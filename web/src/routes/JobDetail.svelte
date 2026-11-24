<script>
  import { onMount } from 'svelte';
  import { api, onEvent, formatSize, STATUS_LABELS } from '../lib/api.js';

  let { id } = $props();
  let job = $state(null);
  let error = $state('');
  let tab = $state('render');
  let bytes = $state(null); // Uint8Array des premiers 64 Kio
  let rawLoading = $state(false);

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
    const off = onEvent((type, data) => {
      if (type === 'job.updated' && (data?.id === id || !data?.id)) load();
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

  // Retire une séquence UTF-8 incomplète en fin de tampon (au plus 3 octets).
  function trimIncompleteUtf8(b) {
    for (let back = 1; back <= Math.min(3, b.length); back++) {
      const c = b[b.length - back];
      if ((c & 0xc0) === 0x80) continue; // octet de continuation : remonter
      const need = c >= 0xf0 ? 4 : c >= 0xe0 ? 3 : c >= 0xc0 ? 2 : 1;
      return need > back ? b.subarray(0, b.length - back) : b;
    }
    return b;
  }

  // Texte « imprimable » : ASCII visible, tabulations et sauts de ligne, ou UTF-8 valide.
  const asText = $derived.by(() => {
    if (!bytes) return null;
    try {
      // Un aperçu coupé à la limite peut finir au milieu d'un caractère UTF-8 : on retire cette fin incomplète.
      const s = new TextDecoder('utf-8', { fatal: true }).decode(trimIncompleteUtf8(bytes));
      // eslint-disable-next-line no-control-regex
      return /[\x00-\x08\x0e-\x1f\x7f]/.test(s) ? null : s;
    } catch {
      return null;
    }
  });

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
    <a class="btn" href={api.rawUrl(job.id) + '?download=1'} download>Télécharger</a>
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
      {#if job.renderable}
        <p class="muted">Rendu indisponible dans cette variante.</p>
      {:else}
        <p class="muted">Aperçu disponible dans une prochaine version</p>
      {/if}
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
