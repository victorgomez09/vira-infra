crates/worker-agent/
├── Cargo.toml
└── src/
    ├── main.rs          # Inicialización, estado compartido (Arc<RwLock<...>>) y tokio::join!
    ├── config.rs        # Carga de variables de entorno del agente (CONTROL_PLANE_URL, JOIN_TOKEN, NODE_ID)
    ├── runtime.rs       # Wrapper sobre bollard (Docker / Podman), pull, create, start, stop, inspect
    ├── secrets.rs       # Gestión de archivos secretos en /dev/shm (tmpfs en RAM) y limpieza segura
    ├── health.rs        # Sondeo HTTP local (reqwest) con máquina de estados (Starting -> Healthy -> Unhealthy)
    ├── telemetry.rs     # Lectura de hardware (sysinfo + /sys/class/thermal) y stats de contenedores
    ├── reconciler.rs    # Bucle de reconciliación, Rolling Updates zero-downtime y Exponential Backoff
    └── uplink.rs        # Cliente gRPC bidireccional (tonic) con reconexión automática y modo offline