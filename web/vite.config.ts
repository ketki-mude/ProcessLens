import { defineConfig } from 'vite';
import react from '@vitejs/plugin-react';

// In development the API runs separately (make run); Vite forwards /api to it.
export default defineConfig({
  plugins: [react()],
  server: {
    port: 3000,
    proxy: { '/api': process.env.API_URL ?? 'http://localhost:8080' },
  },
});
