import { describe, expect, it } from 'vitest'
import { deadAtLabel, failureCategoryLabel, pipelineKey } from './deadLetters'

describe('failureCategoryLabel', () => {
  it('names each category the service writes in the words the screen shows', () => {
    expect(failureCategoryLabel('timeout')).toBe('Timed out')
    expect(failureCategoryLabel('unavailable')).toBe('Dependency unavailable')
    expect(failureCategoryLabel('handler')).toBe('Handler failed')
  })

  it('says the category is not recorded rather than guessing it for an older entry', () => {
    expect(failureCategoryLabel('unrecorded')).toBe('Not recorded')
    expect(failureCategoryLabel('')).toBe('Not recorded')
    expect(failureCategoryLabel('something-new')).toBe('Not recorded')
  })
})

describe('deadAtLabel', () => {
  it('shows the instant the entry was dead-lettered', () => {
    expect(deadAtLabel('2026-12-07T10:00:00Z')).toBe(new Date('2026-12-07T10:00:00Z').toLocaleString())
  })

  it('shows unknown rather than the year one for the zero instant of an unreadable stream id', () => {
    expect(deadAtLabel('0001-01-01T00:00:00Z')).toBe('Unknown')
  })

  it('shows unknown for a value that is not a time', () => {
    expect(deadAtLabel('not a time')).toBe('Unknown')
  })
})

describe('pipelineKey', () => {
  it('identifies a pipeline by its application, since two applications may name one pipeline alike', () => {
    const shared = { pipeline: 'talkwalker-clouds', handled: { total: 0, window: 'lifetime' } }
    expect(pipelineKey({ ...shared, application: 'tenant-admo' } as never)).toBe('tenant-admo/talkwalker-clouds')
    expect(pipelineKey({ ...shared, application: 'tenant-other' } as never)).toBe('tenant-other/talkwalker-clouds')
  })
})
