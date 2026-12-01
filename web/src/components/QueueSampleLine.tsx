import type { QueueSample } from '../view'

// Both screens draw the same table from the same sample, so they say the same thing about it:
// how old the counts are, and whether the loop behind them has gone quiet or kept failing.
export default function QueueSampleLine({ sample }: { sample: QueueSample }) {
  return (
    <p className={sample.stale || sample.failing ? 'banner' : 'muted'}>
      {sample.line}
      {sample.stale && ' The sampling loop has gone quiet, so every depth below may be out of date.'}
      {sample.failing && ' Inspection has failed repeatedly, so the counts are the ones the reason replaced.'}
    </p>
  )
}
