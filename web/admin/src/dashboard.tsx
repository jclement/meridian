// The dashboard combines usage, health and geographic rollups without exposing request-level data.
import { Activity, ArrowDownToLine, Database, Globe2, Layers3, Route } from 'lucide-react'
import { useMemo, useState } from 'react'
import { groups, type Dataset, type KeyRecord, type Regions, type Selection, type Usage, type UsageRow, useAdmin } from './api'
import { age, dateTime, Empty, ErrorText, formatBytes, formatNumber, PageHeading, Panel, Status, title } from './common'
import { JobProgress } from './job-progress'
import { MapPanel } from './map'

const colors = { tiles: '#4ad8a0', routing: '#64a8ed', elevation: '#e0af5d', geocode: '#aa94e2' }

export function Dashboard() {
  const [window, setWindow] = useState('7d')
  const [tiles, setTiles] = useState(true)
  const [routes, setRoutes] = useState(false)
  const usage = useAdmin<Usage>(`/usage?window=${window}`, 60000)
  const datasets = useAdmin<Dataset[]>('/datasets', items => items?.some(item => item.running_job) ? 5000 : 15000)
  const keys = useAdmin<KeyRecord[]>('/keys')
  const selection = useAdmin<Selection>('/coverage')
  const regions = useAdmin<Regions>('/coverage/index')
  const records = usage.data?.usage ?? []
  const requests = records.reduce((sum, row) => sum + row.requests, 0)
  const bytes = records.reduce((sum, row) => sum + row.bytes, 0)
  const success = records.filter(row => row.status_class === 2 || row.status_class === 3).reduce((sum, row) => sum + row.requests, 0)
  const coverage = useMemo(() => {
    if (!regions.data) return undefined
    return { ...regions.data, features: regions.data.features.filter(item => selection.data?.ids.includes(item.properties.id)) }
  }, [regions.data, selection.data])

  return <>
    <PageHeading name="Overview" description="Gateway traffic, map coverage and data freshness."
      actions={<div className="segmented" aria-label="Usage window">
        {['24h', '7d', '30d', 'all'].map(value => <button key={value} aria-pressed={window === value} onClick={() => setWindow(value)}>{value === 'all' ? 'All time' : value}</button>)}
      </div>} />
    <ErrorText error={usage.error || datasets.error} />
    <div className="metric-grid">
      <Metric icon={<Activity size={15} />} name="Requests" value={formatNumber(requests)} detail="Across endpoint groups" />
      <Metric icon={<ArrowDownToLine size={15} />} name="Bytes served" value={formatBytes(bytes)} detail="Recorded response bytes" />
      <Metric icon={<Globe2 size={15} />} name="Successful responses" value={requests ? `${formatNumber(success / requests * 100)}%` : '—'} detail="2xx and 3xx responses" />
      <Metric icon={<Database size={15} />} name="Datasets loaded" value={`${datasets.data?.filter(item => item.current).length ?? 0} / 3`} detail="Published generations" />
    </div>
    <div className="overview-grid">
      <Panel title="Geographic usage" className="map-panel" actions={<div className="segmented">
        <button aria-pressed={tiles} onClick={() => setTiles(!tiles)}><Layers3 size={14} />Tiles</button>
        <button aria-pressed={routes} onClick={() => setRoutes(!routes)}><Route size={14} />Routes</button>
      </div>}>
        <MapPanel label="Usage and dataset coverage map" coverage={coverage} selected={selection.data?.ids}
          tiles={tiles ? usage.data?.tiles : []} routes={routes ? usage.data?.routes : []} />
      </Panel>
      <Panel title="Dataset status">
        <div className="dataset-stack">{datasets.isPending && <div className="loading">Loading datasets…</div>}
          {datasets.data?.map(dataset => <div className="dataset-summary" key={dataset.name}>
            <div><strong>{title(dataset.name)}</strong><Status state={dataset.current ? 'succeeded' : 'pending'}>{dataset.current ? 'Published' : 'Pending'}</Status></div>
            <code>{dataset.current?.id ?? 'Awaiting first build'}</code>
            <dl><dt>Data age</dt><dd>{age(dataset.current?.source_timestamp)}</dd><dt>Size</dt><dd>{formatBytes(dataset.current?.bytes)}</dd>
              <dt>Next refresh</dt><dd>{dateTime(dataset.next_run)}</dd></dl>
            {dataset.running_job && <JobProgress job={dataset.running_job} />}
          </div>)}
        </div>
      </Panel>
    </div>
    <div className="overview-grid chart-grid">
      <Panel title="Request volume"><Volume rows={records} /></Panel>
      <Panel title="Response status"><StatusMix rows={records} requests={requests} /></Panel>
    </div>
    <div className="overview-grid lower-grid">
      <Panel title="Top API keys"><KeyTotals rows={records} keys={keys.data} /></Panel>
      <Panel title="Requester countries">
        {usage.data?.countries.length ? <div className="table-wrap"><table><thead><tr><th>Country</th><th className="numeric">Requests</th></tr></thead><tbody>
          {usage.data.countries.slice(0, 12).map(row => <tr key={row.country}><td>{countryName(row.country)}</td><td className="numeric">{formatNumber(row.requests)}</td></tr>)}
        </tbody></table></div> : <Empty>No country data in this window.</Empty>}
      </Panel>
    </div>
  </>
}

function Metric({ icon, name, value, detail }: { icon: React.ReactNode; name: string; value: string; detail: string }) {
  return <div className="metric panel"><div>{icon}{name}</div><strong>{value}</strong><p>{detail}</p></div>
}

function Volume({ rows }: { rows: UsageRow[] }) {
  const buckets = new Map<number, Record<string, number>>()
  for (const row of rows) {
    const bucket = buckets.get(row.hour) ?? {}
    bucket[row.group] = (bucket[row.group] ?? 0) + row.requests
    buckets.set(row.hour, bucket)
  }
  const maximum = Math.max(1, ...Array.from(buckets.values(), bucket => Object.values(bucket).reduce((a, b) => a + b, 0)))
  const data = [...buckets.entries()].slice(-90)
  if (!data.length) return <Empty>No traffic recorded in this window.</Empty>
  return <div className="chart-body">
    <div className="volume-chart" role="img" aria-label="Stacked requests over time by endpoint group">
      {data.map(([time, values]) => <div className="bar-column" key={time} title={dateTime(time)}>
        {groups.map(group => <i key={group} style={{ height: `${(values[group] ?? 0) / maximum * 100}%`, background: colors[group] }} />)}
      </div>)}
    </div>
    <div className="chart-dates"><span>{dateTime(data[0][0])}</span><span>{dateTime(data.at(-1)?.[0])}</span></div>
    <div className="chart-legend">{groups.map(group => <span key={group}><i style={{ background: colors[group] }} />{title(group)}</span>)}</div>
  </div>
}

function StatusMix({ rows, requests }: { rows: UsageRow[]; requests: number }) {
  return <div className="chart-body status-bars">
    {[2, 3, 4, 5].map((status, i) => {
      const count = rows.filter(row => row.status_class === status).reduce((total, row) => total + row.requests, 0)
      return <div key={status}><code>{status}xx</code><div><i style={{ width: `${requests ? count / requests * 100 : 0}%`, background: ['#4ad8a0','#64a8ed','#e0af5d','#e79590'][i] }} /></div><code>{formatNumber(count)}</code></div>
    })}
  </div>
}

function KeyTotals({ rows, keys }: { rows: UsageRow[]; keys?: KeyRecord[] }) {
  const totals = new Map<number, number>()
  for (const row of rows) totals.set(row.key_id, (totals.get(row.key_id) ?? 0) + row.requests)
  if (!totals.size) return <Empty>No key traffic in this window.</Empty>
  return <div className="table-wrap"><table><thead><tr><th>API key</th><th className="numeric">Requests</th></tr></thead><tbody>
    {[...totals.entries()].sort((a,b) => b[1] - a[1]).slice(0, 8).map(([id, total]) => <tr key={id}>
      <td>{id ? keys?.find(key => key.id === id)?.name ?? (keys ? `Deleted key #${id}` : `Key #${id}`) : 'Public traffic'}</td><td className="numeric">{formatNumber(total)}</td>
    </tr>)}
  </tbody></table></div>
}

function countryName(code: string) {
  if (code === 'XX') return 'Unknown'
  return new Intl.DisplayNames(['en'], { type: 'region' }).of(code) ?? code
}
