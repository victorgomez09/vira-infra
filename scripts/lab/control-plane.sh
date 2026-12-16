#!/usr/bin/env bash
set -euo pipefail

root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)"

usage() {
  echo "Uso: $0 init <ip-wireguard-control-plane> | run <directorio-laboratorio>" >&2
  exit 2
}

need() {
  command -v "$1" >/dev/null 2>&1 || { echo "Falta el comando requerido: $1" >&2; exit 1; }
}

[[ $# == 2 ]] || usage
need python3

case "$1" in
  init)
    need openssl
    ip="$2"
    python3 - "$ip" <<'PY'
import ipaddress
import sys

try:
    ip = ipaddress.ip_address(sys.argv[1])
except ValueError:
    sys.exit("IP invalida")
if ip.version != 4 or ip.is_unspecified or ip.is_multicast:
    sys.exit("El laboratorio requiere una direccion IPv4 unicast")
PY
    umask 077
    lab="$(mktemp -d "${TMPDIR:-/tmp}/vira-lab.XXXXXXXX")"
    printf '%s\n' "vira-lab-v1" > "$lab/.vira-lab"
    printf '%s\n' "$ip" > "$lab/control-plane-ip"
    openssl rand -hex 32 > "$lab/api-token"
    openssl rand -hex 32 > "$lab/join-token"
    openssl rand -hex 32 > "$lab/node-1.token"
    openssl rand -hex 32 > "$lab/node-2.token"
    openssl rand -base64 32 > "$lab/secrets-key"
    mkdir -m 700 "$lab/caddy-data" "$lab/caddy-config"
    cat > "$lab/caddy.json" <<'JSON'
{"admin":{"listen":"127.0.0.1:12019"},"apps":{"http":{"servers":{"ingress":{"@id":"vira-ingress","listen":["127.0.0.1:18443"],"automatic_https":{"disable_redirects":true},"routes":[]}}}}}
JSON
    printf 'Laboratorio creado: %s\n' "$lab"
    printf 'Copia cada archivo node-1.token/node-2.token al nodo correspondiente por un canal seguro.\n'
    printf 'Los archivos contienen credenciales; no los subas al repositorio ni los compartas en chats.\n'
    ;;
  run)
    need docker
    need go
    need curl
    need flock
    lab="$(cd -- "$2" && pwd -P)"
    [[ -f "$lab/.vira-lab" && "$(<"$lab/.vira-lab")" == "vira-lab-v1" ]] || {
      echo "Directorio de laboratorio invalido: $lab" >&2; exit 1;
    }
    [[ "$lab" != *","* ]] || { echo "La ruta del laboratorio no puede contener comas" >&2; exit 1; }
    exec 9>"$lab/control-plane.lock"
    flock -n 9 || { echo "Este laboratorio ya esta en ejecucion" >&2; exit 1; }
    ip="$(<"$lab/control-plane-ip")"
    python3 - "$ip" <<'PY'
import socket
import sys

listeners = []
try:
    for host, port in [("127.0.0.1", 18080), ("127.0.0.1", 12019),
                       ("127.0.0.1", 18443), (sys.argv[1], 15051)]:
        sock = socket.socket()
        listeners.append(sock)
        try:
            sock.bind((host, port))
        except OSError as exc:
            sys.exit(f"No se puede escuchar en {host}:{port}: {exc}")
finally:
    for sock in listeners:
        sock.close()
PY
    docker info >/dev/null
    api_token="$(<"$lab/api-token")"
    join_token="$(<"$lab/join-token")"
    node1_token="$(<"$lab/node-1.token")"
    node2_token="$(<"$lab/node-2.token")"
    secrets_key="$(<"$lab/secrets-key")"
    for token in "$api_token" "$join_token" "$node1_token" "$node2_token"; do
      [[ "$token" =~ ^[0-9a-f]{64}$ ]] || { echo "Credencial del laboratorio invalida" >&2; exit 1; }
    done
    (
      cd -- "$root"
      go build -o "$lab/control-plane" ./cmd/control-plane
    )
    caddy_id=""
    control_pid=""
    cleanup() {
      local status=$? failed=0 remaining=""
      trap - EXIT INT TERM
      if [[ -n "$control_pid" ]] && kill -0 "$control_pid" 2>/dev/null; then
        kill -TERM "$control_pid" 2>/dev/null || failed=1
        wait "$control_pid" 2>/dev/null || true
      fi
      if [[ -n "$caddy_id" ]]; then
        if ! remaining="$(docker ps -aq --no-trunc --filter "id=$caddy_id")"; then
          echo "No se pudo consultar el Caddy del laboratorio: $caddy_id" >&2
          failed=1
        elif [[ -n "$remaining" ]] && ! docker stop --time 5 "$caddy_id" >/dev/null; then
          echo "No se pudo detener el Caddy del laboratorio: $caddy_id" >&2
          failed=1
        fi
        if [[ -f "$lab/caddy-container-id" && "$(<"$lab/caddy-container-id")" == "$caddy_id" ]]; then
          rm -- "$lab/caddy-container-id" || failed=1
        fi
      fi
      if (( failed )); then
        echo "La limpieza del laboratorio no se completo" >&2
        (( status != 0 )) || status=1
      fi
      exit "$status"
    }
    trap cleanup EXIT
    trap 'exit 130' INT
    trap 'exit 143' TERM
    caddy_id="$(docker run -d --rm --network host --user "$(id -u):$(id -g)" \
      --label "vira.lab=true" \
      --mount "type=bind,src=$lab/caddy.json,dst=/etc/caddy/caddy.json,readonly" \
      --mount "type=bind,src=$lab/caddy-data,dst=/data" \
      --mount "type=bind,src=$lab/caddy-config,dst=/config" \
      caddy:2 caddy run --config /etc/caddy/caddy.json)"
    printf '%s\n' "$caddy_id" > "$lab/caddy-container-id"
    ready=0
    for _ in {1..30}; do
      if ! running="$(docker inspect --format '{{.State.Running}}' "$caddy_id")" || [[ "$running" != "true" ]]; then
        echo "Caddy se detuvo durante el arranque" >&2
        docker logs "$caddy_id" >&2 || true
        exit 1
      fi
      if curl -fs --max-time 1 http://127.0.0.1:12019/id/vira-ingress/routes >/dev/null; then
        ready=1
        break
      fi
      sleep 1
    done
    (( ready )) || { echo "Caddy no esta listo" >&2; exit 1; }
    export API_TOKEN="$api_token" JOIN_TOKEN="$join_token" APP_SECRETS_KEY="$secrets_key"
    export NODE_TOKENS="{\"node-1\":\"$node1_token\",\"node-2\":\"$node2_token\"}"
    export SQLITE_PATH="$lab/cluster.db" HTTP_ADDR="127.0.0.1:18080" GRPC_ADDR="$ip:15051"
    export ROUTE_PROXY=caddy PROXY_API_URL="http://127.0.0.1:12019" CADDY_SERVER_ID=vira-ingress
    "$lab/control-plane" &
    control_pid=$!
    ready=0
    for _ in {1..30}; do
      kill -0 "$control_pid" 2>/dev/null || { echo "El control plane se detuvo durante el arranque" >&2; exit 1; }
      if curl -fs --max-time 1 http://127.0.0.1:18080/healthz >/dev/null; then
        ready=1
        break
      fi
      sleep 1
    done
    (( ready )) || { echo "El control plane no esta listo" >&2; exit 1; }
    printf 'Laboratorio listo: %s\n' "$lab"
    printf 'REST: 127.0.0.1:18080; gRPC: %s:15051; HTTPS: 127.0.0.1:18443\n' "$ip"
    printf 'Deja esta terminal abierta; Ctrl+C detiene este control plane y su Caddy.\n'
    wait "$control_pid"
    control_pid=""
    ;;
  *) usage ;;
esac
