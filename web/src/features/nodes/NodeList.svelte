<script lang="ts">
  import type { Node } from './api';

  let { nodes, selectedNode, placements, onselect, onclose }: {
    nodes: Node[];
    selectedNode: string;
    placements: unknown;
    onselect: (id: string) => void;
    onclose: () => void;
  } = $props();
</script>

<section class="card bg-base-200">
  <div class="card-body">
    <h2 class="card-title">Nodos <span class="badge">{nodes.length}</span></h2>
    {#if nodes.length === 0}<p>No hay nodos registrados.</p>{:else}
      <div class="overflow-x-auto"><table class="table">
        <thead><tr><th>Nombre</th><th>Estado</th><th>IP WireGuard</th><th>Arquitectura</th><th>Último heartbeat</th><th></th></tr></thead>
        <tbody>{#each nodes as node (node.node_id)}
          <tr><td>{node.hostname}<div class="text-xs opacity-60">{node.node_id}</div></td>
            <td><span class={['badge', node.status === 'online' ? 'badge-success' : 'badge-error']}>{node.status}</span></td>
            <td>{node.wg_ip}</td><td>{node.arch}</td><td>{new Date(node.last_heartbeat_at).toLocaleString()}</td>
            <td><button class="btn btn-ghost btn-xs" onclick={() => onselect(node.node_id)}>Réplicas</button></td></tr>
        {/each}</tbody>
      </table></div>
    {/if}
    {#if selectedNode}
      <div class="mt-4"><div class="flex justify-between"><h3 class="font-bold">Placements de {selectedNode}</h3><button class="btn btn-ghost btn-xs" onclick={onclose}>Cerrar</button></div>
        {#if placements}<pre class="text-xs whitespace-pre-wrap break-all mt-2">{JSON.stringify(placements, null, 2)}</pre>{:else}<p>Cargando…</p>{/if}
      </div>
    {/if}
  </div>
</section>
