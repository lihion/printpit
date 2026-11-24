// État partagé des services réseau (IPP, LPD, SNMP, mDNS), rafraîchi par scrutation :
// le serveur ne publie pas d'événement SSE pour les services.
import { api } from './api.js';

export const SERVICE_LABELS = { ipp: 'IPP', lpd: 'LPD', snmp: 'SNMP', mdns: 'mDNS' };
export const SERVICE_NAMES = ['ipp', 'lpd', 'snmp', 'mdns'];
const POLL_MS = 10000;

export const services = $state({ data: null, failed: false });

export async function refreshServices() {
  try {
    services.data = await api.services();
    services.failed = false;
  } catch {
    services.failed = true;
  }
}

// Démarre la scrutation ; retourne la fonction d'arrêt.
export function pollServices() {
  refreshServices();
  const t = setInterval(refreshServices, POLL_MS);
  return () => clearInterval(t);
}
