import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { parseEnv } from 'node:util';
import { defineConfig, loadEnv } from 'vite';
import { svelte } from '@sveltejs/vite-plugin-svelte';
import tailwindcss from '@tailwindcss/vite';

export function dashboardAddress(root, mode) {
  let env;
  try {
    env = parseEnv(readFileSync(join(root, 'control-plane.env'), 'utf8'));
  } catch (error) {
    if (error.code !== 'ENOENT') throw error;
    env = loadEnv(mode, root, 'DASHBOARD_');
  }
  const value = Object.hasOwn(process.env, 'DASHBOARD_ADDR') ? process.env.DASHBOARD_ADDR : env.DASHBOARD_ADDR;
  return value || '127.0.0.1:8081';
}

export default defineConfig(({ mode }) => {
  const root = fileURLToPath(new URL('..', import.meta.url));
  const dashboardAddr = dashboardAddress(root, mode);
  return {
    plugins: [svelte(), tailwindcss()],
    server: {
      proxy: {
        '/api': { target: `http://${dashboardAddr}` },
      },
    },
  };
});
