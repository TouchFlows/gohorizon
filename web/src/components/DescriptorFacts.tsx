import type { Capabilities } from '../api'
import { descriptorFacts } from '../capabilities'

// DescriptorFacts draws what the descriptor publishes about the application that no control is
// gated on directly: the PHP and Laravel it runs, the events it emits, and the two payload
// versions a withheld screen's reason is about. The reason says which fact withheld a control;
// this card is that fact with its numbers, so diagnosing one does not mean curling the API
// (docs/adr/0014).
export default function DescriptorFacts({ capabilities }: { capabilities: Capabilities | null }) {
  const facts = descriptorFacts(capabilities)
  if (facts === null) {
    return null
  }

  return (
    // Labelled by its own heading rather than by an aria-label, so the region a screen reader
    // announces is the same words the heading shows.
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
