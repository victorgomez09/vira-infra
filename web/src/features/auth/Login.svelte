<script lang="ts">
  let { onlogin, error, notice, loading }: {
    onlogin: (username: string, password: string) => Promise<void>;
    error: string;
    notice: string;
    loading: boolean;
  } = $props();
  let username = $state('');
  let password = $state('');

  async function submit(event: SubmitEvent) {
    event.preventDefault();
    try {
      await onlogin(username, password);
    } finally {
      password = '';
    }
  }
</script>

<main class="min-h-screen flex items-center justify-center p-6">
  <section class="card bg-base-200 w-full max-w-sm shadow-xl">
    <div class="card-body">
      <h1 class="card-title text-2xl">Vira</h1>
      <p>Acceso al panel local del clúster</p>
      {#if error}<div class="alert alert-error" role="alert">{error}</div>{/if}
      {#if notice}<div class="alert alert-success" role="status">{notice}</div>{/if}
      <form onsubmit={submit} class="space-y-4">
        <label class="block">
          <span class="label-text">Usuario</span>
          <input class="input input-bordered w-full mt-1" autocomplete="username" bind:value={username} required />
        </label>
        <label class="block">
          <span class="label-text">Contraseña</span>
          <input class="input input-bordered w-full mt-1" type="password" autocomplete="current-password" bind:value={password} required />
        </label>
        <button class="btn btn-primary w-full" disabled={loading}>Entrar</button>
      </form>
    </div>
  </section>
</main>
