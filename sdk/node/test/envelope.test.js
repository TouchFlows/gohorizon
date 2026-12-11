import assert from 'node:assert/strict'
import { test } from 'node:test'

import { buildEnvelope, MAX_PAYLOAD_BYTES } from '../src/index.js'

const base = {
  application: 'bots',
  pipeline: 'talkwalker-customer',
  handler: 'talkwalker.upsert',
  idempotencyKey: 'message-1',
  payload: { url: 'https://example.com/a' },
}

test('builds the v1 envelope the runner reads', () => {
  const { jobId, json } = buildEnvelope({ ...base, timeoutSeconds: 60, maxAttempts: 3, jobId: 'job-1' })
  const envelope = JSON.parse(json)

  assert.deepEqual(envelope, {
    protocol_version: 1,
    job_id: 'job-1',
    application: 'bots',
    pipeline: 'talkwalker-customer',
    handler: 'talkwalker.upsert',
    idempotency_key: 'message-1',
    payload: { url: 'https://example.com/a' },
    limits: { timeout_seconds: 60, max_attempts: 3 },
  })
  assert.equal(jobId, 'job-1')
})

test('defaults the limits and gives each job its own id', () => {
  const first = JSON.parse(buildEnvelope(base).json)
  const second = JSON.parse(buildEnvelope(base).json)

  assert.deepEqual(first.limits, { timeout_seconds: 0, max_attempts: 5 })
  assert.notEqual(first.job_id, second.job_id)
  assert.ok(first.job_id.length > 0 && first.job_id.length <= 128)
})

test('accepts a handler name of 200 bytes and refuses 201', () => {
  assert.doesNotThrow(() => buildEnvelope({ ...base, handler: 'h'.repeat(200) }))
  assert.throws(() => buildEnvelope({ ...base, handler: 'h'.repeat(201) }), /201 bytes/)
})

test('accepts an idempotency key of 200 bytes and refuses 201', () => {
  assert.doesNotThrow(() => buildEnvelope({ ...base, idempotencyKey: 'k'.repeat(200) }))
  assert.throws(
    () => buildEnvelope({ ...base, idempotencyKey: 'k'.repeat(201) }),
    /idempotency key is 201 bytes, longer than the 200/,
  )
})

test('measures the idempotency key in bytes, not characters', () => {
  // 100 two-byte characters are 200 bytes and must pass; 101 are 202 bytes and must not.
  assert.doesNotThrow(() => buildEnvelope({ ...base, idempotencyKey: 'é'.repeat(100) }))
  assert.throws(() => buildEnvelope({ ...base, idempotencyKey: 'é'.repeat(101) }), /202 bytes/)
})

test('accepts a payload of exactly 1 MiB and refuses one byte more', () => {
  // {"data":""} is 11 bytes around the string, so this length makes the whole payload exactly MAX_PAYLOAD_BYTES.
  const exact = { data: 'a'.repeat(MAX_PAYLOAD_BYTES - 11) }
  assert.equal(Buffer.byteLength(JSON.stringify(exact)), MAX_PAYLOAD_BYTES)
  assert.doesNotThrow(() => buildEnvelope({ ...base, payload: exact }))

  const over = { data: 'a'.repeat(MAX_PAYLOAD_BYTES - 10) }
  assert.throws(() => buildEnvelope({ ...base, payload: over }), /larger than the 1048576/)
})

test('refuses a payload that is empty, a list, or not an object', () => {
  assert.throws(() => buildEnvelope({ ...base, payload: {} }), /payload is required/)
  assert.throws(() => buildEnvelope({ ...base, payload: [1, 2] }), /must be a JSON object/)
  assert.throws(() => buildEnvelope({ ...base, payload: null }), /must be a JSON object/)
  assert.throws(() => buildEnvelope({ ...base, payload: 'text' }), /must be a JSON object/)
})

test('refuses a limit that would let a job run without bound', () => {
  assert.throws(() => buildEnvelope({ ...base, maxAttempts: 0 }), /at least 1, got 0/)
  assert.throws(() => buildEnvelope({ ...base, timeoutSeconds: -1 }), /zero or more/)
  assert.throws(() => buildEnvelope({ ...base, maxAttempts: 1.5 }), /whole number/)
})

test('refuses a name the runner would not route', () => {
  assert.throws(() => buildEnvelope({ ...base, application: 'Bots' }), /application/)
  assert.throws(() => buildEnvelope({ ...base, pipeline: 'talkwalker_customer' }), /pipeline/)
  assert.throws(() => buildEnvelope({ ...base, handler: '' }), /handler/)
  assert.throws(() => buildEnvelope({ ...base, handler: 'has space' }), /handler/)
  assert.throws(() => buildEnvelope({ ...base, idempotencyKey: '' }), /idempotency key is required/)
})
