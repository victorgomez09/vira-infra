<script lang="ts">
  import { untrack } from 'svelte';
  import type { App, AppInput, AppVolume, Replica, SecretInput } from './api';
  import type { Node } from '../nodes/api';

  let { app, nodes, saving, onsave, oncancel }: {
    app: App | null;
    nodes: Node[];
    saving: boolean;
    onsave: (input: AppInput) => Promise<void>;
    oncancel: () => void;
  } = $props();

  const initial = untrack(() => app);
  let slug = $state(initial?.slug ?? '');
  let image = $state(initial?.image ?? '');
  let port = $state(initial?.internal_port ?? 80);
  let healthPath = $state(initial?.health_path ?? '/');
  let cpu = $state(initial?.cpu_millicores ?? 250);
  let memory = $state(initial?.memory_bytes ?? 67108864);
  let arch = $state(initial?.target_arch ?? '');
  let domain = $state(initial?.domain ?? '');
  let automatic = $state(!!initial?.autoscaling);
  let min = $state(initial?.autoscaling?.min_replicas ?? 1);
  let max = $state(initial?.autoscaling?.max_replicas ?? 3);
  let target = $state(initial?.autoscaling?.target_cpu_percent ?? 70);
  let replicas = $state<Replica[]>((initial?.replicas ?? []).map(({ placement_id, node_id }) => ({ placement_id, node_id })));
  let env = $state(Object.entries(initial?.env_vars ?? {}).map(([name, value]) => ({ name, value })));
  let volumes = $state<AppVolume[]>((initial?.volumes ?? []).map((volume) => ({ ...volume })));
  let secrets = $state<{ filename: string; mount_path: string; content: string }[]>([]);
  let removed = $state<string[]>([]);
  let formError = $state('');

  function encode(content: string): string {
    const bytes = new TextEncoder().encode(content);
    let binary = '';
    for (const byte of bytes) binary += String.fromCharCode(byte);
    return btoa(binary);
  }

  async function submit(event: SubmitEvent) {
    event.preventDefault();
    formError = '';
    if (new Set(env.map((item) => item.name)).size !== env.length) {
      formError = 'Los nombres de las variables deben ser únicos.';
      return;
    }
    if (new Set(volumes.map((volume) => volume.name)).size !== volumes.length ||
      new Set(volumes.map((volume) => volume.container_path)).size !== volumes.length) {
      formError = 'Los nombres y rutas de montaje de los volúmenes deben ser únicos.';
      return;
    }
    if (secrets.some((secret) => removed.includes(secret.filename))) {
      formError = 'Un secreto no se puede actualizar y eliminar a la vez.';
      return;
    }
    const upsert: SecretInput[] = secrets.map(({ filename, mount_path, content }) => ({
      filename, mount_path, content_base64: encode(content),
    }));
    const input: AppInput = {
      slug, image, internal_port: port, health_path: healthPath, cpu_millicores: cpu,
      memory_bytes: memory, env_vars: Object.fromEntries(env.map(({ name, value }) => [name, value])),
      volumes,
      target_arch: arch, domain,
      ...(initial?.build ? { build: initial.build } : {}),
      ...(initial?.pull_image ? { pull_image: true } : {}),
      ...(initial?.migration_command ? { migration_command: initial.migration_command } : {}),
      ...(automatic
        ? { autoscaling: { min_replicas: min, max_replicas: max, target_cpu_percent: target } }
        : { replicas }),
      ...(app
        ? (upsert.length || removed.length ? { secret_changes: { upsert, delete: removed } } : {})
        : (upsert.length ? { secrets: upsert } : {})),
    };
    await onsave(input);
  }
</script>

<section class="card bg-base-200"><div class="card-body">
  <h2 class="card-title">{app ? 'Editar aplicación' : 'Nueva aplicación'}</h2>
  {#if formError}<div class="alert alert-error" role="alert">{formError}</div>{/if}
  <form onsubmit={submit} class="space-y-5">
    <div class="grid md:grid-cols-2 gap-3">
      <label>Nombre <input class="input input-bordered w-full" bind:value={slug} required /></label>
      <label>Imagen <input class="input input-bordered w-full" bind:value={image} required /></label>
      <label>Puerto interno <input class="input input-bordered w-full" type="number" min="1" max="65535" bind:value={port} required /></label>
      <label>Ruta de salud <input class="input input-bordered w-full" bind:value={healthPath} /></label>
      <label>CPU (milicores) <input class="input input-bordered w-full" type="number" min="1" bind:value={cpu} required /></label>
      <label>Memoria (bytes) <input class="input input-bordered w-full" type="number" min="1" bind:value={memory} required /></label>
      <label>Arquitectura <select class="select select-bordered w-full" bind:value={arch}><option value="">Cualquiera</option><option value="amd64">amd64</option><option value="arm64">arm64</option></select></label>
      <label>Dominio <input class="input input-bordered w-full" bind:value={domain} /></label>
    </div>
    <fieldset class="space-y-2"><legend class="font-bold">Réplicas</legend>
      <label class="flex gap-2 items-center"><input type="checkbox" class="checkbox" bind:checked={automatic} disabled={!!app} /> Escalado automático</label>
      {#if app}<p class="text-sm opacity-70">El modo de planificación no se puede cambiar después de crear la aplicación.</p>{/if}
      {#if automatic}
        <div class="grid md:grid-cols-3 gap-3">
          <label>Mínimo <input class="input input-bordered w-full" type="number" min="1" max="100" bind:value={min} required /></label>
          <label>Máximo <input class="input input-bordered w-full" type="number" min={min} max="100" bind:value={max} required /></label>
          <label>CPU objetivo (%) <input class="input input-bordered w-full" type="number" min="1" max="100" bind:value={target} required /></label>
        </div>
      {:else}
        {#each replicas as replica, i}
          <div class="flex flex-wrap gap-2">
            <label class="flex-1">ID de réplica <input class="input input-bordered w-full" bind:value={replica.placement_id} required /></label>
            <label class="flex-1">Nodo <select class="select select-bordered w-full" bind:value={replica.node_id} required><option value="">Seleccionar</option>{#each nodes as node}<option value={node.node_id}>{node.hostname} ({node.node_id})</option>{/each}</select></label>
            <button type="button" class="btn btn-ghost self-end" onclick={() => replicas.splice(i, 1)}>Quitar</button>
          </div>
        {/each}
        <button type="button" class="btn btn-outline btn-sm" onclick={() => replicas.push({ placement_id: '', node_id: '' })}>Añadir réplica</button>
      {/if}
    </fieldset>
    <fieldset class="space-y-2"><legend class="font-bold">Variables de entorno</legend>
      {#each env as variable, i}
        <div class="flex flex-wrap gap-2"><label class="flex-1">Nombre <input class="input input-bordered w-full" bind:value={variable.name} required /></label><label class="flex-1">Valor <input class="input input-bordered w-full" bind:value={variable.value} /></label><button type="button" class="btn btn-ghost self-end" onclick={() => env.splice(i, 1)}>Quitar</button></div>
      {/each}
      <button type="button" class="btn btn-outline btn-sm" onclick={() => env.push({ name: '', value: '' })}>Añadir variable</button>
    </fieldset>
    <fieldset class="space-y-2"><legend class="font-bold">Secretos</legend>
      <p class="text-sm">El contenido guardado no se puede consultar. Para sustituirlo, añade un secreto con el mismo nombre.</p>
      {#each app?.secrets ?? [] as secret (secret.filename)}
        <label class="flex gap-2 items-center"><input type="checkbox" class="checkbox checkbox-sm" value={secret.filename} bind:group={removed} /> Eliminar {secret.filename} ({secret.mount_path})</label>
      {/each}
      {#each secrets as secret, i}
        <div class="border border-base-300 rounded p-3 space-y-2">
          <div class="grid md:grid-cols-2 gap-2"><label>Nombre de archivo <input class="input input-bordered w-full" bind:value={secret.filename} required /></label><label>Ruta de montaje <input class="input input-bordered w-full" bind:value={secret.mount_path} placeholder="/run/secrets/archivo" required /></label></div>
          <label>Contenido <textarea class="textarea textarea-bordered w-full" bind:value={secret.content}></textarea></label>
          <button type="button" class="btn btn-ghost btn-sm" onclick={() => secrets.splice(i, 1)}>Quitar</button>
        </div>
      {/each}
      <button type="button" class="btn btn-outline btn-sm" onclick={() => secrets.push({ filename: '', mount_path: '', content: '' })}>Añadir o sustituir secreto</button>
    </fieldset>
    <fieldset class="space-y-2"><legend class="font-bold">Volúmenes GlusterFS compartidos</legend>
      <p class="text-sm">El nombre identifica el directorio persistente de esta aplicación. El GlusterFS debe estar montado en todos los nodos; quitar un volumen de la configuración no elimina sus datos.</p>
      {#each volumes as volume, i}
        <div class="grid md:grid-cols-[1fr_2fr_auto_auto] gap-2 items-end">
          <label>Nombre <input class="input input-bordered w-full" bind:value={volume.name} placeholder="data" required /></label>
          <label>Ruta del contenedor <input class="input input-bordered w-full" bind:value={volume.container_path} placeholder="/app/data" required /></label>
          <label class="flex gap-2 items-center"><input type="checkbox" class="checkbox" bind:checked={volume.read_only} /> Solo lectura</label>
          <button type="button" class="btn btn-ghost" onclick={() => volumes.splice(i, 1)}>Quitar</button>
        </div>
      {/each}
      <button type="button" class="btn btn-outline btn-sm" onclick={() => volumes.push({ name: '', container_path: '' })}>Añadir volumen</button>
    </fieldset>
    <div class="flex gap-2"><button class="btn btn-primary" disabled={saving}>Guardar</button><button type="button" class="btn btn-ghost" onclick={oncancel} disabled={saving}>Cancelar</button></div>
  </form>
</div></section>
