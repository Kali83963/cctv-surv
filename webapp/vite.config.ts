// SPEC-018 REQ-018-11: built in Docker into dist/, served by the api-gateway at /.
// `npm run dev` proxies the API and sign-in to the gateway (GATEWAY, default localhost:8080).
import { defineConfig } from 'vitest/config';
import react from '@vitejs/plugin-react';

const gateway = process.env.GATEWAY ?? 'http://localhost:8080';

export default defineConfig({
  plugins: [react()],
  server: {
    port: 5173,
    proxy: {
      '/v1': { target: gateway, changeOrigin: false },
      '/auth': { target: gateway, changeOrigin: false },
      '/classic': { target: gateway, changeOrigin: false },
    },
  },
  build: {
    outDir: 'dist',
    sourcemap: false,
    chunkSizeWarningLimit: 2500,
    reportCompressedSize: true,
  },
  test: {
    environment: 'jsdom',
    include: ['src/**/*.test.{ts,tsx}'],
  },
});
