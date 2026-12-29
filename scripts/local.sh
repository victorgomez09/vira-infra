#!/usr/bin/env bash
# Production-like single-node environment: WireGuard mesh, internal DNS, Traefik, ACME and a registry.
set -euo pipefail

root=$(cd -- "$(dirname -- "$0")/.." && pwd)
cd "$root"
bin="$root/.vira-local/bin"
nixpacks_version=1.41.0
nixpacks_sha256=0f55de7874507b9cf7502113120bd96f2ab6979f78d10eaf2eb2ade9207b3af6

usage() {
  echo "Usage: $0 up|control-plane|agent|down" >&2
  exit 2
}

compose() {
  docker compose --env-file control-plane.env -f deploy/local/compose.yaml "$@"
}

env_value() {
  sed -n "s/^$2=//p" "$1" | tail -n 1
}

install_nixpacks() {
  [[ -x "$bin/nixpacks" ]] && return
  command -v nixpacks >/dev/null && return
  if [[ $(uname -m) != x86_64 ]]; then
    echo "Install nixpacks $nixpacks_version manually for $(uname -m)." >&2
    exit 1
  fi
  local archive
  archive=$(mktemp)
  curl -fsSL -o "$archive" \
    "https://github.com/railwayapp/nixpacks/releases/download/v$nixpacks_version/nixpacks-v$nixpacks_version-x86_64-unknown-linux-musl.tar.gz"
  echo "$nixpacks_sha256  $archive" | sha256sum --check --quiet
  tar -xzf "$archive" -C "$bin" nixpacks
  rm -f "$archive"
}

[[ $# == 1 ]] || usage
for file in control-plane.env agent.env; do
  [[ -f "$file" ]] || { echo "Missing $file; run 'make setup-local' first." >&2; exit 1; }
done
mkdir -p "$bin"

case $1 in
  up)
    compose up -d --wait
    compose cp step-ca:/home/step/certs/root_ca.crt .vira-local/step-root-ca.crt
    ;;
  control-plane)
    go build -o "$bin/control-plane" ./cmd/control-plane
    exec "$bin/control-plane"
    ;;
  agent)
    [[ -f .vira-local/tls/ca.crt ]] || { echo "Start the control plane first." >&2; exit 1; }
    [[ -z $(env_value agent.env BUILD_REGISTRY) ]] || install_nixpacks
    go build -o "$bin/agent" ./cmd/agent
    endpoint=${WG_ENDPOINT_IP:-$(env_value agent.env WG_ENDPOINT_IP)}
    if [[ -z $endpoint ]]; then
      endpoint=$(ip -4 route get 1.1.1.1 | sed -n 's/.* src \([0-9.]*\).*/\1/p')
    fi
    [[ -n $endpoint ]] || { echo "Set WG_ENDPOINT_IP in agent.env." >&2; exit 1; }
    # An unprivileged run leaves a lock that the root agent cannot open (fs.protected_regular).
    lock=/run/lock/vira-infra-mesh.lock
    if [[ -f $lock && -O $lock ]]; then
      flock -n "$lock" rm "$lock" || { echo "Stop the agent running as $(id -un) first." >&2; exit 1; }
    fi
    # WireGuard, iptables and the DNS port require root. SUDO can be overridden, e.g. SUDO='sudo -A'.
    read -ra sudo_command <<<"${SUDO:-sudo}"
    exec "${sudo_command[@]}" env PATH="$bin:$PATH" WG_ENDPOINT_IP="$endpoint" "$bin/agent"
    ;;
  down)
    compose down
    ;;
  *) usage ;;
esac
