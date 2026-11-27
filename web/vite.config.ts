import { defineConfig } from 'vite'
import preact from '@preact/preset-vite'

// `npm run dev` proxies the API to a console started with `make run`.
// The console's TLS cert is self-signed, hence secure:false.
export default defineConfig({
  plugins: [preact()],
  build: {
    outDir: 'dist',
    emptyOutDir: false, // keep dist/.gitkeep so `go build` works on a fresh clone; `make web` cleans assets/
    assetsDir: 'assets',
  },
  server: {
    proxy: {
      '/api': { target: 'https://localhost:8443', secure: false, ws: true },
      '/brand': { target: 'https://localhost:8443', secure: false },
    },
  },
})
