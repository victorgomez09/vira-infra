#!/usr/bin/env bash
set -euo pipefail

root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)"

if [[ $# != 5 ]]; then
  echo "Uso: VIRA_LAB_ISOLATED_DOCKER=1 $0 <node-1|node-2> <ip-control-plane> <ip-nodo> <archivo-token> <directorio-nuevo>" >&2
  exit 2
fi
[[ "${VIRA_LAB_ISOLATED_DOCKER:-}" == 1 ]] || {
  echo "Usa un Docker exclusivo para el laboratorio y confirma con VIRA_LAB_ISOLATED_DOCKER=1." >&2
  exit 1
}
for cmd in docker go python3 flock; do
  command -v "$cmd" >/dev/null 2>&1 || { echo "Falta el comando requerido: $cmd" >&2; exit 1; }
done
node="$1"
control_ip="$2"
node_ip="$3"
token_file="$4"
data_dir="$5"
[[ "$node" == node-1 || "$node" == node-2 ]] || { echo "Nodo invalido" >&2; exit 1; }
python3 - "$control_ip" "$node_ip" "$token_file" <<'PY'
import ipaddress
import os
import socket
import stat
import sys

for value in sys.argv[1:3]:
    try:
        ip = ipaddress.ip_address(value)
    except ValueError:
        sys.exit("IP invalida")
    if ip.version != 4 or ip.is_unspecified or ip.is_multicast:
        sys.exit("El laboratorio requiere direcciones IPv4 unicast")
try:
    sock = socket.socket()
    sock.bind((sys.argv[2], 0))
    sock.close()
except OSError as exc:
    sys.exit(f"La IP del nodo no esta disponible: {exc}")
try:
    info = os.stat(sys.argv[3])
except OSError as exc:
    sys.exit(f"No se puede leer el archivo de token: {exc}")
if not stat.S_ISREG(info.st_mode) or info.st_mode & 0o077:
    sys.exit("El archivo de token debe ser regular y tener permisos 0600 o mas restrictivos")
PY
token="$(<"$token_file")"
[[ "$token" =~ ^[0-9a-f]{64}$ ]] || { echo "Token del laboratorio invalido" >&2; exit 1; }
docker info >/dev/null
managed="$(docker ps -aq --filter label=paas.managed=true)"
if [[ -n "$managed" ]]; then
  echo "Hay contenedores gestionados en este Docker. No se arrancara el agente ni se detendra ninguno." >&2
  exit 1
fi
umask 077
if [[ ! -e "$data_dir" ]]; then
  mkdir -m 700 -- "$data_dir"
  printf '%s\n' "vira-lab-node-v1" > "$data_dir/.vira-lab-node"
  printf '%s' "$node" > "$data_dir/node_id"
else
  [[ -f "$data_dir/.vira-lab-node" && "$(<"$data_dir/.vira-lab-node")" == "vira-lab-node-v1" &&
     -f "$data_dir/node_id" && "$(<"$data_dir/node_id")" == "$node" ]] || {
    echo "Usa un directorio nuevo o el directorio de este nodo de laboratorio" >&2; exit 1;
  }
fi
data_dir="$(cd -- "$data_dir" && pwd -P)"
exec 9>"$data_dir/agent.lock"
flock -n 9 || { echo "Este agente ya esta en ejecucion" >&2; exit 1; }
(
  cd -- "$root"
  go build -o "$data_dir/agent" ./cmd/agent
)
export DATA_DIR="$data_dir" CONTROL_PLANE_ADDR="$control_ip:15051" WG_IP="$node_ip"
export JOIN_TOKEN="$token" SELF_FENCING=true
echo "Iniciando $node. Ctrl+C detendra el agente y activara su self-fencing."
exec "$data_dir/agent"
