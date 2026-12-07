<?php

declare(strict_types=1);

namespace GoHorizon\Laravel\Jobs;

use GoHorizon\Laravel\Redis\Keys;
use Illuminate\Contracts\Redis\Factory;
use Illuminate\Redis\Connections\PredisConnection;
use Illuminate\Support\Str;
use InvalidArgumentException;
use JsonException;
use Opis\JsonSchema\Errors\ValidationError;
use Opis\JsonSchema\Validator;
use Throwable;

/**
 * Publishes a job to the GoHorizon job stream: the language-neutral envelope the Go
 * runner reads (docs/adr/0015, handoff §4). This is the only producer of a pipeline's
 * work; the Go service claims it, executes it and acknowledges it.
 */
final class JobPublisher
{
    /**
     * The only envelope version the Go runner reads. A later version there is a Go
     * release first, not a field the runner can ignore.
     */
    public const ProtocolVersion = 1;

    /**
     * How many deliveries a job gets before the runner dead-letters it. Five outlasts a short
     * database or Redis outage without leaving a malformed payload to retry forever.
     */
    public const DefaultMaxAttempts = 5;

    /** Equals jobs.MaxPayloadBytes in internal/jobs/envelope.go. */
    public const MaxPayloadBytes = 1048576;

    /** Equals jobs.MaxIdempotencyKeyLength in internal/jobs/envelope.go. */
    public const MaxKeyBytes = 200;

    /**
     * The payload schema of each handler that has one, as the copy under src/Jobs/schemas. A handler
     * missing from this map is not checked for shape; its payload need only be a JSON object.
     */
    private const PayloadSchemas = [
        'provider.fetch-and-store' => __DIR__.'/schemas/provider.fetch-and-store.v1.json',
    ];

    private const Rfc3339Pattern = '/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})$/';

    public function __construct(
        private readonly Factory $redis,
        private readonly ?string $connection,
        private readonly Keys $keys,
    ) {
    }

    /**
     * Publishes one job and returns its id, so the producer can name the delivery in
     * its own record.
     *
     * The payload is the handler's documented business payload, not a serialized
     * Laravel job: the Go handler decodes it, and the service never unserializes PHP.
     *
     * @param  array<string, mixed>  $payload
     */
    public function publish(
        string $pipeline,
        string $handler,
        string $idempotencyKey,
        array $payload,
        int $timeoutSeconds = 0,
        int $maxAttempts = self::DefaultMaxAttempts,
    ): string {
        $envelope = $this->envelope($pipeline, $handler, $idempotencyKey, $payload, $timeoutSeconds, $maxAttempts);

        $redis = $this->redis->connection($this->connection);
        $this->xadd($redis, $this->keys->jobs($pipeline), $envelope['json']);

        return $envelope['job_id'];
    }

    /**
     * Builds one envelope as the Go runner reads it: the entry's `payload` field
     * holds this document, which is what internal/jobs/runner.go decodes.
     *
     * @param  array<string, mixed>  $payload
     * @return array{job_id: string, json: string}
     */
    public function envelope(
        string $pipeline,
        string $handler,
        string $idempotencyKey,
        array $payload,
        int $timeoutSeconds = 0,
        int $maxAttempts = self::DefaultMaxAttempts,
    ): array {
        // Keys::jobs() refuses a pipeline that would escape its key segment.
        $this->keys->jobs($pipeline);

        // The same alphabet the Go envelope validates, so a name the runner routes on
        // cannot be one it refuses to decode.
        if (preg_match('/^[A-Za-z0-9][A-Za-z0-9._:-]*$/', $handler) !== 1) {
            throw new InvalidArgumentException(
                sprintf('GoHorizon handler "%s" must match ^[A-Za-z0-9][A-Za-z0-9._:-]*$', $handler)
            );
        }
        self::assertKeyLength($handler, 'handler');

        if ($idempotencyKey === '') {
            throw new InvalidArgumentException(
                'GoHorizon idempotency key is required: it is the key the application\'s own transaction makes a redelivery a no-op'
            );
        }
        self::assertKeyLength($idempotencyKey, 'idempotency key');

        if ($timeoutSeconds < 0) {
            throw new InvalidArgumentException('GoHorizon timeout_seconds must be zero or positive');
        }
        // Zero would mean no limit on the runner, and a published job must be able to end in the
        // dead-letter stream rather than retry forever.
        if ($maxAttempts < 1) {
            throw new InvalidArgumentException(sprintf(
                'GoHorizon limits.max_attempts must be at least 1, got %d: a published job must be bounded',
                $maxAttempts,
            ));
        }
        if ($payload === []) {
            throw new InvalidArgumentException('GoHorizon job payload is required');
        }
        // The Go handler decodes into a struct, and json.Unmarshal refuses a JSON array
        // there. A list is a payload no delivery can execute, so it is refused here rather
        // than delivered and retried until it exhausts its attempts.
        if (array_is_list($payload)) {
            throw new InvalidArgumentException(
                'GoHorizon job payload must be a JSON object: the handler decodes named fields, and a list cannot be decoded'
            );
        }
        $this->assertPayloadShape($handler, $payload);

        $jobID = (string) Str::ulid();

        try {
            $encoded = json_encode([
                'protocol_version' => self::ProtocolVersion,
                'job_id' => $jobID,
                'application' => $this->keys->application(),
                'pipeline' => $pipeline,
                'handler' => $handler,
                'idempotency_key' => $idempotencyKey,
                'payload' => $payload,
                'limits' => ['timeout_seconds' => $timeoutSeconds, 'max_attempts' => $maxAttempts],
            ], JSON_UNESCAPED_SLASHES | JSON_UNESCAPED_UNICODE | JSON_THROW_ON_ERROR);
        } catch (Throwable $e) {
            throw new InvalidArgumentException('GoHorizon job payload cannot be encoded: '.$e->getMessage(), 0, $e);
        }

        // Measured on the payload alone, because that is the bound the runner applies.
        $payloadBytes = strlen((string) json_encode($payload, JSON_UNESCAPED_SLASHES | JSON_UNESCAPED_UNICODE));
        if ($payloadBytes > self::MaxPayloadBytes) {
            throw new InvalidArgumentException(sprintf(
                'GoHorizon job payload is %d bytes, larger than the %d the runner carries; give the job a pipeline, not a bigger message',
                $payloadBytes,
                self::MaxPayloadBytes,
            ));
        }

        return ['job_id' => $jobID, 'json' => $encoded];
    }

    /**
     * XADD is issued as a raw command for the same reason telemetry is: Laravel gives a
     * Redis connection a key prefix derived from APP_NAME, and the Go runner reads the
     * literal `gohorizon:{application}:{environment}:jobs:{pipeline}` stream key
     * (docs/adr/0003). A normal command would land under a prefix GoHorizon cannot
     * know, and the job would silently never run.
     *
     * There is no MAXLEN here: a telemetry entry is an observation that can be trimmed,
     * while a published job is work that has not run, and trimming it would discard it
     * (docs/adr/0015 item 4).
     */
    private function xadd(object $connection, string $stream, string $envelope): void
    {
        $command = ['XADD', $stream, '*', 'payload', $envelope];

        if ($connection instanceof PredisConnection) {
            $connection->client()->executeRaw($command);

            return;
        }

        $connection->executeRaw($command);
    }

    /**
     * The handler's payload shape is the schema the Go runner's tests also read (the copy under
     * src/Jobs/schemas). The byte bound on source and record_id stays here, because JSON Schema counts
     * characters and the runner bounds bytes.
     *
     * @param  array<string, mixed>  $payload
     */
    private function assertPayloadShape(string $handler, array $payload): void
    {
        $schemaPath = self::PayloadSchemas[$handler] ?? null;
        if ($schemaPath === null) {
            return;
        }

        foreach (['source', 'record_id'] as $field) {
            if (is_string($payload[$field] ?? null) && strlen($payload[$field]) > self::MaxKeyBytes) {
                throw new InvalidArgumentException(sprintf(
                    'GoHorizon job payload %s is %d bytes, longer than the %d the handler indexes',
                    $field,
                    strlen($payload[$field]),
                    self::MaxKeyBytes,
                ));
            }
        }

        try {
            $instance = json_decode(json_encode($payload, JSON_THROW_ON_ERROR), flags: JSON_THROW_ON_ERROR);
        } catch (JsonException $e) {
            throw new InvalidArgumentException('GoHorizon job payload cannot be encoded: '.$e->getMessage(), 0, $e);
        }

        $result = self::payloadValidator()->validate(
            $instance,
            json_decode(file_get_contents($schemaPath), flags: JSON_THROW_ON_ERROR),
        );

        if (! $result->isValid()) {
            throw new InvalidArgumentException(self::payloadShapeMessage($result->error()));
        }
    }

    private static function payloadValidator(): Validator
    {
        $validator = new Validator;
        // JSON Schema's date-time makes the offset optional; RFC 3339 requires it, and the Go runner
        // refuses a value without one, so the publisher refuses it here too.
        $validator->parser()->getFormatResolver()->registerCallable(
            'string',
            'date-time',
            static fn (string $value): bool => preg_match(self::Rfc3339Pattern, $value) === 1,
        );

        return $validator;
    }

    /**
     * Keeps the refusal wording the publisher has always used, so a producer's log line does not change
     * when the check moves from hand-written code to the schema.
     */
    private static function payloadShapeMessage(ValidationError $error): string
    {
        while ($error->subErrors() !== []) {
            $error = $error->subErrors()[0];
        }

        $field = $error->data()->path()[0] ?? null;

        if ($error->keyword() === 'required') {
            $missing = $error->args()['missing'];

            return in_array('data', $missing, true)
                ? 'GoHorizon job payload requires data'
                : sprintf('GoHorizon job payload requires %s as a non-empty string', $missing[0]);
        }

        return match (true) {
            $field === null => 'GoHorizon job payload must be a JSON object: the handler decodes named fields, and a list cannot be decoded',
            $field === 'observed_at' => 'GoHorizon job payload observed_at must be an RFC 3339 string (for example 2026-12-01T10:00:00Z)',
            $field === 'source', $field === 'record_id' => sprintf('GoHorizon job payload requires %s as a non-empty string', $field),
            default => 'GoHorizon job payload does not match its schema: '.$error->message(),
        };
    }

    private static function assertKeyLength(string $value, string $label): void
    {
        if (strlen($value) > self::MaxKeyBytes) {
            throw new InvalidArgumentException(sprintf(
                'GoHorizon %s is %d bytes, longer than the %d the runner carries',
                $label,
                strlen($value),
                self::MaxKeyBytes,
            ));
        }
    }
}
