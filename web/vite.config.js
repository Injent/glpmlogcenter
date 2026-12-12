import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'

export default defineConfig({
  base: './',
  plugins: [vue({
    template: { compilerOptions: { isCustomElement: tag => tag.startsWith('m3e-') } },
  })],
  server: { proxy: { '/v1': 'http://127.0.0.1:8080' } },
})
