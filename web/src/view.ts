// Everything a screen shows is built here, away from React, so it can be tested without a
// browser. A count the driver could not report becomes "unknown": zero is a real answer and
// saying it for an unanswered question would be a lie.
import { Unauthorized } from './api'
import type { HealthReport, QueueDepth, Queues, Supervisor, Worker } from './api'

export function count(value: number | null | undefined): string {
  return typeof value === 'number' ? String(value) : 'unknown'
}

// countNoun words a tally of a noun that pluralizes with -s: one is singular, everything
// else — zero included — takes the plural, so a lone worker reads "1 worker" and not
// "1 workers".
export function countNoun(value: number, noun: string): string {
  return `${value} ${noun}${value === 1 ? '' : 's'}`
}

// formatSpan renders a duration in whole seconds the way an operator reads it: seconds,
// then minutes, then hours and minutes, then days and hours.
export function formatSpan(seconds: number): string {
  if (seconds < 60) {
    return `${seconds}s`
  }
  const minutes = Math.floor(seconds / 60)
  if (minutes < 60) {
    return `${minutes}m`
  }
  const hours = Math.floor(minutes / 60)
  if (hours < 24) {
    return `${hours}h ${minutes % 60}m`
  }
  const days = Math.floor(hours / 24)
  const remaining = hours % 24
  return remaining === 0 ? `${days}d` : `${days}d ${remaining}h`
}

// formatAge reports how long something has been waiting. It takes the browser's clock, not
// the service's, so the two only have to agree on unix seconds.
export function formatAge(atSeconds: number | null, nowMilliseconds: number): string {
  if (atSeconds === null) {
    return 'unknown'
  }
  const age = Math.max(0, Math.floor(nowMilliseconds / 1000) - atSeconds)
  return age < 5 ? 'just now' : formatSpan(age)
}

export interface TelemetryRow {
  label: string
  value: string
}

export interface QueueRow {
  queue: string
  pending: string
  reserved: string
  delayed: string
  oldest: string
  error: string | null
}

export interface OverviewModel {
  status: string
  healthy: boolean
  application: string
  version: string
  uptime: string
  lock: { ok: boolean; label: string; detail: string }
  telemetry: TelemetryRow[]
  telemetryFailure: string | null
  supervisors: SupervisorTally
  queues: QueueRow[]
  queueError: string | null
  // The sample's age and streak, drawn beside the same table the Queues page shows: a stale
  // sample would otherwise look like a current one on both screens.
  queueSample: QueueSample
}

export function queueRows(depths: QueueDepth[] | null, nowMilliseconds: number): QueueRow[] {
  return (depths ?? []).map((depth) => ({
    queue: depth.queue,
    pending: count(depth.pending),
    reserved: count(depth.reserved),
    delayed: count(depth.delayed),
    oldest: formatAge(depth.oldest_pending_at, nowMilliseconds),
    error: depth.oldest_pending_error === undefined || depth.oldest_pending_error === '' ? null : depth.oldest_pending_error,
  }))
}

// queueStaleAfterSeconds and queueFailureThreshold are the queue alerts' own numbers
// (deployments/prometheus/gohorizon.rules.yml). The screen marks a sample the way the alert
// pages on it, so an operator sees the stale or failing state itself rather than working it out
// from a timestamp the page does not otherwise show.
export const queueStaleAfterSeconds = 120
export const queueFailureThreshold = 2

export interface QueueSample {
  // The page's sentence about the sample: how old it is and the failure streak behind it.
  line: string
  // Older than the stale alert's two minutes, so the counts below may not be current.
  stale: boolean
  // The streak has reached the failure alert's threshold.
  failing: boolean
}

// queueSample dates the depths and counts the failures they survived, because the counts alone
// cannot say whether the loop behind them is still running.
export function queueSample(queues: Queues, nowMilliseconds: number): QueueSample {
  const at = typeof queues.sampled_at === 'number' ? queues.sampled_at : 0
  const failed = typeof queues.failed_samples === 'number' ? queues.failed_samples : 0

  // A published failure replaces the counts, so "nothing has been sampled yet" would be wrong:
  // there was a sample, and the streak is what happened to it.
  let line = failed > 0 && at === 0 ? 'No current sample.' : 'No queue sample has been taken yet.'
  let stale = false
  if (at > 0) {
    const age = formatAge(at, nowMilliseconds)
    line = age === 'just now' ? 'Depths sampled just now.' : `Depths sampled ${age} ago.`
    stale = Math.max(0, Math.floor(nowMilliseconds / 1000) - at) > queueStaleAfterSeconds
  }
  if (failed > 0) {
    const verb = failed === 1 ? 'has' : 'have'
    line +=
      at > 0
        ? ` ${countNoun(failed, 'inspection')} since then ${verb} failed.`
        : ` ${countNoun(failed, 'inspection')} in a row ${verb} failed.`
  }

  return { line, stale, failing: failed >= queueFailureThreshold }
}

// queueError is why the inspection failed, or nothing when it answered. Both pages that
// show queues need the same answer, so they ask here instead of repeating the test.
export function queueError(queues: Queues): string | null {
  return queues.error === undefined || queues.error === '' ? null : queues.error
}

// SupervisorTally is the pool as the Overview words it: the supervisors seen, the workers
// they report, and the trouble behind them.
export interface SupervisorTally {
  count: number
  running: number
  desired: number
  crashed: number
  crashLooping: number
}

// supervisorSummary is the Overview's sentence about that pool. It lives out here so the
// crashed and crash-looping suffixes can be read without a browser to render them.
export function supervisorSummary(tally: SupervisorTally): string {
  let sentence = `${countNoun(tally.count, 'supervisor')}, ${tally.running} of ${countNoun(tally.desired, 'worker')} running`
  if (tally.crashed > 0) {
    sentence += `, ${tally.crashed} crashed`
  }
  if (tally.crashLooping > 0) {
    sentence += `, ${tally.crashLooping} crash looping`
  }
  return `${sentence}.`
}

export function crashLooping(supervisors: Supervisor[] | null): number {
  return (supervisors ?? []).reduce(
    (total, supervisor) => total + (supervisor.workers ?? []).filter((worker) => worker.crash_looping).length,
    0,
  )
}

export function buildOverview(report: HealthReport, nowMilliseconds: number): OverviewModel {
  const supervisors = report.supervisors ?? []
  const lock = report.lock
  return {
    status: report.status,
    healthy: report.status === 'ok',
    application: [report.application, report.environment].filter(Boolean).join(' / '),
    version: report.version,
    uptime: formatSpan(report.uptime_seconds),
    lock: {
      ok: lock.held,
      label: lock.held ? 'held' : 'lost',
      detail: lock.last_error === undefined || lock.last_error === '' ? '' : lock.last_error,
    },
    telemetry: [
      { label: 'events', value: String(report.telemetry.events) },
      { label: 'duplicates', value: String(report.telemetry.duplicates) },
      { label: 'invalid', value: String(report.telemetry.invalid) },
      { label: 'errors', value: String(report.telemetry.errors) },
    ],
    telemetryFailure: report.telemetry.failing
      ? (report.telemetry.last_error ?? 'ingestion is failing right now')
      : null,
    supervisors: {
      count: supervisors.length,
      running: supervisors.reduce((total, supervisor) => total + supervisor.running, 0),
      desired: supervisors.reduce((total, supervisor) => total + supervisor.desired, 0),
      crashed: supervisors.reduce((total, supervisor) => total + supervisor.crashed, 0),
      crashLooping: crashLooping(supervisors),
    },
    queues: queueRows(report.queues.depths, nowMilliseconds),
    queueError: queueError(report.queues),
    queueSample: queueSample(report.queues, nowMilliseconds),
  }
}

export interface WorkerRow {
  uuid: string
  queue: string
  pid: number
  state: string
  restarts: number
  lastExit: string
  reason: string
  crashLooping: boolean
  adopted: boolean
}

export interface SupervisorRows {
  id: string
  running: number
  desired: number
  crashed: number
  escalations: number
  workers: WorkerRow[]
}

function workerRow(worker: Worker): WorkerRow {
  return {
    uuid: worker.uuid,
    queue: worker.queue,
    pid: worker.pid,
    state: worker.state,
    restarts: worker.restarts,
    lastExit: String(worker.last_exit_code),
    reason: worker.last_exit_reason ?? '',
    crashLooping: worker.crash_looping,
    adopted: worker.adopted,
  }
}

// mutationMessage is what an administrative action's failure says on screen: an ended session
// asks for a sign-in, and anything else repeats the service's own wording.
export function mutationMessage(failure: unknown): string {
  if (failure instanceof Unauthorized) {
    return 'Your session ended. Sign in again.'
  }
  return failure instanceof Error ? failure.message : String(failure)
}

export function buildWorkers(report: HealthReport): SupervisorRows[] {
  return (report.supervisors ?? []).map((supervisor) => ({
    id: supervisor.id,
    running: supervisor.running,
    desired: supervisor.desired,
    crashed: supervisor.crashed,
    escalations: supervisor.escalations,
    workers: (supervisor.workers ?? []).map(workerRow),
  }))
}
