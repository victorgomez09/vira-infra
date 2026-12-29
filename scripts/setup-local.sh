#!/usr/bin/env bash
set -euo pipefail

root=$(cd -- "$(dirname -- "$0")/.." && pwd)
for path in control-plane.env agent.env .vira-local; do
  if [[ -e "$path" || -L "$path" ]]; then
    echo "Refusing to overwrite $path; move it aside before initializing a new lab." >&2
    exit 1
  fi
done
if ! command -v openssl >/dev/null || [[ ! -r /proc/sys/kernel/random/uuid ]]; then
  echo "Local setup requires openssl and /proc/sys/kernel/random/uuid." >&2
  exit 1
fi

umask 077
api_token=$(openssl rand -hex 32)
join_token=$(openssl rand -hex 32)
node_token=$(openssl rand -hex 32)
secrets_key=$(openssl rand -base64 32)
traefik_token=$(openssl rand -hex 32)
node_id=$(cat /proc/sys/kernel/random/uuid)
control=$(< "$root/control-plane.env.example")
agent=$(< "$root/agent.env.example")
control=${control//__API_TOKEN__/$api_token}
control=${control//__JOIN_TOKEN__/$join_token}
control=${control//__APP_SECRETS_KEY__/$secrets_key}
control=${control//__NODE_ID__/$node_id}
control=${control//__NODE_TOKEN__/$node_token}
control=${control//__TRAEFIK_TOKEN__/$traefik_token}
agent=${agent//__NODE_TOKEN__/$node_token}
agent=${agent//__SHARED_STORAGE_ROOT__/$root/.vira-local/shared-storage}

mkdir -m 700 .vira-local
mkdir -m 700 .vira-local/agent
mkdir .vira-local/shared-storage
printf '%s' "$node_id" > .vira-local/agent/node_id
printf '%s\n' "$control" > control-plane.env
printf '%s\n' "$agent" > agent.env
echo "Created private local configuration for control plane and agent."
