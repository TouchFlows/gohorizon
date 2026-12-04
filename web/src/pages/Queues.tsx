import type { Capabilities, HealthReport } from '../api'
import { queueError, queueRows, queueSample } from '../view'
import QueueTable from '../components/QueueTable'
import QueueSampleLine from '../components/QueueSampleLine'
import DescriptorFacts from '../components/DescriptorFacts'

// capabilities gates nothing here: the card is drawn because the service withholds inspection
// over payload schemas, which is what it carries.
export default function Queues({
  report,
  capabilities = null,
}: {
  report: HealthReport
  capabilities?: Capabilities | null
}) {
  const now = Date.now()
  const rows = queueRows(report.queues.depths, now)
  const error = queueError(report.queues)
  const sample = queueSample(report.queues, now)

  return (
    <>
      <h1>Queues</h1>
      {report.queues.connection !== undefined && report.queues.connection !== '' && (
        <p className="muted">Inspected through the {report.queues.connection} connection.</p>
      )}
      {error !== null && <p className="banner">Queue inspection failed: {error}</p>}
      <QueueSampleLine sample={sample} />
      <section className="panel">
        <QueueTable rows={rows} />
      </section>
      <p className="muted">
        A count the driver could not report is shown as unknown, never as zero. The oldest
        pending age is measured against this browser's clock.
      </p>

      <DescriptorFacts capabilities={capabilities} />
    </>
  )
}
