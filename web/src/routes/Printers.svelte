<script>
  import { onMount } from 'svelte';
  import { api, onEvent } from '../lib/api.js';
  import PrinterForm from './PrinterForm.svelte';
  import { services, refreshServices } from '../lib/services.svelte.js';
  import { printerUris } from '../lib/uris.js';
  import { copyText } from '../lib/clipboard.js';

  const FAULTS = [
    ['offline', 'Hors ligne'],
    ['slow', 'Lente'],
    ['media-empty', 'Support épuisé'],
    ['door-open', 'Capot ouvert'],
    ['paused', 'En pause'],
    ['reject', 'Refus (IPP)'],
    ['http-500', 'Erreur HTTP 500'],
  ];
  const NO_ONCE = ['media-empty', 'door-open', 'paused'];
  const faultLabel = (t) => FAULTS.find(([k]) => k === t)?.[1] ?? t;

  let printers = $state([]);
  let error = $state('');
  let form = $state(null); // { printer } : null = fermé ; printer null = création
  let faultFor = $state(null); // slug dont le formulaire de panne est ouvert
  let fault = $state({ type: 'offline', delayMs: 2000, ippStatus: '', once: false });
  let copied = $state('');

  async function load() {
    try {
      printers = await api.printers();
    } catch (e) {
      error = e.message;
    }
  }
  onMount(() => {
    load();
    refreshServices();
    return onEvent((t) => (t.startsWith('printer') || t === 'resync') && load());
  });

  const uris = (p) => printerUris(p, services.data, location.hostname);

  // Copie d'une URI ; sur HTTP non sécurisé, repli par sélection du texte.
  async function copy(id, text, el) {
    const r = await copyText(text, el);
    copied = r === 'failed' ? '' : `${id}:${r}`;
    if (r === 'failed') error = "Copie impossible : sélectionnez l'URI manuellement.";
    setTimeout(() => (copied = ''), 2500);
  }

  async function act(fn) {
    try {
      error = '';
      await fn();
      await load();
      return true;
    } catch (e) {
      error = e.message;
      return false;
    }
  }

  function openFault(p) {
    faultFor = p.slug;
    fault = { type: 'offline', delayMs: 2000, ippStatus: '', once: false };
  }
  $effect(() => {
    if (NO_ONCE.includes(fault.type)) fault.once = false;
  });

  async function applyFault(slug) {
    const body = { type: fault.type, once: fault.once };
    if (fault.type === 'slow') body.delayMs = Number(fault.delayMs);
    if (fault.type === 'reject' && fault.ippStatus) body.ippStatus = fault.ippStatus;
    if (await act(() => api.setFault(slug, body))) faultFor = null;
  }

  async function remove(p) {
    if (!confirm(`Supprimer l'imprimante « ${p.name} » ?`)) return;
    act(() => api.deletePrinter(p.slug));
  }

  function saved() {
    form = null;
    load();
  }
</script>

<h1>Imprimantes</h1>
{#if error}<p class="error" role="alert">{error}</p>{/if}

{#if form}
  <PrinterForm printer={form.printer} onsaved={saved} oncancel={() => (form = null)} />
{:else}
  <div class="toolbar"><button class="primary" onclick={() => (form = { printer: null })}>Nouvelle imprimante</button></div>
  {#if printers.length === 0}<p class="muted">Aucune imprimante.</p>{/if}
  <div class="cards">
    {#each printers as p (p.slug)}
      <article class="card" aria-label={p.name}>
        <h2>
          {p.name}
          {#if p.origin === 'config'}<span class="pill neutral" aria-describedby="config-{p.slug}">config</span>{/if}
        </h2>
        {#if p.origin === 'config'}
          <p class="muted config-note" id="config-{p.slug}">
            Déclarée dans le fichier de configuration : non modifiable ici (rechargée à chaque démarrage). Seules les pannes sont pilotables.
          </p>
        {/if}
        <div class="muted">{[p.make, p.model].filter(Boolean).join(' ')} · <code>{p.slug}</code></div>
        {#each uris(p) as u (u.id)}
          {#if u.uri}
            <div class="row uri">
              <span class="muted">{u.label}</span>
              <code id="uri-{p.slug}-{u.id}">{u.uri}</code>
              <button onclick={(e) => copy(`${p.slug}-${u.id}`, u.uri, e.currentTarget.previousElementSibling)} aria-label={`Copier l'URI ${u.label} de ${p.name}`}>
                {copied === `${p.slug}-${u.id}:copied` ? 'Copié' : 'Copier'}
              </button>
              {#if copied === `${p.slug}-${u.id}:selected`}<span class="muted" role="status">Sélectionné : Ctrl+C pour copier</span>{/if}
            </div>
          {:else}
            <div class="row uri off"><span>{u.label}</span> <span>indisponible : {u.reason}</span></div>
          {/if}
        {/each}
        {#if p.raw.enabled}
          {#if p.listener?.listening}
            <div><span class="pill ok">à l'écoute</span> <span class="muted mono">{p.listener.addr}</span></div>
          {:else}
            <div>
              <span class="pill err">listener en erreur</span>
              {#if p.listener?.error}<span style="color:var(--err)"> {p.listener.error}</span>{/if}
            </div>
          {/if}
        {:else}
          <div class="muted">Port RAW désactivé</div>
        {/if}
        {#if p.fault}
          <div><span class="pill warn">Panne : {faultLabel(p.fault.type)}{p.fault.once ? ' (prochain travail)' : ''}</span></div>
        {/if}

        {#if faultFor === p.slug}
          <form class="row" onsubmit={(e) => { e.preventDefault(); applyFault(p.slug); }}>
            <label>Type de panne
              <select bind:value={fault.type}>
                {#each FAULTS as [k, l]}<option value={k}>{l}</option>{/each}
              </select>
            </label>
            {#if fault.type === 'slow'}
              <label>Délai (ms)<input type="number" min="0" step="100" bind:value={fault.delayMs} /></label>
            {/if}
            {#if fault.type === 'reject'}
              <label>Statut IPP<input type="text" placeholder="server-error-busy" bind:value={fault.ippStatus} /></label>
            {/if}
            <label class="inline">
              <input type="checkbox" bind:checked={fault.once} disabled={NO_ONCE.includes(fault.type)} />
              Prochain travail seulement
            </label>
            <button class="primary" type="submit">Appliquer</button>
            <button type="button" onclick={() => (faultFor = null)}>Annuler</button>
          </form>
        {:else}
          <div class="row">
            <button onclick={() => openFault(p)}>Panne…</button>
            {#if p.fault}<button onclick={() => act(() => api.clearFault(p.slug))}>Lever la panne</button>{/if}
            {#if p.origin !== 'config'}
              <button onclick={() => (form = { printer: p })}>Modifier</button>
              <button class="danger" onclick={() => remove(p)}>Supprimer</button>
            {/if}
          </div>
        {/if}
      </article>
    {/each}
  </div>
{/if}
