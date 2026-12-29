<script lang="ts">
  import { onMount } from 'svelte';
  import Login from './features/auth/Login.svelte';
  import Register from './features/auth/Register.svelte';
  import * as auth from './features/auth/api';
  import type { User } from './features/auth/api';
  import NodeList from './features/nodes/NodeList.svelte';
  import SSHProbe from './features/nodes/SSHProbe.svelte';
  import * as nodeAPI from './features/nodes/api';
  import type { Node } from './features/nodes/api';
  import AppList from './features/apps/AppList.svelte';
  import AppForm from './features/apps/AppForm.svelte';
  import * as appAPI from './features/apps/api';
  import type { App, AppInput } from './features/apps/api';
  import { ApiError, errorMessage } from './shared/api';

  let user = $state<User | null>(null);
  let nodes = $state<Node[]>([]);
  let apps = $state<App[]>([]);
  let selectedNode = $state('');
  let placements = $state<unknown>(null);
  let editing = $state<App | 'new' | null>(null);
  let error = $state('');
  let notice = $state('');
  let loading = $state(false);
  let saving = $state(false);
  let ready = $state(false);
  let setupRequired = $state(false);
  let creatingUser = $state(false);

  function report(e: unknown) {
    if (e instanceof ApiError && e.status === 401) {
      user = null;
      nodes = [];
      apps = [];
      editing = null;
      selectedNode = '';
      placements = null;
      creatingUser = false;
    }
    error = errorMessage(e);
  }

  async function refresh(): Promise<boolean> {
    loading = true;
    error = '';
    try {
      [nodes, apps] = await Promise.all([nodeAPI.listNodes(), appAPI.listApps()]);
      if (selectedNode) placements = await nodeAPI.getPlacements(selectedNode);
      return true;
    } catch (e) {
      report(e);
      return false;
    } finally {
      loading = false;
    }
  }

  onMount(() => {
    void (async () => {
      try {
        user = await auth.getSession();
        await refresh();
      } catch (e) {
        if (e instanceof ApiError && e.status === 401) {
          try {
            setupRequired = (await auth.getSetup()).required;
          } catch (setupError) {
            report(setupError);
          }
        } else report(e);
      } finally {
        ready = true;
      }
    })();
  });

  async function login(username: string, password: string) {
    loading = true;
    error = '';
    notice = '';
    try {
      user = await auth.login(username, password);
      await refresh();
    } catch (e) {
      report(e);
    } finally {
      loading = false;
    }
  }

  async function logout() {
    error = '';
    try {
      await auth.logout();
      user = null;
      nodes = [];
      apps = [];
      placements = null;
      selectedNode = '';
      editing = null;
      creatingUser = false;
      notice = '';
    } catch (e) {
      report(e);
    }
  }

  async function register(username: string, password: string, role: User['role']) {
    loading = true;
    error = '';
    notice = '';
    try {
      if (setupRequired) {
        await auth.registerInitialAdmin(username, password);
        setupRequired = false;
        notice = 'Administrador creado. Ya puedes iniciar sesión.';
      } else {
        await auth.createUser(username, password, role);
        creatingUser = false;
        notice = 'Usuario creado.';
      }
    } catch (e) {
      report(e);
    } finally {
      loading = false;
    }
  }

  async function showNode(id: string) {
    error = '';
    selectedNode = id;
    placements = null;
    try {
      const result = await nodeAPI.getPlacements(id);
      if (selectedNode === id) placements = result;
    } catch (e) {
      report(e);
    }
  }

  async function saveApp(input: AppInput) {
    if (saving || !editing) return;
    saving = true;
    error = '';
    notice = '';
    try {
      if (editing === 'new') await appAPI.createApp(input);
      else await appAPI.updateApp(editing.app_id, input);
      editing = null;
      if (await refresh()) notice = 'Aplicación guardada.';
    } catch (e) {
      report(e);
    } finally {
      saving = false;
    }
  }

  async function deleteApp(app: App) {
    if (!window.confirm(`¿Eliminar la aplicación ${app.slug}? Esta acción retirará sus réplicas.`)) return;
    error = '';
    notice = '';
    try {
      await appAPI.deleteApp(app.app_id);
      if (await refresh()) notice = 'Eliminación solicitada. Puede tardar mientras se drenan las rutas.';
    } catch (e) {
      report(e);
    }
  }
</script>

<svelte:head><meta name="description" content="Panel local de administración de Vira" /></svelte:head>

{#if !ready}
  <main class="p-8">Cargando…</main>
{:else if !user}
  {#if setupRequired}
    <main class="min-h-screen flex items-center justify-center p-6"><Register initial onregister={register} {error} {loading} /></main>
  {:else}
    <Login onlogin={login} {error} {notice} {loading} />
  {/if}
{:else}
  <header class="navbar bg-base-200 px-4 md:px-8">
    <div class="flex-1"><span class="text-xl font-bold">Vira</span><span class="ml-3 text-base-content/60">Clúster</span></div>
    <span class="text-sm mr-3">{user.username} · {user.role === 'admin' ? 'administrador' : 'lector'}</span>
    {#if user.role === 'admin'}<button class="btn btn-ghost btn-sm" onclick={() => { creatingUser = !creatingUser; error = ''; notice = ''; }}>Crear usuario</button>{/if}
    <button class="btn btn-ghost btn-sm" onclick={logout}>Salir</button>
  </header>
  <main class="max-w-6xl mx-auto p-4 md:p-8 space-y-6">
    <div class="flex flex-wrap items-center justify-between gap-3"><div><h1 class="text-3xl font-bold">Estado del clúster</h1><p class="text-base-content/60">Nodos, aplicaciones y réplicas</p></div><button class="btn btn-outline btn-sm" onclick={refresh} disabled={loading}>Actualizar</button></div>
    {#if error}<div class="alert alert-error" role="alert">{error}</div>{/if}
    {#if notice}<div class="alert alert-success" role="status">{notice}</div>{/if}
    {#if creatingUser && user.role === 'admin'}
      <Register onregister={register} oncancel={() => { creatingUser = false; error = ''; }} {error} {loading} />
    {/if}
    <NodeList {nodes} {selectedNode} {placements} onselect={showNode} onclose={() => { selectedNode = ''; placements = null; }} />
    {#if user.role === 'admin'}<SSHProbe onerror={report} onstart={() => error = ''} />{/if}
    <AppList {apps} admin={user.role === 'admin'} oncreate={() => { editing = 'new'; error = ''; notice = ''; }} onedit={(app) => { editing = app; error = ''; notice = ''; }} ondelete={deleteApp} />
    {#if editing && user.role === 'admin'}
      {#key editing}
        <AppForm app={editing === 'new' ? null : editing} {nodes} {saving} onsave={saveApp} oncancel={() => editing = null} />
      {/key}
    {/if}
  </main>
{/if}
