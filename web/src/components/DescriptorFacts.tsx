import type { Capabilities } from '../api'
import { descriptorFacts } from '../capabilities'

// DescriptorFacts draws what the descriptor published, so a reason that names a schema or a
// missing stream can be checked against its numbers instead of a curl (docs/adr/0014).
export default function DescriptorFacts({ capabilities }: { capabilities: Capabilities | null }) {
  const facts = descriptorFacts(capabilities)
  if (facts === null) {
    return null
  }

  return (
    // Named by its own heading, so the region a screen reader announces is the words shown.
    <section className="panel" aria-labelledby="descriptor-facts">
      <h2 id="descriptor-facts">Descriptor</h2>
      <dl className="detail__fields">
        <dt>PHP</dt>
        <dd>{facts.php}</dd>
        <dt>Laravel</dt>
        <dd>{facts.laravel}</dd>
        <dt>Events</dt>
        <dd>{facts.events}</dd>
        <dt>Payloads read</dt>
        <dd>{facts.payloads}</dd>
        <dt>Payloads emitted</dt>
        <dd>
          {facts.applicationPayloads}
          {facts.mismatch !== '' && <span className="badge badge--bad">mismatch</span>}
        </dd>
      </dl>
      {facts.mismatch !== '' && (
        <p className="notice notice--bad" role="status">
          {facts.mismatch}
        </p>
      )}
    </section>
  )
}
