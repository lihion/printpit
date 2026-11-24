// Chargement paresseux de pdf.js : la bibliothèque et son worker forment des
// morceaux séparés du bundle principal, téléchargés seulement à l'ouverture
// d'un PDF sans rendu serveur.

let lib = null;

// loadPdfjs importe pdf.js (build moderne) et déclare l'URL de son worker
// (fichier copié tel quel par Vite grâce au suffixe ?url).
export function loadPdfjs() {
  if (!lib) {
    lib = Promise.all([import('pdfjs-dist'), import('pdfjs-dist/build/pdf.worker.min.mjs?url')])
      .then(([pdfjs, worker]) => {
        pdfjs.GlobalWorkerOptions.workerSrc = worker.default;
        return pdfjs;
      })
      .catch((e) => {
        lib = null; // nouvel essai possible (réseau rétabli…)
        throw e;
      });
  }
  return lib;
}

// openPdf ouvre le document à l'URL donnée ; retourne la tâche de chargement
// (sa propriété promise donne le document, destroy() l'abandonne).
export async function openPdf(url) {
  const pdfjs = await loadPdfjs();
  return pdfjs.getDocument({ url, isEvalSupported: false });
}

// renderPdfPage dessine la page n (à partir de 1) de doc dans canvas, à la
// largeur CSS cssWidth (en pixels, multipliée par la densité de l'écran).
// Retourne la tâche de rendu pdf.js (cancel() l'interrompt).
export async function renderPdfPage(doc, n, canvas, cssWidth) {
  const page = await doc.getPage(n);
  const base = page.getViewport({ scale: 1 });
  const ratio = globalThis.devicePixelRatio || 1;
  const width = Math.max(1, Math.min(cssWidth, base.width * 2));
  const viewport = page.getViewport({ scale: (width * ratio) / base.width });
  canvas.width = Math.floor(viewport.width);
  canvas.height = Math.floor(viewport.height);
  canvas.style.aspectRatio = `${base.width} / ${base.height}`;
  return page.render({ canvas, viewport });
}
