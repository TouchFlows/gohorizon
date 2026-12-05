import type { PipelineRow } from '../pipelines'
import { windowNote } from '../pipelines'

// PipelinesTable prints each native pipeline's delivery counters. Each column names the window its
// count covers, because a lifetime total and a count since this process started answer different
// questions.
export default function PipelinesTable({ rows }: { rows: PipelineRow[] }) {
  return (
    <table className="table">
      <thead>
        <tr>
          <th>Pipeline</th>
          <th className="num">Handled</th>
          <th className="num">Failed</th>
          <th className="num">Discarded</th>
          <th className="num">Dead-lettered</th>
          <th className="num">Backlog</th>
        </tr>
        <tr className="muted">
          <th />
          <th className="num">{windowNote('lifetime')}</th>
          <th className="num">{windowNote('process')}</th>
          <th className="num">{windowNote('lifetime')}</th>
          <th className="num">{windowNote('lifetime')}</th>
          <th className="num">{windowNote('current')}</th>
        </tr>
      </thead>
      <tbody>
        {rows.map((row) => (
          <tr key={row.pipeline} className={row.deadLetteredWaiting ? 'table__row--warn' : undefined}>
            <td className="mono">{row.pipeline}</td>
            <td className="num">{row.handled}</td>
            <td className="num">{row.failed}</td>
            <td className="num">{row.discarded}</td>
            <td className="num">
              {row.deadLetteredWaiting ? <strong>{row.deadLettered} waiting</strong> : row.deadLettered}
            </td>
            <td className="num">{row.backlog}</td>
          </tr>
        ))}
      </tbody>
    </table>
  )
}
