// Logique pure de l'onglet Rendu (testée par node --test, sans DOM).

// Langages dont l'aperçu serveur n'existe que dans l'image printpit:full.
const FULL_ONLY = ['postscript', 'pcl'];

// renderMode choisit l'affichage de l'onglet Rendu d'un travail :
// - pages : aperçus PNG du serveur ; pending : rendu en cours ; failed : rendu échoué ;
// - pdfjs : PDF sans rendu serveur, rendu dans le navigateur ;
// - text : texte affiché tel quel ; unavailable : aucun aperçu.
// Le statut du rendu serveur prime : un PDF rendu par l'image full s'affiche en pages.
// variant n'influe que sur le message d'absence d'aperçu (unavailableMessage).
// preferBrowser : l'utilisateur a demandé l'affichage pdf.js d'un PDF dont le
// rendu serveur a échoué (voir browserFallback).
export function renderMode(job, variant, preferBrowser = false) {
  if (!job) return 'unavailable';
  if (preferBrowser && browserFallback(job)) return 'pdfjs';
  switch (job.renderStatus) {
    case 'done':
      return 'pages';
    case 'pending':
      return 'pending';
    case 'failed':
      return 'failed';
  }
  // Rendu serveur prévu mais pas encore commencé (file d'attente) : en cours.
  if (job.renderable) return 'pending';
  if (job.language === 'pdf') return 'pdfjs';
  if (job.language === 'text') return 'text';
  return 'unavailable';
}

// browserFallback indique si un repli pdf.js est proposé : PDF dont le rendu
// serveur (image full, Ghostscript) a échoué ; pdf.js peut encore l'afficher.
export function browserFallback(job) {
  return job?.language === 'pdf' && job.renderStatus === 'failed';
}

// unavailableMessage explique l'absence d'aperçu (mode « unavailable »).
export function unavailableMessage(job, variant) {
  if (FULL_ONLY.includes(job?.language) && variant !== 'full') {
    return "Aperçu disponible dans l'image printpit:full";
  }
  if (variant === 'full') return 'Aucun aperçu pour ce travail.';
  return 'Aucun aperçu pour ce langage.';
}

// pageCount : nombre de pages d'aperçu à demander (au moins une une fois le rendu terminé).
export function pageCount(job) {
  return job?.pages > 0 ? job.pages : 1;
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

// decodeText retourne le texte « imprimable » des octets (UTF-8 valide, sans
// caractère de contrôle hors tabulations et sauts de ligne), sinon null. Un
// aperçu coupé à la limite peut finir au milieu d'un caractère : cette fin
// incomplète est retirée.
export function decodeText(bytes) {
  if (!bytes) return null;
  try {
    const s = new TextDecoder('utf-8', { fatal: true }).decode(trimIncompleteUtf8(bytes));
    // eslint-disable-next-line no-control-regex
    return /[\x00-\x08\x0e-\x1f\x7f]/.test(s) ? null : s;
  } catch {
    return null;
  }
}
