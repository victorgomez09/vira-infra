# Roadmap de Implementación: Fase 3 - Control Plane (`crates/control-plane`)

---

## Paso 1: Configuración y Dependencias (`Cargo.toml` y `src/config.rs`)
- [X] **Configurar `crates/control-plane/Cargo.toml`**
  - [X] Añadir `shared = { path = "../shared" }`.
  - [X] Añadir crates del workspace: `tokio`, `tonic`, `prost`, `axum`, `sqlx`, `chacha20poly1305`, `dashmap`, `serde`, `serde_json`, `uuid`, `anyhow`, `thiserror`, `tracing`, `tracing-subscriber`, `tokio-stream`, `futures-util`.
  - [X] Añadir `tower-http = { version = "0.6", features = ["cors", "trace"] }` para permitir peticiones desde Svelte en desarrollo (`localhost:5173`) y producción.
  - [X] Añadir `hex` o `base64` y `rand` para decodificar la `MASTER_KEY` y generar *nonces*.
- [X] **Implementar `ControlPlaneConfig` (`src/config.rs`)**
  - [X] `database_url`: default `"sqlite://paas.db?mode=rwc"`.
  - [X] `master_key`: leer `PAAS_MASTER_KEY` (64 caracteres hex = 32 bytes); fallar en arranque si no existe o tiene longitud inválida.
  - [X] `join_token`: token secreto que validará el `Handshake` de los `worker-agent`.
  - [X] `api_token`: token Bearer para autenticar las peticiones desde el frontend Svelte.
  - [X] `grpc_addr`: default `"0.0.0.0:50051"`.
  - [X] `http_addr`: default `"0.0.0.0:8080"`.

---

## Paso 2: Motor Criptográfico de Secretos (`src/crypto.rs`)
- [ ] **Inicializar Cifrador (`SecretVault`)**
  - [ ] Decodificar los 32 bytes de `PAAS_MASTER_KEY` y construir `ChaCha20Poly1305::new(Key::from_slice(&key_bytes))`.
- [ ] **Funciones de Cifrado y Descifrado**
  - [ ] `encrypt(&self, plaintext: &[u8]) -> Result<(Vec<u8>, Vec<u8>)>`:
    - [ ] Generar *nonce* aleatorio de 12 bytes (96 bits) con `ChaCha20Poly1305::generate_nonce(&mut OsRng)`.
    - [ ] Cifrar con `cipher.encrypt(&nonce, plaintext)` y devolver `(ciphertext, nonce.to_vec())`.
  - [ ] `decrypt(&self, ciphertext: &[u8], nonce_bytes: &[u8]) -> Result<Vec<u8>>`:
    - [ ] Reconstruir `Nonce::from_slice(nonce_bytes)` y descifrar únicamente en memoria RAM.

---

## Paso 3: Base de Datos SQLite en Modo WAL (`migrations/` y `src/db.rs`)
- [ ] **Crear Migración Inicial (`migrations/001_initial_schema.sql`)**
  - [ ] Tabla `nodes`:
    - `id TEXT PRIMARY KEY`, `hostname TEXT NOT NULL`, `wg_ip TEXT NOT NULL`, `arch TEXT NOT NULL`, `status TEXT NOT NULL` (`online` | `offline`), `cpu_cores INTEGER NOT NULL DEFAULT 0`, `cpu_used_percent REAL NOT NULL DEFAULT 0.0`, `ram_total_mb INTEGER NOT NULL DEFAULT 0`, `ram_free_mb INTEGER NOT NULL DEFAULT 0`, `disk_free_gb INTEGER NOT NULL DEFAULT 0`, `temp_celsius REAL NOT NULL DEFAULT 0.0`, `last_seen INTEGER NOT NULL`.
  - [ ] Tabla `apps`:
    - `id TEXT PRIMARY KEY`, `name TEXT NOT NULL`, `slug TEXT NOT NULL UNIQUE`, `image TEXT NOT NULL`, `replicas INTEGER NOT NULL DEFAULT 1`, `min_replicas INTEGER NOT NULL DEFAULT 1`, `max_replicas INTEGER NOT NULL DEFAULT 1`, `target_cpu_percent REAL NOT NULL DEFAULT 75.0`, `cpu_millicores INTEGER NOT NULL DEFAULT 500`, `memory_bytes INTEGER NOT NULL DEFAULT 268435456`, `internal_port INTEGER NOT NULL DEFAULT 80`, `health_path TEXT NOT NULL DEFAULT "/"`, `config_version INTEGER NOT NULL DEFAULT 1`, `created_at INTEGER NOT NULL`.
  - [ ] Tabla `env_vars`:
    - `id TEXT PRIMARY KEY`, `app_id TEXT NOT NULL REFERENCES apps(id) ON DELETE CASCADE`, `key TEXT NOT NULL`, `value_ciphertext BLOB NOT NULL`, `nonce BLOB NOT NULL`, `is_secret INTEGER NOT NULL DEFAULT 0`, `is_file INTEGER NOT NULL DEFAULT 0`, `mount_path TEXT`, `UNIQUE(app_id, key)`.
  - [ ] Tabla `placements`:
    - `id TEXT PRIMARY KEY`, `app_id TEXT NOT NULL REFERENCES apps(id) ON DELETE CASCADE`, `node_id TEXT NOT NULL REFERENCES nodes(id) ON DELETE CASCADE`, `container_id TEXT`, `host_port INTEGER NOT NULL DEFAULT 0`, `config_version INTEGER NOT NULL DEFAULT 1`, `state TEXT NOT NULL DEFAULT "pending"`, `health_status TEXT NOT NULL DEFAULT "starting"`, `cpu_percent REAL NOT NULL DEFAULT 0.0`, `memory_mb INTEGER NOT NULL DEFAULT 0`, `updated_at INTEGER NOT NULL`.
  - [ ] Tabla `domains`:
    - `id TEXT PRIMARY KEY`, `app_id TEXT NOT NULL REFERENCES apps(id) ON DELETE CASCADE`, `hostname TEXT NOT NULL UNIQUE`, `tls_enabled INTEGER NOT NULL DEFAULT 1`.
- [ ] **Configurar Pool SQLite (`src/db.rs`)**
  - [ ] Configurar `SqliteConnectOptions` con `journal_mode(SqliteJournalMode::Wal)`, `synchronous(SqliteSynchronous::Normal)`, `busy_timeout(Duration::from_secs(5))` y `foreign_keys(true)`.
  - [ ] Ejecutar `sqlx::migrate!("./migrations").run(&pool).await?` al iniciar.
- [ ] **Implementar Métodos de Acceso a Datos (`DbRepo`)**
  - [ ] Nodos: `upsert_node_handshake`, `update_node_heartbeat`, `mark_stale_nodes_offline`, `list_nodes`.
  - [ ] Apps: `create_app`, `get_app`, `list_apps`, `update_app_scale`, `increment_config_version`, `delete_app`.
  - [ ] Variables/Secretos: `upsert_env_var`, `list_env_vars_by_app`, `delete_env_var`.
  - [ ] Placements: `upsert_placement`, `update_placement_observed`, `list_placements_by_node`, `list_placements_by_app`, `delete_placements_by_node`.

---

## Paso 4: Estado Global del Control Plane (`src/state.rs`)
- [ ] **Definir `ControlPlaneState`**
  - [ ] `db: SqlitePool`
  - [ ] `vault: SecretVault`
  - [ ] `config: ControlPlaneConfig`
  - [ ] `active_nodes: DashMap<String, mpsc::Sender<ControlToAgent>>` (canales de envío hacia cada `worker-agent` conectado).
  - [ ] `scheduler_tx: mpsc::Sender<ScheduleEvent>` (notifica al Scheduler cuando Svelte crea/escala una app o entra/cae un nodo).
  - [ ] `log_broadcast: broadcast::Sender<LogEvent>` (canal de difusión para reenviar `LogChunk` desde gRPC hacia clientes SSE de Svelte).
  - [ ] `log_subscribers: DashMap<String, usize>` (contador de clientes Svelte viendo logs de un `placement_id` para enviar `LogStreamCommand { active: true/false }`).

---

## Paso 5: Hub gRPC para los Worker Agents (`src/grpc_hub.rs`)
- [ ] **Implementar `ClusterControl` (`tonic`)**
  - [ ] En `stream_sync`:
    - [ ] Leer el primer mensaje del stream entrante; exigir que sea `Payload::Handshake` y verificar `handshake.join_token == state.config.join_token` (devolver `Status::unauthenticated` si falla).
    - [ ] Registrar nodo en SQLite (`upsert_node_handshake` con `status = "online"`).
    - [ ] Crear canal `(tx_to_agent, rx_to_agent)` y guardarlo en `state.active_nodes.insert(node_id, tx_to_agent)`.
    - [ ] Disparar evento `ScheduleEvent::NodeOnline(node_id)` hacia el Scheduler para sincronizar su `DesiredStateUpdate` inicial.
  - [ ] **Bucle de recepción en segundo plano por cada nodo conectado:**
    - [ ] `Payload::Heartbeat`: actualizar métricas del nodo en SQLite (`update_node_heartbeat`) y actualizar estado observado (`container_id`, `host_port`, `health_status`, `cpu_percent`, `memory_mb`) de cada `ObservedContainer` en la tabla `placements`.
    - [ ] `Payload::LogChunk`: publicar en `state.log_broadcast.send(...)`.
    - [ ] Al cerrarse el stream (desconexión del agente): eliminar de `active_nodes`, marcar nodo como `offline` en SQLite y disparar `ScheduleEvent::NodeOffline(node_id)`.
- [ ] **Worker de Vigilancia de Heartbeats (`monitor_node_health`)**
  - [ ] Ejecutar cada 5 segundos: buscar nodos `online` cuyo `last_seen` supere los 20 segundos, marcarlos `offline`, cerrar su canal y disparar `ScheduleEvent::NodeOffline`.

---

## Paso 6: API REST y SSE para el Frontend en Svelte (`src/api/`)
- [ ] **Middleware y Seguridad (`src/api/mod.rs`)**
  - [ ] Configurar `CorsLayer` permitiendo orígenes del frontend, métodos (`GET`, `POST`, `PATCH`, `DELETE`) y cabeceras (`Authorization`, `Content-Type`).
  - [ ] Implementar extractor/middleware de autenticación que valide `Authorization: Bearer <API_ADMIN_TOKEN>` (y soporte `?token=...` en el endpoint SSE porque `EventSource` en navegadores no permite cabeceras custom).
  - [ ] Estandarizar respuestas JSON de error (`AppError` implementando `IntoResponse` con códigos HTTP semánticos `400`, `401`, `404`, `409`, `500`).
- [ ] **Endpoints de Nodos (`src/api/nodes.rs`)**
  - [ ] `GET /api/nodes`: Lista todos los nodos del clúster (VPS + Raspberry Pi) con su arquitectura, IP WireGuard, estado (`online`/`offline`), CPU, RAM libre, disco y temperatura.
  - [ ] `DELETE /api/nodes/:id`: Elimina un nodo retirado del inventario.
- [ ] **Endpoints de Aplicaciones (`src/api/apps.rs`)**
  - [ ] `GET /api/apps`: Lista aplicaciones con resumen de réplicas activas vs deseadas.
  - [ ] `POST /api/apps`: Crea aplicación (valida slug único, imagen, puerto interno, límites CPU/RAM, réplicas) y dispara `ScheduleEvent::AppUpdated`.
  - [ ] `GET /api/apps/:id`: Devuelve detalle completo de la app incluyendo sus `placements` activos (en qué nodo corre cada réplica, puerto asignado, salud y consumo).
  - [ ] `PATCH /api/apps/:id`: Actualiza réplicas, imagen, CPU/RAM o `health_path`; si cambia configuración de contenedor, incrementa `config_version` y dispara `ScheduleEvent::AppUpdated`.
  - [ ] `DELETE /api/apps/:id`: Elimina la app (en cascada borra `placements` y `env_vars`) y dispara el Scheduler para que los agentes detengan los contenedores huérfanos.
- [ ] **Endpoints de Variables y Secretos (`src/api/env.rs`)**
  - [ ] `GET /api/apps/:id/env`: Lista variables de la app. Si `is_secret == true`, devuelve `value: "••••••••"` (nunca expone secretos cifrados al frontend); si `is_secret == false`, descifra y devuelve el valor real para facilitar su edición en Svelte.
  - [ ] `POST /api/apps/:id/env`: Cifra con `SecretVault`, guarda/actualiza la variable, incrementa `app.config_version` (disparando *Rolling Update* automático) y notifica al Scheduler.
  - [ ] `DELETE /api/apps/:id/env/:key`: Borra la variable, incrementa `config_version` y notifica al Scheduler.
- [ ] **Streaming de Logs en Tiempo Real (`src/api/logs.rs`)**
  - [ ] `GET /api/apps/:id/logs` (Server-Sent Events):
    - [ ] Suscribirse a `state.log_broadcast.subscribe()`.
    - [ ] Identificar los `placement_id` activos de la app y enviar `ControlToAgent { payload: LogCommand { active: true } }` a los nodos correspondientes.
    - [ ] Filtrar eventos del `broadcast` que pertenezcan a esa app y emitirlos en formato SSE (`Event::default().json_data(...)`) hacia Svelte.
    - [ ] Implementar un guard `Drop` para enviar `LogCommand { active: false }` cuando el usuario cierre la pestaña de logs en Svelte.

---

## Paso 7: Ensamblaje y Prueba End-to-End (`src/main.rs`)
- [ ] **Arranque Concurrente (`src/main.rs`)**
  - [ ] Inicializar `ControlPlaneConfig`, `SecretVault`, `SqlitePool` y `ControlPlaneState`.
  - [ ] Crear un canal puente temporal hacia un reconciliador básico antes de implementar el Scheduler avanzado de la Fase 4 (o enlazar directamente con el stub del Scheduler).
  - [ ] Levantar en paralelo con `tokio::try_join!`:
    1. Servidor gRPC `tonic::transport::Server` en `0.0.0.0:50051`.
    2. Servidor HTTP `axum::serve` en `0.0.0.0:8080`.
    3. Loop de `monitor_node_health`.
- [ ] **Validación de la Fase 3**
  - [ ] Arrancar `control-plane` y conectar `worker-agent`.
  - [ ] Consultar `GET http://localhost:8080/api/nodes` con `curl` y verificar que aparece tu nodo con sus cores, RAM y temperatura.
  - [ ] Crear una app con `POST http://localhost:8080/api/apps` y añadir un secreto con `POST http://localhost:8080/api/apps/:id/env`, comprobando en SQLite que el valor guardado está cifrado y con su *nonce* único.