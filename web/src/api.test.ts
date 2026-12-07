import { afterEach, describe, expect, it, vi } from 'vitest'
import {
  AdminActionError,
  FailedJobsUnavailable,
  HistoryUnavailable,
  Unauthorized,
  deleteFailedJob,
  fetchDeadJobs,
  fetchFailedJobs,
  fetchHistory,
  fetchJobs,
  isCapabilities,
  isDeadJobPage,
  isFailedJobPage,
  isHealthReport,
  isHistory,
  isJobPage,
  rereadCapabilities,
  purgeDeadJob,
  requeueDeadJob,
  retryFailedJob,
} from './api'

const report = {
  status: 'ok',
  version: '0.1.0-m1',
  uptime_seconds: 17,
  lock: { held: true, degraded: false },
  telemetry: { events: 0, duplicates: 0, invalid: 0, errors: 0, failing: false },
  queues: { depths: [] },
  supervisors: [],
}

const history = {
  queue: 'default',
  resolution: 'minute',
  from: '2026-11-21T12:00:00Z',
  to: '2026-11-21T12:05:00Z',
  buckets: [{ start: '2026-11-21T12:00:00Z', processed: 1, released: 0, failed: 0, timed_out: 0, duration_ms: 120 }],
}

describe('isHistory', () => {
  it('accepts a history the chart can draw', () => {
    expect(isHistory(history)).toBe(true)
    expect(isHistory({ ...history, buckets: [] })).toBe(true)
  })

  it('rejects a bucket without the counters a column needs', () => {
    expect(isHistory({ ...history, buckets: [{ start: '2026-11-21T12:00:00Z', processed: 1 }] })).toBe(false)
    expect(isHistory({ ...history, resolution: 'weekly' })).toBe(false)
    expect(isHistory({ ...history, buckets: null })).toBe(false)
  })

  it('rejects a bucket whose duration the screen would draw as NaN', () => {
    expect(
      isHistory({
        ...history,
        buckets: [
          { start: '2026-11-21T12:00:00Z', processed: 1, released: 0, failed: 0, timed_out: 0 },
        ],
      }),
    ).toBe(false)
  })
})

const jobPage = {
  jobs: [
    {
      id: '1774191600000-0',
      job_id: '7',
      uuid: '',
      class: 'App\\Jobs\\Marker',
      queue: 'default',
      connection: 'default',
      outcome: 'failed',
      attempts: 3,
      duration_ms: 120,
      finished_at: '2026-11-21T20:40:00Z',
      exception: { class: 'RuntimeException', message: 'boom' },
    },
  ],
  next_before: '',
}

describe('isJobPage', () => {
  it('accepts a page whose attempt failed and one whose attempt did not', () => {
    expect(isJobPage(jobPage)).toBe(true)
    expect(isJobPage({ jobs: [{ ...jobPage.jobs[0], exception: null }], next_before: 'c1' })).toBe(true)
    expect(isJobPage({ jobs: [], next_before: '' })).toBe(true)
  })

  it('rejects an attempt that omits the exception instead of saying there was none', () => {
    const withoutException: Record<string, unknown> = { ...jobPage.jobs[0] }
    delete withoutException.exception

    expect(isJobPage({ jobs: [withoutException], next_before: '' })).toBe(false)
  })

  it('rejects a page or attempt missing what the table reads', () => {
    expect(isJobPage({ jobs: jobPage.jobs })).toBe(false)
    expect(isJobPage({ ...jobPage, jobs: [{ ...jobPage.jobs[0], outcome: 7 }] })).toBe(false)
    expect(isJobPage({ ...jobPage, jobs: [{ ...jobPage.jobs[0], exception: { class: 'E' } }] })).toBe(false)
    expect(isJobPage(null)).toBe(false)
  })

  it('rejects an attempt without the identity the detail panel prints', () => {
    const withoutUuid: Record<string, unknown> = { ...jobPage.jobs[0] }
    delete withoutUuid.uuid
    const withoutJobID: Record<string, unknown> = { ...jobPage.jobs[0] }
    delete withoutJobID.job_id

    expect(isJobPage({ jobs: [withoutUuid], next_before: '' })).toBe(false)
    expect(isJobPage({ jobs: [withoutJobID], next_before: '' })).toBe(false)
  })
})

const failedPage = {
  failed_jobs: [
    {
      id: 'e0a1c2d3-4b5f-4a6b-8c7d-9e0f1a2b3c4d',
      uuid: 'e0a1c2d3-4b5f-4a6b-8c7d-9e0f1a2b3c4d',
      connection: 'redis',
      queue: 'default',
      job: 'App\\Jobs\\AlwaysFails',
      failed_at: '2026-11-26 09:30:00',
      exception: 'RuntimeException: boom',
    },
  ],
  next_before: '',
}

describe('isFailedJobPage', () => {
  it('accepts a page of the application failed store', () => {
    expect(isFailedJobPage(failedPage)).toBe(true)
    expect(isFailedJobPage({ failed_jobs: [], next_before: 'cursor' })).toBe(true)
  })

  it('rejects a record missing what the row or the actions take', () => {
    for (const field of ['id', 'uuid', 'queue', 'job', 'failed_at', 'exception']) {
      const without: Record<string, unknown> = { ...failedPage.failed_jobs[0] }
      delete without[field]
      expect(isFailedJobPage({ failed_jobs: [without], next_before: '' }), field).toBe(false)
    }
  })

  it('rejects a page without its cursor or record list', () => {
    expect(isFailedJobPage({ failed_jobs: failedPage.failed_jobs })).toBe(false)
    expect(isFailedJobPage({ ...failedPage, failed_jobs: null })).toBe(false)
    expect(isFailedJobPage(null)).toBe(false)
  })
})

// failed-job answers, as the service sends them: the queue is detail history supplies, so a
// pruned attempt or a deployment with history disabled answers with an empty or absent name.
function failedJobAnswer(status: number, body: unknown): void {
  vi.stubGlobal('fetch', vi.fn(async () => ({ status, json: async () => body }) as Response))
}

describe('failed job actions', () => {
  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it('resolves a retry whose answer names no queue', async () => {
    // readCSRFToken reads the cookie, so the action needs a document under test.
    vi.stubGlobal('document', { cookie: '' })
    failedJobAnswer(202, { job: 'e0a1c2d3-4b5f-4a6b-8c7d-9e0f1a2b3c4d', queue: '' })

    await expect(retryFailedJob('e0a1c2d3-4b5f-4a6b-8c7d-9e0f1a2b3c4d')).resolves.toBe('')
  })

  it('resolves a delete whose answer carries no queue field', async () => {
    vi.stubGlobal('document', { cookie: '' })
    failedJobAnswer(200, { job: 'e0a1c2d3-4b5f-4a6b-8c7d-9e0f1a2b3c4d' })

    await expect(deleteFailedJob('e0a1c2d3-4b5f-4a6b-8c7d-9e0f1a2b3c4d')).resolves.toBe('')
  })

  it('still answers with the queue when the service named one', async () => {
    vi.stubGlobal('document', { cookie: '' })
    failedJobAnswer(202, { job: 'e0a1c2d3-4b5f-4a6b-8c7d-9e0f1a2b3c4d', queue: 'default' })

    await expect(retryFailedJob('e0a1c2d3-4b5f-4a6b-8c7d-9e0f1a2b3c4d')).resolves.toBe('default')
  })
})

describe('isCapabilities', () => {
  const operations = {
    inspect_queues: true,
    telemetry: true,
    failed_jobs_list: true,
    failed_job_retry: false,
    failed_job_delete: false,
    restart_workers: true,
  }

  it('accepts a descriptor that says which operations work', () => {
    expect(isCapabilities({ available: false, operations, error: 'the package is not installed' })).toBe(true)
  })

  it('rejects a descriptor missing an operation the controls are gated on', () => {
    const withoutRestart: Record<string, unknown> = { ...operations }
    delete withoutRestart.restart_workers

    expect(isCapabilities({ available: true, operations: withoutRestart })).toBe(false)
    expect(isCapabilities({ available: true, operations: { ...operations, failed_job_retry: 'no' } })).toBe(false)
    expect(isCapabilities({ operations })).toBe(false)
    expect(isCapabilities(null)).toBe(false)
  })
})

describe('isHealthReport', () => {
  it('accepts a report the screens can render', () => {
    expect(isHealthReport(report)).toBe(true)
  })

  it('rejects a payload missing a section a screen reads', () => {
    const withoutQueues: Record<string, unknown> = { ...report }
    delete withoutQueues.queues

    expect(isHealthReport(withoutQueues)).toBe(false)
    expect(isHealthReport({ ...report, telemetry: null })).toBe(false)
    expect(isHealthReport({ ...report, lock: null })).toBe(false)
    expect(isHealthReport({ ...report, uptime_seconds: '17' })).toBe(false)
  })

  it('rejects what is not an object', () => {
    expect(isHealthReport(null)).toBe(false)
    expect(isHealthReport('ok')).toBe(false)
  })
})

// rereadAnswer stubs the one request the control makes and answers it with this status and
// body, so the test reads the call the page sends as well as what it does with the reply.
function rereadAnswer(status: number, body: unknown) {
  const fetchMock = vi.fn(async (_url: RequestInfo | URL, _init?: RequestInit) => {
    return { status, json: async () => body } as Response
  })
  vi.stubGlobal('fetch', fetchMock)
  return fetchMock
}

const rereadDescriptor = {
  available: true,
  schema: 1,
  package: 'gohorizon/laravel',
  operations: {
    inspect_queues: true,
    telemetry: true,
    failed_jobs_list: true,
    failed_job_retry: true,
    failed_job_delete: true,
    restart_workers: true,
  },
}

describe('rereadCapabilities', () => {
  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it('asks for a read now, carrying the token a mutation has to echo', async () => {
    vi.stubGlobal('document', { cookie: 'gohorizon_csrf=token-1' })
    const fetchMock = rereadAnswer(200, rereadDescriptor)

    await expect(rereadCapabilities()).resolves.toMatchObject({ available: true })

    const call = fetchMock.mock.calls[0]
    expect(call[0]).toBe('/api/v1/capabilities/refresh')
    expect(call[1]?.method).toBe('POST')
    const headers = (call[1]?.headers ?? {}) as Record<string, string>
    expect(headers['X-CSRF-Token']).toBe('token-1')
  })

  it('rejects an answer that is not a descriptor instead of publishing it', async () => {
    // A refresh that answered something else would otherwise replace the descriptor the controls
    // are gated on with fields that are not there.
    vi.stubGlobal('document', { cookie: '' })
    rereadAnswer(200, { available: true })

    await expect(rereadCapabilities()).rejects.toThrow(
      '/api/v1/capabilities/refresh did not return a capability descriptor',
    )
  })

  it("carries the service's refusal wording and the status that said it", async () => {
    vi.stubGlobal('document', { cookie: '' })
    rereadAnswer(403, { error: 'administrator role required' })

    const failure = rereadCapabilities()
    await expect(failure).rejects.toBeInstanceOf(AdminActionError)
    await expect(failure).rejects.toMatchObject({
      status: 403,
      message: 'administrator role required',
    })
  })

  it('reports an ended session as the 401 it is', async () => {
    vi.stubGlobal('document', { cookie: '' })
    rereadAnswer(401, { error: 'authentication required' })

    await expect(rereadCapabilities()).rejects.toBeInstanceOf(Unauthorized)
  })
})

// Both history screens read their own endpoint, and both are refused the same way: a 503 whose
// sentence is the service's — a store it never opened, or an operation the application's answer
// withholds. The screen can only repeat that sentence if the read carries it.
describe('history refusals', () => {
  afterEach(() => {
    vi.unstubAllGlobals()
  })

  function refusal(status: number, body: unknown): void {
    vi.stubGlobal('fetch', vi.fn(async () => ({ status, json: async () => body }) as Response))
  }

  it("carries the service's reason for both reads, as the reason and the message", async () => {
    const reason = 'the application reports no telemetry stream, so there are no events to show'
    refusal(503, { error: reason })

    for (const read of [() => fetchHistory('queue=default'), () => fetchJobs('')]) {
      const failure = await read().catch((error: unknown) => error)
      expect(failure).toBeInstanceOf(HistoryUnavailable)
      expect((failure as HistoryUnavailable).reason).toBe(reason)
      expect((failure as Error).message).toBe(reason)
    }
  })

  it('still words a refusal whose body carries no sentence', async () => {
    refusal(503, {})

    await expect(fetchHistory('queue=default')).rejects.toMatchObject({
      reason: 'the service answered 503',
    })
  })

  it('never leaves the reason empty, so a screen has something to say', () => {
    // A blank body would otherwise draw "History is unavailable: ." on the screen.
    expect(new HistoryUnavailable('   ').reason).toBe('the service did not say why')
    expect(new HistoryUnavailable('').message).toBe('the service did not say why')
  })
})

// The failed list is the third read the service can refuse, and it refuses it the same way: a 503
// whose sentence is the service's — a store it could not list, or a failed-list payload it does
// not read. The screen used to guess at the first cause for both.
describe('failed list refusals', () => {
  afterEach(() => {
    vi.unstubAllGlobals()
  })

  function refusal(status: number, body: unknown): void {
    vi.stubGlobal('fetch', vi.fn(async () => ({ status, json: async () => body }) as Response))
  }

  it("carries the service's reason, as the reason and the message", async () => {
    const reason = "the application's failed-list command emits schema 2; this GoHorizon reads schema 1"
    refusal(503, { error: reason })

    const failure = await fetchFailedJobs('').catch((error: unknown) => error)
    expect(failure).toBeInstanceOf(FailedJobsUnavailable)
    expect((failure as FailedJobsUnavailable).reason).toBe(reason)
    expect((failure as Error).message).toBe(reason)
  })

  it('still words a refusal whose body carries no sentence', async () => {
    refusal(503, {})

    await expect(fetchFailedJobs('')).rejects.toMatchObject({
      reason: 'the service answered 503',
    })
  })

  it('never leaves the reason empty, so the screen has something to say', () => {
    expect(new FailedJobsUnavailable('  ').reason).toBe('the service did not say why')
    expect(new FailedJobsUnavailable('').message).toBe('the service did not say why')
  })
})

const deadEntry = {
  id: '1733572800000-0',
  source_id: '1733572700000-0',
  attempts: 3,
  category: 'handler',
  dead_at: '2026-12-07T10:00:00Z',
}

const deadPage = { application: 'tenant-admo', pipeline: 'provider', dead_jobs: [deadEntry], next_before: '' }

describe('isDeadJobPage', () => {
  it('accepts a page of entries by id, source, attempts, category and dead time', () => {
    expect(isDeadJobPage(deadPage)).toBe(true)
    expect(isDeadJobPage({ ...deadPage, dead_jobs: [], next_before: '' })).toBe(true)
  })

  it('refuses an entry without its id, source, attempts, category or dead time', () => {
    expect(isDeadJobPage({ ...deadPage, dead_jobs: [{ id: '1-0', attempts: 3 }] })).toBe(false)
    expect(isDeadJobPage({ ...deadPage, dead_jobs: [{ ...deadEntry, attempts: '3' }] })).toBe(false)
    expect(isDeadJobPage({ ...deadPage, dead_jobs: [{ ...deadEntry, category: undefined }] })).toBe(false)
    expect(isDeadJobPage({ ...deadPage, dead_jobs: [{ ...deadEntry, dead_at: undefined }] })).toBe(false)
  })

  it('refuses a page that does not name its application', () => {
    expect(isDeadJobPage({ pipeline: 'provider', dead_jobs: [], next_before: '' })).toBe(false)
  })
})

describe('native dead-letter requests', () => {
  afterEach(() => {
    vi.unstubAllGlobals()
  })

  function answer(status: number, body: unknown) {
    const fetchMock = vi.fn(async (_url: RequestInfo | URL, _init?: RequestInit) => ({
      status,
      json: async () => body,
    }) as Response)
    vi.stubGlobal('fetch', fetchMock)
    return fetchMock
  }

  it('reads the newest fifty entries of the chosen pipeline in its application', async () => {
    const fetchMock = answer(200, deadPage)

    await expect(fetchDeadJobs('tenant-admo', 'provider', '')).resolves.toEqual(deadPage)
    expect(fetchMock.mock.calls[0][0]).toBe('/api/v1/native/tenant-admo/provider/dead?limit=50')
  })

  it('passes the cursor of the page before when reading older entries', async () => {
    const fetchMock = answer(200, { ...deadPage, next_before: '' })

    await fetchDeadJobs('tenant-admo', 'provider', '1733572800000-0')
    expect(fetchMock.mock.calls[0][0]).toBe(
      '/api/v1/native/tenant-admo/provider/dead?limit=50&before=1733572800000-0',
    )
  })

  it('names the refusal the service gives for a pipeline it does not run', async () => {
    answer(404, { error: 'the service runs no native pipeline named nope' })

    await expect(fetchDeadJobs('tenant-admo', 'nope', '')).rejects.toThrow(
      'the service runs no native pipeline named nope',
    )
  })

  it('refuses a listing that is not a page of dead jobs', async () => {
    answer(200, { application: 'tenant-admo', pipeline: 'provider', dead_jobs: 'none' })

    await expect(fetchDeadJobs('tenant-admo', 'provider', '')).rejects.toThrow('did not return a page of dead jobs')
  })

  it('requeues one entry in its application with a POST and answers with the new entry', async () => {
    vi.stubGlobal('document', { cookie: 'gohorizon_csrf=token-2' })
    const fetchMock = answer(202, { pipeline: 'provider', job: deadEntry.id, requeued: '1733572900000-0' })

    await expect(requeueDeadJob('tenant-admo', 'provider', deadEntry.id)).resolves.toBe('1733572900000-0')
    expect(fetchMock.mock.calls[0][0]).toBe(`/api/v1/native/tenant-admo/provider/dead/${deadEntry.id}/requeue`)
    expect(fetchMock.mock.calls[0][1]?.method).toBe('POST')
  })

  it('purges one entry in its application with a DELETE', async () => {
    vi.stubGlobal('document', { cookie: 'gohorizon_csrf=token-2' })
    const fetchMock = answer(200, { pipeline: 'provider', job: deadEntry.id })

    await expect(purgeDeadJob('tenant-admo', 'provider', deadEntry.id)).resolves.toBeUndefined()
    expect(fetchMock.mock.calls[0][0]).toBe(`/api/v1/native/tenant-admo/provider/dead/${deadEntry.id}`)
    expect(fetchMock.mock.calls[0][1]?.method).toBe('DELETE')
  })

  it('reports a purge of an entry that is already gone as a 404 the caller can tell apart', async () => {
    vi.stubGlobal('document', { cookie: '' })
    answer(404, { error: 'the dead-letter stream no longer holds 1-0' })

    const failure = await purgeDeadJob('tenant-admo', 'provider', '1-0').catch((error: unknown) => error)
    expect(failure).toBeInstanceOf(AdminActionError)
    expect((failure as AdminActionError).status).toBe(404)
  })

  it('ends the session when a native action is answered 401', async () => {
    vi.stubGlobal('document', { cookie: '' })
    answer(401, { error: 'sign in' })

    await expect(requeueDeadJob('tenant-admo', 'provider', deadEntry.id)).rejects.toBeInstanceOf(Unauthorized)
  })
})
