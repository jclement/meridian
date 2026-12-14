// The extract selector uses the same canonical Geofabrik features for keyboard and map input.
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { Check, HardDrive, Search, X } from 'lucide-react'
import { useEffect, useMemo, useState } from 'react'
import { admin, type Estimate, type Regions, type Selection, useAdmin } from './api'
import { Empty, ErrorText, formatBytes, PageHeading, Panel } from './common'
import { MapPanel } from './map'

export function Coverage() {
  const index = useAdmin<Regions>('/coverage/index')
  const stored = useAdmin<Selection>('/coverage')
  const queries = useQueryClient()
  const [draft, setDraft] = useState<string[]>()
  const [search, setSearch] = useState('')
  const [notice, setNotice] = useState('')
  const ids = draft ?? stored.data?.ids ?? []
  const save = useMutation({
    mutationFn: () => admin<Selection>('/coverage', 'PUT', { ids }),
    onSuccess: value => { queries.setQueryData(['/coverage'],value); setDraft(undefined); setNotice('Coverage saved. Queue a dataset build to apply it.') },
  })
  const estimate = useMutation({ mutationFn: (keys: string[]) => admin<Estimate>('/coverage/estimate', 'POST', { ids: keys }) })
  const features = useMemo(() => {
    const term = search.trim().toLowerCase()
    return index.data?.features.filter(item => !term || item.properties.name.toLowerCase().includes(term) || item.properties.id.toLowerCase().includes(term)) ?? []
  }, [index.data, search])
  const filtered = useMemo(() => index.data && ({ ...index.data, features }), [index.data, features])
  const byID = useMemo(() => new Map(index.data?.features.map(item => [item.properties.id,item.properties.name])), [index.data])
  const dirty = !!draft
  useEffect(() => { if (notice) { const id = setTimeout(() => setNotice(''), 6500); return () => clearTimeout(id) } }, [notice])

  function toggle(id: string) {
    setNotice('')
    estimate.reset()
    setDraft(previous => {
      const current = previous ?? stored.data?.ids ?? []
      return current.includes(id) ? current.filter(value => value !== id) : [...current, id]
    })
  }

  return <>
    <PageHeading name="Coverage" description="Choose Geofabrik extracts for the next dataset builds."
      actions={<button className="primary" disabled={!dirty || !ids.length || save.isPending} onClick={() => save.mutate()}><Check size={15} />Save coverage</button>} />
    <ErrorText error={index.error || stored.error || save.error} />
    {notice && <div className="notice" role="status">{notice}</div>}
    <div className="overview-grid coverage-grid">
      <Panel title="Extract map"><MapPanel label="Geofabrik coverage picker" coverage={filtered} selected={ids} onPick={toggle} /></Panel>
      <Panel title="Regions" actions={<span className="muted">{ids.length} selected</span>}>
        <label className="search-field"><Search size={15} /><input aria-label="Search regions" placeholder="Filter by name or ID" value={search} onChange={event => setSearch(event.target.value)} /></label>
        <div className="region-list">{index.isPending ? <Empty>Loading the region index…</Empty> : features.length ? features.map(({properties}) => <label key={properties.id}>
          <input type="checkbox" checked={ids.includes(properties.id)} onChange={() => toggle(properties.id)} />
          <span>{properties.name}<small>{properties.id}</small></span>
        </label>) : <Empty>No matching regions.</Empty>}</div>
      </Panel>
    </div>
    <div className="overview-grid lower-grid">
      <Panel title="Current selection"><div className="selected-list">{ids.length ? ids.map(id => <button className="chip" key={id} onClick={() => toggle(id)} aria-label={`Remove ${byID.get(id) ?? id}`}>{byID.get(id) ?? id}<X size={13} /></button>) : <span className="muted">Select at least one extract.</span>}</div></Panel>
      <Panel title="Build estimates" actions={<button disabled={!ids.length || estimate.isPending} onClick={() => estimate.mutate(ids)}><HardDrive size={14} />{estimate.isPending ? 'Estimating…' : 'Estimate'}</button>}>
        <div className="dataset-detail"><ErrorText error={estimate.error} />
          <dl className="facts"><dt>Download</dt><dd>{formatBytes(estimate.data?.download_bytes)}</dd><dt>Disk</dt><dd>{formatBytes(estimate.data?.disk_bytes)}</dd><dt>RAM</dt><dd>{formatBytes(estimate.data?.ram_bytes)}</dd></dl>
        </div>
      </Panel>
    </div>
  </>
}
