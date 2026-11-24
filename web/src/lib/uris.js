// Construction des URI d'impression d'une imprimante.

// Dernier « :port » d'une adresse d'écoute ("[::]:631", "0.0.0.0:515", ":631").
export function portOf(addr) {
  const m = /:(\d+)$/.exec(addr ?? '');
  return m ? Number(m[1]) : null;
}

// Raison pour laquelle un service ne peut pas servir d'URI, ou '' s'il est utilisable.
function serviceProblem(name, st) {
  if (!st) return `état du service ${name} inconnu`;
  if (!st.enabled) return `service ${name} désactivé`;
  if (!st.listening) return `service ${name} arrêté${st.error ? ` : ${st.error}` : ''}`;
  if (!portOf(st.addr)) return `port du service ${name} inconnu`;
  return '';
}

// Retourne [{ id, label, uri?, reason? }] : une entrée par protocole actif sur l'imprimante.
// `services` = réponse de /api/v1/services (ou null) ; `host` = nom d'hôte tapé dans le navigateur.
export function printerUris(p, services, rawHost) {
  // Hôte IPv6 littéral : crochets obligatoires dans une URI.
  const host = rawHost.includes(':') && !rawHost.includes('[') ? `[${rawHost}]` : rawHost;
  const out = [];
  if (p.ipp?.enabled) {
    const st = services?.ipp;
    const reason = serviceProblem('IPP', st);
    for (const scheme of ['ipp', 'ipps']) {
      out.push(
        reason
          ? { id: scheme, label: scheme.toUpperCase(), reason }
          : { id: scheme, label: scheme.toUpperCase(), uri: `${scheme}://${host}:${portOf(st.addr)}/ipp/print/${p.slug}` },
      );
    }
  }
  if (p.lpd?.enabled) {
    const st = services?.lpd;
    const reason = serviceProblem('LPD', st);
    if (reason) out.push({ id: 'lpd', label: 'LPD', reason });
    else {
      const port = portOf(st.addr);
      out.push({ id: 'lpd', label: 'LPD', uri: `lpd://${host}${port === 515 ? '' : ':' + port}/${p.slug}` });
    }
  }
  if (p.raw?.enabled) out.push({ id: 'raw', label: 'RAW', uri: `socket://${host}:${p.raw.port}` });
  return out;
}
