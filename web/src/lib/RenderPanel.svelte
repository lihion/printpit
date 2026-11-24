<script>
  // Onglet Rendu d'un travail : aperçus PNG du serveur, PDF rendu par pdf.js,
  // texte brut, ou explication de l'absence d'aperçu (voir renderMode).
  import { onDestroy } from 'svelte';
  import { api } from './api.js';
  import { renderMode, unavailableMessage, pageCount, decodeText } from './render.js';
  import { openPdf, renderPdfPage } from './pdf.js';

  let { job, variant } = $props();

  // Pages affichées d'un coup ; « Afficher les suivantes » en ajoute autant.
  const BATCH = 50;
  const TEXT_LIMIT = 64 * 1024;

  const mode = $derived(renderMode(job, variant));
  const downloadUrl = $derived(api.downloadUrl(job.id));

  // Annonce aux lecteurs d'écran (région aria-live) : le passage de pending à
  // done ou failed change ce texte, ce qui le fait lire.
  const announce = $derived(
    mode === 'pending' ? 'Rendu en cours…' : mode === 'pages' ? 'Rendu terminé' : mode === 'failed' ? 'Rendu échoué' : '',
  );

  // --- Aperçus PNG du serveur ---
  // Le serveur peut avoir rendu moins de pages que le travail n'en compte
  // (limite PRINTPIT_RENDER_MAX_PAGES) : une image absente borne la liste.
  let pngMissingFrom = $state(Infinity);
  let pngShown = $state(BATCH);
  const pngCount = $derived(Math.min(pageCount(job), pngMissingFrom - 1));
  function onPngError(n) {
    if (n < pngMissingFrom) pngMissingFrom = n;
  }

  // --- PDF par pdf.js ---
  let pdfDoc = $state.raw(null);
  let pdfPages = $state(0);
  let pdfShown = $state(BATCH);
  let pdfError = $state('');
  let pdfLoading = $state(false);
  // Clé stable : un rechargement du travail (job.updated) ne rouvre pas le document.
  const pdfKey = $derived(mode === 'pdfjs' ? job.id : null);
  let loadingTask = null;

  function closePdf() {
    loadingTask?.destroy();
    loadingTask = null;
    pdfDoc = null;
  }

  $effect(() => {
    const key = pdfKey;
    if (!key) return;
    let cancelled = false;
    pdfLoading = true;
    pdfError = '';
    (async () => {
      try {
        const task = await openPdf(api.rawUrl(key));
        if (cancelled) return task.destroy();
        loadingTask = task;
        const doc = await task.promise;
        if (cancelled) return;
        pdfDoc = doc;
        pdfPages = doc.numPages;
      } catch (e) {
        if (!cancelled) pdfError = e?.message || String(e);
      } finally {
        if (!cancelled) pdfLoading = false;
      }
    })();
    return () => {
      cancelled = true;
      closePdf();
    };
  });
  onDestroy(closePdf);

  // Action : dessine une page PDF dans le canvas quand il approche de la zone
  // visible ; la tâche est annulée si le canvas disparaît.
  function pdfCanvas(canvas, { doc, n, thumb }) {
    let task = null;
    let done = false;
    const draw = async () => {
      if (done) return;
      done = true;
      try {
        const width = thumb ? 96 : canvas.closest('figure')?.clientWidth || 800;
        task = await renderPdfPage(doc, n, canvas, width);
        await task.promise;
      } catch (e) {
        if (e?.name !== 'RenderingCancelledException') pdfError = e?.message || String(e);
      }
    };
    let observer = null;
    if ('IntersectionObserver' in globalThis) {
      observer = new IntersectionObserver(
        (entries) => {
          if (entries.some((e) => e.isIntersecting)) {
            observer.disconnect();
            draw();
          }
        },
        { rootMargin: '600px' },
      );
      observer.observe(canvas);
    } else {
      draw();
    }
    return {
      destroy() {
        observer?.disconnect();
        task?.cancel();
      },
    };
  }

  // --- Texte ---
  let text = $state(null);
  let textError = $state('');
  const textKey = $derived(mode === 'text' ? job.id : null);
  $effect(() => {
    const key = textKey;
    if (!key) return;
    let cancelled = false;
    text = null;
    textError = '';
    api
      .rawBytes(key, TEXT_LIMIT)
      .then((b) => {
        if (cancelled) return;
        const s = decodeText(b);
        if (s === null) textError = 'Le contenu n’est pas du texte affichable : voir l’onglet Brut.';
        else text = s;
      })
      .catch((e) => {
        if (!cancelled) textError = e.message;
      });
    return () => (cancelled = true);
  });

  // Miniature cliquée : la page correspondante est amenée à l'écran et reçoit le focus.
  function goTo(n) {
    const el = document.getElementById(`page-${job.id}-${n}`);
    el?.scrollIntoView({ block: 'start' });
    el?.focus({ preventScroll: true });
  }

  const range = (n) => Array.from({ length: n }, (_, i) => i + 1);
</script>

<div class="visually-hidden" aria-live="polite">{announce}</div>

{#if mode === 'pending'}
  <p class="muted">Rendu en cours…</p>
{:else if mode === 'failed'}
  <p class="error">Rendu impossible : {job.renderError || 'erreur de rendu'}</p>
  <p>Le brut reste disponible : <a href={downloadUrl} download>télécharger le contenu brut</a>.</p>
{:else if mode === 'pages'}
  {#if job.renderError}<p class="notice warn" role="note">{job.renderError}</p>{/if}
  {#if pngCount < 1}
    <p class="error">Aperçu introuvable.</p>
    <p>Le brut reste disponible : <a href={downloadUrl} download>télécharger le contenu brut</a>.</p>
  {:else}
    {#if pngCount > 1}
      <div class="thumbs" aria-label="Miniatures des pages">
        {#each range(Math.min(pngCount, pngShown)) as n (n)}
          <button class="thumb" onclick={() => goTo(n)} aria-label={`Aller à la page ${n}`}>
            <img src={api.renderUrl(job.id, n)} alt="" loading="lazy" />
            <span>{n}</span>
          </button>
        {/each}
      </div>
    {/if}
    <div class="pages">
      {#each range(Math.min(pngCount, pngShown)) as n (n)}
        <figure class="page" id={`page-${job.id}-${n}`} tabindex="-1">
          <img src={api.renderUrl(job.id, n)} alt={`Page ${n}`} loading="lazy" onerror={() => onPngError(n)} />
          <figcaption>
            Page {n}
            · <a href={api.renderUrl(job.id, n)} download={`${job.id}-page-${n}.png`}>Télécharger la page</a>
          </figcaption>
        </figure>
      {/each}
    </div>
    {#if pngCount > pngShown}
      <button onclick={() => (pngShown += BATCH)}>Afficher les suivantes</button>
    {/if}
  {/if}
{:else if mode === 'pdfjs'}
  {#if pdfError}
    <p class="error">Affichage du PDF impossible : {pdfError}</p>
    <p>Le brut reste disponible : <a href={downloadUrl} download>télécharger le PDF</a>.</p>
  {:else if pdfLoading || !pdfDoc}
    <p class="muted">Chargement du PDF…</p>
  {:else}
    {#if pdfPages > 1}
      <div class="thumbs" aria-label="Miniatures des pages">
        {#each range(Math.min(pdfPages, pdfShown)) as n (n)}
          <button class="thumb" onclick={() => goTo(n)} aria-label={`Aller à la page ${n}`}>
            <canvas use:pdfCanvas={{ doc: pdfDoc, n, thumb: true }} aria-hidden="true"></canvas>
            <span>{n}</span>
          </button>
        {/each}
      </div>
    {/if}
    <div class="pages">
      {#each range(Math.min(pdfPages, pdfShown)) as n (n)}
        <figure class="page" id={`page-${job.id}-${n}`} tabindex="-1">
          <div class="canvas-wrap" role="img" aria-label={`Page ${n}`}>
            <canvas use:pdfCanvas={{ doc: pdfDoc, n, thumb: false }}></canvas>
          </div>
          <figcaption>Page {n}</figcaption>
        </figure>
      {/each}
    </div>
    {#if pdfPages > pdfShown}
      <p class="muted">{pdfShown} pages affichées sur {pdfPages}.</p>
      <button onclick={() => (pdfShown += BATCH)}>Afficher les suivantes</button>
    {/if}
  {/if}
{:else if mode === 'text'}
  {#if textError}
    <p class="muted">{textError}</p>
  {:else if text === null}
    <p class="muted">Chargement…</p>
  {:else}
    {#if job.size > TEXT_LIMIT}<p class="muted">Affichage limité aux 64 premiers Kio</p>{/if}
    <pre class="text">{text}</pre>
  {/if}
{:else}
  <p class="muted">{unavailableMessage(job, variant)}</p>
  <p><a href={downloadUrl} download>Télécharger le contenu brut</a></p>
{/if}
