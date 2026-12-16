#!/usr/bin/env bash
set -euo pipefail

root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)"
if [[ $# -gt 1 || ( $# == 1 && "$1" != "--proxies" ) ]]; then
  echo "Uso: $0 [--proxies]" >&2
  exit 2
fi
cd -- "$root"
go test -race ./cmd/agent ./cmd/control-plane ./internal/agent/health ./internal/agent/reconciler ./internal/controlplane/...
go test ./internal/agent/runtime -run 'TestCPUUsagePercent'
if [[ $# == 1 ]]; then
  command -v docker >/dev/null 2>&1 || { echo "Docker es necesario para --proxies" >&2; exit 1; }
  VIRA_PROXY_INTEGRATION=1 go test ./internal/controlplane -run '^TestRealProxyIntegration$' -count=1 -v
fi
