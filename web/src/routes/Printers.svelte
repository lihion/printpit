<script>
  import { onMount } from 'svelte';
  import { api, onEvent } from '../lib/api.js';
  import PrinterForm from './PrinterForm.svelte';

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
    return onEvent((t) => (t.startsWith('printer') || t === 'resync') && load());
  });

  const uri = (p) => `socket://${location.hostname}:${p.raw.port}`;

  async function copy(text) {
    try {
      await navigator.clipboard.writeText(text);
      copied = text;
      setTimeout(() => (copied = ''), 1500);
    } catch {
      error = 'Copie impossible : sélectionnez l\'URI manuellement.';
    }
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
          {#if p.origin === 'config'}<span class="pill neutral">config</span>{/if}
        </h2>
        <div class="muted">{[p.make, p.model].filter(Boolean).join(' ')} · <code>{p.slug}</code></div>
        {#if p.raw.enabled}
          <div class="row">
            <code>{uri(p)}</code>
            <button onclick={() => copy(uri(p))} aria-label={`Copier l'URI de ${p.name}`}>{copied === uri(p) ? 'Copié' : 'Copier'}</button>
          </div>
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
