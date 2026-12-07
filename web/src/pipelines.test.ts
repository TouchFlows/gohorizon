import { describe, expect, it } from 'vitest'
import type { HealthReport, JobPipeline } from './api'
import { pipelineRows, windowNote } from './pipelines'

function report(jobs: HealthReport['jobs']): Pick<HealthReport, 'jobs'> {
  return { jobs }
}

const provider = {
  application: 'production',
  pipeline: 'provider-ingestion',
  handled: { total: 9, window: 'lifetime' },
  failed: { total: 2, window: 'process' },
  discarded: { total: 1, window: 'lifetime' },
  dead_lettered: { total: 4, window: 'lifetime' },
}

describe('pipelineRows', () => {
  it('prints each counter and flags the pipeline whose jobs are waiting on the dead-letter stream', () => {
    expect(pipelineRows(report([provider]))).toEqual([
      {
        pipeline: 'provider-ingestion',
        handled: '9',
        failed: '2',
        discarded: '1',
        deadLettered: '4',
        backlog: 'unread',
        deadLetteredWaiting: true,
      },
    ])
  })

  it('does not flag a pipeline with nothing dead-lettered', () => {
    const [row] = pipelineRows(report([{ ...provider, dead_lettered: { total: 0, window: 'lifetime' } }]))
    expect(row.deadLetteredWaiting).toBe(false)
    expect(row.deadLettered).toBe('0')
  })

  it('reads a counter the report leaves out as zero rather than a blank', () => {
    // A report from a service older than the dead-letter counter has no dead_lettered field.
    const older = { ...provider, dead_lettered: undefined } as unknown as JobPipeline
    const [row] = pipelineRows(report([older]))
    expect(row.deadLettered).toBe('0')
    expect(row.deadLetteredWaiting).toBe(false)
  })

  it('gives no rows when the report has no pipelines, so the overview can say so', () => {
    expect(pipelineRows(report(undefined))).toEqual([])
    expect(pipelineRows(report(null))).toEqual([])
  })
})

describe('windowNote', () => {
  it('says which window each counter covers, and says nothing for a window it does not know', () => {
    expect(windowNote('lifetime')).toBe('since the record was created')
    expect(windowNote('process')).toBe('since this process started')
    expect(windowNote('weekly')).toBe('')
  })
})

describe('pipelineRows backlog', () => {
  it('prints the backlog the stream holds now', () => {
    const [row] = pipelineRows(report([{ ...provider, dead_letter_backlog: { total: 3, window: 'current' } }]))
    expect(row.backlog).toBe('3')
  })

  it('says unread, not zero, when the service could not read the backlog', () => {
    const [row] = pipelineRows(report([{ ...provider, dead_letter_backlog: undefined }]))
    expect(row.backlog).toBe('unread')
  })

  it('names the current window', () => {
    expect(windowNote('current')).toBe('in the stream now')
  })
})
