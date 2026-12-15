// One MapLibre component serves the public map, geographic usage and extract selection.
import type { Map as LibreMap, StyleSpecification, GeoJSONSource } from 'maplibre-gl'
import { useEffect, useRef, useState } from 'react'
import type { FeatureCollection } from 'geojson'
import type { HeatPoint, Regions } from './api'
import 'maplibre-gl/dist/maplibre-gl.css'
// MapLibre 6 loads its worker from a file beside its own module; the bundler only
// copies that file when it is imported as an asset.
import workerURL from 'maplibre-gl/dist/maplibre-gl-worker.mjs?url'

const empty: FeatureCollection = { type: 'FeatureCollection', features: [] }
const fallback: StyleSpecification = {
  version: 8,
  sources: {},
  layers: [{ id: 'background', type: 'background', paint: { 'background-color': '#142327' } }],
}

const grid: FeatureCollection = {
  type: 'FeatureCollection',
  features: [
    ...Array.from({ length: 11 }, (_, i) => ({ type: 'Feature' as const, properties: {}, geometry: { type: 'LineString' as const, coordinates: [[(i - 5) * 30, -85], [(i - 5) * 30, 85]] } })),
    ...Array.from({ length: 5 }, (_, i) => ({ type: 'Feature' as const, properties: {}, geometry: { type: 'LineString' as const, coordinates: [[-179.99, (i - 2) * 30], [179.99, (i - 2) * 30]] } })),
  ],
}

function points(values: HeatPoint[]): FeatureCollection {
  return { type: 'FeatureCollection', features: values.map(({ lon, lat, requests }) => ({
    type: 'Feature', properties: { requests }, geometry: { type: 'Point', coordinates: [lon, lat] },
  })) }
}

function installLayers(map: LibreMap, hasBasemap: boolean) {
  if (!hasBasemap) {
    map.addSource('graticule', { type: 'geojson', data: grid })
    map.addLayer({ id: 'grid', type: 'line', source: 'graticule', paint: { 'line-color': '#29434a', 'line-width': 1 } })
  }
  map.addSource('coverage', { type: 'geojson', data: empty })
  map.addLayer({ id: 'coverage-fill', type: 'fill', source: 'coverage', paint: {
    'fill-color': ['case', ['boolean', ['get', 'selected'], false], '#60dfae', '#59a9be'],
    'fill-opacity': ['case', ['boolean', ['get', 'selected'], false], .20, .025],
  } })
  map.addLayer({ id: 'coverage-outline', type: 'line', source: 'coverage', paint: {
    'line-color': ['case', ['boolean', ['get', 'selected'], false], '#74ecbd', '#688d93'],
    'line-opacity': ['case', ['boolean', ['get', 'selected'], false], .9, .35],
    'line-width': ['case', ['boolean', ['get', 'selected'], false], 2, 1],
  } })
  for (const layer of ['tiles', 'routes'] as const) {
    map.addSource(layer, { type: 'geojson', data: empty })
    const color = layer === 'tiles' ? '#49e6aa' : '#e5a857'
    map.addLayer({ id: `heat-${layer}`, type: 'heatmap', source: layer, paint: {
      'heatmap-weight': ['interpolate', ['linear'], ['ln', ['+', 1, ['get', 'requests']]], 0, .17, 5, 1],
      'heatmap-radius': ['interpolate', ['linear'], ['zoom'], 0, 14, 6, 28],
      'heatmap-intensity': 1.35,
      'heatmap-color': ['interpolate', ['linear'], ['heatmap-density'], 0, 'rgba(0,0,0,0)', .2, layer === 'tiles' ? '#17666c' : '#61384c', .68, color, 1, '#f6f9ae'],
    } })
  }
}

type MapProps = {
  label: string; coverage?: Regions; selected?: string[]; tiles?: HeatPoint[]; routes?: HeatPoint[]
  onPick?: (id: string) => void; publicMap?: boolean
}

export function MapPanel({ label, coverage, selected = [], tiles = [], routes = [], onPick, publicMap = false }: MapProps) {
  const host = useRef<HTMLDivElement>(null)
  const active = useRef<LibreMap | null>(null)
  const pick = useRef(onPick)
  pick.current = onPick
  const [ready, setReady] = useState(false)
  const [mapState, setMapState] = useState<'loading' | 'fallback' | 'online' | 'failed'>('loading')

  useEffect(() => {
    const element = host.current
    if (!element) return
    let disposed = false
    const prefix = publicMap ? '' : '/admin/api/map'
    void Promise.all([fetch(`${prefix}/tiles/basemap.json`).then(result => result.ok).catch(() => false), import('maplibre-gl')]).then(([hasBasemap, library]) => {
      if (disposed) return
      try {
        library.setWorkerUrl(workerURL)
        const map = new library.Map({
          container: element,
          style: hasBasemap ? `${prefix}/styles/dark/style.json` : fallback,
          // The admin style points at same-origin paths; MapLibre needs absolute sprite URLs.
          transformStyle: (_, next) => typeof next.sprite === 'string' ? { ...next, sprite: new URL(next.sprite, location.href).href } : next,
          center: [-97, 38], zoom: 1.65, minZoom: 0.5, maxZoom: 16, renderWorldCopies: false,
        })
        active.current = map
        map.addControl(new library.NavigationControl({ showCompass: false }), 'top-right')
        map.on('style.load', () => {
          installLayers(map, hasBasemap)
          setReady(true)
          setMapState(hasBasemap ? 'online' : 'fallback')
        })
        map.on('click', 'coverage-fill', event => {
          const feature = event.features?.sort((a, b) => (a.properties.parent ? 0 : 1) - (b.properties.parent ? 0 : 1))[0]
          if (feature?.properties.id) pick.current?.(feature.properties.id)
        })
        map.on('mouseenter', 'coverage-fill', () => { if (pick.current) map.getCanvas().style.cursor = 'pointer' })
        map.on('mouseleave', 'coverage-fill', () => { map.getCanvas().style.cursor = '' })
      } catch {
        setMapState('failed')
      }
    }).catch(() => { if (!disposed) setMapState('failed') })
    return () => { disposed = true; active.current?.remove(); active.current = null }
  }, [publicMap])

  useEffect(() => {
    if (!ready) return
    const map = active.current
    const features = coverage?.features.map(feature => ({
      ...feature, properties: { ...feature.properties, selected: selected.includes(feature.properties.id) },
    })) ?? []
    ;(map?.getSource('coverage') as GeoJSONSource | undefined)?.setData({ type: 'FeatureCollection', features })
    ;(map?.getSource('tiles') as GeoJSONSource | undefined)?.setData(points(tiles))
    ;(map?.getSource('routes') as GeoJSONSource | undefined)?.setData(points(routes))
  }, [ready, coverage, selected, tiles, routes])

  return <div className="map-frame">
    <div ref={host} className="map-canvas" role="region" aria-label={label} />
    {mapState !== 'online' && <span className="map-state">{mapState === 'loading' ? 'Loading map' : mapState === 'fallback' ? 'Basemap pending' : 'Map unavailable in this browser'}</span>}
    <div className="map-coordinate">WGS 84 · WEB MERCATOR</div>
  </div>
}
