// Publishes one job through the SDK, for the Go conformance test (tests/integration/conformance_node_test.go).
// Usage: node publish-job.mjs <pipeline> <handler> <idempotency-key> <payload-json> [max-attempts]
// Reads GOHORIZON_APPLICATION, GOHORIZON_ENVIRONMENT, REDIS_HOST, REDIS_PORT and REDIS_DB. Prints the job id on
// success; on a refusal it prints the message and exits 1, and it writes nothing to Redis.
import Redis from 'ioredis'

import { publish } from '../../src/index.js'

const [pipeline, handler, idempotencyKey, payloadJSON, maxAttempts] = process.argv.slice(2)

const redis = new Redis({
  host: process.env.REDIS_HOST ?? '127.0.0.1',
  port: Number(process.env.REDIS_PORT ?? 6379),
  db: Number(process.env.REDIS_DB ?? 0),
  lazyConnect: true,
})

try {
  const identity = {
    application: process.env.GOHORIZON_APPLICATION,
    environment: process.env.GOHORIZON_ENVIRONMENT,
  }
  const jobId = await publish(redis, identity, {
    pipeline,
    handler,
    idempotencyKey,
    payload: JSON.parse(payloadJSON),
    maxAttempts: maxAttempts === undefined ? undefined : Number(maxAttempts),
  })
  process.stdout.write(`${jobId}\n`)
} catch (error) {
  process.stdout.write(`${error.message}\n`)
  process.exitCode = 1
} finally {
  redis.disconnect()
}
