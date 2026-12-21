// Key management shows a plaintext credential once and uses the rollups for activity.
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { Check, ClipboardCopy, Download, KeyRound, Pencil, Plus, Power, Trash2 } from 'lucide-react'
import { useState, type FormEvent } from 'react'
import { KeyImport } from './key-import'
import { admin, groups, type Group, type KeyCreated, type KeyInput, type KeyRecord, type Usage, useAdmin } from './api'
import { csv, dateTime, download, Empty, ErrorText, formatNumber, Modal, PageHeading, Panel, Status, title, words } from './common'

export function Keys() {
  const query = useAdmin<KeyRecord[]>('/keys')
  const usage = useAdmin<Usage>('/usage?window=7d', 60000)
  const [editing, setEditing] = useState<KeyRecord | 'new'>()
  const [secret, setSecret] = useState<KeyCreated>()
  const [disable, setDisable] = useState<KeyRecord>()
  const [deleting, setDeleting] = useState<KeyRecord>()
  const [importing, setImporting] = useState(false)
  const queries = useQueryClient()
  const update = useMutation({
    mutationFn: (key: KeyRecord) => admin<KeyRecord>(`/keys/${key.id}`, 'PUT', { ...keyInput(key), enabled: false }),
    onSuccess: () => { setDisable(undefined); void queries.invalidateQueries({ queryKey: ['/keys'] }) },
  })
  const remove = useMutation({
    mutationFn: (key: KeyRecord) => admin<void>(`/keys/${key.id}`, 'DELETE'),
    onSuccess: () => { setDeleting(undefined); void queries.invalidateQueries({ queryKey: ['/keys'] }) },
  })
  const keys = query.data ?? []
  const days = [...new Set(usage.data?.usage.map(row => row.hour))].slice(-7)
  return <>
    <PageHeading name="API keys" description="Scope credentials, restrict browser origins and set per-key request limits."
      actions={<button className="primary" onClick={() => setEditing('new')}><Plus size={16} />Create key</button>} />
    <ErrorText error={query.error || update.error} />
    <Panel title="Credentials" actions={<div className="toolbar">
      <button onClick={() => setImporting(true)}>Import</button>
      <button onClick={() => download('meridian-keys.json','application/json',JSON.stringify(keys,null,2))}><Download size={14} />JSON</button>
      <button onClick={() => download('meridian-keys.csv','text/csv',csv([['Name','Prefix','Groups','Enabled','Requests per minute','Note','Origins','Expires'],...keys.map(key => [key.name,key.prefix,key.groups.join(' '),String(key.enabled),key.rate_limit,key.note,key.origins.join(' '),key.expires ?? ''])]))}>CSV</button>
    </div>}>
      {keys.length ? <div className="table-wrap"><table>
        <thead><tr><th>Name</th><th>Prefix</th><th>Groups</th><th>Limit / min</th><th>Last used</th><th>7-day activity</th><th>State</th><th>Actions</th></tr></thead>
        <tbody>{keys.map(key => <tr key={key.id}>
          <td><strong>{key.name}</strong>{key.note && <small className="table-note">{key.note}</small>}</td><td><code>{key.prefix}…</code></td>
          <td><div className="group-list">{key.groups.map(group => <span className="tag" key={group}>{group}</span>)}</div></td>
          <td className="mono">{formatNumber(key.rate_limit)}</td><td>{dateTime(key.last_used)}</td>
          <td><Spark values={days.map(day => usage.data?.usage.filter(row => row.key_id === key.id && row.hour === day).reduce((total,row) => total + row.requests,0) ?? 0)} /></td>
          <td><Status state={key.enabled ? 'succeeded' : 'cancelled'}>{key.enabled ? 'Enabled' : 'Disabled'}</Status></td>
          <td><div className="toolbar">
            <button aria-label={`Edit ${key.name}`} onClick={() => setEditing(key)}><Pencil size={14} /></button>
            {key.enabled && <button aria-label={`Disable ${key.name}`} onClick={() => setDisable(key)}><Power size={14} /></button>}
            <button className="danger" aria-label={`Delete ${key.name}`} onClick={() => { remove.reset(); setDeleting(key) }}><Trash2 size={14} /></button>
          </div></td>
        </tr>)}</tbody>
      </table></div> : <Empty>{query.isPending ? 'Loading keys…' : <button onClick={() => setEditing('new')}><KeyRound size={15} />Create the first API key</button>}</Empty>}
    </Panel>
    {importing && <KeyImport onClose={() => setImporting(false)} />}
    {editing && <KeyForm record={editing === 'new' ? undefined : editing} onClose={() => setEditing(undefined)} onCreated={setSecret} />}
    {secret && <Secret value={secret} onClose={() => setSecret(undefined)} />}
    {disable && <Modal title={`Disable ${disable.name}?`} onClose={() => setDisable(undefined)}>
      <p>New gateway requests using this key will be denied. Edge-cached tiles can remain accessible until they expire.</p>
      <div className="toolbar"><button onClick={() => setDisable(undefined)}>Cancel</button><button className="danger" disabled={update.isPending} onClick={() => update.mutate(disable)}>Disable key</button></div>
      <ErrorText error={update.error} />
    </Modal>}
    {deleting && <Modal title={`Delete ${deleting.name}?`} onClose={() => setDeleting(undefined)}>
      <p>Apps using it stop working. This cannot be undone.</p>
      <div className="toolbar"><button onClick={() => setDeleting(undefined)}>Cancel</button><button className="danger" disabled={remove.isPending} onClick={() => remove.mutate(deleting)}>Delete key</button></div>
      <ErrorText error={remove.error} />
    </Modal>}
  </>
}

function keyInput(record: KeyRecord): KeyInput {
  return { name: record.name, note: record.note, groups: record.groups, origins: record.origins,
    rate_limit: record.rate_limit, enabled: record.enabled, expires: record.expires }
}

function Spark({ values }: { values: number[] }) {
  const max = Math.max(1, ...values)
  return <div className="spark" role="img" aria-label={`${values.reduce((a,b) => a + b,0)} requests in 7 days`}>
    {Array.from({ length: 7 }, (_, i) => values[i] ?? 0).map((value, i) => <i key={i} style={{ height: `${Math.max(7,value / max * 100)}%` }} />)}
  </div>
}

function KeyForm({ record, onClose, onCreated }: { record?: KeyRecord; onClose: () => void; onCreated: (key: KeyCreated) => void }) {
  const queries = useQueryClient()
  const save = useMutation({
    mutationFn: (input: KeyInput) => record ? admin<KeyRecord>(`/keys/${record.id}`, 'PUT', input) : admin<KeyCreated>('/keys', 'POST', input),
    onSuccess: result => {
      void queries.invalidateQueries({ queryKey: ['/keys'] })
      onClose()
      if ('secret' in result) onCreated(result as KeyCreated)
    },
  })
  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const form = new FormData(event.currentTarget)
    const expires = String(form.get('expires') ?? '')
    save.mutate({
      name: String(form.get('name')), note: String(form.get('note')), groups: form.getAll('groups') as Group[],
      origins: words(String(form.get('origins'))), rate_limit: Number(form.get('rate_limit')), enabled: form.get('enabled') === 'on',
      ...(expires ? { expires: new Date(expires + 'T23:59:59Z').getTime() / 1000 } : {}),
    })
  }
  return <Modal title={record ? `Edit ${record.name}` : 'Create API key'} onClose={onClose}>
    <form onSubmit={submit}>
      <label>Name<input name="name" required maxLength={200} defaultValue={record?.name} /></label>
      <label>Note<input name="note" defaultValue={record?.note} /></label>
      <fieldset><legend>Endpoint groups</legend><div className="choice-list">
        {groups.map(group => <label key={group}><input type="checkbox" name="groups" value={group} defaultChecked={record?.groups.includes(group) ?? group === 'tiles'} />{title(group)}</label>)}
      </div></fieldset>
      <label>Allowed browser origins<textarea name="origins" placeholder="https://app.example.com" defaultValue={record?.origins.join('\n')} /></label>
      <div className="form-columns">
        <label>Requests per minute<input type="number" name="rate_limit" min={1} max={1000000} required defaultValue={record?.rate_limit ?? 600} /></label>
        <label>Expires on (UTC)<input type="date" name="expires" defaultValue={record?.expires ? new Date(record.expires * 1000).toISOString().slice(0, 10) : ''} /></label>
      </div>
      <label className="checkbox-line"><input type="checkbox" name="enabled" defaultChecked={record?.enabled ?? true} />Enabled</label>
      <ErrorText error={save.error} />
      <button className="primary" disabled={save.isPending}>{record ? 'Save key' : 'Create key'}</button>
    </form>
  </Modal>
}

function Secret({ value, onClose }: { value: KeyCreated; onClose: () => void }) {
  const [copied, setCopied] = useState(false)
  return <Modal title="Copy your API key" onClose={onClose}>
    <p>Save the credential for <strong>{value.name}</strong>. This is the only time meridian displays it.</p>
    <input className="mono secret" aria-label="New API key" readOnly value={value.secret} onFocus={event => event.target.select()} />
    <div className="toolbar">
      <button className="primary" onClick={() => void navigator.clipboard.writeText(value.secret).then(() => setCopied(true)).catch(() => setCopied(false))}>
        {copied ? <Check size={15} /> : <ClipboardCopy size={15} />}{copied ? 'Copied' : 'Copy key'}
      </button>
      <button onClick={onClose}>Done</button>
    </div>
  </Modal>
}
