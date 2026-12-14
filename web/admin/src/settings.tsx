// Access settings and runtime status report only operator-safe configuration fields.
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { Save } from 'lucide-react'
import { useState, type FormEvent } from 'react'
import { admin, groups, type AccessPolicy, type Limits, type SystemInfo, useAdmin } from './api'
import { ErrorText, formatBytes, PageHeading, Panel, Status, title, words } from './common'

export function AccessPage() {
  const access = useAdmin<AccessPolicy>('/access')
  return <>
    <PageHeading name="Access" description="Choose which endpoint groups are public and set browser access policy." />
    <ErrorText error={access.error} />
    {access.data ? <AccessForm policy={access.data} /> : <Panel title="Policies"><div className="loading">Loading access settings…</div></Panel>}
  </>
}

function AccessForm({ policy }: { policy: AccessPolicy }) {
  const query = useQueryClient()
  const [saved, setSaved] = useState(false)
  const save = useMutation({
    mutationFn: (input: AccessPolicy) => admin<AccessPolicy>('/access', 'PUT', input),
    onSuccess: input => { query.setQueryData(['/access'],input); setSaved(true) },
  })
  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const form = new FormData(event.currentTarget)
    const modes = Object.fromEntries(groups.map(group => [group,form.get(group)])) as AccessPolicy['groups']
    save.mutate({ groups:modes, public_rate_limit:Number(form.get('public_rate_limit')), cors_origins:words(String(form.get('cors_origins'))) })
  }
  return <Panel title="Endpoint policies"><form className="settings-form" onSubmit={submit} onChange={() => setSaved(false)}>
    <div className="policy-grid">{groups.map(group => <label key={group}>{title(group)}
      <select name={group} defaultValue={policy.groups[group]}><option value="key">API key required</option><option value="public">Public</option></select>
    </label>)}</div>
    <label>Public requests per IP per minute<input type="number" name="public_rate_limit" required min={1} max={1000000} defaultValue={policy.public_rate_limit} /></label>
    <label>Allowed CORS origins<textarea name="cors_origins" defaultValue={policy.cors_origins.join('\n')} placeholder="https://maps.example.com" /></label>
    <p className="muted">Use one origin per line. An empty list permits all browser origins without credentialed CORS.</p>
    <ErrorText error={save.error} />
    <div className="toolbar"><button className="primary" disabled={save.isPending}><Save size={15} />Save access policy</button>{saved && <span role="status">Access policy saved.</span>}</div>
  </form></Panel>
}

const fields: { name: keyof Limits; label: string; min: number; max: number }[] = [
  { name:'route_max_locations', label:'Maximum route locations', min:2, max:100 },
  { name:'route_max_distance_m', label:'Maximum route distance (m)', min:1000, max:5000000 },
  { name:'isochrone_max_contours', label:'Maximum isochrone contours', min:1, max:16 },
  { name:'isochrone_max_minutes', label:'Maximum isochrone time (min)', min:1, max:240 },
  { name:'usage_retention_days', label:'Hourly usage retention (days)', min:1, max:3650 },
  { name:'heat_retention_days', label:'Heat and country retention (days)', min:1, max:3650 },
]

export function System() {
  const info = useAdmin<SystemInfo>('/system', 15000)
  const limits = useAdmin<Limits>('/limits')
  const data = info.data
  return <>
    <PageHeading name="System" description="Service health, capacity and effective gateway configuration." />
    <ErrorText error={info.error || limits.error} />
    <div className="overview-grid lower-grid">
      <Panel title="Services"><dl className="facts system-facts">
        <dt>meridian</dt><dd><code>{data?.version ?? '—'}</code></dd>
        <dt>Valhalla</dt><dd><Status state={data?.valhalla.reachable ? 'succeeded' : 'pending'}>{data?.valhalla.reachable ? data.valhalla.version || 'Reachable' : 'Waiting'}</Status></dd>
        <dt>Go runtime</dt><dd>{data?.go ?? '—'}</dd><dt>Platform</dt><dd>{data?.platform ?? '—'}</dd>
        <dt>Gateway memory</dt><dd>{formatBytes(data?.process_bytes)}</dd><dt>System memory</dt><dd>{formatBytes(data?.host_memory_bytes)}</dd>
      </dl></Panel>
      <Panel title="Storage"><div className="table-wrap"><table><thead><tr><th>Data directory</th><th className="numeric">Free space</th></tr></thead><tbody>
        {data?.disk.map(row => <tr key={row.path}><td><code>{row.path}</code></td><td className="numeric">{formatBytes(row.free_bytes)}</td></tr>)}
      </tbody></table></div></Panel>
    </div>
    <div className="overview-grid lower-grid">
      <Panel title="Configuration"><dl className="facts system-facts">
        <dt>Public URL</dt><dd>{data?.public_url ?? '—'}</dd><dt>Listen address</dt><dd>{data?.listen ?? '—'}</dd>
        <dt>Valhalla upstream</dt><dd>{data?.valhalla_url ?? '—'}</dd><dt>Worker threads</dt><dd>{data?.worker_threads ?? '—'}</dd>
        <dt>Planetiler heap</dt><dd>{data?.worker_java_xmx ?? '—'}</dd><dt>Cloudflare headers</dt><dd>{data?.trust_cloudflare ? 'Trusted' : 'Disabled'}</dd>
        <dt>Log level</dt><dd>{data?.log_level ?? '—'}</dd>
      </dl></Panel>
      <Panel title="Service limits and retention">{limits.data && <LimitsForm limits={limits.data} />}</Panel>
    </div>
  </>
}

function LimitsForm({ limits }: { limits: Limits }) {
  const [saved, setSaved] = useState(false)
  const save = useMutation({ mutationFn: (input: Limits) => admin<Limits>('/limits','PUT',input), onSuccess: () => setSaved(true) })
  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const form = new FormData(event.currentTarget)
    save.mutate(Object.fromEntries(fields.map(field => [field.name,Number(form.get(field.name))])) as Limits)
  }
  return <form className="settings-form" onSubmit={submit} onChange={() => setSaved(false)}>
    <div className="policy-grid">{fields.map(field => <label key={field.name}>{field.label}
      <input type="number" name={field.name} min={field.min} max={field.max} defaultValue={limits[field.name]} required />
    </label>)}</div>
    <p className="muted">Routing and isochrone limits apply to the next routing generation.</p>
    <ErrorText error={save.error} />
    <div className="toolbar"><button className="primary" disabled={save.isPending}><Save size={15} />Save limits</button>{saved && <span role="status">Limits saved.</span>}</div>
  </form>
}
