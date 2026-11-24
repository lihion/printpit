<script>
  import { onMount } from 'svelte';
  import { api, onEvent, formatSize, STATUS_LABELS } from '../lib/api.js';
  import { decodeText } from '../lib/render.js';
  import RenderPanel from '../lib/RenderPanel.svelte';

  let { id } = $props();
  let job = $state(null);
  let error = $state('');
  let tab = $state('render');
  let bytes = $state(null); // Uint8Array des premiers 64 Kio
  let rawLoading = $state(false);
  let variant = $state(undefined); // variante de l'image (« latest » ou « full »)

  const LIMIT = 64 * 1024;

  async function load() {
    try {
      job = await api.job(id);
      error = '';
    } catch (e) {
      error = e.message;
    }
  }
  onMount(() => {
    load();
    api
      .health()
      .then((h) => (variant = h?.variant))
      .catch(() => {});
    const off = onEvent((type, data) => {
      // resync : des événements ont pu être manqués pendant une coupure SSE
      // (fin de rendu notamment) : le travail est rechargé.
      if (type === 'resync' || (type === 'job.updated' && (data?.id === id || !data?.id))) load();
    });
    return off;
  });

  async function showTab(t) {
    tab = t;
    if (t === 'raw' && bytes === null && !rawLoading) {
      rawLoading = true;
      try {
        bytes = await api.rawBytes(id, LIMIT);
      } catch (e) {
        error = e.message;
      } finally {
        rawLoading = false;
      }
    }
  }

  // Texte « imprimable » des premiers octets, sinon null (vue hexadécimale).
  const asText = $derived(decodeText(bytes));

  const hexLines = $derived.by(() => {
    if (!bytes) return '';
    const out = [];
    for (let o = 0; o < bytes.length; o += 16) {
      const chunk = bytes.subarray(o, o + 16);
      const hex = Array.from(chunk, (b) => b.toString(16).padStart(2, '0')).join(' ');
      const ascii = Array.from(chunk, (b) => (b >= 32 && b < 127 ? String.fromCharCode(b) : '.')).join('');
      out.push(`${o.toString(16).padStart(8, '0')}  ${hex.padEnd(47, ' ')}  |${ascii}|`);
    }
    return out.join('\n');
  });

  async function remove() {
    if (!confirm('Supprimer ce travail ?')) return;
    try {
      await api.deleteJob(id);
      location.hash = '#/';
    } catch (e) {
      error = e.message;
    }
  }

  const tabs = [
    ['render', 'Rendu'],
    ['raw', 'Brut'],
    ['attrs', 'Attributs'],
  ];
</script>

<p><a href="#/">← Retour aux travaux</a></p>
{#if error}<p class="error" role="alert">{error}</p>{/if}
{#if job}
  <h1>Travail {job.id}</h1>
  <div class="row" style="margin-bottom:1rem">
    <span class="pill {job.status}">{STATUS_LABELS[job.status] ?? job.status}</span>
    {#if job.truncated}<span class="pill warn">tronqué</span>{/if}
    <a class="btn" href={api.downloadUrl(job.id)} download>Télécharger</a>
    <button class="danger" onclick={remove}>Supprimer</button>
  </div>
  <dl class="meta">
    <dt>Reçu le</dt><dd>{new Date(job.receivedAt).toLocaleString('fr-FR')}</dd>
    {#if job.completedAt}<dt>Terminé le</dt><dd>{new Date(job.completedAt).toLocaleString('fr-FR')}</dd>{/if}
    {#if job.number > 0}<dt>N°</dt><dd>{job.number}</dd>{/if}
    <dt>Imprimante</dt><dd>{job.printer}</dd>
    <dt>Client</dt><dd>{job.client}</dd>
    <dt>Protocole</dt><dd>{job.protocol}</dd>
    <dt>Langage</dt><dd>{job.language}{#if job.declaredFormat} (déclaré : {job.declaredFormat}){/if}</dd>
    <dt>Pages/étiquettes</dt><dd>{job.pages > 0 ? job.pages : 'inconnu'}</dd>
    <dt>Taille</dt><dd>{formatSize(job.size)}</dd>
    {#if job.reason}<dt>Raison</dt><dd>{job.reason}</dd>{/if}
  </dl>

  <div role="tablist" aria-label="Contenu du travail">
    {#each tabs as [k, label]}
      <button role="tab" id={'tab-' + k} aria-selected={tab === k} aria-controls="panel" onclick={() => showTab(k)}>{label}</button>
    {/each}
  </div>
  <div role="tabpanel" id="panel" aria-labelledby={'tab-' + tab}>
    {#if tab === 'render'}
      <RenderPanel {job} {variant} />
    {:else if tab === 'raw'}
      {#if rawLoading}
        <p class="muted">Chargement…</p>
      {:else if bytes}
        {#if job.size > LIMIT}<p class="muted">Affichage limité aux 64 premiers Kio</p>{/if}
        {#if asText !== null}
          <pre class="text">{asText}</pre>
        {:else}
          <pre class="hex" aria-label="Vue hexadécimale">{hexLines}</pre>
        {/if}
      {/if}
    {:else if Object.keys(job.attributes ?? {}).length === 0}
      <p class="muted">Aucun attribut.</p>
    {:else}
      <table>
        <thead><tr><th>Attribut</th><th>Valeur</th></tr></thead>
        <tbody>
          {#each Object.entries(job.attributes) as [k, v]}<tr><td>{k}</td><td style="white-space:normal">{v}</td></tr>{/each}
        </tbody>
      </table>
    {/if}
  </div>
{/if}
