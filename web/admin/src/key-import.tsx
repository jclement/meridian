// A preview makes each key import reviewable before the server generates fresh secrets.
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useState, type FormEvent } from 'react'
import { admin, type KeyCreated, type KeyInput } from './api'
import { download, ErrorText, Modal } from './common'

export function KeyImport({ onClose }: { onClose: () => void }) {
  const queries = useQueryClient()
  const [source,setSource] = useState<{ format: string; content: string }>()
  const [error,setError] = useState<unknown>()
  const preview = useMutation({ mutationFn: (input: { format: string; content: string }) => admin<KeyInput[]>('/keys/import','POST',{...input,dry_run:true}) })
  const create = useMutation({
    mutationFn: (input: { format: string; content: string }) => admin<KeyCreated[]>('/keys/import','POST',{...input,dry_run:false}),
    onSuccess: () => void queries.invalidateQueries({queryKey:['/keys']}),
  })
  async function open(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const file = new FormData(event.currentTarget).get('file')
    if (!(file instanceof File) || !file.size || file.size > 1_000_000) {
      setError(new Error('Choose a CSV or JSON file under 1 MB.'))
      return
    }
    setError(undefined)
    preview.reset()
    try {
      const input = { format: file.name.toLowerCase().endsWith('.csv') ? 'csv' : 'json', content: await file.text() }
      setSource(input)
      preview.mutate(input)
    } catch (err) { setError(err) }
  }
  return <Modal title={create.data ? 'Imported API keys' : 'Import API keys'} onClose={onClose}>
    {create.data ? <>
      <p>Save these credentials now. The gateway displays them once.</p>
      <div className="table-wrap"><table><thead><tr><th>Name</th><th>New credential</th></tr></thead><tbody>
        {create.data.map(key => <tr key={key.id}><td>{key.name}</td><td><input className="mono" readOnly value={key.secret} aria-label={`Credential for ${key.name}`} onFocus={event => event.target.select()} /></td></tr>)}
      </tbody></table></div>
      <div className="toolbar"><button className="primary" onClick={() => download('meridian-new-credentials.json','application/json',JSON.stringify(create.data,null,2))}>Download credentials</button><button onClick={onClose}>Done</button></div>
    </> : <>
      <p>Upload key settings from a meridian export. Import creates fresh credentials with the selected settings.</p>
      <form onSubmit={event => void open(event)}>
        <label>CSV or JSON file<input type="file" name="file" accept=".csv,.json" required /></label>
        <button disabled={preview.isPending}>Preview import</button>
      </form>
      <ErrorText error={error || preview.error || create.error} />
      {preview.data && source && <>
        <div className="table-wrap"><table><thead><tr><th>Name</th><th>Groups</th><th>Limit / min</th></tr></thead><tbody>
          {preview.data.map((key,index) => <tr key={index}><td>{key.name}</td><td>{key.groups.join(', ')}</td><td>{key.rate_limit}</td></tr>)}
        </tbody></table></div>
        <button className="primary" disabled={create.isPending} onClick={() => create.mutate(source)}>Generate {preview.data.length} {preview.data.length === 1 ? 'key' : 'keys'}</button>
      </>}
    </>}
  </Modal>
}
