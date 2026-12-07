import type { JobPipeline } from './api'

// failureCategoryLabel names a dead entry's failure category in the words the screen shows. An entry written
// before categories existed, or a category this screen does not know, is "Not recorded" rather than guessed.
export function failureCategoryLabel(category: string): string {
  switch (category) {
    case 'timeout':
      return 'Timed out'
    case 'unavailable':
      return 'Dependency unavailable'
    case 'handler':
      return 'Handler failed'
    default:
      return 'Not recorded'
  }
}

// deadAtLabel shows when an entry was dead-lettered in the reader's own time. A zero instant, which the
// service writes for a stream id it could not read, is "Unknown" rather than the year one.
export function deadAtLabel(instant: string): string {
  const time = Date.parse(instant)
  if (Number.isNaN(time) || instant.startsWith('0001-')) {
    return 'Unknown'
  }
  return new Date(time).toLocaleString()
}

// pipelineKey identifies a native pipeline on the screen. Pipeline names are unique only inside one
// application, so the pair is the identity.
export function pipelineKey(job: JobPipeline): string {
  return `${job.application}/${job.pipeline}`
}
