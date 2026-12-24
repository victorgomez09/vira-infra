<script lang="ts">
  import { probeSSH } from './api';
  import type { SSHProbeResult } from './api';

  let { onerror, onstart }: { onerror: (error: unknown) => void; onstart: () => void } = $props();
  let host = $state('');
  let port = $state(22);
  let username = $state('');
  let loading = $state(false);
  let result = $state<SSHProbeResult | null>(null);

  async function submit(event: SubmitEvent) {
    event.preventDefault();
    onstart();
    loading = true;
    result = null;
    try {
      result = await probeSSH(host, port, username);
    } catch (error) {
      onerror(error);
    } finally {
      loading = false;
    }
  }
</script>

<section class="card bg-base-200"><div class="card-body">
  <h2 class="card-title">Comprobar conexión SSH</h2>
  <p>Solo comprueba la identidad del servidor y el sistema remoto; todavía no instala ni registra el nodo.</p>
  <form onsubmit={submit} class="space-y-3">
    <div class="grid md:grid-cols-3 gap-3">
      <label>Servidor <input class="input input-bordered w-full" bind:value={host} required /></label>
      <label>Puerto <input class="input input-bordered w-full" type="number" min="1" max="65535" bind:value={port} required /></label>
      <label>Usuario SSH <input class="input input-bordered w-full" bind:value={username} required /></label>
    </div>
    <button class="btn btn-outline btn-sm" disabled={loading}>Comprobar</button>
  </form>
  {#if result}
    <div class="alert" role="status">Conexión verificada: {result.kernel}, {result.distribution}, {result.architecture}.</div>
  {/if}
</div></section>
