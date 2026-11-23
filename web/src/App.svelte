<script>
  import { onMount } from 'svelte';
  import { startEvents, onConnection } from './lib/api.js';
  import Jobs from './routes/Jobs.svelte';
  import JobDetail from './routes/JobDetail.svelte';
  import Printers from './routes/Printers.svelte';
  import ServiceStatus from './lib/ServiceStatus.svelte';
  import { pollServices } from './lib/services.svelte.js';

  let hash = $state(location.hash || '#/');
  let lost = $state(false);

  onMount(() => {
    const onHash = () => (hash = location.hash || '#/');
    window.addEventListener('hashchange', onHash);
    const off = onConnection((v) => (lost = v));
    startEvents();
    const stopPolling = pollServices();
    return () => {
      stopPolling();
      window.removeEventListener('hashchange', onHash);
      off();
    };
  });

  const route = $derived.by(() => {
    const m = hash.match(/^#\/jobs\/([^/]+)$/);
    if (m) return { name: 'job', id: decodeURIComponent(m[1]) };
    if (hash.startsWith('#/printers')) return { name: 'printers' };
    return { name: 'jobs' };
  });
</script>

<header class="top">
  <strong>Printpit</strong>
  <nav aria-label="Navigation principale">
    <a href="#/" aria-current={route.name !== 'printers' ? 'page' : undefined}>Travaux</a>
    <a href="#/printers" aria-current={route.name === 'printers' ? 'page' : undefined}>Imprimantes</a>
  </nav>
  <ServiceStatus />
</header>
{#if lost}
  <div class="banner" role="alert">Connexion perdue — reconnexion en cours…</div>
{/if}
<main>
  {#if route.name === 'job'}
    {#key route.id}<JobDetail id={route.id} />{/key}
  {:else if route.name === 'printers'}
    <Printers />
  {:else}
    <Jobs />
  {/if}
</main>
