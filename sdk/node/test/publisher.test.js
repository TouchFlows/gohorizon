import assert from 'node:assert/strict'
import { test } from 'node:test'

import { jobsStreamKey, publish } from '../src/index.js'

const identity = { application: 'bots', environment: 'production' }
const job = {
  pipeline: 'talkwalker-customer',
  handler: 'talkwalker.upsert',
  idempotencyKey: 'message-1',
  payload: { url: 'https://example.com/a' },
  jobId: 'job-1',
}

test('builds the stream key the runner reads', () => {
  assert.equal(jobsStreamKey({ ...identity, pipeline: 'talkwalker-customer' }), 'gohorizon:bots:production:jobs:talkwalker-customer')
  assert.throws(() => jobsStreamKey({ ...identity, pipeline: 'Talkwalker' }), /pipeline/)
  assert.throws(() => jobsStreamKey({ ...identity, environment: 'prod_1' }), /environment/)
})

test('appends one entry with XADD, no MAXLEN, and the envelope in the payload field', async () => {
  const calls = []
  const redis = { xadd: async (...args) => calls.push(args) }

  const jobId = await publish(redis, identity, job)

  assert.equal(jobId, 'job-1')
  assert.equal(calls.length, 1)
  const [key, id, field, value, ...rest] = calls[0]
  assert.equal(key, 'gohorizon:bots:production:jobs:talkwalker-customer')
  assert.equal(id, '*')
  assert.equal(field, 'payload')
  assert.deepEqual(rest, [])
  assert.equal(JSON.parse(value).job_id, 'job-1')
})

test('refuses a job before it reaches Redis', async () => {
  let written = false
  const redis = { xadd: async () => (written = true) }

  await assert.rejects(publish(redis, identity, { ...job, idempotencyKey: '' }), /idempotency key is required/)
  assert.equal(written, false)
})

const liveURL = process.env.GOHORIZON_REDIS_URL

test('the entry reads back from a live Redis with the same envelope', { skip: !liveURL && 'set GOHORIZON_REDIS_URL' }, async () => {
  const { default: Redis } = await import('ioredis')
  const redis = new Redis(liveURL)
  const live = { application: 'sdk-test', environment: 'test' }
  const pipeline = `sdk-${Date.now()}`
  const key = jobsStreamKey({ ...live, pipeline })

  try {
    await publish(redis, live, { ...job, pipeline })
    const entries = await redis.xrange(key, '-', '+')

    assert.equal(entries.length, 1)
    const [[, fields]] = entries
    assert.equal(fields[0], 'payload')
    assert.equal(JSON.parse(fields[1]).job_id, 'job-1')
  } finally {
    await redis.del(key)
    redis.disconnect()
  }
})
