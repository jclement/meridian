// Start the real gateway against disposable, locally seeded status data.
import { execFileSync, spawn } from 'node:child_process'
import { copyFileSync, existsSync, mkdirSync, symlinkSync } from 'node:fs'
import { createServer } from 'node:http'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { fileURLToPath } from 'node:url'

const dbFile = join(process.env.MERIDIAN_DATA_DIR, 'meridian.db')
if (existsSync(dbFile)) throw new Error('The browser fixture requires a fresh data directory')
const repo = fileURLToPath(new URL('../../../', import.meta.url))
const binary = join(repo, 'bin', 'meridian')
execFileSync(binary, ['admin', 'create-key', '--name', 'Browser fixture'], { stdio: 'ignore' })
const dir = join(process.env.MERIDIAN_DATA_DIR, 'tiles', 'basemap')
const id = '20261214T120000Z-1'
mkdirSync(dir, { recursive: true })
copyFileSync(join(repo, 'internal/tiles/testdata/basemap.pmtiles'), join(dir, id + '.pmtiles'))
copyFileSync(join(repo, 'internal/geofabrik/testdata/north-america.geojson'), join(dir, id + '.pmtiles.coverage.geojson'))
symlinkSync(id + '.pmtiles', join(dir, 'current'))

const now = Math.floor(Date.now() / 1000)
const database = new DatabaseSync(dbFile)
const generation = database.prepare(`INSERT INTO generations
  (dataset,id,built,source_timestamp,duration_seconds,bytes,fingerprint,region_names,source_hosts)
  VALUES (?,?,?,?,?,?,?,?,?)`)
for (const dataset of ['basemap', 'routing']) {
  const sourceHosts = dataset === 'basemap' ? ['download.geofabrik.de', 'download.openstreetmap.fr'] : []
  generation.run(dataset, id, now - 3600, now - 86400, 42, 1073741824, 'fixture', '["North America"]', JSON.stringify(sourceHosts))
  database.prepare('UPDATE datasets SET current_generation=?, next_run=? WHERE name=?').run(id, now + 86400, dataset)
}
database.exec("UPDATE policies SET mode='public' WHERE grp='tiles'")
database.prepare(`INSERT INTO jobs
  (dataset,action,state,scheduled,step,queued,started,progress_done,progress_total,progress_unit,progress_label,step_started,progress_updated,progress_started,progress_rate)
  VALUES ('routing','build','running',0,'build',?,?,42,100,'tiles','Valhalla: building tiles (4/6)',?,?,?,.5)`)
  .run(now - 120, now - 110, now - 60, now, now - 60)
database.prepare(`INSERT INTO usage_hourly
  (hour,grp,status_class,country,requests,bytes,units) VALUES (?,'tiles',2,'XX',621,1200,540)`)
  .run(Math.floor(now / 3600) * 3600)
database.prepare(`INSERT INTO jobs
  (id,dataset,action,state,scheduled,step,queued,finished,message,publish_plan,publish_until)
  VALUES (901,'basemap','build','failed',0,'publish',?,?,?, ?,?)`)
  .run(now - 100, now - 35, 'Validated artifacts were kept for retry.',
    JSON.stringify({ generation: 'kept-basemap', base: id, validated_at: now - 40 }), now + 3600)
database.close()

const upstream = createServer((req, res) => {
  res.setHeader('Content-Type', 'application/json')
  res.statusCode = req.url === '/status' ? 200 : 404
  res.end(JSON.stringify({ version: 'fixture' }))
})
upstream.listen(0, '127.0.0.1')
await new Promise(resolve => upstream.once('listening', resolve))
const gateway = spawn(binary, ['serve'], {
  env: { ...process.env, MERIDIAN_VALHALLA_URL: `http://127.0.0.1:${upstream.address().port}` },
  stdio: 'inherit',
})
for (const signal of ['SIGTERM', 'SIGINT']) process.once(signal, () => gateway.kill(signal))
gateway.on('exit', status => { upstream.close(); process.exitCode = status ?? 1 })
