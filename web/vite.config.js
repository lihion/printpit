import { defineConfig } from 'vite';
import { svelte } from '@sveltejs/vite-plugin-svelte';

// En développement, l'API est relayée vers le serveur Go local.
export default defineConfig({
  plugins: [svelte()],
  server: { proxy: { '/api': 'http://localhost:8631' } },
  // pdf.js (morceau séparé, chargé seulement pour un PDF) dépasse le seuil
  // d'avertissement par défaut de 500 kB ; sourcemaps jamais produites.
  build: { outDir: 'dist', emptyOutDir: true, sourcemap: false, chunkSizeWarningLimit: 600 },
});
