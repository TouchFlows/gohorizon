import { describe, expect, it } from 'vitest'
import type { Capabilities } from './api'
import {
  descriptorFacts,
  descriptorNotice,
  elapsedSince,
  failedJobControls,
  mayReread,
  nativeDeadControls,
  nativeDeadListing,
  readResult,
  workerControls,
} from './capabilities'

function descriptor(overrides: Partial<Capabilities> = {}): Capabilities {
  return {
    available: true,
    operations: {
      inspect_queues: true,
      telemetry: true,
      failed_jobs_list: true,
      failed_job_retry: true,
      failed_job_delete: true,
      restart_workers: true,
    },
    ...overrides,
  }
}

describe('failedJobControls', () => {
  it('offers both actions when the application reports supporting them', () => {
    expect(failedJobControls(descriptor(), true)).toEqual({ retry: true, delete: true, reason: '' })
  })

  it('gates each action on its own capability', () => {
    const caps = descriptor()
    caps.operations.failed_job_delete = false

    expect(failedJobControls(caps, true)).toEqual({ retry: true, delete: false, reason: '' })
  })

  it('leaves both actions alone until the descriptor arrives', () => {
    // A transient read failure must not hide a control the service still offers: it refuses an
    // action it cannot take, and the screen asks again on the next load.
    expect(failedJobControls(null, true)).toEqual({ retry: true, delete: true, reason: '' })
  })

  it('offers nothing without users, whatever the application supports', () => {
    const controls = failedJobControls(descriptor(), false)

    expect(controls.retry).toBe(false)
    expect(controls.delete).toBe(false)
    expect(controls.reason).toContain('without users')
  })

  it('says why the actions are missing when the application cannot answer', () => {
    const caps = descriptor({
      available: false,
      error: 'gohorizon/laravel adapter is unavailable: could not open input file: artisan',
    })
    caps.operations.failed_job_retry = false
    caps.operations.failed_job_delete = false

    const controls = failedJobControls(caps, true)
    expect(controls.retry).toBe(false)
    expect(controls.delete).toBe(false)
    expect(controls.reason).toContain('could not open input file')
  })

  it("prefers the operation's own reason over the descriptor error", () => {
    // A readable descriptor can withhold one screen without the deployment being read-only, so
    // the reason names the fact that withheld it (docs/adr/0014).
    const caps = descriptor({
      operation_reasons: { failed_job_retry: 'the application reports no failed store' },
    })
    caps.operations.failed_job_retry = false
    caps.operations.failed_job_delete = false

    expect(failedJobControls(caps, true).reason).toBe(
      'Read-only: the application reports no failed store',
    )
  })

  it('explains an unsupported action without inventing a reason', () => {
    const caps = descriptor()
    caps.operations.failed_job_retry = false
    caps.operations.failed_job_delete = false

    expect(failedJobControls(caps, true).reason).toBe(
      'Read-only: the application does not report support for this action.',
    )
  })
})

describe('elapsedSince', () => {
  it('counts minutes, hours and days, and never reports a negative age', () => {
    const start = 1_000_000

    expect(elapsedSince(start, start + 30)).toBe('less than a minute')
    expect(elapsedSince(start, start + 60)).toBe('1 minute')
    expect(elapsedSince(start, start + 600)).toBe('10 minutes')
    expect(elapsedSince(start, start + 3599)).toBe('59 minutes')
    expect(elapsedSince(start, start + 3600)).toBe('1 hour')
    expect(elapsedSince(start, start + 7200)).toBe('2 hours')
    expect(elapsedSince(start, start + 86_400)).toBe('1 day')
    expect(elapsedSince(start, start + 3 * 86_400)).toBe('3 days')
    // An instant from the future is a clock disagreement, not an age: the banner says the
    // shortest thing it can rather than a negative duration.
    expect(elapsedSince(start, start - 600)).toBe('less than a minute')
  })
})

describe('descriptorFacts', () => {
  it('reads the application’s own facts and both payload versions', () => {
    const facts = descriptorFacts(
      descriptor({
        php: '8.4.0',
        laravel: '13.0.0',
        events: [
          'Illuminate\\Queue\\Events\\JobProcessing',
          'Illuminate\\Queue\\Events\\JobFailed',
        ],
        payload_schemas: { inspect: 1, failed_jobs: 1 },
        application_payload_schemas: { inspect: 1, failed_jobs: 1 },
      }),
    )

    expect(facts).toEqual({
      php: '8.4.0',
      laravel: '13.0.0',
      events: 'JobProcessing, JobFailed',
      payloads: 'inspect 1, failed jobs 1',
      applicationPayloads: 'inspect 1, failed jobs 1',
      mismatch: '',
    })
  })

  it('says a side that reported nothing rather than leaving the row blank', () => {
    // A package old enough to report no facts still publishes the versions this service reads:
    // the card says what is missing instead of drawing a card of empty rows.
    const facts = descriptorFacts(descriptor({ payload_schemas: { inspect: 1, failed_jobs: 1 } }))

    expect(facts).toEqual({
      php: 'not reported',
      laravel: 'not reported',
      events: 'none reported',
      payloads: 'inspect 1, failed jobs 1',
      applicationPayloads: 'not reported',
      mismatch: '',
    })
  })

  it('names the payload versions a withheld screen’s reason is about', () => {
    // The reason a control is missing says "schema 2"; this is the number on each side that
    // sentence leaves the reader to curl for.
    const facts = descriptorFacts(
      descriptor({
        payload_schemas: { inspect: 1, failed_jobs: 1 },
        application_payload_schemas: { inspect: 2, failed_jobs: 3 },
      }),
    )

    expect(facts?.mismatch).toBe(
      'Payload schema mismatch: inspect: this service reads 1, the application emits 2; failed jobs: this service reads 1, the application emits 3.',
    )
  })

  it('draws nothing for a descriptor the application could not answer', () => {
    expect(descriptorFacts(null)).toBeNull()
    expect(descriptorFacts(descriptor({ available: false, error: 'artisan is missing' }))).toBeNull()
  })
})

describe('descriptorNotice', () => {
  const contradiction =
    "worker launch contradicts the application's capabilities: retry_after (30s) is below worker.timeout (60s)"

  it('says nothing about a readable, current descriptor', () => {
    const now = 1_000_000

    expect(descriptorNotice(descriptor({ last_read_at: now - 20 }), now)).toEqual({
      contradiction: '',
      stale: '',
    })
  })

  it('repeats the launch’s objection in the service’s own words', () => {
    const notice = descriptorNotice(descriptor({ contradiction, last_read_at: 1_000_000 }), 1_000_000)

    expect(notice.contradiction).toBe(contradiction)
  })

  it('calls a descriptor the loop stopped refreshing stale, and says how old', () => {
    const now = 1_000_000
    const notice = descriptorNotice(descriptor({ last_read_at: now - 300 }), now)

    // Five minutes is past the two-minute mark the stale-loop alert fires on.
    expect(notice.stale).toBe(
      'This descriptor was read 5 minutes ago, so what this screen offers may be out of date.',
    )
  })

  it('leaves a descriptor at the mark alone, so a slow tick is not a warning', () => {
    const now = 1_000_000

    expect(descriptorNotice(descriptor({ last_read_at: now - 120 }), now).stale).toBe('')
    expect(descriptorNotice(descriptor({ last_read_at: now - 121 }), now).stale).not.toBe('')
  })

  it('says nothing it was not told', () => {
    // A descriptor that does not date its answer, and no descriptor at all: neither is a stale
    // read, and neither invents an instant to count from.
    expect(descriptorNotice(descriptor(), 1_000_000).stale).toBe('')
    expect(descriptorNotice(null, 1_000_000)).toEqual({ contradiction: '', stale: '' })
  })

  it('leaves the read-only state to the banner that explains it', () => {
    // A read-only deployment's reads are failing by definition; its old instant is the state the
    // banner already names, not a second problem.
    const notice = descriptorNotice(
      descriptor({ available: false, error: 'the package is not installed', last_read_at: 1_000_000, contradiction }),
      1_000_000 + 3_600,
    )

    expect(notice).toEqual({ contradiction: '', stale: '' })
  })
})

describe('the read-only banner', () => {
  it('says how long the deployment has been read-only, not only why', () => {
    // The descriptor publishes the instant the service recorded, so the banner needs no second
    // poll to say how long the controls have been missing (docs/adr/0014).
    const now = Math.floor(Date.now() / 1000)
    const caps = descriptor({
      available: false,
      error: 'the package is not installed',
      read_only_since: now - 900,
    })
    caps.operations.restart_workers = false

    expect(workerControls(caps, true).reason).toBe(
      'Read-only for 15 minutes: the package is not installed',
    )
  })

  it('leaves the age out when only one screen is withheld', () => {
    // A readable descriptor withholds one operation with a reason of its own; nothing went
    // read-only, so there is no instant and nothing to count from.
    const caps = descriptor({ operation_reasons: { failed_job_retry: 'the application reports no failed store' } })
    caps.operations.failed_job_retry = false
    caps.operations.failed_job_delete = false

    expect(failedJobControls(caps, true).reason).toBe(
      'Read-only: the application reports no failed store',
    )
  })
})

describe('workerControls', () => {
  it('offers a restart when the service advertises it', () => {
    expect(workerControls(descriptor(), true)).toEqual({
      restart: true,
      consequence: '',
      reason: '',
    })
  })

  it('keeps the restart offered and repeats what it costs when the stop cannot be graceful', () => {
    // Without pcntl the service does not withhold the control — the deployment has no
    // enforceable timeout either, so that kill is the only recovery — it publishes the cost
    // instead, and the screen says it beside the button rather than after the job is gone.
    const consequence =
      'the application’s PHP has no pcntl extension, so queue:work cannot catch SIGTERM: the restart stops the worker at once and the job it is running is lost instead of finishing first'
    const caps = descriptor({ pcntl: false, operation_consequences: { restart_workers: consequence } })

    expect(workerControls(caps, true)).toEqual({ restart: true, consequence, reason: '' })
  })

  it('draws no consequence for a restart the descriptor does not offer', () => {
    // A consequence describes an offered control, so it is not allowed to outlive the gate: a
    // withheld restart says why it is gone and nothing about what pressing it would cost.
    const caps = descriptor({
      operation_consequences: { restart_workers: 'the running job is lost' },
    })
    caps.operations.restart_workers = false

    const controls = workerControls(caps, true)
    expect(controls.restart).toBe(false)
    expect(controls.consequence).toBe('')
    expect(controls.reason).toContain('does not report support')
  })

  it('drops the restart and says why when the application cannot answer', () => {
    // A deployment whose descriptor cannot be read is read-only as a whole, restart included
    // (docs/adr/0014).
    const caps = descriptor({ available: false, error: 'the package is not installed' })
    caps.operations.restart_workers = false

    const controls = workerControls(caps, true)
    expect(controls.restart).toBe(false)
    expect(controls.reason).toBe('Read-only: the package is not installed')
  })

  it('disables the restart the descriptor does not advertise, and says so', () => {
    const caps = descriptor()
    caps.operations.restart_workers = false

    const controls = workerControls(caps, true)
    expect(controls.restart).toBe(false)
    expect(controls.reason).toContain('does not report support')
  })

  it('offers nothing without users, and leaves the descriptor alone until it arrives', () => {
    expect(workerControls(descriptor(), false).reason).toContain('without users')
    expect(workerControls(null, true)).toEqual({ restart: true, consequence: '', reason: '' })
  })
})

describe('readResult', () => {
  it('says what a readable descriptor reports, so a repair is confirmed in words', () => {
    expect(
      readResult(
        descriptor({ schema: 1, package: 'gohorizon/laravel', package_version: '0.1.0' }),
      ),
    ).toBe('Readable: schema 1, package gohorizon/laravel 0.1.0')
  })

  it('names a package once when the application reports no version', () => {
    expect(readResult(descriptor({ schema: 1, package: 'gohorizon/laravel' }))).toBe(
      'Readable: schema 1, package gohorizon/laravel',
    )
  })

  it('repeats the reason when the read found the deployment still unreadable', () => {
    // A read that answered "still broken" is an answer about the deployment, not a failure of
    // the call: the control repeats the service's sentence rather than inventing a status.
    expect(
      readResult(descriptor({ available: false, error: 'could not open input file: artisan' })),
    ).toBe('Still read-only: could not open input file: artisan')
  })

  it('does not invent a reason the descriptor did not carry', () => {
    expect(readResult(descriptor({ available: false }))).toBe('Still read-only.')
  })
})

describe('mayReread', () => {
  it("is the administrator's control, the role the service requires of the call", () => {
    expect(mayReread('administrator')).toBe(true)
    expect(mayReread('operator')).toBe(false)
    expect(mayReread('viewer')).toBe(false)
    // A service started without users has nobody to hold the role, and an older service answers
    // no role at all.
    expect(mayReread('')).toBe(false)
    expect(mayReread(null)).toBe(false)
  })
})

describe('nativeDeadListing', () => {
  it('offers the listing to a reader without a session, since reading is not an action', () => {
    expect(nativeDeadListing(descriptor())).toEqual({ offered: true, reason: '' })
  })

  it('offers the listing while the descriptor has not answered', () => {
    expect(nativeDeadListing(null)).toEqual({ offered: true, reason: '' })
  })

  it('offers the listing to a descriptor written before the operation was gated', () => {
    expect(nativeDeadListing(descriptor())).toEqual({ offered: true, reason: '' })
  })

  it('withholds the listing on a service started without users, and says there is no sign-in to read it with', () => {
    expect(nativeDeadListing(descriptor(), true)).toEqual({
      offered: false,
      reason: 'Read-only: this service was started without users, so it has no sign-in and cannot list dead letters.',
    })
  })

  it('withholds the listing without users even before the descriptor has answered', () => {
    expect(nativeDeadListing(null, true).offered).toBe(false)
  })

  it('withholds the listing when the service runs no native pipeline, and names the reason it gives', () => {
    const caps = descriptor({
      operations: { ...descriptor().operations, native_job_list: false },
      operation_reasons: { native_job_list: 'the service runs no native job pipeline' },
    })
    expect(nativeDeadListing(caps)).toEqual({
      offered: false,
      reason: 'Read-only: the service runs no native job pipeline',
    })
  })
})

describe('nativeDeadControls', () => {
  const native = {
    native_job_requeue: true,
    native_job_purge: true,
  }

  it('offers both actions when the service reports them', () => {
    const caps = descriptor({ operations: { ...descriptor().operations, ...native } })
    expect(nativeDeadControls(caps, true)).toEqual({ requeue: true, purge: true, reason: '' })
  })

  it('offers both while the descriptor has not answered, as the failed screen does', () => {
    expect(nativeDeadControls(null, true)).toEqual({ requeue: true, purge: true, reason: '' })
  })

  it('offers neither without a session, and says why', () => {
    const caps = descriptor({ operations: { ...descriptor().operations, ...native } })
    const controls = nativeDeadControls(caps, false)
    expect(controls.requeue).toBe(false)
    expect(controls.purge).toBe(false)
    expect(controls.reason).toContain('Read-only')
  })

  it('withholds an action the descriptor does not report, and names the reason it gives', () => {
    const caps = descriptor({
      operations: { ...descriptor().operations, ...native, native_job_purge: false },
      operation_reasons: { native_job_purge: 'purge is disabled by configuration' },
    })
    const controls = nativeDeadControls(caps, true)
    expect(controls).toEqual({ requeue: true, purge: false, reason: 'Read-only: purge is disabled by configuration' })
  })

  it('withholds both when an older descriptor does not name the operations at all', () => {
    const controls = nativeDeadControls(descriptor(), true)
    expect(controls.requeue).toBe(false)
    expect(controls.purge).toBe(false)
    expect(controls.reason).not.toBe('')
  })
})
