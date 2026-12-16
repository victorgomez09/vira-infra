#!/usr/bin/env bash
set -euo pipefail

if [[ $# -lt 1 ]]; then
  echo "Uso: $0 <directorio-laboratorio> [--skip-scaling] [--skip-failover]" >&2
  exit 2
fi
lab="$(cd -- "$1" && pwd -P)"
shift
skip_scaling=0
skip_failover=0
while (($#)); do
  case "$1" in
    --skip-scaling) skip_scaling=1 ;;
    --skip-failover) skip_failover=1 ;;
    *) echo "Opcion desconocida: $1" >&2; exit 2 ;;
  esac
  shift
done
[[ -f "$lab/.vira-lab" && "$(<"$lab/.vira-lab")" == "vira-lab-v1" ]] || {
  echo "Directorio de laboratorio invalido" >&2; exit 1;
}
command -v python3 >/dev/null 2>&1 || { echo "Falta python3" >&2; exit 1; }
python3 - "$lab" "$skip_scaling" "$skip_failover" <<'PY'
import base64
import http.client
import json
import os
import secrets
import socket
import ssl
import sys
import threading
import time
import urllib.error
import urllib.request

lab, skip_scaling, skip_failover = sys.argv[1:]
skip_scaling = skip_scaling == "1"
skip_failover = skip_failover == "1"
terminal = None
if not skip_failover:
    try:
        terminal = open("/dev/tty", encoding="utf-8")
    except OSError:
        sys.exit("El failover requiere una terminal interactiva; usa --skip-failover para omitirlo.")
with open(os.path.join(lab, "api-token"), encoding="ascii") as f:
    token = f.read().strip()
if len(token) != 64 or any(c not in "0123456789abcdef" for c in token):
    sys.exit("Token de API invalido")

base = "http://127.0.0.1:18080/api/v1"
suffix = secrets.token_hex(6)
slug = "lab-" + suffix
domain = slug + ".localhost"
marker = "vira-lab-fixture-" + suffix
ca_file = os.path.join(lab, "caddy-data", "caddy", "pki", "authorities", "local", "root.crt")
config = ("server {\n  listen 80;\n  location / {\n"
          "    default_type text/plain;\n    return 200 '" + marker + "';\n  }\n}\n")
app_id = None


def api(method, path, body=None, expected=(200,)):
    data = None if body is None else json.dumps(body).encode()
    request = urllib.request.Request(base + path, data=data, method=method,
                                     headers={"Authorization": "Bearer " + token,
                                              "Content-Type": "application/json"})
    try:
        with urllib.request.urlopen(request, timeout=5) as response:
            status, data = response.status, response.read()
    except urllib.error.HTTPError as exc:
        status, data = exc.code, exc.read()
    if status not in expected:
        raise RuntimeError(f"{method} {path}: HTTP {status}, se esperaba {expected}")
    return status, json.loads(data) if data else None


def wait(label, seconds, check, interval=3):
    print(label, flush=True)
    deadline = time.monotonic() + seconds
    last = "sin resultado"
    while time.monotonic() < deadline:
        ok, last = check()
        if ok:
            print("  OK", flush=True)
            return
        time.sleep(interval)
    raise RuntimeError(f"{label}: tiempo agotado; ultimo estado: {last}")


def nodes():
    return {n["node_id"]: n for n in api("GET", "/nodes")[1]}


def app():
    return api("GET", "/apps/" + app_id)[1]


def observed(a):
    grouped = {}
    for replica in a["replicas"]:
        node = replica["node_id"]
        if node not in grouped:
            grouped[node] = {
                p["placement_id"]: p
                for p in api("GET", "/nodes/" + node + "/placements")[1]["placements"]
            }
    return [grouped[r["node_id"]].get(r["placement_id"]) for r in a["replicas"]]


def ready(version, count, spread=False):
    a = app()
    replicas = a["replicas"]
    if len(replicas) != count:
        return False, f"{len(replicas)}/{count} replicas, deseadas={a['autoscaling']['desired_replicas']}"
    if spread and {r["node_id"] for r in replicas} != {"node-1", "node-2"}:
        return False, "las replicas aun no estan distribuidas entre los dos nodos"
    states = observed(a)
    for p in states:
        if p is None:
            return False, "placement todavia no observado"
        spec, status = p.get("spec") or {}, p.get("status") or {}
        if (spec.get("config_version") != version or
                status.get("observed_config_version") != version or
                status.get("state") != "running" or status.get("health_status") != "healthy" or
                status.get("rollout_in_progress") or not spec.get("route_managed")):
            return False, f"placement {p['placement_id']}: spec={spec.get('config_version')}, estado={status}"
    return True, "replicas listas"


class LocalHTTPS(http.client.HTTPSConnection):
    def connect(self):
        raw = socket.create_connection(("127.0.0.1", 18443), timeout=self.timeout)
        try:
            self.sock = self._context.wrap_socket(raw, server_hostname=self.host)
        except Exception:
            raw.close()
            raise


def https_check():
    if not os.path.isfile(ca_file):
        return False, "Caddy aun no ha generado su CA local"
    try:
        context = ssl.create_default_context(cafile=ca_file)
        conn = LocalHTTPS(domain, 18443, timeout=5, context=context)
        try:
            conn.request("GET", "/")
            response = conn.getresponse()
            body = response.read().decode()
            if response.status != 200 or body != marker:
                return False, f"HTTPS devolvio {response.status} con contenido inesperado"
        finally:
            conn.close()
    except (OSError, ssl.SSLError, http.client.HTTPException) as exc:
        return False, str(exc)
    return True, "HTTPS y certificado correctos"


def assert_secret_hidden(a):
    refs = a.get("secrets") or []
    if refs != [{"filename": "default.conf", "mount_path": "/etc/nginx/conf.d/default.conf"}]:
        raise RuntimeError("REST no devolvio las referencias de secreto esperadas")
    serialized = json.dumps(a)
    if marker in serialized or base64.b64encode(config.encode()).decode() in serialized:
        raise RuntimeError("REST expuso el contenido del secreto")
    for p in observed(a):
        if p is not None:
            serialized = json.dumps(p)
            if marker in serialized or base64.b64encode(config.encode()).decode() in serialized:
                raise RuntimeError("REST de placements expuso el contenido del secreto")


def update(body):
    result = api("PUT", "/apps/" + app_id, body)[1]
    return result["config_version"]


rollout_conflict = False


def rollout(version):
    global rollout_conflict
    a = app()
    states = observed(a)
    pending = 0
    for p in states:
        if p is None:
            continue
        spec, status = p.get("spec") or {}, p.get("status") or {}
        if (spec.get("config_version") == version and
                (status.get("observed_config_version") != version or status.get("rollout_in_progress"))):
            pending += 1
    if pending > 1:
        if rollout_conflict:
            raise RuntimeError("Se observaron varias replicas en actualizacion simultanea")
        rollout_conflict = True
        return False, "comprobando posibles lecturas concurrentes"
    rollout_conflict = False
    return ready(version, 2, True)


class Load:
    def __init__(self):
        self.stop = threading.Event()
        self.lock = threading.Lock()
        self.successes = 0
        self.errors = 0
        self.first_error = None
        self.threads = []

    def worker(self):
        context = ssl.create_default_context(cafile=ca_file)
        conn = None
        while not self.stop.is_set():
            try:
                if conn is None:
                    conn = LocalHTTPS(domain, 18443, timeout=5, context=context)
                conn.request("GET", "/")
                response = conn.getresponse()
                body = response.read()
                if response.status != 200 or body.decode() != marker:
                    raise RuntimeError(f"respuesta HTTPS inesperada: {response.status}")
                with self.lock:
                    self.successes += 1
            except (OSError, ssl.SSLError, http.client.HTTPException, RuntimeError) as exc:
                with self.lock:
                    self.errors += 1
                    if self.first_error is None:
                        self.first_error = str(exc)
                if conn is not None:
                    conn.close()
                conn = None
                self.stop.wait(0.2)
        if conn is not None:
            conn.close()

    def start(self):
        for _ in range(16):
            thread = threading.Thread(target=self.worker)
            thread.start()
            self.threads.append(thread)

    def finish(self):
        self.stop.set()
        for thread in self.threads:
            thread.join()
        print(f"Carga: {self.successes} respuestas correctas, {self.errors} errores.", flush=True)
        if self.first_error:
            print(f"Primer error HTTPS durante la carga: {self.first_error}", file=sys.stderr)


try:
    print(f"Aplicacion de prueba: {slug}; dominio: {domain}", flush=True)
    if skip_scaling:
        print("AVISO: autoescalado omitido.", flush=True)
    if skip_failover:
        print("AVISO: failover y reconexion omitidos.", flush=True)
    wait("Esperando node-1 y node-2 online", 180,
         lambda: (all(nodes().get(n, {}).get("status") == "online" for n in ("node-1", "node-2")),
                  "faltan nodos online"))
    body = {
        "slug": slug, "image": "nginx:1.27-alpine", "internal_port": 80,
        "health_path": "/", "cpu_millicores": 250, "memory_bytes": 134217728,
        "domain": domain,
        "autoscaling": {"min_replicas": 2, "max_replicas": 4, "target_cpu_percent": 70},
    }
    create = dict(body)
    create["secrets"] = [{"filename": "default.conf",
                           "mount_path": "/etc/nginx/conf.d/default.conf",
                           "content_base64": base64.b64encode(config.encode()).decode()}]
    created = api("POST", "/apps", create, (201,))[1]
    app_id = created["app_id"]
    print(f"ID de la aplicacion: {app_id}", flush=True)
    wait("Esperando dos replicas sanas y distribuidas", 240, lambda: ready(1, 2, True))
    assert_secret_hidden(app())
    wait("Comprobando HTTPS, CA local y contenido del secreto ficticio", 120, https_check)
    body["image"] = "nginx:1.28-alpine"
    version = update(body)
    if version != 2:
        raise RuntimeError(f"Version inesperada tras actualizacion: {version}")
    wait("Observando el rolling update secuencial de las dos replicas", 360,
         lambda: rollout(version), interval=1)
    wait("Comprobando HTTPS despues del rolling update", 90, https_check)
    assert_secret_hidden(app())

    if not skip_scaling:
        body["autoscaling"]["target_cpu_percent"] = 10
        version = update(body)
        wait("Aplicando politica de autoescalado", 360, lambda: ready(version, 2, True))
        wait("Comprobando HTTPS antes de generar carga", 90, https_check)
        load = Load()
        load.start()
        try:
            def scaled_up():
                a = app()
                desired = a["autoscaling"]["desired_replicas"]
                if desired < 3:
                    return False, f"replicas deseadas: {desired}; carga o capacidad insuficientes"
                return ready(version, desired)

            wait("Generando carga y esperando subida a al menos 3 replicas", 240, scaled_up)
        finally:
            load.finish()
        if not load.successes or load.errors:
            raise RuntimeError("La carga HTTPS produjo errores o no recibio respuestas")
        wait("Esperando bajada a 2 replicas tras el cooldown", 420,
             lambda: (ready(version, 2)[0] and app()["autoscaling"]["desired_replicas"] == 2,
                      "aun no hay 2 replicas sanas y deseadas"))
        wait("Comprobando HTTPS despues del autoescalado", 90, https_check)

    if not skip_failover:
        before = app()
        victim = before["replicas"][0]["node_id"]
        survivor = "node-2" if victim == "node-1" else "node-1"
        ids = {r["placement_id"] for r in before["replicas"] if r["node_id"] == victim}
        print(f"\nDeten el agente {victim} con Ctrl+C en su terminal, sin detener {survivor}.", flush=True)
        print("Cuando haya terminado, escribe STOPPED: ", end="", flush=True)
        if terminal.readline().strip() != "STOPPED":
            raise RuntimeError("Failover cancelado; la aplicacion se conserva")
        wait("Esperando nodo offline", 90,
             lambda: (nodes().get(victim, {}).get("status") == "offline", "nodo aun online"))

        def relocated():
            a = app()
            moved = {r["placement_id"] for r in a["replicas"] if r["node_id"] == survivor}
            if not ids.issubset(moved):
                return False, "las replicas del nodo detenido aun no se han reasignado"
            return ready(version, 2)

        wait("Esperando reasignacion y replicas sanas en el nodo superviviente", 240, relocated)
        wait("Comprobando HTTPS tras el failover", 90, https_check)
        print(f"\nReinicia {victim} con el mismo comando y directorio de datos.", flush=True)
        print("Cuando este iniciado, escribe STARTED: ", end="", flush=True)
        if terminal.readline().strip() != "STARTED":
            raise RuntimeError("Reconexion cancelada; la aplicacion se conserva")
        wait("Esperando reconexion del nodo", 180,
             lambda: (nodes().get(victim, {}).get("status") == "online", "nodo aun offline"))
        wait("Comprobando replicas despues de la reconexion", 120, lambda: ready(version, 2))
        wait("Comprobando HTTPS despues de la reconexion", 90, https_check)

    api("DELETE", "/apps/" + app_id, expected=(202, 204))
    wait("Esperando borrado asincrono de la aplicacion", 120,
         lambda: (api("GET", "/apps/" + app_id, expected=(200, 404))[0] == 404,
                  "drenaje o borrado pendientes"))
    print("Ejercicio completado. La aplicacion del laboratorio se ha eliminado.", flush=True)
except (RuntimeError, OSError, urllib.error.URLError, ValueError, KeyError, EOFError, KeyboardInterrupt) as exc:
    print(f"ERROR: {exc}", file=sys.stderr)
    if app_id:
        print(f"Se conserva la aplicacion {app_id} ({slug}) para diagnostico; no se ha borrado.", file=sys.stderr)
    else:
        print(f"Busca {slug} en la API si la creacion llego al servidor antes del error.", file=sys.stderr)
    sys.exit(130 if isinstance(exc, KeyboardInterrupt) else 1)
PY
