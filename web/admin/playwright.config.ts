// Browser smoke tests run against the embedded gateway with a disposable local database.
import { defineConfig, devices } from '@playwright/test'
import { mkdtempSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'

const directory = process.env.MAPSRV_BROWSER_TEST_DATA || mkdtempSync(join(tmpdir(), 'mapsrv-browser-'))
const baseURL = 'http://127.0.0.1:18781'
const password = 'local-browser-test-only'

export default defineConfig({
  testDir: './e2e',
  workers: 1,
  use: { ...devices['Desktop Chrome'], baseURL, launchOptions: { args: ['--use-gl=angle','--use-angle=swiftshader','--enable-unsafe-swiftshader'] } },
  webServer: {
    command: '../../bin/mapsrv serve',
    url: baseURL + '/healthz',
    reuseExistingServer: false,
    env: {
      MAPSRV_ADMIN_PASSWORD: password, MAPSRV_LISTEN: '127.0.0.1:18781',
      MAPSRV_PUBLIC_URL: baseURL, MAPSRV_DATA_DIR: directory,
    },
  },
})
