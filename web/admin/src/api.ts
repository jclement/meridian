// Shared API calls keep session credentials same-origin and surface server errors verbatim.
import { useQuery } from '@tanstack/react-query'
import type { Feature, FeatureCollection, MultiPolygon, Polygon } from 'geojson'

export class RequestError extends Error {
  constructor(readonly status: number, message: string) { super(message) }
}

export async function request<T>(path: string, method = 'GET', payload?: unknown): Promise<T> {
  const response = await fetch(path, {
    method,
    ...(payload !== undefined ? { headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(payload) } : {}),
  })
  if (!response.ok) {
    const reply = await response.json().catch(() => null)
    throw new RequestError(response.status, reply?.error?.message ?? `Request failed (${response.status}).`)
  }
  if (response.status === 204) return undefined as T
  return response.json() as Promise<T>
}

export function admin<T>(path: string, method = 'GET', payload?: unknown) {
  return request<T>(`/admin/api${path}`, method, payload)
}

export function useAdmin<T>(path: string, interval?: number | ((data: T | undefined) => number)) {
  return useQuery({
    queryKey: [path],
    queryFn: () => admin<T>(path),
    refetchInterval: typeof interval === 'function' ? query => interval(query.state.data) : interval,
    retry: false,
  })
}

export const groups = ['tiles', 'routing', 'elevation', 'geocode'] as const
export type Group = typeof groups[number]
export type Health = { status: string; version: string }
export type Generation = { id: string; built: number; source_timestamp: number; source_hosts?: string[]; duration_seconds: number; bytes: number }
export type Dataset = { name: string; schedule: string; next_run: number; current?: Generation; previous?: Generation; running_job?: Job }
export type Job = {
  id: number; dataset: string; action: string; state: string; scheduled: boolean
  step: string; message: string; queued: number; started?: number; finished?: number; cancel_requested: boolean
  progress_done: number; progress_total: number | null; progress_unit: string; progress_label: string
  retryable?: boolean
  step_started: number | null; progress_updated: number | null; step_number: number; step_count: number; eta: number | null
}
export type Selection = { ids: string[] }
export type RegionProperties = { id: string; name: string; parent?: string }
export type Region = Feature<Polygon | MultiPolygon, RegionProperties>
export type Regions = FeatureCollection<Polygon | MultiPolygon, RegionProperties>
export type Estimate = { download_bytes: number; osm_bytes: number; disk_bytes: number; ram_bytes: number }
export type KeyRecord = {
  id: number; prefix: string; name: string; note: string; groups: Group[]; origins: string[]
  rate_limit: number; enabled: boolean; created: number; last_used?: number; expires?: number
}
export type KeyInput = Omit<KeyRecord, 'id' | 'prefix' | 'created' | 'last_used'>
export type KeyCreated = KeyRecord & { secret: string }
export type AccessPolicy = { groups: Record<Group, 'key' | 'public'>; public_rate_limit: number; cors_origins: string[] }
export type UsageRow = { hour: number; key_id: number; group: Group; status_class: number; requests: number; bytes: number }
export type HeatPoint = { lon: number; lat: number; requests: number }
export type Usage = {
  usage: UsageRow[]; countries: { country: string; requests: number }[]
  tiles: HeatPoint[]; routes: HeatPoint[]
}
export type Limits = {
  route_max_locations: number; route_max_distance_m: number; isochrone_max_contours: number
  isochrone_max_minutes: number; usage_retention_days: number; heat_retention_days: number
}
export type SystemInfo = {
  version: string; go: string; platform: string; valhalla: { reachable: boolean; version?: string }
  disk: { path: string; free_bytes: number }[]; process_bytes: number; host_memory_bytes?: number
  public_url: string; listen: string; valhalla_url: string; worker_threads: number
  worker_java_xmx: string; trust_cloudflare: boolean; log_level: string
}
