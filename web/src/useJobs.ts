import { useEffect, useState } from 'react'
import { fetchJobs, HistoryUnavailable } from './api'
import type { JobPage } from './api'

export interface JobsState {
  page: JobPage | null
  // unavailable is the service's own reason for refusing the read, "" while it is served: job
  // history shares the metrics database, and it is also one of the reads the application's
  // answer can withhold, so the page says what the service said (docs/adr/0014).
  unavailable: string
  error: string | null
}

// useJobs reads one page of history for the query the filters and cursor build. A new query
// drops the previous page rather than showing rows that answer a different question.
export function useJobs(query: string): JobsState {
  const [state, setState] = useState<JobsState>({ page: null, unavailable: '', error: null })

  useEffect(() => {
    const controller = new AbortController()
    setState({ page: null, unavailable: '', error: null })

    // Only the catch below can see this read's abort: one aborted before it answered rejects
    // there, and one that answered settled before the next query's cleanup could run, so this
    // continuation is only ever reached with a live signal.
    fetchJobs(query, controller.signal)
      .then((page) => {
        setState({ page, unavailable: '', error: null })
      })
      .catch((failure: unknown) => {
        if (controller.signal.aborted) {
          return
        }
        if (failure instanceof HistoryUnavailable) {
          setState({ page: null, unavailable: failure.reason, error: null })
          return
        }
        const message = failure instanceof Error ? failure.message : String(failure)
        setState({ page: null, unavailable: '', error: message })
      })

    return () => controller.abort()
  }, [query])

  return state
}
