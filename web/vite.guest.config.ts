import { defineConfig } from 'vite'

export default defineConfig({
  root: 'guest',
  build: { outDir: '../dist/guest', emptyOutDir: true },
})
