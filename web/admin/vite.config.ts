// Build output lands in the gateway embed directory and can be previewed with the Go API.
import react from '@vitejs/plugin-react'
import tailwind from '@tailwindcss/vite'
import { defineConfig } from 'vitest/config'
import { fileURLToPath } from 'node:url'

export default defineConfig({
  base: '/ui/',
  plugins: [react(), tailwind()],
  build: {
    outDir: '../../internal/server/static/admin',
    emptyOutDir: true,
    rolldownOptions: {
      input: {
        admin: fileURLToPath(new URL('./index.html', import.meta.url)),
        status: fileURLToPath(new URL('./status.html', import.meta.url)),
      },
    },
  },
  test: { environment: 'jsdom', include: ['src/**/*.test.{ts,tsx}'] },
  server: {
    proxy: {
      '/admin/api': process.env.MERIDIAN_ADMIN_DEV_UPSTREAM || 'http://localhost:8080',
      '/api/v1/status': 'http://localhost:8080',
      '/healthz': 'http://localhost:8080',
      '/readyz': 'http://localhost:8080',
      '/styles': 'http://localhost:8080',
      '/tiles': 'http://localhost:8080',
    },
  },
})
