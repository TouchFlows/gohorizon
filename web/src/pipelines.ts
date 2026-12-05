// The native pipelines' counters, shaped for the overview's table, away from React.

import type { HealthReport, JobCount, JobPipeline } from './api'

export interface PipelineRow {
  pipeline: string
  handled: string
  failed: string
  discarded: string
  deadLettered: string
  // backlog is what the dead-letter stream holds now. It reads "unread" when the service could not
  // read it, so an outage is not shown as an empty stream.
  backlog: string
  // deadLetteredWaiting is true when jobs are parked on the dead-letter stream, so the row
  // draws the eye: they wait for a person and do not retry on their own.
  deadLetteredWaiting: boolean
}

// windowNote says which window a column's count covers, in the words the table's header uses.
// An unknown window says nothing rather than guessing one.
export function windowNote(window: string): string {
  switch (window) {
    case 'lifetime':
      return 'since the record was created'
    case 'process':
      return 'since this process started'
    case 'current':
      return 'in the stream now'
    default:
      return ''
  }
}

// pipelineRows turns the report's pipelines into table rows, in the order the service reports them.
// A report without pipelines gives no rows, so the overview says so instead of showing an empty table.
export function pipelineRows(report: Pick<HealthReport, 'jobs'>): PipelineRow[] {
  return (report.jobs ?? []).map(toRow)
}

function toRow(pipeline: JobPipeline): PipelineRow {
  return {
    pipeline: pipeline.pipeline,
    handled: count(pipeline.handled),
    failed: count(pipeline.failed),
    discarded: count(pipeline.discarded),
    deadLettered: count(pipeline.dead_lettered),
    backlog: pipeline.dead_letter_backlog ? count(pipeline.dead_letter_backlog) : 'unread',
    deadLetteredWaiting: (pipeline.dead_lettered?.total ?? 0) > 0,
  }
}

// count prints a counter's total; a counter that is missing from the report reads as zero, the
// same as a pipeline that has not run.
function count(value: JobCount | undefined): string {
  return String(value?.total ?? 0)
}
