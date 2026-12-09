import { useState } from 'react'
import type { Capabilities, HealthReport, JobPipeline } from '../api'
import { nativeDeadControls, nativeDeadListing } from '../capabilities'
import { deadAtLabel, failureCategoryLabel, pipelineKey } from '../deadLetters'
import { useDeadJobs } from '../useDeadJobs'
import DeadJobActions from '../components/DeadJobActions'
import DescriptorState from '../components/DescriptorState'

// DeadLetters lists the entries a native pipeline has parked on its dead-letter stream, with the category of
// the failure that parked each, and offers the two operator actions on each (docs/adr/0017). The pipelines
// are the ones the report names, each with the application that owns it; the list is read a page at a time
// for the one chosen.
export default function DeadLetters({
  report,
  canAct,
  capabilities = null,
  openService = false,
}: {
  report: HealthReport
  canAct: boolean
  capabilities?: Capabilities | null
  // openService is a service started without users: it has no session to read the listing with.
  openService?: boolean
}) {
  const pipelines: JobPipeline[] = report.jobs ?? []
  const [chosen, setChosen] = useState('')
  // The chosen pipeline is kept only while the report still names it; otherwise the first one stands.
  const active = pipelines.find((job) => pipelineKey(job) === chosen) ?? pipelines[0]
  // An action changes the stream, not the question, so the same pipeline is read again.
  const [revision, setRevision] = useState(0)
  const listing = nativeDeadListing(capabilities, openService)
  const application = listing.offered ? (active?.application ?? '') : ''
  const pipeline = active?.pipeline ?? ''
  const { jobs, nextBefore, error, loaded, olderPending, loadOlder } = useDeadJobs(application, pipeline, revision)
  const controls = nativeDeadControls(capabilities, canAct)

  return (
    <>
      <h1>Dead letters</h1>
      <p className="muted">
        These jobs used their attempts and wait for a person. The category says what kind of failure parked each.
        Requeue runs one again; purge removes it for good.
      </p>
      {openService && <p className="banner">{listing.reason}</p>}

      {pipelines.length === 0 ? (
        <p className="muted">This service runs no native job pipeline, so it holds no dead letters.</p>
      ) : (
        <>
          <section className="controls">
            <div className="controls__group" role="group" aria-label="Pipeline">
              {pipelines.map((job) => (
                <button
                  key={pipelineKey(job)}
                  type="button"
                  className="chip"
                  aria-pressed={pipelineKey(job) === pipelineKey(active)}
                  onClick={() => setChosen(pipelineKey(job))}
                >
                  {job.application} · {job.pipeline}
                </button>
              ))}
            </div>
          </section>

          {!listing.offered && !openService && <p className="banner">{listing.reason}</p>}
          {listing.offered && error !== null && <p className="banner">Could not read dead letters: {error}</p>}
          {listing.offered && !loaded && error === null && <p className="muted">Reading dead letters…</p>}

          {listing.offered && loaded && (
            <table className="table">
              <thead>
                <tr>
                  <th>Entry</th>
                  <th>Source entry</th>
                  <th>Failure</th>
                  <th className="num">Attempts</th>
                  <th>Dead since</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {jobs.length === 0 ? (
                  <tr>
                    <td colSpan={6} className="muted">
                      No dead entries are held for {active?.application} · {pipeline}.
                    </td>
                  </tr>
                ) : (
                  jobs.map((entry) => (
                    <tr key={entry.id}>
                      <td className="mono">{entry.id}</td>
                      <td className="mono">{entry.source_id}</td>
                      <td>{failureCategoryLabel(entry.category)}</td>
                      <td className="num">{entry.attempts}</td>
                      <td>{deadAtLabel(entry.dead_at)}</td>
                      <td>
                        <DeadJobActions
                          application={application}
                          pipeline={pipeline}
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

          {listing.offered && loaded && nextBefore !== '' && (
            <div className="controls">
              <button
                type="button"
                className="chip"
                disabled={olderPending}
                onClick={() => loadOlder(nextBefore)}
              >
                {olderPending ? 'Reading older entries…' : 'Load older entries'}
              </button>
            </div>
          )}
        </>
      )}

      <DescriptorState capabilities={capabilities} />
    </>
  )
}
