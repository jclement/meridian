// Both dataset views use the progress snapshot already fetched by their polling queries.
import { useEffect, useState } from 'react'
import type { Job } from './api'
import { dateTime, formatBytes, formatNumber, title } from './common'

export function JobProgress({ job }: { job: Job }) {
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    const timer = window.setInterval(() => setNow(Date.now()), 1000)
    return () => window.clearInterval(timer)
  }, [])
  const total = job.progress_total
  const done = job.progress_done
  const unit = job.progress_unit
  const label = job.progress_label
  const started = job.step_started ?? job.started
  const elapsed = started ? Math.max(0, Math.floor(now / 1000 - started)) : 0

  return <div className="job-progress">
    <div className="job-progress-line">
      <strong>{job.step ? title(job.step) : 'Starting'}</strong>
      {job.step_number > 0 && <span>Step {job.step_number} of {job.step_count}</span>}
    </div>
    {label && <div className="job-progress-label">{label}</div>}
    <div className={total == null ? 'job-progress-bar indeterminate' : 'job-progress-bar'} role="progressbar"
      aria-label={`${title(job.dataset)} job progress`}
      aria-valuemin={total == null ? undefined : 0}
      aria-valuemax={total ?? undefined}
      aria-valuenow={total == null ? undefined : Math.min(done, total)}>
      {total != null && <i style={{ width: `${Math.min(100, 100 * done / total)}%` }} />}
    </div>
    <div className="job-progress-line">
      <span>{workDone(done, total, unit)}</span>
      {started && <span>{duration(elapsed)} elapsed</span>}
      <span>ETA {dateTime(job.eta ?? undefined)}</span>
    </div>
  </div>
}

function duration(seconds: number) {
  if (seconds < 60) return `${seconds}s`
  const minutes = Math.floor(seconds / 60)
  if (minutes < 60) return `${minutes}m ${seconds % 60}s`
  return `${Math.floor(minutes / 60)}h ${minutes % 60}m`
}

function workDone(done: number, total: number | null, unit: string) {
  if (unit === 'bytes') {
    return total == null ? formatBytes(done) : `${formatBytes(done)} / ${formatBytes(total)}`
  }
  if (unit === '%') return `${formatNumber(done)}%`
  if (!unit) return null
  const units = unit === 'stage' ? 'stages' : unit
  return total == null ? `${formatNumber(done)} ${units}` : `${formatNumber(done)} / ${formatNumber(total)} ${units}`
}
