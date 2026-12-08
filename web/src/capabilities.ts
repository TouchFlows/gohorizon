import type { Capabilities, CapabilityOperations } from './api'

// The controls each screen offers, and why one is missing. A capabilities read that has not
// answered (null) leaves the controls as they were: a transient failure must not hide a
// control the service does offer, because the service refuses an action it cannot take on its
// own (docs/adr/0014).

export interface FailedJobControls {
  retry: boolean
  delete: boolean
  reason: string
}

export interface WorkerControls {
  restart: boolean
  // consequence is what an offered restart costs beyond its name, "" when it is the graceful stop
  // the control promises. It is not a reason: the restart is offered, so nothing is withheld, and
  // the page draws it beside the button rather than in place of it (docs/adr/0014).
  consequence: string
  reason: string
}

const noUsers = 'Read-only: this service was started without users, so it has no administrative routes.'
const noSessionListing = 'Read-only: this service was started without users, so it has no sign-in and cannot list dead letters.'

// failedJobControls gates the two controls on the application's descriptor: both are its own
// `queue:retry` and `queue:forget`, so a deployment that cannot answer offers neither.
export function failedJobControls(capabilities: Capabilities | null, canAct: boolean): FailedJobControls {
  if (!canAct) {
    return { retry: false, delete: false, reason: noUsers }
  }
  if (capabilities === null) {
    return { retry: true, delete: true, reason: '' }
  }
  const retry = capabilities.operations.failed_job_retry
  const remove = capabilities.operations.failed_job_delete
  return {
    retry,
    delete: remove,
    reason: retry || remove ? '' : unsupported(capabilities, 'failed_job_retry'),
  }
}

export interface NativeDeadControls {
  requeue: boolean
  purge: boolean
  reason: string
}

// nativeDeadControls gates the dead-letter screen's two actions. They act on this service's own
// streams, so an application that cannot answer does not withhold them (docs/adr/0017); only the
// session and the descriptor's own answer about the operations decide.
export function nativeDeadControls(capabilities: Capabilities | null, canAct: boolean): NativeDeadControls {
  if (!canAct) {
    return { requeue: false, purge: false, reason: noUsers }
  }
  if (capabilities === null) {
    return { requeue: true, purge: true, reason: '' }
  }
  const requeue = capabilities.operations.native_job_requeue === true
  const purge = capabilities.operations.native_job_purge === true
  if (requeue && purge) {
    return { requeue, purge, reason: '' }
  }
  const missing: keyof CapabilityOperations = requeue ? 'native_job_purge' : 'native_job_requeue'
  return { requeue, purge, reason: unsupported(capabilities, missing) }
}

// NativeListingControls says whether the dead-letter listing is offered, and why when it is not.
export interface NativeListingControls {
  offered: boolean
  reason: string
}

// nativeDeadListing gates the listing of a native pipeline's dead entries on the descriptor's own answer. The
// listing needs a signed-in session but no operator role, so a viewer sees it; the session is enforced by the
// service, not here. A service started without users has no session to offer, so the service does not mount
// the listing and the screen says so instead (docs/adr/0017). An absent answer, from a descriptor written before
// the operation was gated, keeps the listing offered as it always was.
export function nativeDeadListing(capabilities: Capabilities | null, openService = false): NativeListingControls {
  if (openService) {
    return { offered: false, reason: noSessionListing }
  }
  if (capabilities === null || capabilities.operations.native_job_list !== false) {
    return { offered: true, reason: '' }
  }
  return { offered: false, reason: unsupported(capabilities, 'native_job_list') }
}

// workerControls gates the restart button. Restarting is the supervisor's own action, so it
// outlives an application that cannot answer; the descriptor still decides, so a deployment
// that later supervises workers elsewhere needs no new screen. An offered restart also carries
// the consequence the descriptor publishes for it: without pcntl the stop kills the job the
// worker is running, and that is worth saying before it is pressed rather than after.
export function workerControls(capabilities: Capabilities | null, canAct: boolean): WorkerControls {
  if (!canAct) {
    return { restart: false, consequence: '', reason: noUsers }
  }
  if (capabilities === null) {
    return { restart: true, consequence: '', reason: '' }
  }
  if (!capabilities.operations.restart_workers) {
    return { restart: false, consequence: '', reason: unsupported(capabilities, 'restart_workers') }
  }
  return {
    restart: true,
    consequence: capabilities.operation_consequences?.restart_workers ?? '',
    reason: '',
  }
}

// elapsedSince is how long ago an instant was, in the words a banner uses: how long a deployment
// has been read-only, or how old the descriptor's answer is. Minutes are enough up to an hour and
// hours up to a day: the exact instant is published, and a line that ticked by the second would be
// noise on a screen that already refreshes. An instant from the future reads as the shortest age
// rather than a negative one.
export function elapsedSince(since: number, now: number = Math.floor(Date.now() / 1000)): string {
  const seconds = now - since
  if (seconds < 60) {
    return 'less than a minute'
  }
  const minutes = Math.floor(seconds / 60)
  if (minutes < 60) {
    return minutes === 1 ? '1 minute' : `${minutes} minutes`
  }
  const hours = Math.floor(minutes / 60)
  if (hours < 24) {
    return hours === 1 ? '1 hour' : `${hours} hours`
  }
  const days = Math.floor(hours / 24)
  return days === 1 ? '1 day' : `${days} days`
}

// mayReread is who the re-read control is drawn for: asking the application to account for
// itself again starts a command on its host, so it is the administrator's, which is the role the
// service requires of the call. A service started without users has nobody holding it.
export function mayReread(role: string | null): boolean {
  return role === 'administrator'
}

// readResult is what a re-read found, in the words the control shows beside the banner. A
// descriptor that is still unreadable is an answer about the deployment rather than a failure of
// the call, so it repeats the reason the banner is already carrying rather than a status.
export function readResult(capabilities: Capabilities): string {
  if (!capabilities.available) {
    const reason = capabilities.error ?? ''
    return reason === '' ? 'Still read-only.' : `Still read-only: ${reason}`
  }
  const schema = capabilities.schema ?? 0
  const packageName = [capabilities.package, capabilities.package_version]
    .filter((part) => part !== undefined && part !== '')
    .join(' ')
  return packageName === ''
    ? `Readable: schema ${schema}`
    : `Readable: schema ${schema}, package ${packageName}`
}

// unsupported is the service's own answer, so a control that is missing says why rather than
// only disappearing. The operation's own reason comes first: it names the fact that withheld it
// (no telemetry stream, no inspectable connection), where the descriptor's error only describes
// a deployment that could not be read at all. The age is added only when there is one: a readable
// descriptor that withholds one screen publishes no instant, so that banner says why and nothing
// else (docs/adr/0014).
function unsupported(capabilities: Capabilities, operation: keyof CapabilityOperations): string {
  const reason = capabilities.operation_reasons?.[operation] ?? capabilities.error ?? ''
  const detail =
    reason === '' ? 'the application does not report support for this action.' : reason
  const since = capabilities.read_only_since ?? 0
  return since > 0 ? `Read-only for ${elapsedSince(since)}: ${detail}` : `Read-only: ${detail}`
}

// DescriptorFacts is what the card draws, worded for it.
export interface DescriptorFacts {
  php: string
  laravel: string
  events: string
  // payloads are the versions this service reads, applicationPayloads the ones the application
  // says its own commands emit. A side that reports nothing says so rather than going blank.
  payloads: string
  applicationPayloads: string
  // mismatch names the payload versions the two sides disagree about, "" when they agree or
  // when one side reports nothing to compare.
  mismatch: string
}

const notReported = 'not reported'

// shortEvent is a class name without its namespace: the descriptor publishes what the application
// listens for as fully qualified names, and ten of those on one line bury the card's other rows.
// The last segment is the part an operator says out loud, and it is unique for the framework's own
// events.
function shortEvent(name: string): string {
  const parts = name.split('\\')
  return parts[parts.length - 1]
}

function payloadVersions(schemas: { inspect: number; failed_jobs: number } | undefined): string {
  return schemas === undefined
    ? notReported
    : `inspect ${schemas.inspect}, failed jobs ${schemas.failed_jobs}`
}

// descriptorFacts reads those values, or null when there is nothing to read them from: a
// descriptor the application could not answer publishes no PHP, no Laravel and no events, and the
// banner already says why. The payload versions this service reads are published even then, but a
// card of one row beside a reason that is already the whole story is noise, so the card waits for
// an answer (docs/adr/0014).
export function descriptorFacts(capabilities: Capabilities | null): DescriptorFacts | null {
  if (capabilities === null || !capabilities.available) {
    return null
  }
  const events = capabilities.events ?? []
  const mine = capabilities.payload_schemas
  const theirs = capabilities.application_payload_schemas
  const mismatches: string[] = []
  if (mine !== undefined && theirs !== undefined) {
    if (mine.inspect !== theirs.inspect) {
      mismatches.push(
        `inspect: this service reads ${mine.inspect}, the application emits ${theirs.inspect}`,
      )
    }
    if (mine.failed_jobs !== theirs.failed_jobs) {
      mismatches.push(
        `failed jobs: this service reads ${mine.failed_jobs}, the application emits ${theirs.failed_jobs}`,
      )
    }
  }
  return {
    php: (capabilities.php ?? '').trim() === '' ? notReported : (capabilities.php ?? '').trim(),
    laravel:
      (capabilities.laravel ?? '').trim() === ''
        ? notReported
        : (capabilities.laravel ?? '').trim(),
    events: events.length === 0 ? 'none reported' : events.map(shortEvent).join(', '),
    payloads: payloadVersions(mine),
    applicationPayloads: payloadVersions(theirs),
    mismatch: mismatches.length === 0 ? '' : `Payload schema mismatch: ${mismatches.join('; ')}.`,
  }
}

// descriptorStaleAfter is when the descriptor stops being trusted for freshness: the same
// two-minute mark the stale-loop alert fires on, so the screen and the pager agree about what "not
// re-read" means (deployments/prometheus/gohorizon.rules.yml).
export const descriptorStaleAfter = 120

// DescriptorNotice is what the descriptor admits about itself rather than about the application.
export interface DescriptorNotice {
  // contradiction is the sentence the launch would have been refused with, "" when there is none.
  contradiction: string
  // stale says the answer is older than the loop should ever leave it, "" while it is current.
  stale: string
}

// descriptorNotice reads the two facts the descriptor publishes about its own answer: what the
// launch would have refused over (a retry_after under a worker's timeout, a --timeout without
// pcntl), and when the loop last got an answer. Neither withholds a control — the pool is running
// and the service will not stop it over either — so they are a line beside the controls rather
// than another gate, and they are the same values health publishes so the page and a monitor
// cannot tell two stories (docs/adr/0014).
//
// A read-only deployment draws no staleness line: its reads are failing by definition, so an old
// instant is the state the banner already explains, and repeating it would read as a second
// problem. Only a readable descriptor the loop stopped refreshing is worth saying out loud.
export function descriptorNotice(
  capabilities: Capabilities | null,
  now: number = Math.floor(Date.now() / 1000),
): DescriptorNotice {
  if (capabilities === null || !capabilities.available) {
    return { contradiction: '', stale: '' }
  }
  const contradiction = (capabilities.contradiction ?? '').trim()
  const readAt = capabilities.last_read_at ?? 0
  const stale =
    readAt > 0 && now - readAt > descriptorStaleAfter
      ? `This descriptor was read ${elapsedSince(readAt, now)} ago, so what this screen offers may be out of date.`
      : ''
  return { contradiction, stale }
}
