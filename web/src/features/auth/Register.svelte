<script lang="ts">
  import type { User } from './api';

  let { initial = false, onregister, oncancel, error, loading }: {
    initial?: boolean;
    onregister: (username: string, password: string, role: User['role']) => Promise<void>;
    oncancel?: () => void;
    error: string;
    loading: boolean;
  } = $props();
  let username = $state('');
  let password = $state('');
  let confirmation = $state('');
  let role = $state<User['role']>('viewer');
  let validationError = $state('');

  async function submit(event: SubmitEvent) {
    event.preventDefault();
    validationError = '';
    if (password !== confirmation) {
      validationError = 'Las contraseñas no coinciden.';
      return;
    }
    if (new TextEncoder().encode(password).length < 12 || new TextEncoder().encode(password).length > 1024) {
      validationError = 'La contraseña debe tener entre 12 y 1024 bytes.';
      return;
    }
    try {
      await onregister(username, password, role);
    } finally {
      password = '';
      confirmation = '';
    }
  }
</script>

<section class="card bg-base-200 w-full max-w-sm shadow-xl">
  <div class="card-body">
    <h2 class="card-title">{initial ? 'Crear primer administrador' : 'Crear usuario'}</h2>
    {#if error || validationError}<div class="alert alert-error" role="alert">{validationError || error}</div>{/if}
    <form onsubmit={submit} class="space-y-4">
      <label class="block">Usuario
        <input class="input input-bordered w-full mt-1" autocomplete="username" pattern="[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}" bind:value={username} required />
      </label>
      <label class="block">Contraseña
        <input class="input input-bordered w-full mt-1" type="password" autocomplete="new-password" bind:value={password} required />
      </label>
      <label class="block">Confirmar contraseña
        <input class="input input-bordered w-full mt-1" type="password" autocomplete="new-password" bind:value={confirmation} required />
      </label>
      {#if !initial}
        <label class="block">Rol
          <select class="select select-bordered w-full mt-1" bind:value={role}>
            <option value="viewer">Lector</option>
            <option value="admin">Administrador</option>
          </select>
        </label>
      {/if}
      <button class="btn btn-primary w-full" disabled={loading}>Crear usuario</button>
      {#if oncancel}<button class="btn btn-ghost w-full" type="button" onclick={oncancel} disabled={loading}>Cancelar</button>{/if}
    </form>
  </div>
</section>
