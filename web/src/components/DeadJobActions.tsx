import { useState } from 'react'
import { AdminActionError, purgeDeadJob, requeueDeadJob } from '../api'
import type { DeadJob } from '../api'
import { mutationMessage } from '../view'

type Verb = 'requeue' | 'purge'

interface Notice {
  failed: boolean
  text: string
}

// DeadJobActions is the two controls for one dead entry, and the answer to whichever was pressed.
// Requeue puts the entry back on its job stream, where it runs again, so it is one press. Purge
// removes the entry for good, so it asks first, naming the entry it would remove.
//
// Either answer can leave the stream without the entry: a requeue moves it and a purge removes it,
// and a 404 says it was already gone. onStoreChanged is how the screen learns to re-read its list.
export default function DeadJobActions({
  application,
  pipeline,
  entry,
  onStoreChanged,
  canRequeue = true,
  canPurge = true,
  reason = '',
}: {
  application: string
  pipeline: string
  entry: DeadJob
  onStoreChanged: () => void
  canRequeue?: boolean
  canPurge?: boolean
  reason?: string
}) {
  const [busy, setBusy] = useState<Verb | null>(null)
  const [notice, setNotice] = useState<Notice | null>(null)
  // Whether the stream still holds this entry: after a requeue or a purge the same id has nothing
  // left to act on, so the buttons stay quiet until the list is read again.
  const [settled, setSettled] = useState(false)
  const [confirming, setConfirming] = useState(false)

  const act = async (verb: Verb) => {
    setBusy(verb)
    setNotice(null)
    try {
      if (verb === 'requeue') {
        const requeued = await requeueDeadJob(application, pipeline, entry.id)
        setNotice({
          failed: false,
          text: requeued === '' ? 'Requeued.' : `Requeued as ${requeued}.`,
        })
      } else {
        await purgeDeadJob(application, pipeline, entry.id)
        setNotice({ failed: false, text: 'Purged.' })
      }
      setSettled(true)
      setConfirming(false)
      onStoreChanged()
    } catch (failure) {
      setConfirming(false)
      // A 404 is the service saying the entry is already gone: the buttons go quiet with the
      // message, and the list is read again so the entry stops showing.
      if (failure instanceof AdminActionError && failure.status === 404) {
        setSettled(true)
        onStoreChanged()
      }
      setNotice({ failed: true, text: mutationMessage(failure) })
    } finally {
      setBusy(null)
    }
  }

  if (confirming && busy === null && !settled) {
    return (
      <div className="detail__actions" role="group" aria-label="Confirm purge">
        <span className="notice notice--bad">
          Purge dead entry {entry.id}? It is removed for good and cannot be requeued. This cannot be
          undone.
        </span>
        <button
          type="button"
          className="chip chip--danger"
          disabled={!canPurge}
          onClick={() => void act('purge')}
        >
          Purge now
        </button>
        <button type="button" className="chip" onClick={() => setConfirming(false)}>
          Cancel
        </button>
      </div>
    )
  }

  return (
    <div className="detail__actions">
      <button
        type="button"
        className="chip"
        disabled={busy !== null || settled || !canRequeue}
        title={canRequeue ? undefined : 'the service does not support this action'}
        onClick={() => void act('requeue')}
      >
        {busy === 'requeue' ? 'Requeuing…' : 'Requeue'}
      </button>
      <button
        type="button"
        className="chip chip--danger"
        disabled={busy !== null || settled || !canPurge}
        title={canPurge ? undefined : 'the service does not support this action'}
        onClick={() => setConfirming(true)}
      >
        {busy === 'purge' ? 'Purging…' : 'Purge'}
      </button>
      {reason !== '' && <span className="muted">{reason}</span>}
      {notice !== null && (
        <span
          className={notice.failed ? 'notice notice--bad' : 'notice'}
          role={notice.failed ? 'alert' : 'status'}
        >
          {notice.text}
        </span>
      )}
    </div>
  )
}
