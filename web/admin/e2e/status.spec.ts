import { expect, test } from '@playwright/test'

test('public status renders real seeded data without cross-origin or failed requests', async ({ page, context, baseURL }, testInfo) => {
  const unsuccessful: string[] = []
  const otherHosts: string[] = []
  const mapAssets: string[] = []
  const clientErrors: string[] = []
  page.on('pageerror', error => clientErrors.push(error.message))
  page.on('console', message => {
    if (message.type() === 'error') clientErrors.push(message.text())
  })
  page.on('requestfailed', request => unsuccessful.push(request.url()))
  page.on('response', response => {
    if (response.status() >= 400) unsuccessful.push(`${response.status()} ${response.url()}`)
  })
  page.on('request', request => {
    if (new URL(request.url()).origin !== baseURL) otherHosts.push(request.url())
    if (request.url().includes('maplibre-gl')) mapAssets.push(request.url())
  })
  await context.grantPermissions(['clipboard-read', 'clipboard-write'])
  await page.setViewportSize({ width: 375, height: 812 })
  await page.emulateMedia({ colorScheme: 'dark', reducedMotion: 'reduce' })
  await page.clock.install()
  const shellResponse = await page.goto('/')
  expect(shellResponse?.headers()['content-security-policy']).toContain("script-src 'self'")
  await expect(page).toHaveTitle('meridian · Service status')
  await expect(page.getByRole('heading', { level: 1 })).toContainText('meridian')
  await expect(page.getByLabel('Platform status: Loading data')).toBeVisible()
  for (const name of ['Tiles', 'Routing', 'Elevation', 'Geocode']) {
    await expect(page.getByRole('article', { name, exact: true }).getByRole('heading')).toHaveText(name)
  }
  await expect(page.getByLabel('Routing status: Up')).toBeVisible()
  await expect(page.getByRole('progressbar')).toHaveAttribute('value', '42')
  await expect(page.getByText(/^ETA /)).toBeVisible()
  await expect(page.getByRole('img', { name: 'Map of published coverage' })).toBeVisible()
  await expect(page.locator('.coastline')).toHaveAttribute('d', /^M/)
  await expect(page.getByText('North America', { exact: true })).toBeVisible()
  await expect(page.getByRole('img', { name: 'Hourly requests over the last seven days' })).toBeVisible()
  await expect(page.locator('.requests .count [aria-hidden]').first()).toHaveText('621')
  expect(await page.locator('.pill i').first().evaluate(element => getComputedStyle(element, '::after').animationName)).toBe('none')
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(375)

  for (const colorScheme of ['dark', 'light'] as const) {
    await page.emulateMedia({ colorScheme })
    const ratios = await page.locator('.service-card').first().evaluate(card => {
      function brightness(rgb: string) {
        const rgbValues = rgb.match(/[\d.]+/g)?.slice(0, 3).map(Number) ?? []
        const [r, g, b] = rgbValues.map(value => value / 255).map(value =>
          value <= .04045 ? value / 12.92 : ((value + .055) / 1.055) ** 2.4)
        return .2126 * r + .7152 * g + .0722 * b
      }
      const pairs: [string, Element][] = [['.service-description', card], ['.pill', card.querySelector('.pill')!]]
      return pairs.map(([selector, background]) => {
        const text = brightness(getComputedStyle(card.querySelector(selector)!).color)
        const surface = brightness(getComputedStyle(background).backgroundColor)
        return (Math.max(text, surface) + .05) / (Math.min(text, surface) + .05)
      })
    })
    expect(Math.min(...ratios)).toBeGreaterThanOrEqual(4.5)
    await page.screenshot({ path: testInfo.outputPath(`status-${colorScheme}.png`), fullPage: true })
  }

  await page.setViewportSize({ width: 1365, height: 940 })
  await page.emulateMedia({ colorScheme: 'dark' })
  await expect(page.getByRole('article', { name: 'Geocode', exact: true })).toBeVisible()
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(1365)
  await page.screenshot({ path: testInfo.outputPath('status-desktop.png'), fullPage: true })
  await page.getByRole('button', { name: 'Copy MapLibre style URL' }).click()
  await expect.poll(() => page.evaluate(() => navigator.clipboard.readText())).toBe(`${baseURL}/styles/light/style.json?key=KEY`)
  const nextRefresh = page.waitForResponse(response => new URL(response.url()).pathname === '/api/v1/status')
  await page.clock.fastForward(30500)
  expect((await nextRefresh).ok()).toBe(true)
  expect(unsuccessful).toEqual([])
  expect(otherHosts).toEqual([])
  expect(mapAssets).toEqual([])
  expect(clientErrors).toEqual([])
})
