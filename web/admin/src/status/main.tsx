import { ArrowUpRight, Check, Clipboard, Layers3, Mountain, Route, Search } from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import { createRoot } from 'react-dom/client'
import mark from './meridian.svg'
import './status.css'

type Generation = { id: string; built_at: number | null; source_at: number | null }
type Service = {
  name: 'tiles' | 'routing' | 'elevation' | 'geocode'
  state: 'up' | 'loading' | 'no_data'
  public: boolean
  generation: Generation | null
  next_refresh: number | null
  build: { phase: string; percent: number | null; eta: number | null } | null
}
type Coverage = { service: string; regions: string[]; area_km2: number; outline: string; graticule: string; coastline: string }
type Usage = {
  requests_today: number; requests_7d: number; requests_30d: number
  tiles_served: number; routes_computed: number; elevation_samples: number; geocode_results: number
  hourly: { hour: number; requests: number }[]
}
type Snapshot = {
  version: string; base_url: string; state: 'operational' | 'loading' | 'degraded'
  generated_at: number; uptime_seconds: number; data_bytes: number
  services: Service[]; coverage: Coverage; usage: Usage
}

const overall = { operational: 'All systems go', loading: 'Loading data', degraded: 'Degraded' }
const serviceStatus = { up: 'Up', loading: 'Loading', no_data: 'No data' }
const services = {
  tiles: { label: 'Tiles', description: 'OpenMapTiles vector tiles', icon: Layers3, source: 'OSM extract' },
  routing: { label: 'Routing', description: 'Valhalla turn-by-turn navigation', icon: Route, source: 'OSM extract' },
  geocode: { label: 'Geocode', description: 'Place search and reverse geocoding', icon: Search, source: 'OSM extract' },
  elevation: { label: 'Elevation', description: 'Terrain and elevation samples', icon: Mountain, source: 'Copernicus GLO-90' },
}
const number = new Intl.NumberFormat()
const exactTime = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'long' })
const calendar = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeZone: 'UTC' })
const smallTime = new Intl.DateTimeFormat(undefined, { timeStyle: 'short' })

function StatusHome() {
  const [snapshot, setSnapshot] = useState<Snapshot>()
  const [offline, setOffline] = useState(false)
  useEffect(() => {
    const controller = new AbortController()
    let next: number | undefined
    async function refresh() {
      try {
        const response = await fetch('/api/v1/status', { signal: controller.signal })
        if (!response.ok) throw new Error('Status unavailable')
        setSnapshot(await response.json() as Snapshot)
        setOffline(false)
      } catch {
        if (!controller.signal.aborted) setOffline(true)
      } finally {
        if (!controller.signal.aborted) next = window.setTimeout(refresh, 30000)
      }
    }
    void refresh()
    return () => { controller.abort(); window.clearTimeout(next) }
  }, [])

  const base = snapshot?.base_url ?? window.location.origin
  const stale = snapshot && Date.now() / 1000 - snapshot.generated_at > 90
  const unavailable = offline || stale
  const state = unavailable ? 'degraded' : snapshot?.state ?? 'loading'
  return <>
    <header className="masthead shell">
      <a className="brand" href="/" aria-label="meridian home"><img src={mark} alt="" />meridian</a>
      <a className="guide-link" href={`${base}/AGENTS.md`}>API guide <ArrowUpRight size={15} aria-hidden /></a>
    </header>
    <main className="shell">
      <section className="hero" aria-labelledby="hero-title">
        <Contours />
        <div className="hero-text">
          <h1 id="hero-title">meridian<span aria-hidden>.</span></h1>
          <p>Vector tiles, turn-by-turn routing, elevation and geocoding</p>
          <div className="hero-status">
            <Pill state={state} label={overall[state]} subject="Platform" />
            {snapshot?.version && <span className="version">{snapshot.version}</span>}
          </div>
          {unavailable && <p className="refresh-note" role="status">Status is temporarily unavailable.{snapshot ? ' Showing the last update.' : ''}</p>}
        </div>
      </section>
      {snapshot && <>
        <section className="section" aria-labelledby="services-title">
          <div className="section-head"><h2 id="services-title">Services</h2><span>Updated <RelativeTime stamp={snapshot.generated_at} /></span></div>
          <div className="services-grid">{snapshot.services.map(service => <ServiceCard key={service.name} service={service} />)}</div>
        </section>
        <CoveragePanel coverage={snapshot.coverage} />
        <Numbers snapshot={snapshot} />
      </>}
      <DeveloperPanel base={base} />
    </main>
    <footer className="footer shell">
      <p>© OpenStreetMap contributors · © OpenMapTiles<br />Copernicus DEM © DLR / Airbus, provided under COPERNICUS by the European Union and ESA</p>
      <nav aria-label="Project links"><a href="https://github.com/jclement/meridian">GitHub <ArrowUpRight size={13} aria-hidden /></a><a href="/admin/">Admin</a></nav>
    </footer>
  </>
}

function Pill({ state, label, subject }: { state: string; label: string; subject: string }) {
  return <span className="pill" role="status" data-state={state} aria-label={`${subject} status: ${label}`}><i aria-hidden />{label}</span>
}

function ServiceCard({ service }: { service: Service }) {
  const { icon: Icon, label, description, source } = services[service.name]
  const live = service.generation
  return <article className="card service-card" aria-label={label}>
    <div className="service-top"><span className="service-icon"><Icon size={20} aria-hidden /></span><Pill state={service.state} label={serviceStatus[service.state]} subject={label} /></div>
    <h3>{label}</h3>
    <p className="service-description">{description}</p>
    <dl>
      <dt>Generation</dt><dd>{live ? <code>{live.id}</code> : 'Awaiting first build'}</dd>
      <dt>Built</dt><dd><RelativeTime stamp={live?.built_at} /></dd>
      <dt>{source}</dt><dd><DateStamp stamp={live?.source_at} /></dd>
      <dt>Next refresh</dt><dd><DateStamp stamp={service.next_refresh} dateAndTime /></dd>
      <dt>Access</dt><dd>{service.public ? 'Public' : 'API key required'}</dd>
    </dl>
    {service.build && <div className="progress-panel">
      <div className="progress-detail"><span id={`${service.name}-phase`}>{service.build.phase}</span>
        {service.build.percent !== null && <strong>{service.build.percent}%</strong>}</div>
      <progress max={100} value={service.build.percent ?? undefined} aria-labelledby={`${service.name}-phase`} />
      {service.build.eta && <span className="progress-eta">ETA <DateStamp stamp={service.build.eta} timeOnly /></span>}
    </div>}
  </article>
}

function DateStamp({ stamp, dateAndTime, timeOnly }: { stamp?: number | null; dateAndTime?: boolean; timeOnly?: boolean }) {
  if (!stamp) return <>—</>
  const date = new Date(stamp * 1000)
  const format = timeOnly ? smallTime : dateAndTime ? exactTime : calendar
  return <time dateTime={date.toISOString()} title={exactTime.format(date)}>{format.format(date)}</time>
}

function RelativeTime({ stamp }: { stamp?: number | null }) {
  if (!stamp) return <>—</>
  const date = new Date(stamp * 1000)
  const seconds = Math.max(0, Math.floor(Date.now() / 1000) - stamp)
  const [value, unit]: [number, Intl.RelativeTimeFormatUnit] = seconds < 60 ? [0, 'second']
    : seconds < 3600 ? [Math.floor(seconds / 60), 'minute']
      : seconds < 86400 ? [Math.floor(seconds / 3600), 'hour'] : [Math.floor(seconds / 86400), 'day']
  const relative = value === 0 ? 'just now' : new Intl.RelativeTimeFormat(undefined, { numeric: 'always' }).format(-value, unit)
  return <time dateTime={date.toISOString()} title={exactTime.format(date)}>{relative}</time>
}

function CoveragePanel({ coverage }: { coverage: Coverage }) {
  return <section className="section" aria-labelledby="coverage-title">
    <div className="section-head"><h2 id="coverage-title">Coverage</h2><span>Albers equal-area projection</span></div>
    <div className="card coverage-grid">
      <div className="map-frame">
        <svg viewBox="0 0 720 410" role="img" aria-labelledby="map-title">
          <title id="map-title">{coverage.outline ? 'Map of published coverage' : 'Coverage map awaiting a published generation'}</title>
          <defs>
            <radialGradient id="map-glow"><stop stopColor="var(--accent)" stopOpacity=".14" /><stop offset="1" stopColor="var(--accent)" stopOpacity="0" /></radialGradient>
            <linearGradient id="coverage-fill" x2="0" y2="1"><stop stopColor="var(--accent)" stopOpacity=".35" /><stop offset="1" stopColor="var(--accent)" stopOpacity=".13" /></linearGradient>
          </defs>
          <rect x="0" y="0" width="720" height="410" fill="url(#map-glow)" />
          <path className="graticule" d={coverage.graticule} />
          {coverage.outline && <path className="map-outline" fillRule="evenodd" d={coverage.outline} />}
          <path className="coastline" d={coverage.coastline} />
        </svg>
        {coverage.outline && <span className="map-legend"><i /> Published footprint</span>}
      </div>
      <div className="coverage-info">
        <h3>Published regions</h3>
        {coverage.outline ? <>
          <div className="area"><Count value={coverage.area_km2} format={formatArea} /> <span>km²</span></div>
          {coverage.regions.length > 0
            ? <ul>{coverage.regions.map((name, i) => <li key={`${i}-${name}`}><i aria-hidden />{name}</li>)}</ul>
            : <p>Region names are unavailable for this generation.</p>}
          <p className="coverage-source">Footprint from {services[coverage.service as Service['name']]?.label.toLowerCase()}.</p>
        </> : <p>The map will fill in after the first coverage generation is published.</p>}
      </div>
    </div>
  </section>
}

function Count({ value, format = number.format }: { value: number; format?: (value: number) => string }) {
  const [shown, setShown] = useState(() => matchMedia('(prefers-reduced-motion: reduce)').matches ? value : 0)
  const animated = useRef(false)
  useEffect(() => {
    const media = matchMedia('(prefers-reduced-motion: reduce)')
    if (animated.current || media.matches || value === 0) {
      setShown(value)
      return
    }
    let frame: number
    const start = performance.now()
    const update = (now: number) => {
      const progress = Math.min(1, (now - start) / 850)
      setShown(Math.round(value * (1 - (1 - progress) ** 3)))
      if (progress < 1) frame = requestAnimationFrame(update)
      else animated.current = true
    }
    const settle = () => { cancelAnimationFrame(frame); animated.current = true; setShown(value) }
    media.addEventListener('change', settle)
    frame = requestAnimationFrame(update)
    return () => { cancelAnimationFrame(frame); media.removeEventListener('change', settle) }
  }, [value])
  return <span className="count"><span className="sr-only">{format(value)}</span><span aria-hidden="true">{format(shown)}</span></span>
}

function Numbers({ snapshot }: { snapshot: Snapshot }) {
  const u = snapshot.usage
  return <section className="section" aria-labelledby="numbers-title">
    <div className="section-head"><h2 id="numbers-title">By the numbers</h2><span>Gateway totals</span></div>
    <div className="card numbers">
      <div className="requests">
        <Metric label="Requests today" value={u.requests_today} />
        <Metric label="Requests · 7 days" value={u.requests_7d} />
        <Metric label="Requests · 30 days" value={u.requests_30d} />
      </div>
      <Sparkline hourly={u.hourly} />
      <div className="volume">
        <Metric label="Tiles served" value={u.tiles_served} />
        <Metric label="Routes computed" value={u.routes_computed} />
        <Metric label="Elevation samples" value={u.elevation_samples} />
        <Metric label="Geocode results" value={u.geocode_results} />
        <Metric label="Live data on disk" value={snapshot.data_bytes} format={formatBytes} />
        <Metric label="Gateway uptime" value={snapshot.uptime_seconds} format={formatUptime} />
      </div>
    </div>
  </section>
}

function Metric({ label, value, format }: { label: string; value: number; format?: (v: number) => string }) {
  return <div className="metric"><span>{label}</span><strong><Count value={value} format={format} /></strong></div>
}

function formatArea(area: number) {
  return area.toLocaleString(undefined, { maximumFractionDigits: area < 100 ? 1 : 0 })
}

function formatBytes(bytes: number) {
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB']
  const unit = bytes > 0 ? Math.min(units.length - 1, Math.floor(Math.log(bytes) / Math.log(1024))) : 0
  const value = bytes / 1024 ** unit
  return `${value.toLocaleString(undefined, { maximumFractionDigits: unit ? 1 : 0 })} ${units[unit]}`
}

function formatUptime(seconds: number) {
  if (seconds >= 86400) return `${Math.floor(seconds / 86400)}d ${Math.floor(seconds % 86400 / 3600)}h`
  if (seconds >= 3600) return `${Math.floor(seconds / 3600)}h ${Math.floor(seconds % 3600 / 60)}m`
  if (seconds >= 60) return `${Math.floor(seconds / 60)}m`
  return `${seconds}s`
}

function Sparkline({ hourly }: { hourly: Usage['hourly'] }) {
  const peak = Math.max(1, ...hourly.map(point => point.requests))
  const line = hourly.map((point, i) => `${i === 0 ? 'M' : 'L'}${i * 840 / Math.max(1, hourly.length - 1)} ${70 - point.requests / peak * 62}`).join('')
  return <figure className="spark">
    <figcaption>Hourly requests <span>Last 7 days</span></figcaption>
    <svg viewBox="0 0 840 74" preserveAspectRatio="none" role="img" aria-label="Hourly requests over the last seven days">
      <defs><linearGradient id="spark-fill" x2="0" y2="1"><stop stopColor="var(--accent)" stopOpacity=".25" /><stop offset="1" stopColor="var(--accent)" stopOpacity="0" /></linearGradient></defs>
      <path className="spark-grid" d="M0 17H840M0 44H840M0 70H840" />
      {line && <><path fill="url(#spark-fill)" d={`${line}L840 74H0Z`} /><path className="spark-line" d={line} /></>}
    </svg>
  </figure>
}

function DeveloperPanel({ base }: { base: string }) {
  const snippets = [
    { name: 'MapLibre style URL', body: `${base}/styles/light/style.json?key=KEY` },
    { name: 'Valhalla route', body: `curl -H 'Authorization: Bearer KEY' \\\n  --json '{"locations":[{"lat":51.0447,"lon":-114.0719},{"lat":51.1784,"lon":-115.5708}],"costing":"auto"}' \\\n  '${base}/valhalla/route'` },
    { name: 'OSRM route URL', body: `${base}/osrm/route/v1/driving/-114.072,51.045;-115.571,51.178?key=KEY` },
    { name: 'Geocode search', body: `${base}/geocode/v1/search?q=Banff&key=KEY` },
    { name: 'Elevation point lookup', body: `${base}/elevation/v1/point?lat=51.05&lon=-114.07&key=KEY` },
  ]
  return <section className="section" aria-labelledby="developer-title">
    <div className="section-head"><h2 id="developer-title">For developers</h2><a className="guide-link" href={`${base}/AGENTS.md`}>API guide <ArrowUpRight size={15} aria-hidden /></a></div>
    <div className="snippet-grid">{snippets.map(snippet => <Snippet key={snippet.name} {...snippet} />)}</div>
  </section>
}

function Snippet({ name, body }: { name: string; body: string }) {
  const [message, setMessage] = useState('')
  async function copy() {
    try {
      await navigator.clipboard.writeText(body)
      setMessage('Copied')
    } catch {
      const input = document.createElement('textarea')
      input.value = body
      input.style.position = 'fixed'
      input.style.opacity = '0'
      document.body.append(input)
      input.select()
      try { setMessage(document.execCommand('copy') ? 'Copied' : 'Copy unavailable') }
      catch { setMessage('Copy unavailable') }
      finally { input.remove() }
    }
  }
  return <article className="card snippet">
    <div><h3>{name}</h3><button type="button" aria-label={`Copy ${name}`} onClick={copy}>{message === 'Copied' ? <Check size={14} aria-hidden /> : <Clipboard size={14} aria-hidden />}<span aria-live="polite">{message || 'Copy'}</span></button></div>
    <pre tabIndex={0} aria-label={name}><code>{body}</code></pre>
  </article>
}

function Contours() {
  return <svg className="contours" viewBox="0 0 600 340" aria-hidden="true">
    {Array.from({ length: 13 }, (_, index) => <path key={index} transform={`translate(380 160) scale(${.44 + index * .083}) translate(-380 -160)`}
      d="M118 197C73 145 132 78 207 62S276 9 343 26s63 5 133 28 114 24 106 89-69 56-121 107-114 58-172 21-122-22-171-74Z" />)}
  </svg>
}

createRoot(document.getElementById('root')!).render(<StatusHome />)
