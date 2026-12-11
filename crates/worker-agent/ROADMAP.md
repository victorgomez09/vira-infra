# Roadmap de Implementación: `crates/worker-agent`

## Arquitectura de Directorios
- [ ] Crear estructura base en `crates/worker-agent/`:
  - [X] `Cargo.toml`
  - [X] `src/main.rs` (Inicialización, estado compartido y `tokio::join!`)
  - [X] `src/config.rs` (Carga de variables de entorno del agente)
  - [X] `src/runtime.rs` (Wrapper sobre `bollard` para Docker / Podman)
  - [X] `src/secrets.rs` (Gestión de secretos en `/dev/shm` y limpieza)
  - [X] `src/health.rs` (Sondeo HTTP local con `reqwest`)
  - [X] `src/telemetry.rs` (Métricas de hardware `sysinfo` y stats de contenedores)
  - [X] `src/reconciler.rs` (Bucle de reconciliación, Rolling Updates y Backoff)
  - [X] `src/uplink.rs` (Cliente gRPC bidireccional `tonic` con modo offline)

---

## Paso 1: Configuración (`src/config.rs`) y Arranque (`src/main.rs`)
- [ ] **Definir `AgentConfig` (`src/config.rs`)**
  - [X] Leer `CONTROL_PLANE_URL`, `JOIN_TOKEN`, `WG_IP` y `DOCKER_SOCKET_PATH` (opcional) desde variables de entorno.
  - [X] Persistir o leer `NODE_ID` en `/var/lib/paas/node_id` (generar `Uuid::new_v4()` si no existe) para mantener la identidad tras reinicios.
- [ ] **Definir Estado Compartido `AppState` (`src/main.rs`)**
  - [X] `desired_state: tokio::sync::RwLock<Option<DesiredStateUpdate>>` (última orden recibida del Control Plane).
  - [X] `observed_containers: dashmap::DashMap<String, ObservedContainer>` (mapa concurrente `placement_id -> estado real`).
  - [X] `reconcile_notify: tokio::sync::Notify` (disparador inmediato para el bucle de reconciliación).
- [X] **Orquestar Tareas Concurrentes (`src/main.rs`)**
  - [X] Envolver `AppState` en `Arc<AppState>` y lanzar los workers concurrentes con `tokio::join!` o `tokio::spawn` (reconciliador, health checker, colector de telemetría y uplink gRPC).

---

## Paso 2: Wrapper del Runtime de Contenedores (`src/runtime.rs`)
- [X] **Conexión al Daemon (`Docker::connect_*`)**
  - [X] Intentar conexión por defecto (`Docker::connect_with_socket_defaults()`).
  - [X] Implementar fallback a Podman rootless (`XDG_RUNTIME_DIR/podman/podman.sock`) mediante `Docker::connect_with_unix`.
  - [X] Validar conexión al inicio llamando a `docker.ping().await?`.
- [X] **Descarga de Imágenes (`pull_image`)**
  - [X] Inspeccionar si la imagen existe localmente con `docker.inspect_image(image).await` (si el tag no es `:latest`, omitir descarga).
  - [X] Ejecutar `docker.create_image(...)` y consumir el stream con `futures_util::StreamExt::next().await`.
  - [X] Interceptar errores en `CreateImageInfo { error: Some(msg), .. }` y abortar devolviendo `Err`.
- [X] **Creación y Arranque (`spawn_container`)**
  - [X] Inyectar labels de `shared`: `paas.managed = "true"`, `paas.app.id`, `paas.placement.id`, `paas.config.version`.
  - [X] Configurar puerto dinámico del host: declarar `"{internal_port}/tcp"` en `Config.exposed_ports` y mapear a `HostConfig.port_bindings` con `host_ip: "0.0.0.0"` y `host_port: "0"`.
  - [X] Configurar límites de recursos en `HostConfig`:
    - [X] `nano_cpus: Some((spec.cpu_millicores * 1_000_000) as i64)`
    - [X] `memory: Some(spec.memory_bytes as i64)`
    - [X] `memory_swap: Some(spec.memory_bytes as i64)` (desactiva swap para proteger tarjetas SD en Raspberry Pi).
    - [X] `pids_limit: Some(256)` (protección contra fork-bombs).
  - [X] Configurar rotación de logs en `HostConfig.log_config` (`type_: "json-file"`, `max-size: "10m"`, `max-file: "3"`).
  - [X] Ejecutar `docker.create_container(...)` y `docker.start_container(...)`.
- [X] **Inspección y Extracción de Puerto (`get_assigned_port`)**
  - [X] Llamar a `docker.inspect_container(&id, None)` y extraer `u16` desde `network_settings.ports["{internal_port}/tcp"][0].host_port`.
- [X] **Listado y Parada Limpia**
  - [X] Implementar `list_managed()` usando `docker.list_containers` con `all: true` y filtro `label=paas.managed=true`.
  - [X] Implementar `stop_and_remove(&id)`: `docker.stop_container` con timeout de 15s (ignorando HTTP 304) seguido de `docker.remove_container` con `force: true` y `v: true`.

---

## Paso 3: Secretos y Archivos en Memoria RAM (`src/secrets.rs`)
- [X] **Materialización de Archivos Secretos (`prepare_secret_files`)**
  - [X] Crear directorio en memoria RAM `/dev/shm/paas/{placement_id}` mediante `tokio::fs::create_dir_all`.
  - [X] Escribir el contenido binario de cada `SecretFile` en `/dev/shm/paas/{placement_id}/{filename}`.
  - [X] Aplicar permisos POSIX estrictos `0o400` con `std::os::unix::fs::PermissionsExt::from_mode(0o400)` y `tokio::fs::set_permissions`.
  - [X] Retornar vector de bind-mounts en formato `"/dev/shm/paas/{placement_id}/{filename}:{mount_path}:ro"`.
- [X] **Limpieza Segura (`cleanup_secret_files`)**
  - [X] Eliminar `/dev/shm/paas/{placement_id}` mediante `tokio::fs::remove_dir_all` al detener o reemplazar el contenedor.
  - [X] Añadir fallback a `/tmp/paas-secrets` verificando `tmpfs` si `/dev/shm` no está disponible.

---

## Paso 4: Sondeo de Salud HTTP (`src/health.rs`)
- [X] **Cliente HTTP Reutilizable**
  - [X] Instanciar `reqwest::Client` con `timeout(Duration::from_secs(2))` y `redirect(Policy::none())`.
- [X] **Máquina de Estados de Salud (`HealthTracker`)**
  - [X] Mantener `DashMap<String, HealthTracker>` (`container_id -> { consecutive_ok, consecutive_fail, status }`).
  - [X] Ejecutar bucle cada 5 segundos sobre contenedores `running`:
    - [X] Si `health_path` está vacío, marcar `Healthy` tras 2s de uptime.
    - [X] Realizar `GET http://127.0.0.1:{host_port}{health_path}`.
    - [X] Status `200..=299`: incrementar `consecutive_ok`, resetear `consecutive_fail`. Cambiar a `Healthy` si `consecutive_ok >= 2`.
    - [X] Error de conexión o status `>= 500`: incrementar `consecutive_fail`, resetear `consecutive_ok`. Cambiar a `Unhealthy` si `consecutive_fail >= 3`.

---

## Paso 5: Telemetría de Hardware y Contenedores (`src/telemetry.rs`)
- [X] **Métricas del Host (`collect_node_metrics`)**
  - [X] Mantener instancia persistente de `sysinfo::System` y `sysinfo::Disks` entre ticks de 5s para calcular `sys.global_cpu_usage()`.
  - [X] Leer `sys.total_memory()` y `sys.available_memory()` en MB.
  - [X] Leer espacio total y libre del disco raíz (`/`) en GB.
  - [X] Leer temperatura en Linux/Raspberry Pi desde `/sys/class/thermal/thermal_zone0/temp` (`valor / 1000.0`, fallback a `0.0` si no existe).
- [X] **Métricas por Contenedor (`collect_container_stats`)**
  - [X] Consultar `docker.stats(&container_id, Some(StatsOptions { stream: false, one_shot: true })).next().await`.
  - [X] Calcular porcentaje de CPU: `((cpu_delta / system_delta) * online_cpus) * 100.0`.
  - [X] Calcular uso de RAM en MB desde `stats.memory_stats.usage` (descontando caché si aplica).

---

## Paso 6: El Bucle de Reconciliación y Rolling Updates (`src/reconciler.rs`)
- [X] **Disparador Híbrido**
  - [X] Implementar bucle con `tokio::select!` escuchando `state.reconcile_notify.notified()` o `tokio::time::sleep(Duration::from_secs(3))`.
- [X] **Algoritmo de Reconciliación (`reconcile_once`)**
  - [X] Leer `state.desired_state.read().await`; abortar ciclo si es `None` (protege contenedores activos antes del primer sync).
  - [X] Listar contenedores con `runtime.list_managed()` y agrupar por `paas.placement.id`.
  - [X] **Limpieza de Huérfanos:** Detener contenedores cuyo `placement_id` no figure en `desired.containers` y limpiar `/dev/shm/paas/{placement_id}`.
  - [X] **Caso A (Contenedor inexistente):**
    - [X] Consultar `BackoffTracker` (`2^failures` segundos, máx 60s).
    - [X] Preparar secretos en `/dev/shm`, ejecutar `pull_image` y llamar a `spawn_container`.
  - [X] **Caso B (Contenedor existente con `config_version == spec.config_version`):**
    - [X] Si está `running` y no es `Unhealthy`: actualizar puerto y estado en `observed_containers`.
    - [X] Si está `exited`, `dead` o `Unhealthy`: incrementar fallos en `BackoffTracker` y eliminar contenedor muerto para recrearlo en el siguiente ciclo.
  - [X] **Caso C (Rolling Update - `config_version < spec.config_version`):**
    - [X] Levantar contenedor nuevo (`v_new`) en paralelo con nuevo puerto dinámico manteniendo vivo `v_old`.
    - [X] Esperar a que `v_new` alcance estado `Healthy` en `health.rs`.
    - [X] Actualizar `observed_containers` al nuevo puerto, esperar 3 segundos de gracia para drenaje y ejecutar `stop_and_remove` sobre `v_old` (limpiando sus secretos).

---

## Paso 7: Túnel Bidireccional gRPC y Logs (`src/uplink.rs`)
- [X] **Canal de Salida y Handshake**
  - [X] Crear canal `tokio::sync::mpsc::channel::<AgentToControl>(128)`.
  - [X] Enviar mensaje inicial `Handshake` (`node_id`, `join_token`, `hostname`, `wg_ip`, `arch`).
  - [X] Iniciar stream bidireccional `client.stream_sync(ReceiverStream::new(rx_out)).await?`.
- [X] **Tareas Concurrentes de Sesión**
  - [X] **Heartbeat Sender:** Cada 5 segundos enviar `Heartbeat` con `NodeMetrics` y el listado de `observed_containers`.
  - [X] **Command Receiver:** Escuchar mensajes entrantes del Control Plane:
    - [X] `DesiredStateUpdate`: guardar en `state.desired_state.write().await` y disparar `state.reconcile_notify.notify_one()`.
    - [X] `LogStreamCommand`: si `active == true`, lanzar tarea `tokio::spawn` consumiendo `docker.logs(follow: true, tail: "100")` y enviando `LogChunk` por `tx_out`, guardando un `CancellationToken` para abortar la tarea cuando `active == false`.
- [X] **Reconexión Automática y Modo Supervivencia**
  - [X] Envolver la conexión gRPC en un `loop` con reconexión por *Exponential Backoff* + *jitter* aleatorio (`0..1000ms`), manteniendo activo el reconciliador local con el último `desired_state` en RAM durante desconexiones.

---

## Checklist de Validación Local (Sin Control Plane)
- [ ] **Test 1 (Runtime y Secretos):** Arrancar `nginx:alpine` con límite de `64MB` RAM y un archivo secreto en `/dev/shm`, verificando con `docker inspect` y `curl` al puerto dinámico.
- [ ] **Test 2 (Self-Healing):** Cargar un `DesiredStateUpdate` de prueba en memoria, matar el contenedor con `docker kill <id>` y verificar que el reconciliador lo levanta de nuevo en < 4 segundos.
- [ ] **Test 3 (Rolling Update):** Incrementar `config_version` en el estado de prueba y comprobar que `v_new` pasa su health check antes de que `v_old` sea eliminado.