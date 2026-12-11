import { assertSegment, buildEnvelope } from './envelope.js'

/**
 * The stream key the Go runner reads: gohorizon:{application}:{environment}:jobs:{pipeline}
 * (docs/architecture/job-wire-contract.md §1).
 *
 * @param {{ application: string, environment: string, pipeline: string }} identity
 */
export function jobsStreamKey({ application, environment, pipeline }) {
  assertSegment(application, 'application')
  assertSegment(environment, 'environment')
  assertSegment(pipeline, 'pipeline')

  return `gohorizon:${application}:${environment}:jobs:${pipeline}`
}

/**
 * Publishes one job and returns its id. The Redis client must not set a keyPrefix: the stream key is written
 * literally, and a prefix would put the job where the runner never looks.
 *
 * XADD carries no MAXLEN. A job is work that has not run, and trimming it would discard it.
 *
 * @param {{ xadd: (...args: unknown[]) => Promise<unknown> }} redis an ioredis client, or anything with xadd
 * @param {{ application: string, environment: string }} identity
 * @param {{
 *   pipeline: string,
 *   handler: string,
 *   idempotencyKey: string,
 *   payload: Record<string, unknown>,
 *   timeoutSeconds?: number,
 *   maxAttempts?: number,
 *   jobId?: string,
 * }} job
 * @returns {Promise<string>} the job id
 */
export async function publish(redis, identity, job) {
  const key = jobsStreamKey({ ...identity, pipeline: job.pipeline })
  const { jobId, json } = buildEnvelope({ application: identity.application, ...job })

  await redis.xadd(key, '*', 'payload', json)

  return jobId
}
