<?php

declare(strict_types=1);

namespace GoHorizon\Laravel\Tests;

use GoHorizon\Laravel\GoHorizonServiceProvider;
use GoHorizon\Laravel\Jobs\JobPublisher;
use GoHorizon\Laravel\Redis\Keys;
use Illuminate\Contracts\Redis\Factory;
use InvalidArgumentException;
use RuntimeException;
use Orchestra\Testbench\TestCase;
use PHPUnit\Framework\Attributes\DataProvider;

final class JobPublisherTest extends TestCase
{
    protected function getPackageProviders($app): array
    {
        return [GoHorizonServiceProvider::class];
    }

    protected function defineEnvironment($app): void
    {
        $app['config']->set('gohorizon.application', 'production');
        $app['config']->set('gohorizon.environment', 'production');
        $app['config']->set('gohorizon.telemetry.enabled', false);
    }

    /**
     * The whole cross-language contract in one test: the stream key, the entry's
     * `payload` field, and the envelope the Go runner decodes. Its Go counterpart is
     * internal/jobs/envelope_test.go; changing either side is a protocol change.
     */
    public function test_it_writes_the_envelope_the_go_runner_reads_under_payload(): void
    {
        $redis = new RecordingRedis();
        $publisher = new JobPublisher($redis, null, new Keys('production', 'production'));

        $jobID = $publisher->publish(
            'provider-ingestion',
            'provider.fetch-and-store',
            'provider-a:record:12345',
            ['source' => 'provider-a', 'record_id' => '12345', 'data' => ['total' => 420]],
            120,
        );

        self::assertCount(1, $redis->commands);
        $command = $redis->commands[0];

        self::assertSame('XADD', $command[0]);
        self::assertSame('gohorizon:production:production:jobs:provider-ingestion', $command[1]);
        self::assertSame('*', $command[2]);
        self::assertSame('payload', $command[3]);
        self::assertNotContains('MAXLEN', $command, 'a published job is not an observation to trim');

        $envelope = json_decode($command[4], true, flags: JSON_THROW_ON_ERROR);

        self::assertSame(1, $envelope['protocol_version']);
        self::assertMatchesRegularExpression('/^[0-9A-HJKMNP-TV-Z]{26}$/', $envelope['job_id']);
        self::assertSame($envelope['job_id'], $jobID);
        self::assertSame('production', $envelope['application']);
        self::assertSame('provider-ingestion', $envelope['pipeline']);
        self::assertSame('provider.fetch-and-store', $envelope['handler']);
        self::assertSame('provider-a:record:12345', $envelope['idempotency_key']);
        self::assertSame(['timeout_seconds' => 120, 'max_attempts' => JobPublisher::DefaultMaxAttempts], $envelope['limits']);
        self::assertSame(['source' => 'provider-a', 'record_id' => '12345', 'data' => ['total' => 420]], $envelope['payload']);
    }

    public function test_a_payload_for_another_handler_is_not_checked_against_the_provider_schema(): void
    {
        $redis = new RecordingRedis();
        $publisher = new JobPublisher($redis, null, new Keys('production', 'production'));

        $publisher->publish(
            'talkwalker-clouds',
            'talkwalker.cloud',
            'talkwalker:cloud:1',
            ['utc' => 1789462283, 'topic' => 'dash-widget', 'value' => ['total' => 42]],
        );

        $envelope = json_decode($redis->commands[0][4], true, flags: JSON_THROW_ON_ERROR);
        self::assertSame('talkwalker.cloud', $envelope['handler']);
        self::assertSame(['utc' => 1789462283, 'topic' => 'dash-widget', 'value' => ['total' => 42]], $envelope['payload']);
    }

    public function test_a_published_job_is_bounded_by_the_default_attempt_limit(): void
    {
        self::assertSame(5, JobPublisher::DefaultMaxAttempts);
    }

    public function test_the_producer_can_set_a_different_attempt_limit(): void
    {
        $redis = new RecordingRedis();
        $publisher = new JobPublisher($redis, null, new Keys('production', 'production'));

        $publisher->publish(
            'provider-ingestion',
            'provider.fetch-and-store',
            'provider-a:record:12345',
            ['source' => 'provider-a', 'record_id' => '12345', 'data' => []],
            0,
            3,
        );

        $envelope = json_decode($redis->commands[0][4], true, flags: JSON_THROW_ON_ERROR);
        self::assertSame(['timeout_seconds' => 0, 'max_attempts' => 3], $envelope['limits']);
    }

    public function test_the_bounded_retention_is_the_go_envelopes_limit(): void
    {
        self::assertSame(1048576, JobPublisher::MaxPayloadBytes);
        self::assertSame(200, JobPublisher::MaxKeyBytes);
        self::assertSame(1, JobPublisher::ProtocolVersion);
    }

    public function test_the_container_supplies_a_publisher(): void
    {
        self::assertInstanceOf(JobPublisher::class, $this->app->make(JobPublisher::class));
    }

    /**
     * @return array<string, array{0: array<string, mixed>, 1: string}>
     */
    public static function unwritableJobs(): array
    {
        return [
            'pipeline that would escape its key' => [['pipeline' => 'Provider Ingestion:1'], 'pipeline'],
            'handler that is not a name' => [['handler' => 'a b'], 'handler'],
            'missing idempotency key' => [['idempotencyKey' => ''], 'idempotency key'],
            'idempotency key past the bound' => [['idempotencyKey' => str_repeat('k', 201)], 'idempotency key'],
            'negative timeout' => [['timeoutSeconds' => -1], 'timeout_seconds'],
            'zero attempts would be no limit' => [['maxAttempts' => 0], 'max_attempts'],
            'negative attempts' => [['maxAttempts' => -2], 'max_attempts'],
            'no payload' => [['payload' => []], 'payload'],
            'payload that is a list' => [['payload' => ['provider-a', '12345']], 'must be a JSON object'],
            'payload with a numeric source' => [['payload' => ['source' => 42, 'record_id' => '1', 'data' => []]], 'source as a non-empty string'],
            'payload without a record id' => [['payload' => ['source' => 'provider-a', 'data' => []]], 'record_id'],
            'payload without data' => [['payload' => ['source' => 'provider-a', 'record_id' => '1']], 'requires data'],
            'payload whose observed_at is not RFC 3339' => [['payload' => ['source' => 'provider-a', 'record_id' => '1', 'observed_at' => 'yesterday', 'data' => []]], 'RFC 3339'],
            'payload that is not valid UTF-8' => [['payload' => ['source' => "provider-\xB1", 'record_id' => '12345', 'data' => []]], 'cannot be encoded'],
            'payload past the bound' => [['payload' => [
                'source' => 'provider-a',
                'record_id' => '12345',
                'data' => str_repeat('x', 1048577),
            ]], 'larger than'],
        ];
    }

    /**
     * Every refusal happens before the connection is asked for anything, so a producer's
     * mistake never reaches Redis.
     *
     * @param  array<string, mixed>  $overrides
     */
    #[DataProvider('unwritableJobs')]
    public function test_it_refuses_a_job_the_runner_could_not_read(array $overrides, string $expected): void
    {
        $redis = new RecordingRedis();
        $publisher = new JobPublisher($redis, null, new Keys('production', 'production'));

        try {
            $publisher->publish(
                (string) ($overrides['pipeline'] ?? 'provider-ingestion'),
                (string) ($overrides['handler'] ?? 'provider.fetch-and-store'),
                (string) ($overrides['idempotencyKey'] ?? 'provider-a:record:12345'),
                (array) ($overrides['payload'] ?? ['source' => 'provider-a', 'record_id' => '12345']),
                (int) ($overrides['timeoutSeconds'] ?? 0),
                (int) ($overrides['maxAttempts'] ?? JobPublisher::DefaultMaxAttempts),
            );
            self::fail('the publisher accepted a job the runner could not read');
        } catch (InvalidArgumentException $e) {
            self::assertStringContainsString($expected, $e->getMessage());
        }

        self::assertSame([], $redis->commands, 'a refused job must not reach Redis');
    }

    #[DataProvider('validPayloadFixtures')]
    public function test_it_publishes_every_valid_payload_fixture_the_go_runner_accepts(array $payload): void
    {
        $redis = new RecordingRedis();
        $publisher = new JobPublisher($redis, null, new Keys('production', 'production'));

        $publisher->publish('provider-ingestion', 'provider.fetch-and-store', 'provider-a:record:12345', $payload);

        self::assertCount(1, $redis->commands);
        $envelope = json_decode($redis->commands[0][4], true, flags: JSON_THROW_ON_ERROR);
        self::assertSame($payload, $envelope['payload']);
    }

    #[DataProvider('invalidPayloadFixtures')]
    public function test_it_refuses_every_invalid_payload_fixture_the_go_runner_refuses(array $payload): void
    {
        $redis = new RecordingRedis();
        $publisher = new JobPublisher($redis, null, new Keys('production', 'production'));

        try {
            $publisher->publish('provider-ingestion', 'provider.fetch-and-store', 'provider-a:record:12345', $payload);
            self::fail('the publisher accepted a payload the schema refuses');
        } catch (InvalidArgumentException) {
        }

        self::assertSame([], $redis->commands, 'a refused payload must not reach Redis');
    }

    public function test_a_handler_without_a_schema_is_not_checked_against_the_provider_shape(): void
    {
        $redis = new RecordingRedis();
        $publisher = new JobPublisher($redis, null, new Keys('production', 'production'));

        $publisher->publish('reports', 'reports.build-summary', 'report:2026-12', ['month' => '2026-12']);

        self::assertCount(1, $redis->commands);
        $envelope = json_decode($redis->commands[0][4], true, flags: JSON_THROW_ON_ERROR);
        self::assertSame(['month' => '2026-12'], $envelope['payload']);
    }

    public function test_the_bundled_payload_schema_is_the_copy_the_go_runner_reads(): void
    {
        self::assertSame(
            file_get_contents(dirname(__DIR__, 3).'/pkg/jobs/schemas/provider.fetch-and-store/v1.json'),
            file_get_contents(dirname(__DIR__).'/src/Jobs/schemas/provider.fetch-and-store.v1.json'),
            'the package schema must stay byte-identical to pkg/jobs/schemas, which the Go runner reads',
        );
    }

    /**
     * The same fixtures the Go runner's tests read (pkg/jobs/schemas): one set of examples, two suites.
     *
     * @return array<string, array{0: array<string, mixed>}>
     */
    public static function validPayloadFixtures(): array
    {
        return self::payloadFixtures('valid');
    }

    /**
     * @return array<string, array{0: array<string, mixed>}>
     */
    public static function invalidPayloadFixtures(): array
    {
        return self::payloadFixtures('invalid');
    }

    /**
     * @return array<string, array{0: array<string, mixed>}>
     */
    private static function payloadFixtures(string $kind): array
    {
        $files = glob(dirname(__DIR__, 3).'/pkg/jobs/schemas/provider.fetch-and-store/fixtures/'.$kind.'/*.json') ?: [];
        if ($files === []) {
            throw new RuntimeException("no $kind payload fixtures found");
        }

        $fixtures = [];
        foreach ($files as $file) {
            $fixtures[basename($file)] = [json_decode(file_get_contents($file), true, flags: JSON_THROW_ON_ERROR)];
        }

        return $fixtures;
    }
}

/**
 * RecordingRedis is the Factory and the connection in one: it records the raw commands the
 * publisher issues, so the test proves what lands in Redis without a server.
 */
final class RecordingRedis implements Factory
{
    /** @var list<array<int, string>> */
    public array $commands = [];

    public function connection($name = null): self
    {
        return $this;
    }

    /**
     * @param  array<int, string>  $command
     */
    public function executeRaw(array $command): int
    {
        $this->commands[] = $command;

        return 1;
    }
}
