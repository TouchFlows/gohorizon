import { useEffect, useState } from 'react'
import { fetchHistory, HistoryUnavailable } from './api'
import type { History } from './api'

export interface HistoryState {
  history: History | null
  // unavailable is the service's own reason for refusing the read, "" while it is served. A 503
  // is not only a missing database: it is how the service answers a read the application's
  // answer withholds, so the page repeats that sentence rather than guessing the cause
  // (docs/adr/0014).
  unavailable: string
  error: string | null
}

// useHistory reads the window the metrics page asks for. A null query means there is
// nothing to ask yet, such as before a queue has been sampled.
export function useHistory(query: string | null): HistoryState {
  const [state, setState] = useState<HistoryState>({ history: null, unavailable: '', error: null })

  useEffect(() => {
    if (query === null) {
      setState({ history: null, unavailable: '', error: null })
      return
    }

    const controller = new AbortController()
    // A different window is a different question, so the previous answer is dropped rather
    // than drawn under the new selection while this read is in flight.
    setState({ history: null, unavailable: '', error: null })

    // Only the catch below can see this read's abort: one aborted before it answered rejects
    // there, and one that answered settled before the next window's cleanup could run, so this
    // continuation is only ever reached with a live signal.
    fetchHistory(query, controller.signal)
      .then((history) => {
        setState({ history, unavailable: '', error: null })
      })
      .catch((failure: unknown) => {
        if (controller.signal.aborted) {
          return
        }
        if (failure instanceof HistoryUnavailable) {
          setState({ history: null, unavailable: failure.reason, error: null })
          return
        }
        const message = failure instanceof Error ? failure.message : String(failure)
        setState({ history: null, unavailable: '', error: message })
      })

    return () => controller.abort()
  }, [query])

  return state
}
