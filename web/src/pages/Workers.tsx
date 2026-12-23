import type { Capabilities, HealthReport } from '../api'
import { workerControls } from '../capabilities'
import { buildWorkers, countNoun } from '../view'
import RestartWorker from '../components/RestartWorker'
import DescriptorState from '../components/DescriptorState'
import DescriptorFacts from '../components/DescriptorFacts'
import RereadCapabilities from '../components/RereadCapabilities'

// canAct is whether this deployment has administrative routes at all: a service started
// without users mounts none. capabilities is what the application supports, which decides
// whether a restart is offered at all (docs/adr/0014); while it is still being read, the
// session alone decides.
export default function Workers({
  report,
  canAct = false,
  capabilities = null,
  reread,
  canReread = false,
}: {
  report: HealthReport
  canAct?: boolean
  capabilities?: Capabilities | null
  // reread asks the service for a descriptor read now; the control beside the banner draws it
  // for administrators only (docs/adr/0014).
  reread: () => Promise<Capabilities>
  canReread?: boolean
}) {
  const supervisors = buildWorkers(report)
  const controls = workerControls(capabilities, canAct)

  return (
    <>
      <h1>Workers</h1>
      {supervisors.length === 0 && (
        <p className="muted">
          {report.units?.length
            ? 'No queue supervisor has reported yet. Watched units are listed below.'
            : 'No supervisor has reported yet.'}
        </p>
      )}

      {supervisors.map((supervisor) => (
        <section key={supervisor.id} className="panel workers__supervisor">
          <h2>
            {supervisor.id}{' '}
            <span className="muted">
              {supervisor.running} of {countNoun(supervisor.desired, 'worker')} running
              {supervisor.crashed > 0 && `, ${supervisor.crashed} crashed`}
              {supervisor.escalations > 0 && `, ${supervisor.escalations} escalated`}
            </span>
          </h2>

          {supervisor.workers.length === 0 ? (
            <p className="muted">This supervisor has no workers yet.</p>
          ) : (
            <>
              {/* What a restart costs when the descriptor offers it without a graceful stop, said
                  above the buttons so it is read before one is pressed (docs/adr/0014). */}
              {controls.restart && controls.consequence !== '' && (
                <p className="notice notice--bad" role="status">
                  {controls.consequence}
                </p>
              )}
              <table className="table">
                <thead>
                  <tr>
                    <th>Worker</th>
                    <th>Queue</th>
                    <th className="num">PID</th>
                    <th>State</th>
                    <th className="num">Restarts</th>
                    <th>Last exit</th>
                    {controls.restart && <th>Action</th>}
                  </tr>
                </thead>
                <tbody>
                  {supervisor.workers.map((worker) => (
                    <tr key={worker.uuid}>
                      <td className="mono">{worker.uuid}</td>
                      <td>{worker.queue}</td>
                      <td className="num">{worker.pid}</td>
                      <td>
                        {worker.state}
                        {worker.crashLooping && <span className="badge badge--bad">crash looping</span>}
                        {worker.adopted && <span className="badge">adopted</span>}
                      </td>
                      <td className="num">{worker.restarts}</td>
                      <td>
                        {worker.lastExit}
                        {worker.reason !== '' && <span className="muted"> {worker.reason}</span>}
                      </td>
                      {controls.restart && (
                        <td className="workers__action">
                          <RestartWorker uuid={worker.uuid} />
                        </td>
                      )}
                    </tr>
                  ))}
                </tbody>
              </table>
            </>
          )}
        </section>
      ))}

      {report.units && report.units.length > 0 && (
        <section className="panel workers__units">
          <h2>Watched units</h2>
          <p className="muted">
            Systemd services this supervisor watches. A broken unit leaves its workers down; GoHorizon never
            starts a failed unit itself.
          </p>
          <table className="table">
            <thead>
              <tr>
                <th>Unit</th>
                <th>State</th>
                <th className="num">Restarts</th>
                <th>Note</th>
              </tr>
            </thead>
            <tbody>
              {report.units.map((unit) => (
                <tr key={unit.name}>
                  <td className="mono">{unit.name}</td>
                  <td>
                    {unit.active_state ?? 'unknown'}
                    {unit.sub_state ? <span className="muted"> ({unit.sub_state})</span> : null}
                    {unit.broken && <span className="badge badge--bad">broken</span>}
                  </td>
                  <td className="num">{unit.restarts}</td>
                  <td>
                    {unit.broken ? unit.broken_reason : unit.note}
                    {unit.last_error && !unit.broken && <span className="muted"> {unit.last_error}</span>}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </section>
      )}

      {/* What the descriptor says about its own answer — a configuration the launch would have
          refused, a document the loop stopped refreshing — drawn whether or not a control is
          withheld, because neither takes a control away (docs/adr/0014). */}
      <DescriptorState capabilities={capabilities} />

      {/* What the application reported about itself, so a reason that names a schema or a
          missing event can be read against its numbers instead of a curl (docs/adr/0014). */}
      <DescriptorFacts capabilities={capabilities} />

      {/* Mounted whether or not a banner is drawn: a successful re-read removes the banner and has
          to leave its answer on screen (docs/adr/0014). */}
      <RereadCapabilities reason={controls.reason} reread={reread} canReread={canReread} />
    </>
  )
}
