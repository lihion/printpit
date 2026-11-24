<script>
  import { onMount } from 'svelte';
  import { api, onEvent, formatSize, STATUS_LABELS, LANGUAGES, PROTOCOLS } from '../lib/api.js';

  let jobs = $state([]);
  let total = $state(0);
  let printers = $state([]);
  let error = $state('');
  let fPrinter = $state('');
  let fLanguage = $state('');
  let fProtocol = $state('');
  let fStatus = $state('');

  async function load() {
    try {
      const r = await api.jobs({ printer: fPrinter, language: fLanguage, protocol: fProtocol, status: fStatus });
      jobs = r.jobs;
      total = r.total;
      error = '';
    } catch (e) {
      error = e.message;
    }
  }
  async function loadPrinters() {
    try {
      printers = await api.printers();
    } catch (e) {
      error = e.message;
    }
  }

  let timer;
  function debounced(fn) {
    clearTimeout(timer);
    timer = setTimeout(fn, 300);
  }

  onMount(() => {
    load();
    loadPrinters();
    const off = onEvent((type, data) => {
      // Fin de rendu (pages, statut du rendu) : la ligne est mise à jour tout de suite.
      if (type === 'job.updated' && data?.id) {
        const i = jobs.findIndex((j) => j.id === data.id);
        if (i >= 0) jobs[i] = data;
      }
      if (type === 'resync') {
        load();
        loadPrinters();
      } else if (type.startsWith('job')) debounced(load);
      else if (type.startsWith('printer')) loadPrinters();
    });
    return () => {
      off();
      clearTimeout(timer);
    };
  });

  async function clearAll() {
    if (!confirm('Supprimer tous les travaux ? Cette action est irréversible.')) return;
    try {
      await api.deleteAllJobs();
      await load();
    } catch (e) {
      error = e.message;
    }
  }

  const time = (s) => new Date(s).toLocaleString('fr-FR');
  const pages = (j) => (j.pages > 0 ? j.pages : '—');
</script>

<h1>Travaux <span class="muted">({total})</span></h1>
<div class="toolbar">
  <label>Imprimante
    <select bind:value={fPrinter} onchange={load}>
      <option value="">Toutes</option>
      {#each printers as p}<option value={p.slug}>{p.name}</option>{/each}
    </select>
  </label>
  <label>Protocole
    <select bind:value={fProtocol} onchange={load}>
      <option value="">Tous</option>
      {#each PROTOCOLS as p}<option value={p}>{p}</option>{/each}
    </select>
  </label>
  <label>Langage
    <select bind:value={fLanguage} onchange={load}>
      <option value="">Tous</option>
      {#each LANGUAGES as l}<option value={l}>{l}</option>{/each}
    </select>
  </label>
  <label>Statut
    <select bind:value={fStatus} onchange={load}>
      <option value="">Tous</option>
      {#each Object.entries(STATUS_LABELS) as [v, l]}<option value={v}>{l}</option>{/each}
    </select>
  </label>
  <button class="danger" onclick={clearAll} disabled={total === 0}>Tout supprimer</button>
</div>
{#if error}<p class="error" role="alert">{error}</p>{/if}
{#if jobs.length === 0}
  <p class="muted">Aucun travail capturé pour le moment.</p>
{:else}
  <div style="overflow-x:auto">
    <table>
      <thead>
        <tr>
          <th>N°</th><th>Heure</th><th>Imprimante</th><th>Client</th><th>Protocole</th><th>Langage</th>
          <th>Pages/étiquettes</th><th>Statut</th><th>Taille</th>
        </tr>
      </thead>
      <tbody>
        {#each jobs as j (j.id)}
          <tr>
            <td>{j.number > 0 ? j.number : '—'}</td>
            <td><a href={'#/jobs/' + j.id}>{time(j.receivedAt)}</a></td>
            <td>{j.printer}</td>
            <td>{j.client}</td>
            <td>{j.protocol}</td>
            <td>{j.language}</td>
            <td>{pages(j)}</td>
            <td><span class="pill {j.status}">{STATUS_LABELS[j.status] ?? j.status}</span></td>
            <td>{formatSize(j.size)}{#if j.truncated} <span class="pill warn">tronqué</span>{/if}</td>
          </tr>
        {/each}
      </tbody>
    </table>
  </div>
{/if}
