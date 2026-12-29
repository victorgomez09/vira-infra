import assert from 'node:assert/strict';
import { mkdtempSync, rmSync, rmdirSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import { dashboardAddress } from './vite.config.js';

test('dashboard proxy uses service config and respects process overrides', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'vira-vite-config-'));
  const legacy = join(dir, '.env');
  const service = join(dir, 'control-plane.env');
  const previous = process.env.DASHBOARD_ADDR;
  t.after(() => {
    if (previous === undefined) delete process.env.DASHBOARD_ADDR;
    else process.env.DASHBOARD_ADDR = previous;
    rmSync(legacy, { force: true });
    rmSync(service, { force: true });
    rmdirSync(dir);
  });
  delete process.env.DASHBOARD_ADDR;
  writeFileSync(legacy, 'DASHBOARD_ADDR=127.0.0.1:8001\n');
  assert.equal(dashboardAddress(dir, 'development'), '127.0.0.1:8001');
  writeFileSync(service, 'DASHBOARD_ADDR=127.0.0.1:8002\n');
  assert.equal(dashboardAddress(dir, 'development'), '127.0.0.1:8002');
  process.env.DASHBOARD_ADDR = '127.0.0.1:8003';
  assert.equal(dashboardAddress(dir, 'development'), '127.0.0.1:8003');
  process.env.DASHBOARD_ADDR = '';
  assert.equal(dashboardAddress(dir, 'development'), '127.0.0.1:8081');
});
