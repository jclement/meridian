// Dataset controls enqueue durable work and read job logs over a reconnectable SSE stream.
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { CalendarClock, Play, RotateCcw, Search, Terminal } from 'lucide-react'
import { useEffect, useState, type FormEvent } from 'react'
import { admin, type Dataset, type Job, useAdmin } from './api'
import { age, csv, dateTime, download, Empty, ErrorText, formatBytes, Modal, PageHeading, Panel, Status, title } from './common'
import { JobProgress } from './job-progress'

export function Datasets() {
  const queries = useQueryClient()
  const datasets = useAdmin<Dataset[]>('/datasets', 5000)
  const jobs = useAdmin<Job[]>('/jobs', 2500)
  const active = jobs.data?.filter(job => job.state === 'queued' || job.state === 'running').length ?? 0
  const running = jobs.data?.find(job => job.state === 'running')
  const [selected, setSelected] = useState<Job>()
  const [schedule, setSchedule] = useState<Dataset>()
  const [rollback, setRollback] = useState<Dataset>()
  const [geocode, setGeocode] = useState(false)
  const action = useMutation({
    mutationFn: (path: string) => admin<Job>(path, 'POST'),
    onSuccess: job => {
      setRollback(undefined)
      setSelected(job)
      void queries.invalidateQueries({ queryKey: ['/jobs'] })
      void queries.invalidateQueries({ queryKey: ['/datasets'] })
    },
  })
  return <>
    <PageHeading name="Datasets" description="Published generations, refresh schedules and build jobs." />
    <ErrorText error={datasets.error || jobs.error || action.error} />
    <div className="dataset-grid">{datasets.data?.map(dataset => <Panel key={dataset.name} title={title(dataset.name)} actions={<Status state={dataset.current ? 'succeeded' : 'pending'}>{dataset.current ? 'Published' : 'Pending'}</Status>}>
      <div className="dataset-detail"><code>{dataset.current?.id ?? 'Awaiting first build'}</code>
        <dl className="facts"><dt>Source age</dt><dd>{age(dataset.current?.source_timestamp)}</dd>
          {dataset.current?.source_hosts?.length ? <><dt>Source hosts</dt><dd className="source-hosts">{dataset.current.source_hosts.join(', ')}</dd></> : null}
          <dt>Published</dt><dd>{dateTime(dataset.current?.built)}</dd><dt>Disk size</dt><dd>{formatBytes(dataset.current?.bytes)}</dd>
          <dt>Build duration</dt><dd>{dataset.current ? `${dataset.current.duration_seconds}s` : '—'}</dd><dt>Next run</dt><dd>{dateTime(dataset.next_run)}</dd>
          <dt>Schedule</dt><dd><code>{dataset.schedule || 'Disabled'}</code></dd></dl>
        {running?.dataset === dataset.name && <JobProgress job={running} />}
        <div className="toolbar">
          <button className="primary" disabled={action.isPending} onClick={() => action.mutate(`/datasets/${dataset.name}/build`)}><Play size={14} />Build now</button>
          <button onClick={() => setSchedule(dataset)}><CalendarClock size={14} />Schedule</button>
          {dataset.name === 'geocode' && dataset.current && <button onClick={() => setGeocode(true)}><Search size={14} />Search places</button>}
          <button disabled={!dataset.previous} onClick={() => setRollback(dataset)}><RotateCcw size={14} />Rollback</button>
        </div>
      </div>
    </Panel>)}</div>
    <Panel title="Job history" actions={<div className="toolbar"><span className="muted">{active} active</span>
      <button onClick={() => download('meridian-jobs.json','application/json',JSON.stringify(jobs.data ?? [],null,2))}>JSON</button>
      <button onClick={() => download('meridian-jobs.csv','text/csv',csv([['ID','Dataset','Action','State','Queued','Finished'],...(jobs.data??[]).map(job => [job.id,job.dataset,job.action,job.state,dateTime(job.queued),dateTime(job.finished)])]))}>CSV</button>
    </div>}>
      {jobs.data?.length ? <div className="table-wrap"><table>
        <thead><tr><th>Job</th><th>Dataset</th><th>Action</th><th>State</th><th>Step</th><th>Queued</th><th>Log</th></tr></thead>
        <tbody>{jobs.data.map(job => <tr key={job.id}>
          <td><code>#{job.id}</code></td><td>{title(job.dataset)}</td><td>{job.scheduled ? 'Scheduled build' : title(job.action)}</td>
          <td><Status state={job.state} /></td><td>{job.step || '—'}</td><td>{dateTime(job.queued)}</td>
          <td><button aria-label={`Read job ${job.id} log`} onClick={() => setSelected(job)}><Terminal size={14} /></button></td>
        </tr>)}</tbody>
      </table></div> : <Empty>{jobs.isPending ? 'Loading jobs…' : 'No build jobs yet.'}</Empty>}
    </Panel>
    {geocode && <GeocodeSearch onClose={() => setGeocode(false)} />}
    {schedule && <ScheduleForm dataset={schedule} onClose={() => setSchedule(undefined)} />}
    {rollback && <Modal title={`Roll back ${rollback.name}?`} onClose={() => setRollback(undefined)}>
      <p>Activate generation <code>{rollback.previous?.id}</code>. Clients will start using it after the dataset reload.</p>
      <div className="toolbar"><button onClick={() => setRollback(undefined)}>Cancel</button>
        <button className="primary" onClick={() => action.mutate(`/datasets/${rollback.name}/rollback`)} disabled={action.isPending}>Queue rollback</button></div>
      <ErrorText error={action.error} />
    </Modal>}
    {selected && <JobLog job={jobs.data?.find(job => job.id === selected.id) ?? selected} onClose={() => setSelected(undefined)} />}
  </>
}

type GeocodeResults = { features: { geometry: { coordinates: [number, number] }; properties: {
  osm_type: string; osm_id: number; layer: string; label: string
} }[] }

function GeocodeSearch({ onClose }: { onClose: () => void }) {
  const lookup = useMutation({ mutationFn: (query: string) =>
    admin<GeocodeResults>(`/geocode/v1/search?${new URLSearchParams({ q: query })}`) })
  function search(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const query = String(new FormData(event.currentTarget).get('query')).trim()
    if (query.length >= 2) lookup.mutate(query)
  }
  return <Modal title="Search places" onClose={onClose}>
    <form onSubmit={search}>
      <label>Place, POI, street or address<input name="query" required minLength={2} maxLength={160} /></label>
      <button className="primary" disabled={lookup.isPending}>Search</button>
    </form>
    <ErrorText error={lookup.error} />
    {lookup.data && (lookup.data.features.length ? <ul>{lookup.data.features.map(({ geometry, properties }) =>
      <li key={`${properties.osm_type}${properties.osm_id}-${properties.layer}`}>{properties.label}
        <div className="muted">{geometry.coordinates[1].toFixed(5)}, {geometry.coordinates[0].toFixed(5)}</div>
      </li>)}</ul> : <Empty>No places found.</Empty>)}
    <p className="muted">© OpenStreetMap contributors</p>
  </Modal>
}

function ScheduleForm({ dataset, onClose }: { dataset: Dataset; onClose: () => void }) {
  const queries = useQueryClient()
  const action = useMutation({
    mutationFn: (schedule: string) => admin(`/datasets/${dataset.name}/schedule`, 'PUT', { schedule }),
    onSuccess: () => { void queries.invalidateQueries({ queryKey: ['/datasets'] }); onClose() },
  })
  function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    action.mutate(String(new FormData(event.currentTarget).get('schedule')))
  }
  return <Modal title={`${title(dataset.name)} schedule`} onClose={onClose}><form onSubmit={save}>
    <label>Cron expression<input className="mono" name="schedule" defaultValue={dataset.schedule} placeholder="0 3 1 * *" /></label>
    <p className="muted">Minute, hour, day of month, month, day of week. Leave blank to disable.</p>
    <ErrorText error={action.error} /><button className="primary" disabled={action.isPending}>Save schedule</button>
  </form></Modal>
}

function JobLog({ job, onClose }: { job: Job; onClose: () => void }) {
  const [log, setLog] = useState('')
  const [streamStatus, setStreamStatus] = useState('')
  const [terminal, setTerminal] = useState<Job>()
  const [attempt, setAttempt] = useState(0)
  const queries = useQueryClient()
  const cancel = useMutation({
    mutationFn: () => admin<Job>(`/jobs/${job.id}/cancel`, 'POST'),
    onSuccess: () => void queries.invalidateQueries({ queryKey: ['/jobs'] }),
  })
  const retry = useMutation({
    mutationFn: () => admin<Job>(`/datasets/${job.dataset}/build`, 'POST', { retry_publish: job.id }),
    onSuccess: queued => {
      setTerminal(undefined)
      setLog('')
      setAttempt(previous => previous + 1)
      queries.setQueryData<Job[]>(['/jobs'], jobs => jobs?.map(item => item.id === queued.id ? queued : item))
      void queries.invalidateQueries({ queryKey: ['/jobs'] })
    },
  })
  useEffect(() => {
    const events = new EventSource(`/admin/api/jobs/${job.id}/log`)
    events.onmessage = event => setLog(previous => (previous + JSON.parse(event.data)).slice(-250000))
    events.onopen = () => setStreamStatus('')
    events.onerror = () => setStreamStatus('Reconnecting to the log…')
    events.addEventListener('end', event => {
      setTerminal(JSON.parse(event.data) as Job)
      events.close()
      void queries.invalidateQueries({ queryKey: ['/jobs'] })
    })
    return () => events.close()
  }, [job.id, job.queued, attempt, queries])
  const current = terminal?.queued === job.queued && ['queued', 'running'].includes(job.state) ? terminal : job
  return <Modal title={`Job #${job.id} · ${title(job.dataset)}`} onClose={onClose}>
    <div className="toolbar"><Status state={current.state} />{current.state !== 'running' && <span className="muted">{current.step || 'Waiting for worker'}</span>}
      {current.state === 'failed' && current.retryable && <button onClick={() => retry.mutate()} disabled={retry.isPending}>Retry publish</button>}
      {['queued','running'].includes(current.state) && current.step !== 'publish' && <button onClick={() => cancel.mutate()} disabled={cancel.isPending || current.cancel_requested}>{current.cancel_requested ? 'Cancelling…' : 'Cancel job'}</button>}
    </div>
    {current.state === 'running' && <JobProgress job={current} />}
    <ErrorText error={cancel.error || retry.error} />
    {current.message && <p>{current.message}</p>}
    <pre className="job-log">{log || streamStatus || 'Waiting for log output…'}</pre>
  </Modal>
}
