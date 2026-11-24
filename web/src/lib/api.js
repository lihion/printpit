// Client minimal de l'API REST Printpit.

export class ApiError extends Error {
  constructor(status, code, message) {
    super(message || code || `Erreur HTTP ${status}`);
    this.status = status;
    this.code = code;
  }
}

async function request(method, path, body) {
  const opts = { method, headers: {} };
  if (body !== undefined) {
    opts.headers['Content-Type'] = 'application/json';
    opts.body = JSON.stringify(body);
  }
  const res = await fetch('/api/v1' + path, opts);
  if (res.status === 204) return null;
  let data = null;
  try {
    data = await res.json();
  } catch {
    /* corps vide ou non JSON */
  }
  if (!res.ok) throw new ApiError(res.status, data?.error, data?.message);
  return data;
}

const enc = encodeURIComponent;

export const api = {
  services: () => request('GET', '/services'),
  presets: () => request('GET', '/presets'),
  printers: () => request('GET', '/printers'),
  createPrinter: (p) => request('POST', '/printers', p),
  updatePrinter: (slug, p) => request('PUT', `/printers/${enc(slug)}`, p),
  deletePrinter: (slug) => request('DELETE', `/printers/${enc(slug)}`),
  setFault: (slug, f) => request('PUT', `/printers/${enc(slug)}/fault`, f),
  clearFault: (slug) => request('DELETE', `/printers/${enc(slug)}/fault`),
  jobs: (params = {}) => {
    const q = new URLSearchParams();
    for (const [k, v] of Object.entries(params)) if (v) q.set(k, v);
    return request('GET', '/jobs?' + q);
  },
  job: (id) => request('GET', `/jobs/${enc(id)}`),
  deleteJob: (id) => request('DELETE', `/jobs/${enc(id)}`),
  deleteAllJobs: () => request('DELETE', '/jobs'),
  health: () => request('GET', '/health'),
  rawUrl: (id) => `/api/v1/jobs/${enc(id)}/raw`,
  downloadUrl: (id) => `/api/v1/jobs/${enc(id)}/raw?download=1`,
  // Aperçu PNG de la page n (à partir de 1) rendu par le serveur.
  renderUrl: (id, n) => `/api/v1/jobs/${enc(id)}/render/${n}`,
  // Lit au plus `limit` octets du contenu brut puis annule le flux (jamais le blob entier).
  rawBytes: async (id, limit) => {
    const res = await fetch(`/api/v1/jobs/${enc(id)}/raw`);
    if (!res.ok) throw new ApiError(res.status, 'raw', 'Lecture du contenu brut impossible');
    const reader = res.body.getReader();
    const out = new Uint8Array(limit);
    let n = 0;
    while (n < limit) {
      const { done, value } = await reader.read();
      if (done) break;
      const take = Math.min(value.length, limit - n);
      out.set(value.subarray(0, take), n);
      n += take;
    }
    await reader.cancel().catch(() => {});
    return out.subarray(0, n);
  },
};

// Bus d'événements local alimenté par un unique EventSource.
const listeners = new Set();
const connListeners = new Set();
const setLost = (v) => connListeners.forEach((fn) => fn(v));

// Abonnement à l'état de la connexion (true = perdue).
export function onConnection(fn) {
  connListeners.add(fn);
  return () => connListeners.delete(fn);
}
const TYPES = ['job.created', 'job.updated', 'job.deleted', 'jobs.cleared', 'printer.created', 'printer.updated', 'printer.deleted'];
let source = null;

export function startEvents() {
  if (source) return;
  source = new EventSource('/api/v1/events');
  let hadError = false;
  source.onopen = () => {
    setLost(false);
    // Après une coupure, des événements ont pu être manqués : les vues rechargent leurs listes.
    if (hadError) {
      hadError = false;
      listeners.forEach((fn) => fn('resync', null));
    }
  };
  source.onerror = () => {
    hadError = true;
    setLost(true); // le navigateur se reconnecte seul
  };
  for (const t of TYPES) {
    source.addEventListener(t, (e) => {
      let data = null;
      try {
        data = JSON.parse(e.data);
      } catch {
        /* ignoré */
      }
      listeners.forEach((fn) => fn(t, data));
    });
  }
}

// Abonnement ; retourne la fonction de désabonnement.
export function onEvent(fn) {
  listeners.add(fn);
  return () => listeners.delete(fn);
}

export function formatSize(n) {
  if (n < 1024) return `${n} o`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} Kio`;
  return `${(n / 1024 / 1024).toFixed(1)} Mio`;
}

export const STATUS_LABELS = { completed: 'terminé', held: 'retenu', rejected: 'refusé', canceled: 'annulé' };
export const PROTOCOLS = ['raw', 'ipp', 'ipps', 'lpd'];
export const LANGUAGES = ['pdf', 'postscript', 'pcl', 'pwg-raster', 'urf', 'zpl', 'epl', 'escpos', 'text', 'binary'];
