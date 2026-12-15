# Roadmap de Implementación: `worker-agent` en Go

Este documento detalla los pasos para construir el agente de nodo (`cmd/worker-agent` e `internal/agent/`), encargado de ejecutar contenedores, monitorear salud y métricas, gestionar secretos en RAM y sincronizarse por gRPC con el Control Plane.

---

# WORKER AGENT
## Fase 1: Gestión de Secretos en RAM (`internal/agent/secrets`)
- [X] Crear estructura `SecretManager` con directorio raíz `/dev/shm/paas` (`tmpfs` en memoria RAM, sin escritura en disco).
- [X] Implementar método `Prepare(placementID string, version uint32, files []*pb.SecretFile) ([]VolumeBinding, error)`:
  - [X] Crear carpeta `/dev/shm/paas/<placement_id>-v<version>` con permisos `0700`.
  - [X] Escribir cada archivo secreto con permisos estrictos de solo lectura (`0400`).
  - [X] Devolver la lista de mapeos `(host_path -> container_path)` listos para montar en Docker como `:ro`.
- [X] Implementar método `Cleanup(placementID string, keepVersion uint32) error`:
  - [X] Eliminar directorios de versiones anteriores cuando un contenedor completa un Rolling Update.
  - [X] Eliminar todos los directorios asociados a un `placement_id` cuando se borra la réplica.

---

## Fase 2: Runtime de Contenedores (`internal/agent/runtime`)
- [X] Crear estructura `DockerRuntime` conectada al daemon local (`client.NewClientWithOpts(client.FromEnv, client.WithAPIVersionNegotiation())`).
- [X] Implementar `EnsureImage(ctx context.Context, imageRef string) error`:
  - [X] Inspeccionar si la imagen existe localmente (`ImageInspect`).
  - [X] Si falta o termina en `:latest`, ejecutar `ImagePull` y consumir el `io.ReadCloser` hasta `EOF` para garantizar la descarga completa.
- [X] Implementar `RunContainer(ctx context.Context, placement *pb.Placement, secretMounts []VolumeBinding) (containerID string, hostPort uint32, err error)`:
  - [X] Asignar nombre determinista `paas-<app_slug>-<placement_id>-v<config_version>`.
  - [X] Inyectar etiquetas de control: `paas.managed=true`, `paas.placement.id`, `paas.app.id`, `paas.config.version`.
  - [X] Configurar puerto expuesto (`internal_port/tcp`) con binding dinámico en el host (`0.0.0.0:0`).
  - [X] Configurar límites cgroups: `NanoCPUs` (`cpu_millicores * 1_000_000`), `Memory`, `MemorySwap = Memory` (sin swap) y `PidsLimit: 256`.
  - [X] Configurar rotación de logs `json-file` (`max-size: 10m`, `max-file: 3`).
  - [X] Montar volúmenes persistentes y secretos en modo solo lectura (`:ro`).
  - [X] Arrancar el contenedor (`ContainerStart`) e inspeccionarlo (`ContainerInspect`) para extraer el puerto efímero asignado por el kernel.
- [X] Implementar `ListManaged(ctx context.Context) ([]ManagedContainer, error)` filtrando por `label=paas.managed=true`.
- [X] Implementar `StopAndRemove(ctx context.Context, containerID string) error` con timeout de drenado limpio (ej. 5s antes de `SIGKILL`).
- [X] Implementar `GetContainerStats(ctx context.Context, containerID string) (cpuPercent float32, memoryMB uint64, err error)` usando `ContainerStatsOneShot`.
- [X] Implementar `StreamLogs(ctx context.Context, containerID string, out chan<- *pb.LogChunk) error` leyendo `ContainerLogs` con `Follow: true` y demultiplexando `stdout` y `stderr`.

---

## Fase 3: Sondeos de Salud Locales (`internal/agent/health`)
- [X] Crear estructura `HealthProber` con mapa concurrente (`sync.RWMutex`) de `placement_id -> HealthRecord`.
- [X] Implementar bucle de sondeo cada 5 segundos para todos los contenedores activos en estado `running`:
  - [X] Ejecutar petición `GET http://127.0.0.1:<host_port><health_path>` con `http.Client` (timeout `2s`).
  - [X] Inicializar contenedores nuevos en estado `"starting"`.
  - [X] Transicionar a `"healthy"` tras **2 respuestas HTTP 2xx consecutivas**.
  - [X] Transicionar a `"unhealthy"` tras **3 fallos consecutivos** (timeout, error de conexión o status >= 500).
- [X] Exponer método `GetStatus(placementID string) string` y `Remove(placementID string)` para el reconciliador.

---

## Fase 4: Telemetría del Servidor (`internal/agent/telemetry`)
- [X] Implementar `CollectNodeMetrics(ctx context.Context) (*pb.NodeMetrics, error)`:
  - [X] Obtener núcleos lógicos y porcentaje de CPU global (`gopsutil/v4/cpu`).
  - [X] Obtener RAM total y RAM disponible real (`mem.VirtualMemory().Available`, no `Free`).
  - [X] Obtener disco total y libre en `/` (`disk.Usage("/")`).
  - [X] Obtener uptime del sistema (`host.Uptime()`).
  - [X] Leer temperatura del SoC en `/sys/class/thermal/thermal_zone0/temp` y dividir entre `1000.0` (devolver `0.0` si no existe el sensor).

---

## Fase 5: Bucle de Reconciliación Local (`internal/agent/reconciler`)
- [X] Crear estructura `Reconciler` que mantenga:
  - [X] Último `DesiredStateUpdate` recibido (`sync.RWMutex`).
  - [X] Mapa de fallos y tiempos de espera para *Exponential Backoff* (`2s -> 4s -> 8s -> max 60s`).
- [X] Implementar `ReconcileOnce(ctx context.Context)` disparado cada 3 segundos y al recibir cambios desde gRPC:
  - [X] **Limpieza de huérfanos:** Detener y borrar cualquier contenedor con `paas.managed=true` cuyo `placement_id` ya no exista en la lista deseada, limpiando sus secretos en `/dev/shm`.
  - [X] **Creación de faltantes:** Si un `Placement` deseado no tiene contenedor en Docker, comprobar el *backoff*, descargar imagen, preparar secretos y arrancarlo.
  - [X] **Auto-reparación (Self-Healing):** Si un contenedor está en estado `exited` o `dead`, eliminarlo y recrearlo respetando el *backoff*.
  - [X] **Rolling Update sin caída (`observed_config_version != spec.config_version`):**
    - [X] Levantar la nueva versión (`v_new`) en paralelo manteniendo viva `v_old`.
    - [X] Esperar a que `HealthProber` reporte `"healthy"` para `v_new`.
    - [X] Esperar 3 segundos de gracia para que el proxy actualice rutas, detener `v_old` y limpiar sus secretos antiguos.
- [X] Implementar `BuildObservedPlacements(ctx context.Context) []*pb.Placement` combinando estado de Docker, métricas puntualizadas y resultado de `HealthProber`.

---

## Fase 6: Punto de Entrada y Túnel gRPC (`cmd/worker-agent/main.go`)
- [X] Cargar configuración desde variables de entorno (`CONTROL_PLANE_ADDR`, `JOIN_TOKEN`, `WG_IP`, `DATA_DIR`).
- [X] Implementar persistencia de `NODE_ID`: leer UUID desde `<DATA_DIR>/node_id` o generar uno nuevo en el primer arranque.
- [X] Arrancar `HealthProber` y `Reconciler` en goroutines independientes antes de conectar a la red (permite recuperación autónoma si el Control Plane está caído).
- [X] Implementar bucle principal de conexión gRPC (`connectAndSync`):
  - [X] Conectar con `grpc.NewClient` hacia `CONTROL_PLANE_ADDR` y abrir stream `StreamSync(ctx)`.
  - [X] Enviar inmediatamente el mensaje `Handshake` (`node_id`, `join_token`, `hostname`, `wg_ip`, `runtime.GOARCH`).
  - [X] **Goroutine emisora:** Multiplexar envío de `Heartbeat` cada 5 segundos (`time.NewTicker`) y líneas de `LogChunk` desde un canal bufferizado.
  - [X] **Goroutine receptora:** Escuchar mensajes `ControlToAgent`:
    - [X] Si llega `DesiredStateUpdate`, actualizar el estado deseado en el `Reconciler` y disparar reconciliación inmediata.
    - [X] Si llega `LogStreamCommand`, iniciar o cancelar con `context.WithCancel` la goroutine de `StreamLogs` para ese `placement_id`.
  - [X] **Reconexión automática:** Si el stream se corta, cancelar las goroutines de red, esperar con backoff y volver a conectar sin interrumpir los contenedores en ejecución.

---

## Pruebas
- Monitorizar con ```watch -n 2 "ps -o pid,rss,vsz,%cpu,comm -p PID"```


# CONTROL PLANE

## Fase 1: Almacenamiento SQLite WAL y Migraciones (`database/migrations` + `internal/master/store`)
- [ ] Configurar conexión SQLite en `config/database.go` con `SetMaxOpenConns(1)` para serializar escrituras y evitar bloqueos `SQLITE_BUSY` entre HTTP y heartbeats gRPC.
- [ ] Aplicar pragmas de resiliencia al abrir la base de datos: `PRAGMA journal_mode=WAL;`, `PRAGMA synchronous=NORMAL;` y `PRAGMA foreign_keys=ON;`.
- [ ] Crear las migraciones en `database/migrations/` para las 5 tablas clave:
  - [ ] `nodes`: `id`, `hostname`, `wg_ip`, `arch` (`amd64`/`arm64`), `status` (`online`/`offline`), métricas (`cpu_cores`, `cpu_used`, `ram_total_mb`, `ram_free_mb`, `disk_free_gb`, `temp_celsius`) y `last_heartbeat_at`.
  - [ ] `apps`: `id`, `slug`, `image`, `target_arch`, `desired_replicas`, `min_replicas`, `max_replicas`, `target_cpu_percent`, `internal_port`, `health_path`, `cpu_millicores`, `memory_bytes`, `config_version`, `env_json`, `volumes_json`.
  - [ ] `app_secrets`: `id`, `app_id`, `filename`, `mount_path`, `encrypted_content` (cifrado ChaCha20-Poly1305).
  - [ ] `placements`: `id`, `app_id`, `node_id`, `config_version`, `observed_config_version`, `state`, `health_status`, `host_port`, `cpu_percent`, `memory_mb`, `error_message`.
  - [ ] `routes`: `hostname`, `app_id`, `tls_enabled`.
- [ ] Implementar repositorio en `internal/master/store` usando `*sql.DB` estándar para que tanto el Hub gRPC como el Scheduler operen con transacciones atómicas sin acoplarse al ORM.

---

## Fase 2: Hub gRPC y Sincronización Multi-Nodo (`internal/master/hub`)
- [ ] Implementar `pb.ClusterControlServer` (`StreamSync` y `WatchRoutes`) con mapas concurrentes (`agentStreams`, `proxyStreams`, `logSubscribers`).
- [ ] Validar `JOIN_TOKEN` en el `Handshake`, registrar nodo (`wg_ip`, `arch`, `online`) y despachar al instante su `DesiredStateUpdate` desde SQLite (recuperación idempotente ante caídas del maestro y limpieza de *split-brain*).
- [ ] Procesar `Heartbeat` actualizando métricas y estado observado de cada `Placement`, notificando a `WatchRoutes` si cambian puertos o salud.
- [ ] Exponer `NotifyNode(nodeID)`, `SetLogStream(nodeID, placementID, active)` y `BroadcastRoutes()`.

---

## Fase 3: Planificador Distribuido Multi-Nodo (`internal/master/scheduler`)
- [ ] Implementar bucle reactivo disparado por canal `reconcileCh` (buffer `1`) y ticker cada `5s`.
- [ ] **Failover:** Marcar `"offline"` nodos sin heartbeat en más de `15s` y eliminar sus `placements` para reprogramarlos en nodos sanos.
- [ ] **Filtering + Scoring:** Descartar nodos `"offline"`, incompatibles en `arch`, con `temp_celsius > 80.0` o sin RAM libre; puntuar mejor nodos descargados y penalizar nodos que ya ejecuten réplicas de esa misma `app_id`.

---

## Fase 4: Auto-Escalado Horizontal — HPA (`internal/master/autoscaler`)
- [ ] Evaluar cada `15s` la media de `cpu_percent` de réplicas `"healthy"` aplicando `ceil(current * (avgCPU / targetCPU))` dentro de `[min_replicas, max_replicas]` con *cooldown* (`60s` subida / `180s` bajada) y señal a `reconcileCh`.

---

## Fase 5: Inyección en Laravel Go, Controladores y Tiempo Real (`services/`, `app/Http/`, `routes/`)
- [ ] Registrar `Store`, `Hub`, `Scheduler` y `reconcileCh` dentro de `services/services.go` para inyección explícita en los controladores.
- [ ] Arrancar el servidor gRPC (`:50051`) en una goroutine paralela durante el inicio de la aplicación junto con el servidor HTTP de Laravel Go (`:8080`).
- [ ] Crear controladores híbridos (JSON para CLI / Inertia + Svelte para panel web) para nodos, apps, escalado, secretos y rutas, enviando señal a `reconcileCh` tras cada mutación en SQLite.
- [ ] Implementar endpoint de logs en vivo (`SSE` o `Reverb`) suscrito a `hub.logSubscribers` con limpieza automática al cerrar conexión.