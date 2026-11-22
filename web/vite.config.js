import { defineConfig } from 'vite';
import { svelte } from '@sveltejs/vite-plugin-svelte';

// En développement, l'API est relayée vers le serveur Go local.
export default defineConfig({
  plugins: [svelte()],
  server: { proxy: { '/api': 'http://localhost:8631' } },
  build: { outDir: 'dist', emptyOutDir: true },
});
