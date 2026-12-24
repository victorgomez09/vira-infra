<script lang="ts">
  import type { App } from './api';

  let { apps, admin, oncreate, onedit, ondelete }: {
    apps: App[];
    admin: boolean;
    oncreate: () => void;
    onedit: (app: App) => void;
    ondelete: (app: App) => void;
  } = $props();
</script>

<section class="card bg-base-200">
  <div class="card-body">
    <div class="flex items-center justify-between"><h2 class="card-title">Aplicaciones <span class="badge">{apps.length}</span></h2>
      {#if admin}<button class="btn btn-primary btn-sm" onclick={oncreate}>Nueva aplicación</button>{/if}
    </div>
    {#if apps.length === 0}<p>No hay aplicaciones.</p>{:else}
      <div class="overflow-x-auto"><table class="table">
        <thead><tr><th>Aplicación</th><th>Imagen</th><th>Réplicas</th><th>Dominio</th><th></th></tr></thead>
        <tbody>{#each apps as app (app.app_id)}
          <tr><td>{app.slug}<div class="text-xs opacity-60">{app.app_id}</div></td><td>{app.image}</td>
            <td>{app.replicas?.length ?? 0}{#if app.autoscaling} / {app.autoscaling.desired_replicas} deseadas{/if}</td>
            <td>{app.domain || '—'}</td>
            <td>{#if admin}<div class="flex gap-1"><button class="btn btn-ghost btn-xs" onclick={() => onedit(app)}>Editar</button><button class="btn btn-error btn-outline btn-xs" onclick={() => ondelete(app)} disabled={app.deleting}>Eliminar</button></div>{/if}</td></tr>
        {/each}</tbody>
      </table></div>
    {/if}
  </div>
</section>
