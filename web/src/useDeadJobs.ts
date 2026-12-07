import { useCallback, useEffect, useRef, useState } from 'react'
import { fetchDeadJobs } from './api'
import type { DeadJob } from './api'

export interface DeadJobsState {
  // jobs is every entry read so far for this pipeline, newest first.
  jobs: DeadJob[]
  // nextBefore is the cursor for the page after the last one read, empty when there is none.
  nextBefore: string
  error: string | null
  // loaded is false until the first page of the chosen pipeline has answered.
  loaded: boolean
  // olderPending is true while a further page is being read.
  olderPending: boolean
  loadOlder: (before: string) => void
}

const empty = { jobs: [], nextBefore: '', error: null, loaded: false, olderPending: false }

// useDeadJobs reads the newest dead entries of one native pipeline in one application, a page at a time.
// A new pipeline drops the list shown so far rather than showing entries that belong to another stream; a
// new revision re-reads the first page after an action changed what the stream holds. An empty application
// reads nothing, which is how the screen withholds the listing.
export function useDeadJobs(application: string, pipeline: string, revision: number): DeadJobsState {
  const [state, setState] = useState<Omit<DeadJobsState, 'loadOlder'>>(empty)
  // generation names the pipeline and revision the shown list belongs to, so a page that answers after the
  // screen moved on is dropped instead of appended to the wrong list.
  const generation = useRef(0)

  useEffect(() => {
    const controller = new AbortController()
    generation.current += 1
    setState(empty)
    if (application === '' || pipeline === '') {
      return () => controller.abort()
    }

    fetchDeadJobs(application, pipeline, '', controller.signal)
      .then((page) =>
        setState({ jobs: page.dead_jobs, nextBefore: page.next_before, error: null, loaded: true, olderPending: false }),
      )
      .catch((failure: unknown) => {
        if (controller.signal.aborted) {
          return
        }
        const message = failure instanceof Error ? failure.message : String(failure)
        setState({ ...empty, error: message, loaded: true })
      })

    return () => controller.abort()
  }, [application, pipeline, revision])

  const loadOlder = useCallback(
    (before: string) => {
      if (before === '') {
        return
      }
      const current = generation.current
      setState((previous) => ({ ...previous, olderPending: true }))
      fetchDeadJobs(application, pipeline, before)
        .then((page) => {
          if (generation.current !== current) {
            return
          }
          setState((previous) => ({
            ...previous,
            jobs: [...previous.jobs, ...page.dead_jobs],
            nextBefore: page.next_before,
            error: null,
            olderPending: false,
          }))
        })
        .catch((failure: unknown) => {
          if (generation.current !== current) {
            return
          }
          const message = failure instanceof Error ? failure.message : String(failure)
          setState((previous) => ({ ...previous, error: message, olderPending: false }))
        })
    },
    [application, pipeline],
  )

  return { ...state, loadOlder }
}
