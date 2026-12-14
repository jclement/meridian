// Shared operator interface elements and the formatting used in status tables.
import { AlertCircle, Inbox, X } from 'lucide-react'
import { useEffect, useId, useRef, type ReactNode } from 'react'

export function formatNumber(value: number) {
  return new Intl.NumberFormat(undefined, { maximumFractionDigits: 1 }).format(value)
}

export function formatBytes(value?: number) {
  if (value == null) return '—'
  if (value < 1024) return `${value} B`
  const units = ['KiB', 'MiB', 'GiB', 'TiB']
  let size = value / 1024, unit = 0
  while (size >= 1024 && unit < units.length - 1) { size /= 1024; unit++ }
  return `${formatNumber(size)} ${units[unit]}`
}

export function dateTime(value?: number) {
  if (!value) return '—'
  return new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short' }).format(value * 1000)
}

export function age(value?: number) {
  if (!value) return '—'
  const seconds = Math.max(0, Math.round(Date.now() / 1000 - value))
  if (seconds < 60) return 'Less than a minute'
  if (seconds < 3600) return `${Math.floor(seconds / 60)} min`
  if (seconds < 86400) return `${Math.floor(seconds / 3600)} hr`
  return `${Math.floor(seconds / 86400)} d`
}

export function title(value: string) { return value.slice(0, 1).toUpperCase() + value.slice(1) }
export function words(value: string) { return value.split(/[\n,]+/).map(s => s.trim()).filter(Boolean) }

export function PageHeading({ name, description, actions }: { name: string; description?: string; actions?: ReactNode }) {
  return <header className="page-heading"><div><h1>{name}</h1>{description && <p>{description}</p>}</div>{actions}</header>
}

export function Panel({ title, actions, children, className = '' }: { title: string; actions?: ReactNode; children: ReactNode; className?: string }) {
  return <section className={`panel ${className}`}><header className="panel-heading"><h2>{title}</h2>{actions}</header>{children}</section>
}

export function ErrorText({ error }: { error: unknown }) {
  if (!error) return null
  return <div role="alert" className="error-box"><AlertCircle size={16} /> {error instanceof Error ? error.message : String(error)}</div>
}

export function Empty({ children }: { children: ReactNode }) {
  return <div className="empty"><Inbox size={19} />{children}</div>
}

export function Status({ state, children }: { state: string; children?: ReactNode }) {
  return <span className={`status status-${state}`}><i />{children ?? title(state)}</span>
}

export function Modal({ title, children, onClose }: { title: string; children: ReactNode; onClose: () => void }) {
  const dialog = useRef<HTMLDialogElement>(null)
  const heading = useId()
  useEffect(() => { dialog.current?.showModal() }, [])
  return <dialog ref={dialog} aria-labelledby={heading} onCancel={event => { event.preventDefault(); onClose() }} className="dialog">
    <header className="panel-heading"><h2 id={heading}>{title}</h2><button aria-label="Close dialog" onClick={onClose}><X size={16} /></button></header>
    <div className="dialog-content">{children}</div>
  </dialog>
}

export function download(name: string, mime: string, text: string) {
  const url = URL.createObjectURL(new Blob([text], { type: mime }))
  const anchor = document.createElement('a')
  anchor.href = url
  anchor.download = name
  anchor.click()
  window.setTimeout(() => URL.revokeObjectURL(url), 1000)
}

export function csv(rows: (string | number)[][]) {
  return '\ufeff' + rows.map(row => row.map(field => `"${String(field).replaceAll('"', '""')}"`).join(',')).join('\r\n')
}
