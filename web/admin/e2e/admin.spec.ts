// A real browser exercises login, operator routes and keyboard/mobile coverage controls.
import { expect, test } from '@playwright/test'
import type { Dataset, Job } from '../src/api'

test('sign in and manage the gateway at 375px', async ({ page }) => {
  await page.setViewportSize({ width: 375, height: 815 })
  await page.route('**/admin/api/coverage/index', route => route.fulfill({ json: {
    type: 'FeatureCollection',
    features: [{ type:'Feature', properties:{ id:'monaco', name:'Monaco' }, geometry:{ type:'Polygon',coordinates:[[[7.4,43.7],[7.5,43.7],[7.5,43.77],[7.4,43.77],[7.4,43.7]]] } }],
  } }))
  const now = Math.floor(Date.now() / 1000)
  let running: Job = {
    id: 900, dataset: 'routing', action: 'build', state: 'running', scheduled: false, step: 'build',
    queued: now - 75, started: now - 60, finished: undefined, message: '', cancel_requested: false,
    progress_done: 42, progress_total: 100, progress_unit: 'tiles', progress_label: 'Valhalla: building tiles (4/6)',
    step_started: now - 42, progress_updated: now, step_number: 3, step_count: 5, eta: now + 120,
  }
  await page.route('**/admin/api/datasets', async route => {
    const response = await route.fetch()
    if (!response.ok()) return route.fulfill({ response })
    const datasets: Dataset[] = await response.json()
    await route.fulfill({ json: datasets.map(dataset => dataset.name === running.dataset ? { ...dataset, running_job: running } : dataset) })
  })
  await page.route('**/admin/api/jobs', async route => {
    const response = await route.fetch()
    if (!response.ok()) return route.fulfill({ response })
    const jobs: Job[] = await response.json()
    await route.fulfill({ json: [running, ...jobs] })
  })
  // The basemap only draws once MapLibre's worker loads and requests a tile.
  const basemapTile = page.waitForRequest(request => request.url().includes('/admin/api/map/tiles/basemap/'))
  await page.goto('/admin/')
  await page.getByLabel('Password').fill('local-browser-test-only')
  await page.getByRole('button', { name:'Sign in' }).click()
  await expect(page.getByRole('heading', { name:'Overview' })).toBeVisible()
  await expect(page.getByRole('region', { name:'Usage and dataset coverage map' })).toBeVisible()
  await basemapTile
  await expect(page.getByRole('progressbar', { name: 'Routing job progress' })).toHaveAttribute('aria-valuenow', '42')
  await expect(page.getByText('Valhalla: building tiles (4/6)')).toBeVisible()
  await expect(page.getByText('Step 3 of 5')).toBeVisible()
  await expect(page.getByText('42 / 100 tiles')).toBeVisible()
  await expect(page.getByText(/^ETA /)).not.toHaveText('ETA —')
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(375)

  const navigation = page.getByRole('navigation', { name:'Operator navigation' })
  await navigation.getByRole('link',{ name:'Datasets' }).click()
  await expect(page.getByText('Source hosts', { exact: true })).toBeVisible()
  await expect(page.getByText('download.geofabrik.de, download.openstreetmap.fr', { exact: true })).toBeVisible()
  const progress = page.getByRole('progressbar', { name: 'Routing job progress' })
  await expect(progress).toHaveAttribute('aria-valuenow', '42')
  await expect(page.getByText('42 / 100 tiles')).toBeVisible()
  const elapsed = page.getByText(/elapsed$/)
  const initialElapsed = await elapsed.innerText()
  await expect(elapsed).not.toHaveText(initialElapsed)
  running = { ...running, progress_done: 0, progress_total: null, progress_unit: '', step: 'validate', step_number: 4,
    progress_label: 'Validating the routing output', eta: null }
  await expect(page.getByText('Validating the routing output')).toBeVisible()
  await expect(progress).toHaveClass(/indeterminate/)
  await expect(progress).not.toHaveAttribute('aria-valuenow')
  await expect(page.getByText('ETA —')).toBeVisible()
  await page.getByRole('button',{ name:'Build now' }).first().click()
  await expect(page.getByRole('dialog')).toContainText('Job #')
  await page.getByRole('button',{ name:'Close dialog' }).click()
  await page.getByRole('button', { name: 'Read job 901 log' }).click()
  const failedJob = page.getByRole('dialog', { name: /Job #901/ })
  await expect(failedJob).toContainText('Validated artifacts were kept for retry.')
  const retryURL = '/admin/api/datasets/basemap/build'
  const crossOrigin = await page.request.post(retryURL, {
    headers: { Origin: 'https://unrelated.example.org' }, data: { retry_publish: 901 },
  })
  expect(crossOrigin.status()).toBe(403)
  const retryResponse = page.waitForResponse(response => new URL(response.url()).pathname === retryURL && response.request().method() === 'POST')
  await failedJob.getByRole('button', { name: 'Retry publish' }).click()
  const queued = await retryResponse
  expect(queued.status()).toBe(202)
  expect(await queued.json()).toMatchObject({ id: 901, state: 'queued', step: 'publish' })
  await expect(failedJob).toContainText('Publish retry queued.')
  await page.getByRole('button',{ name:'Close dialog' }).click()
  await navigation.getByRole('link',{ name:'Coverage' }).click()
  await expect(page.getByRole('region',{ name:'Geofabrik coverage picker' }).locator('canvas')).toBeVisible()
  await page.getByRole('checkbox',{ name:'Monaco' }).check()
  await expect(page.getByRole('button',{ name:'Remove Monaco' })).toBeVisible()
  await navigation.getByRole('link',{ name:'API keys' }).click()
  await page.getByRole('button',{ name:'Create key',exact:true }).click()
  const form = page.getByRole('dialog')
  await form.getByLabel('Name',{ exact:true }).fill('Browser sample')
  await form.getByRole('button',{ name:'Create key' }).click()
  await expect(page.getByLabel('New API key')).toHaveValue(/^mrd_[A-Za-z0-9]{32}$/)
  const token = await page.getByLabel('New API key').inputValue()
  await page.getByRole('button',{ name:'Done' }).click()
  const keyHeaders = { 'X-API-Key': token }
  expect((await page.request.get('/styles', { headers: keyHeaders })).status()).toBe(200)
  const sample = page.getByRole('row', { name: /Browser sample/ })
  await sample.getByRole('button', { name: 'Delete Browser sample' }).click()
  const deletion = page.getByRole('dialog', { name: 'Delete Browser sample?' })
  await expect(deletion).toContainText('Apps using it stop working. This cannot be undone.')
  await deletion.getByRole('button', { name: 'Cancel' }).click()
  await expect(sample).toBeVisible()
  await sample.getByRole('button', { name: 'Delete Browser sample' }).click()
  await deletion.getByRole('button', { name: 'Delete key' }).click()
  await expect(sample).toHaveCount(0)
  expect((await page.request.get('/styles', { headers: keyHeaders })).status()).toBe(401)
  await page.getByRole('button',{ name:'Import',exact:true }).click()
  await page.getByLabel('CSV or JSON file').setInputFiles({
    name:'settings.csv', mimeType:'text/csv', buffer:Buffer.from('Name,Groups,Requests per minute\nImported sample,routing,30'),
  })
  await page.getByRole('button',{ name:'Preview import' }).click()
  await expect(page.getByRole('dialog').getByRole('cell',{ name:'Imported sample' })).toBeVisible()
  await page.getByRole('button',{ name:'Generate 1 key' }).click()
  await expect(page.getByLabel('Credential for Imported sample')).toHaveValue(/^mrd_[A-Za-z0-9]{32}$/)
  await page.getByRole('button',{ name:'Done' }).click()
  const imported = page.getByRole('row', { name: /Imported sample/ })
  await imported.getByRole('button', { name: 'Disable Imported sample' }).click()
  await page.getByRole('dialog', { name: 'Disable Imported sample?' }).getByRole('button', { name: 'Disable key' }).click()
  await expect(imported.getByText('Disabled', { exact: true })).toBeVisible()
  await imported.getByRole('button', { name: 'Delete Imported sample' }).click()
  await page.getByRole('dialog', { name: 'Delete Imported sample?' }).getByRole('button', { name: 'Delete key' }).click()
  await expect(imported).toHaveCount(0)
  await navigation.getByRole('link',{ name:'Access' }).click()
  await expect(page.getByRole('heading',{ name:'Endpoint policies' })).toBeVisible()
  await navigation.getByRole('link',{ name:'System' }).click()
  await expect(page.getByRole('heading',{ name:'Storage' })).toBeVisible()
  await page.getByRole('button',{name:'Sign out'}).click()
  await expect(page.getByRole('heading',{ name:'Operator sign-in' })).toBeVisible()
})
