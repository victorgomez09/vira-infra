# Roadmap: Orquestador Ligero de Contenedores en Rust

Este roadmap cubre la construcción desde cero de un orquestador estilo Docker Swarm / Mini-Kubernetes en Rust, delegando la ejecución de contenedores a Docker/Podman y preparando la base para integrarse con un proxy reverso propio y nodos ARM64 (Raspberry Pi).

---

## Fase 1: Cimientos y Conexión con el Motor de Contenedores (Docker / Podman)
**Objetivo:** Lograr que un binario en Rust se comunique con el daemon local de Docker/Podman y controle el ciclo de vida básico de un contenedor.

- [X] **Inicialización del proyecto**
  - [X] Configurar dependencias base en `Cargo.toml`: `tokio` (runtime asíncrono), `bollard` (API Docker), `serde` / `serde_json` (serialización), `tracing` / `tracing-subscriber` (logs estructurados), `anyhow` / `thiserror` (manejo de errores).
- [X] **Abstracción del Runtime de Contenedores (`runtime/docker.rs`)**
  - [X] Implementar conexión automática al socket de Docker (`/var/run/docker.sock`) o Podman (`/run/user/1000/podman/podman.sock`).
  - [X] Crear método `pull_image(image: &str)` con manejo de progreso y errores de red.
  - [X] Crear método `create_and_start_container(spec: &ContainerSpec)` que devuelva el `ContainerId`.
  - [X] Configurar asignación dinámica de puertos del host (`0.0.0.0:0 -> puerto_contenedor`) para evitar colisiones entre réplicas.
  - [X] Configurar límites de recursos en `HostConfig` (`memory` en bytes y `nano_cpus` para limitar CPU vía cgroups).
  - [X] Añadir etiquetas (*labels*) identificativas a cada contenedor gestionado (ej. `orchestrator.managed=true`, `orchestrator.app_id=...`, `orchestrator.version=...`).
- [X] **Operaciones de limpieza e inspección**
  - [X] Implementar `list_managed_containers()` filtrando únicamente por el label `orchestrator.managed=true`.
  - [X] Implementar `stop_and_remove_container(id: &str, timeout_secs: i64)` asegurando una parada limpia (`SIGTERM` antes de `SIGKILL`).

---

## Fase 2: Estado Deseado y Bucle de Reconciliación (El Núcleo)
**Objetivo:** Implementar la lógica declarativa (como Kubernetes): el sistema lee lo que *debería* existir y corrige automáticamente lo que *realmente* existe.

- [X] **Persistencia del Estado Deseado (`db/sqlite.rs`)**
  - [X] Configurar `rusqlite` con SQLite en modo WAL (`PRAGMA journal_mode=WAL;`) para lecturas/escrituras concurrentes sin bloqueos.
  - [X] Crear migración para la tabla `apps`: `id`, `name`, `image`, `replicas`, `port`, `cpu_limit`, `memory_limit`, `config_version`, `created_at`.
  - [X] Crear migración para la tabla `instances` (estado observado): `container_id`, `app_id`, `host_port`, `status`, `config_version`, `last_seen`.
- [ ] **El Bucle de Reconciliación (`engine/reconciler.rs`)**
  - [X] Crear un worker en segundo plano con `tokio::time::interval(Duration::from_secs(5))`.
  - [X] En cada ciclo, leer todas las `apps` de SQLite (Estado Deseado) y consultar `list_managed_containers()` en Docker (Estado Actual).
  - [ ] **Lógica de Scale-Up:** Si `contenedores_activos < app.replicas`, calcular la diferencia y lanzar los contenedores faltantes.
  - [ ] **Lógica de Scale-Down:** Si `contenedores_activos > app.replicas`, seleccionar los sobrantes y detenerlos limpiamente.
  - [ ] **Auto-reparación (Self-Healing):** Detectar contenedores en estado `exited`, `dead` o `oom_killed`, eliminarlos y reemplazarlos por una nueva instancia.
  - [ ] **Protección contra bucles infinitos (Backoff):** Implementar un contador de reinicios fallidos (*CrashLoopBackOff* sencillo) para esperar 10s, 30s, 60s si una imagen falla al arrancar inmediatamente.

---

## Fase 3: Gestión de Variables de Entorno y Secretos Cifrados
**Objetivo:** Replicar `ConfigMaps` y `Secrets` de Kubernetes con cifrado en reposo, inyección en memoria y actualizaciones sin caída de servicio (*Zero-Downtime*).

- [ ] **Almacenamiento Cifrado (`security/crypto.rs`)**
  - [ ] Cargar una `MASTER_KEY` de 32 bytes al arrancar el binario desde variable de entorno o archivo con permisos `0600`.
  - [ ] Implementar funciones `encrypt(plain: &str) -> Vec<u8>` y `decrypt(cipher: &[u8]) -> String` usando `aes-gcm` o `chacha20poly1305` con *nonces* aleatorios por cada registro.
  - [ ] Crear tabla `env_vars` en SQLite: `id`, `app_id`, `key`, `value_encrypted`, `is_secret` (booleano).
- [ ] **Inyección Segura en el Contenedor**
  - [ ] Al preparar `ContainerSpec`, descifrar en RAM todas las variables de la app y pasarlas en el vector `Env` (`KEY=VALUE`) de la API de Docker.
  - [ ] **Soporte para Secretos como Archivos:** Para certificados o JSONs largos, escribir el contenido descifrado en `/dev/shm/<app_id>/<filename>` (memoria RAM `tmpfs`, nunca toca disco) y montarlo como volumen `ro` dentro del contenedor.
- [ ] **Rotación de Configuración y Rolling Restart (`engine/rollout.rs`)**
  - [ ] Incrementar `app.config_version` cada vez que se añade, edita o borra una variable de entorno.
  - [ ] En el reconciliador, detectar si algún contenedor corriendo tiene un `label` `orchestrator.version != app.config_version`.
  - [ ] Ejecutar **Rolling Update** instancia por instancia:
    1. Levantar un contenedor nuevo con la `config_version` actualizada.
    2. Esperar a que responda HTTP 200 en su puerto asignado (*Health Check* activo).
    3. Notificar el nuevo endpoint al registro de rutas (preparado para el proxy reverso).
    4. Detener y eliminar el contenedor con la versión antigua.

---

## Fase 4: Health Checks, Observabilidad y Métricas
**Objetivo:** Saber si las aplicaciones realmente funcionan por dentro y recolectar métricas de consumo para preparar el autoescalado.

- [ ] **Health Checks Activos (`engine/health.rs`)**
  - [ ] Añadir campo `health_check_path` (ej. `/health`) a la tabla `apps`.
  - [ ] Implementar un cliente HTTP ligero con `reqwest` (timeout de 2 segundos) que consulte `http://127.0.0.1:<host_port><health_check_path>`.
  - [ ] Marcar un contenedor como `Healthy` solo tras 2 respuestas `2xx` consecutivas, y como `Unhealthy` tras 3 fallos seguidos (disparando su reemplazo).
- [ ] **Recolector de Métricas (`telemetry/metrics.rs`)**
  - [ ] Consultar el endpoint `/containers/{id}/stats?stream=false` vía `bollard` cada 10 segundos.
  - [ ] Calcular el porcentaje real de uso de CPU y memoria RAM de cada contenedor.
  - [ ] Leer métricas globales del host (CPU total, RAM libre, temperatura en Raspberry Pi) usando el crate `sysinfo`.
  - [ ] Guardar los últimos 60 minutos de métricas en una tabla circular en SQLite o en memoria (`VecDeque`).
- [ ] **Streaming de Logs en Tiempo Real (`telemetry/logs.rs`)**
  - [ ] Conectar con el stream `logs` de `bollard` (`stdout` + `stderr`, `follow: true`, `tail: "100"`).
  - [ ] Exponer un canal de difusión (`tokio::sync::broadcast`) para transmitir las líneas de log en vivo hacia la CLI o API.

---

## Fase 5: API de Control, CLI y Autoescalado (HPA)
**Objetivo:** Dotar al orquestador de una interfaz de control, autoescalado automático y soporte multi-nodo.

- [ ] **API REST Interna (`api/server.rs`)**
  - [ ] Levantar servidor HTTP con `axum` protegido por un Bearer Token estático.
  - [ ] Crear endpoints CRUD para `/apps` (crear, listar, escalar manualmente, borrar).
  - [ ] Crear endpoints para `/apps/:id/env` (añadir/actualizar variables y secretos ocultando valores si `is_secret == true`).
  - [ ] Crear endpoint SSE (Server-Sent Events) en `/apps/:id/logs` para ver logs en tiempo real.
- [ ] **Cliente CLI (`cli/main.rs`)**
  - [ ] Usar `clap` para crear comandos rápidos: `paas deploy`, `paas scale`, `paas env set`, `paas logs`, `paas ps`.
- [ ] **Autoescalador Horizontal (`engine/autoscaler.rs`)**
  - [ ] Añadir campos `min_replicas`, `max_replicas` y `target_cpu_percent` a `apps`.
  - [ ] Evaluar cada 30 segundos el promedio de CPU de todas las réplicas sanas de una app.
  - [ ] Si `cpu_promedio > target_cpu_percent` y `replicas < max_replicas`, incrementar `app.replicas` en SQLite (el reconciliador hará el resto).
  - [ ] Implementar un *cooldown* de 3 minutos antes de reducir réplicas (*Scale-Down*) para evitar fluctuaciones bruscas (*flapping*).
- [ ] **Preparación Multi-Nodo y Compilación ARM64**
  - [ ] Separar la comunicación entre el nodo maestro y los nodos trabajadores mediante llamadas HTTP/gRPC sobre una red privada **WireGuard**.
  - [ ] Configurar compilación cruzada con `cross` hacia `aarch64-unknown-linux-musl` para generar binarios estáticos listos para Raspberry Pi.

---

## Fase 6: Integración con el Proxy Reverso Propio (Siguiente Gran Bloque)
**Objetivo:** Conectar el estado vivo de los contenedores con el enrutamiento de tráfico entrante.

- [ ] **Tabla de Rutas Compartida**
  - [ ] Exponer una estructura concurrente `Arc<DashMap<String, Vec<BackendTarget>>>` (mapeando `dominio.com -> [127.0.0.1:32768, 10.0.0.2:32770]`).
  - [ ] Actualizar este mapa automáticamente cada vez que un contenedor pase a estado `Healthy` o entre en proceso de drenaje/apagado.