import { useEffect, useState } from 'react'
import { fetchDeadJobs } from './api'
import type { DeadJobPage } from './api'

export interface DeadJobsState {
  page: DeadJobPage | null
  error: string | null
}

// useDeadJobs reads the newest dead entries of one native pipeline. A new pipeline drops the previous
// list rather than showing entries that belong to another stream; a new revision re-reads the same
// pipeline after an action changed what the stream holds.
export function useDeadJobs(pipeline: string, revision: number): DeadJobsState {
  const [state, setState] = useState<DeadJobsState>({ page: null, error: null })

  useEffect(() => {
    const controller = new AbortController()
    setState({ page: null, error: null })
    if (pipeline === '') {
      return () => controller.abort()
    }

    fetchDeadJobs(pipeline, controller.signal)
      .then((page) => setState({ page, error: null }))
      .catch((failure: unknown) => {
        if (controller.signal.aborted) {
          return
        }
        const message = failure instanceof Error ? failure.message : String(failure)
        setState({ page: null, error: message })
      })

    return () => controller.abort()
  }, [pipeline, revision])

  return state
}
