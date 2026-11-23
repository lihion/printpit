<script>
  import { onMount } from 'svelte';
  import { api, LANGUAGES } from '../lib/api.js';

  // printer = null : création (choix d'un preset d'abord) ; sinon édition.
  let { printer, onsaved, oncancel } = $props();

  let presets = $state([]);
  // Ports Raw déjà pris par une imprimante dont Raw est actif.
  let usedPorts = $state([]);
  let error = $state('');
  // Valeur initiale voulue : le formulaire est recréé à chaque ouverture.
  // svelte-ignore state_referenced_locally
  let step = $state(printer ? 'form' : 'choose');
  // svelte-ignore state_referenced_locally
  let editing = !!printer;
  let f = $state(blank());

  function blank() {
    return {
      slug: '', name: '', make: '', model: '', location: '', kind: 'document',
      rawEnabled: true, rawPort: 9100, languages: [], media: [], defaultMedia: '',
      resolutions: '300', color: false, duplex: false, mdns: true, ipp: false, lpd: false,
    };
  }
  function fromPrinter(p) {
    return {
      slug: p.slug ?? '', name: p.name ?? '', make: p.make ?? '', model: p.model ?? '',
      location: p.location ?? '', kind: p.kind ?? 'document',
      rawEnabled: p.raw?.enabled ?? false, rawPort: p.raw?.port || 9100,
      languages: [...(p.languages ?? [])],
      media: (p.media ?? []).map((m) => ({ ...m })),
      defaultMedia: p.defaultMedia ?? '',
      resolutions: (p.resolutions ?? []).join(', '),
      color: !!p.color, duplex: !!p.duplex, mdns: !!p.mdns,
      ipp: !!p.ipp?.enabled, lpd: !!p.lpd?.enabled,
    };
  }

  onMount(async () => {
    if (printer) {
      f = fromPrinter(printer);
      return;
    }
    try {
      presets = await api.presets();
      const existing = await api.printers();
      usedPorts = existing.filter((p) => p.raw?.enabled).map((p) => p.raw.port);
    } catch (e) {
      error = e.message;
    }
  });

  // Premier port Raw libre à partir de 9100.
  function firstFreeRawPort() {
    let port = 9100;
    while (usedPorts.includes(port)) port++;
    return port;
  }

  function choose(preset) {
    f = fromPrinter(preset?.printer ?? {});
    if (preset) f.slug = preset.id;
    f.rawPort = firstFreeRawPort();
    step = 'form';
  }

  function addMedia() {
    f.media.push({ name: '', widthMm: 100, heightMm: 150 });
  }
  function removeMedia(i) {
    f.media.splice(i, 1);
  }

  async function submit(e) {
    e.preventDefault();
    error = '';
    const resolutions = f.resolutions.split(/[,\s]+/).filter(Boolean).map(Number);
    if (resolutions.some((n) => !Number.isFinite(n))) {
      error = 'Résolutions : liste de nombres séparés par des virgules.';
      return;
    }
    const body = {
      slug: f.slug, name: f.name, make: f.make, model: f.model, location: f.location, kind: f.kind,
      raw: { enabled: f.rawEnabled, port: f.rawEnabled ? Number(f.rawPort) : 0 },
      ipp: { enabled: f.ipp }, lpd: { enabled: f.lpd }, mdns: f.mdns,
      languages: f.languages,
      media: f.media.map((m) => ({ name: m.name, widthMm: Number(m.widthMm), heightMm: Number(m.heightMm) })),
      defaultMedia: f.defaultMedia, resolutions, color: f.color, duplex: f.duplex,
    };
    try {
      if (editing) {
        body.uuid = printer.uuid;
        body.origin = printer.origin;
        body.fault = printer.fault ?? null;
        await api.updatePrinter(printer.slug, body);
      } else {
        await api.createPrinter(body);
      }
      onsaved();
    } catch (err) {
      error = err.message;
    }
  }
</script>

{#if step === 'choose'}
  <h2>Choisir un modèle</h2>
  {#if error}<p class="error" role="alert">{error}</p>{/if}
  <div class="cards">
    {#each presets as p}
      <button class="card" style="text-align:left" onclick={() => choose(p)}>
        <strong>{p.label}</strong>
        <span class="muted">{p.printer.make} {p.printer.model}</span>
      </button>
    {/each}
    <button class="card" style="text-align:left" onclick={() => choose(null)}><strong>Imprimante vide</strong></button>
  </div>
  <p><button onclick={oncancel}>Annuler</button></p>
{:else}
  <h2>{editing ? `Modifier « ${printer.name} »` : 'Nouvelle imprimante'}</h2>
  {#if error}<p class="error" role="alert">{error}</p>{/if}
  <form class="printer" onsubmit={submit}>
    <label>Identifiant (slug)<input bind:value={f.slug} required disabled={editing} pattern="[a-z0-9][a-z0-9\-]*" /></label>
    <label>Nom<input bind:value={f.name} required /></label>
    <label>Fabricant<input bind:value={f.make} /></label>
    <label>Modèle<input bind:value={f.model} /></label>
    <label>Emplacement<input bind:value={f.location} /></label>
    <label>Type
      <select bind:value={f.kind}>
        <option value="document">Document</option>
        <option value="label">Étiquettes</option>
        <option value="receipt">Tickets</option>
      </select>
    </label>
    <label class="inline"><input type="checkbox" bind:checked={f.rawEnabled} /> Port RAW activé</label>
    <label>Port RAW<input type="number" min="1024" max="65535" bind:value={f.rawPort} disabled={!f.rawEnabled} /></label>
    <label>Langages
      <select multiple size="6" bind:value={f.languages}>
        {#each LANGUAGES as l}<option value={l}>{l}</option>{/each}
      </select>
    </label>
    <label>Résolutions (dpi, séparées par des virgules)<input bind:value={f.resolutions} /></label>
    <div class="row">
      <label class="inline"><input type="checkbox" bind:checked={f.color} /> Couleur</label>
      <label class="inline"><input type="checkbox" bind:checked={f.duplex} /> Recto-verso</label>
      <label class="inline"><input type="checkbox" bind:checked={f.ipp} /> IPP / IPPS</label>
      <label class="inline"><input type="checkbox" bind:checked={f.lpd} /> LPD</label>
      <label class="inline"><input type="checkbox" bind:checked={f.mdns} /> Annonce mDNS</label>
    </div>

    <fieldset class="full">
      <legend>Supports (largeur/hauteur en mm ; hauteur 0 = rouleau)</legend>
      {#each f.media as m, i}
        <div class="media-row">
          <label>Nom PWG<input bind:value={m.name} required /></label>
          <label>Largeur<input type="number" min="1" step="any" bind:value={m.widthMm} required /></label>
          <label>Hauteur<input type="number" min="0" step="any" bind:value={m.heightMm} required /></label>
          <button type="button" class="danger" onclick={() => removeMedia(i)} aria-label={`Retirer le support ${m.name || i + 1}`}>Retirer</button>
        </div>
      {/each}
      <button type="button" onclick={addMedia}>Ajouter un support</button>
    </fieldset>
    <label>Support par défaut
      <select bind:value={f.defaultMedia} required>
        <option value="">—</option>
        {#each f.media.filter((m) => m.name) as m}<option value={m.name}>{m.name}</option>{/each}
      </select>
    </label>

    <div class="row full">
      <button class="primary" type="submit">Enregistrer</button>
      <button type="button" onclick={oncancel}>Annuler</button>
    </div>
  </form>
{/if}
