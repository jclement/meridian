// A real browser exercises login, operator routes and keyboard/mobile coverage controls.
import { expect, test } from '@playwright/test'

test('sign in and manage the gateway at 375px', async ({ page }) => {
  await page.setViewportSize({ width: 375, height: 815 })
  await page.route('**/admin/api/coverage/index', route => route.fulfill({ json: {
    type: 'FeatureCollection',
    features: [{ type:'Feature', properties:{ id:'monaco', name:'Monaco' }, geometry:{ type:'Polygon',coordinates:[[[7.4,43.7],[7.5,43.7],[7.5,43.77],[7.4,43.77],[7.4,43.7]]] } }],
  } }))
  await page.goto('/admin/')
  await page.getByLabel('Password').fill('local-browser-test-only')
  await page.getByRole('button', { name:'Sign in' }).click()
  await expect(page.getByRole('heading', { name:'Overview' })).toBeVisible()
  await expect(page.getByRole('region', { name:'Usage and dataset coverage map' })).toBeVisible()
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(375)

  const navigation = page.getByRole('navigation', { name:'Operator navigation' })
  await navigation.getByRole('link',{ name:'Datasets' }).click()
  await page.getByRole('button',{ name:'Build now' }).first().click()
  await expect(page.getByRole('dialog')).toContainText('Job #')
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
  await page.getByRole('button',{ name:'Done' }).click()
  await page.getByRole('button',{ name:'Import',exact:true }).click()
  await page.getByLabel('CSV or JSON file').setInputFiles({
    name:'settings.csv', mimeType:'text/csv', buffer:Buffer.from('Name,Groups,Requests per minute\nImported sample,routing,30'),
  })
  await page.getByRole('button',{ name:'Preview import' }).click()
  await expect(page.getByRole('dialog').getByRole('cell',{ name:'Imported sample' })).toBeVisible()
  await page.getByRole('button',{ name:'Generate 1 key' }).click()
  await expect(page.getByLabel('Credential for Imported sample')).toHaveValue(/^mrd_[A-Za-z0-9]{32}$/)
  await page.getByRole('button',{ name:'Done' }).click()
  await navigation.getByRole('link',{ name:'Access' }).click()
  await expect(page.getByRole('heading',{ name:'Endpoint policies' })).toBeVisible()
  await navigation.getByRole('link',{ name:'System' }).click()
  await expect(page.getByRole('heading',{ name:'Storage' })).toBeVisible()
  await page.getByRole('button',{name:'Sign out'}).click()
  await expect(page.getByRole('heading',{ name:'Operator sign-in' })).toBeVisible()
})
