import type { Capabilities } from '../api'
import { descriptorNotice } from '../capabilities'

// DescriptorState draws what the descriptor says about its own answer: a configuration the launch
// would have refused, and an answer the re-read loop stopped refreshing. It is a notice rather
// than a gate — neither withholds a control, because the service keeps supervising a pool it
// cannot act on — so it sits beside the read-only banner instead of replacing it (docs/adr/0014).
export default function DescriptorState({ capabilities }: { capabilities: Capabilities | null }) {
  const notice = descriptorNotice(capabilities)
  if (notice.contradiction === '' && notice.stale === '') {
    return null
  }

  return (
    <div className="banner__row">
      {notice.contradiction !== '' && <p className="banner">{notice.contradiction}</p>}
      {notice.stale !== '' && <p className="muted">{notice.stale}</p>}
    </div>
  )
}
