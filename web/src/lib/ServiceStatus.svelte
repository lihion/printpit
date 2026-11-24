<script>
  import { services, SERVICE_LABELS, SERVICE_NAMES } from './services.svelte.js';

  function view(name) {
    const st = services.data?.[name];
    if (!st) return { cls: 'neutral', state: 'inconnu', detail: '' };
    if (st.error) return { cls: 'err', state: 'en erreur', detail: st.error };
    if (!st.enabled) return { cls: 'neutral', state: 'désactivé', detail: '' };
    if (st.listening) return { cls: 'ok', state: 'actif', detail: st.addr ? `écoute sur ${st.addr}` : '' };
    return { cls: 'warn', state: 'arrêté', detail: '' };
  }
</script>

<ul class="services" aria-label="État des services réseau">
  {#each SERVICE_NAMES as name (name)}
    {@const v = view(name)}
    <li>
      <button type="button" class="pill {v.cls} svc" aria-describedby={v.detail ? `svc-tip-${name}` : undefined}>
        {SERVICE_LABELS[name]} : {v.state}
      </button>
      {#if v.detail}<span id="svc-tip-{name}" role="tooltip" class="tip">{SERVICE_LABELS[name]} : {v.detail}</span>{/if}
    </li>
  {/each}
</ul>
