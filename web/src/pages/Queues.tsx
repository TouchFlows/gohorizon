import type { Capabilities, HealthReport } from '../api'
import { queueError, queueRows } from '../view'
import QueueTable from '../components/QueueTable'
import DescriptorFacts from '../components/DescriptorFacts'

// capabilities is what decides whether depth is offered at all: a payload this service cannot read
// withholds the inspection, and the reason names a schema the card below carries the numbers of
// (docs/adr/0014).
export default function Queues({
  report,
  capabilities = null,
}: {
  report: HealthReport
  capabilities?: Capabilities | null
}) {
  const rows = queueRows(report.queues.depths, Date.now())
  const error = queueError(report.queues)

  return (
    <>
      <h1>Queues</h1>
      {report.queues.connection !== undefined && report.queues.connection !== '' && (
        <p className="muted">Inspected through the {report.queues.connection} connection.</p>
      )}
      {error !== null && <p className="banner">Queue inspection failed: {error}</p>}
      <section className="panel">
        <QueueTable rows={rows} />
      </section>
      <p className="muted">
        A count the driver could not report is shown as unknown, never as zero. The oldest
        pending age is measured against this browser's clock.
      </p>

      {/* The schema a withheld inspection names, on both sides, so the reason can be read here
          rather than against a curl (docs/adr/0014). */}
      <DescriptorFacts capabilities={capabilities} />
    </>
  )
}
