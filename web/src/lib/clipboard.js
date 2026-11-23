// Copie de texte : API moderne si disponible (contexte sécurisé), sinon repli.
// Retourne 'copied' (copié), 'selected' (texte sélectionné, Ctrl+C à faire) ou 'failed'.
export async function copyText(text, fallbackEl) {
  try {
    if (navigator.clipboard?.writeText) {
      await navigator.clipboard.writeText(text);
      return 'copied';
    }
  } catch {
    /* refus ou HTTP non sécurisé : repli ci-dessous */
  }
  try {
    const ta = document.createElement('textarea');
    ta.value = text;
    ta.setAttribute('readonly', '');
    ta.style.cssText = 'position:fixed;top:0;left:0;opacity:0';
    document.body.appendChild(ta);
    ta.select();
    const ok = document.execCommand('copy');
    ta.remove();
    if (ok) return 'copied';
  } catch {
    /* repli suivant */
  }
  try {
    if (fallbackEl) {
      const range = document.createRange();
      range.selectNodeContents(fallbackEl);
      const sel = window.getSelection();
      sel.removeAllRanges();
      sel.addRange(range);
      return 'selected';
    }
  } catch {
    /* rien de plus à tenter */
  }
  return 'failed';
}
