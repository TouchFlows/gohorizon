import { useEffect, useState } from 'react'
import { FailedJobsUnavailable, fetchFailedJobs } from './api'
import type { FailedJobPage } from './api'

export interface FailedJobsState {
  page: FailedJobPage | null
  // unavailable is the service's own reason for refusing the read, "" while it is served. A 503 is
  // either a store the application could not list or a read its own answer withholds, so the page
  // repeats that sentence rather than guessing the cause; it is not an empty store either way
  // (docs/adr/0014).
  unavailable: string
  error: string | null
}

// useFailedJobs reads one page of the application's failed store for the cursor the trail
// holds. A new cursor drops the previous page rather than showing records that answer a
// different question; a new revision re-reads the same page after an action changed the store
// behind it.
export function useFailedJobs(query: string, revision: number): FailedJobsState {
  const [state, setState] = useState<FailedJobsState>({ page: null, unavailable: '', error: null })

  useEffect(() => {
    const controller = new AbortController()
    setState({ page: null, unavailable: '', error: null })

    fetchFailedJobs(query, controller.signal)
      .then((page) => {
        setState({ page, unavailable: '', error: null })
      })
      .catch((failure: unknown) => {
        if (controller.signal.aborted) {
          return
        }
        if (failure instanceof FailedJobsUnavailable) {
          setState({ page: null, unavailable: failure.reason, error: null })
          return
        }
        const message = failure instanceof Error ? failure.message : String(failure)
        setState({ page: null, unavailable: '', error: message })
      })

    return () => controller.abort()
  }, [query, revision])

  return state
}
