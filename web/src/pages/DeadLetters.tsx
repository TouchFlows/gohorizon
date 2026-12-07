import { useState } from 'react'
import type { Capabilities, HealthReport } from '../api'
import { nativeDeadControls } from '../capabilities'
import { useDeadJobs } from '../useDeadJobs'
import DeadJobActions from '../components/DeadJobActions'
import DescriptorState from '../components/DescriptorState'

// DeadLetters lists the entries a native pipeline has parked on its dead-letter stream, and offers
// the two operator actions on each (docs/adr/0017). The pipelines are the ones the report names; the
// list is read for the one chosen.
export default function DeadLetters({
  report,
  canAct,
  capabilities = null,
}: {
  report: HealthReport
  canAct: boolean
  capabilities?: Capabilities | null
}) {
  const pipelines = (report.jobs ?? []).map((job) => job.pipeline)
  const [chosen, setChosen] = useState('')
  // The chosen pipeline is kept only while the report still names it; otherwise the first one stands.
  const active = pipelines.includes(chosen) ? chosen : (pipelines[0] ?? '')
  // An action changes the stream, not the question, so the same pipeline is read again.
  const [revision, setRevision] = useState(0)
  const { page, error } = useDeadJobs(active, revision)
  const controls = nativeDeadControls(capabilities, canAct)

  return (
    <>
      <h1>Dead letters</h1>
      <p className="muted">
        These jobs used their attempts and wait for a person. Requeue runs one again; purge removes it
        for good.
      </p>

      {pipelines.length === 0 ? (
        <p className="muted">This service runs no native job pipeline, so it holds no dead letters.</p>
      ) : (
        <>
          <section className="controls">
            <div className="controls__group" role="group" aria-label="Pipeline">
              {pipelines.map((name) => (
                <button
                  key={name}
                  type="button"
                  className="chip"
                  aria-pressed={name === active}
                  onClick={() => setChosen(name)}
                >
                  {name}
                </button>
              ))}
            </div>
          </section>

          {error !== null && <p className="banner">Could not read dead letters: {error}</p>}
          {page === null && error === null && <p className="muted">Reading dead letters…</p>}

          {page !== null && (
            <table className="table">
              <thead>
                <tr>
                  <th>Entry</th>
                  <th>Source entry</th>
                  <th className="num">Attempts</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {page.entries.length === 0 ? (
                  <tr>
                    <td colSpan={4} className="muted">
                      No dead entries are held for {active}.
                    </td>
                  </tr>
                ) : (
                  page.entries.map((entry) => (
                    <tr key={entry.id}>
                      <td className="mono">{entry.id}</td>
                      <td className="mono">{entry.source_id}</td>
                      <td className="num">{entry.attempts}</td>
                      <td>
                        <DeadJobActions
                          pipeline={active}
                          entry={entry}
                          onStoreChanged={() => setRevision((current) => current + 1)}
                          canRequeue={controls.requeue}
                          canPurge={controls.purge}
                          reason={controls.reason}
                        />
                      </td>
                    </tr>
                  ))
                )}
              </tbody>
            </table>
          )}
        </>
      )}

      <DescriptorState capabilities={capabilities} />
    </>
  )
}
