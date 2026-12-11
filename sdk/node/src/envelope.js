import { randomUUID } from 'node:crypto'

// The envelope as the Go runner reads it (docs/architecture/job-wire-contract.md §2). The bounds mirror
// pkg/jobs/envelope.go and packages/laravel/src/Jobs/JobPublisher.php, so a job refused here would be refused there.
export const PROTOCOL_VERSION = 1
export const MAX_PAYLOAD_BYTES = 1048576
export const MAX_KEY_BYTES = 200
export const MAX_JOB_ID_BYTES = 128

const segmentRE = /^[a-z0-9][a-z0-9-]*$/
const handlerRE = /^[A-Za-z0-9][A-Za-z0-9._:-]*$/

export function assertSegment(value, label) {
  if (typeof value !== 'string' || !segmentRE.test(value)) {
    throw new TypeError(`GoHorizon ${label} "${value}" must match ^[a-z0-9][a-z0-9-]*$`)
  }
}

function assertBytes(value, max, label) {
  const bytes = Buffer.byteLength(value)
  if (bytes > max) {
    throw new RangeError(`GoHorizon ${label} is ${bytes} bytes, longer than the ${max} the runner carries`)
  }
}

/**
 * Builds one envelope. The returned json is the value of the stream entry's `payload` field.
 *
 * @param {{
 *   application: string,
 *   pipeline: string,
 *   handler: string,
 *   idempotencyKey: string,
 *   payload: Record<string, unknown>,
 *   timeoutSeconds?: number,
 *   maxAttempts?: number,
 *   jobId?: string,
 * }} job
 * @returns {{ jobId: string, json: string }}
 */
export function buildEnvelope(job) {
  const { application, pipeline, handler, idempotencyKey, payload } = job
  const timeoutSeconds = job.timeoutSeconds ?? 0
  const maxAttempts = job.maxAttempts ?? 5
  const jobId = job.jobId ?? randomUUID()

  assertSegment(application, 'application')
  assertSegment(pipeline, 'pipeline')

  if (typeof handler !== 'string' || !handlerRE.test(handler)) {
    throw new TypeError(`GoHorizon handler "${handler}" must match ^[A-Za-z0-9][A-Za-z0-9._:-]*$`)
  }
  assertBytes(handler, MAX_KEY_BYTES, 'handler')

  if (typeof idempotencyKey !== 'string' || idempotencyKey === '') {
    throw new TypeError('GoHorizon idempotency key is required: it is the key the handler uses to make a redelivery a no-op')
  }
  assertBytes(idempotencyKey, MAX_KEY_BYTES, 'idempotency key')

  if (!Number.isInteger(timeoutSeconds) || timeoutSeconds < 0) {
    throw new RangeError('GoHorizon timeout_seconds must be a whole number of zero or more')
  }
  // Zero would mean no limit on the runner. A published job must be able to end in the dead-letter stream.
  if (!Number.isInteger(maxAttempts) || maxAttempts < 1) {
    throw new RangeError(`GoHorizon limits.max_attempts must be a whole number of at least 1, got ${maxAttempts}`)
  }

  if (payload === null || typeof payload !== 'object' || Array.isArray(payload)) {
    throw new TypeError('GoHorizon job payload must be a JSON object: the handler decodes named fields')
  }
  if (Object.keys(payload).length === 0) {
    throw new TypeError('GoHorizon job payload is required')
  }

  const payloadJSON = JSON.stringify(payload)
  if (Buffer.byteLength(payloadJSON) > MAX_PAYLOAD_BYTES) {
    throw new RangeError(
      `GoHorizon job payload is ${Buffer.byteLength(payloadJSON)} bytes, larger than the ${MAX_PAYLOAD_BYTES} the runner carries`,
    )
  }

  assertBytes(jobId, MAX_JOB_ID_BYTES, 'job id')

  const json = JSON.stringify({
    protocol_version: PROTOCOL_VERSION,
    job_id: jobId,
    application,
    pipeline,
    handler,
    idempotency_key: idempotencyKey,
    payload,
    limits: { timeout_seconds: timeoutSeconds, max_attempts: maxAttempts },
  })

  return { jobId, json }
}
