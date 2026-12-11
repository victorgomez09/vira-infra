use std::{collections::{HashMap, HashSet}, sync::{Arc, RwLock}, time::{Duration, Instant}};

use bollard::secret::ContainerSummary;
use dashmap::DashMap;
use shared::{LABEL_CONFIG_VERSION, LABEL_PLACEMENT_ID, proto::{ContainerSpec, DesiredStateUpdate, ObservedContainer}};
use tokio::sync::Notify;
use tracing::{error, info, warn};
use anyhow::Result;

use crate::{health::{HealthChecker, HealthState}, runtime::ContainerRuntime, secrets, telemetry::TelemetryCollector};

pub struct AgentState {
    pub desired_state: RwLock<Option<DesiredStateUpdate>>,
    pub observed_containers: DashMap<String, ObservedContainer>,
    pub reconcile_notify: Notify
}

impl AgentState {
    pub fn new() -> Self {
        Self {
            desired_state: RwLock::new(None),
            observed_containers: DashMap::new(),
            reconcile_notify: Notify::new(),
        }
    }
}

struct BackoffEntry {
    failures: u32,
    next_retry: Instant
}

pub struct Reconciler {
    state: Arc<AgentState>,
    runtime: Arc<ContainerRuntime>,
    health: Arc<HealthChecker>,
    telemetry: Arc<TelemetryCollector>,
    backoff: DashMap<String, BackoffEntry>, // placement_id -> BackoffEntry
}

impl Reconciler {
    pub fn new(
        state: Arc<AgentState>,
        runtime: Arc<ContainerRuntime>,
        health: Arc<HealthChecker>,
        telemetry: Arc<TelemetryCollector>,
    ) -> Self {
        Self {
            state,
            runtime,
            health,
            telemetry,
            backoff: DashMap::new(),
        }
    }

    pub async fn run_loop(&self) {
        loop {
            tokio::select! {
                _ = self.state.reconcile_notify.notified() => {},
                _ = tokio::time::sleep(Duration::from_secs(3)) => {},
            }

            if let Err(e) = self.reconcile_once().await {
                error!("Fallo en ciclo de reconciliación: {e:?}");
            }
        }
    }

    async fn reconcile_once(&self) -> Result<()> {
        let desired = {
            let guard = self.state.desired_state.read().unwrap();
            match guard.as_ref() {
                Some(desired) => desired.clone(),
                None => return Ok(()), // Aun no hau estado deseado, no tocar contenedores
            }
        };

        let existing = self.runtime.list_managed().await?;
        let mut by_replacement: HashMap<String, Vec<ContainerSummary>> = HashMap::new();

        for c in existing {
            if let Some(pid) = c.labels.as_ref()
            .and_then(|l| l.get(LABEL_PLACEMENT_ID)).cloned() {
                by_replacement.entry(pid).or_default().push(c);
            }
        }

        let desired_ids: HashSet<String> = desired.containers.iter()
            .map(|c| c.placement_id.clone()).collect();

        // 1. Eliminar contenedores huerfanos cuyo placement ya no existe
        for (pid, containers) in &by_replacement {
            if !desired_ids.contains(pid) {
                info!(placement_id = %pid, "Eliminando contenedores huérfanos");
                for c in containers {
                    if let Some(id) = &c.id {
                        let _ = self.runtime.stop_and_remove(id).await;
                        self.health.forget(id);
                    }
                }

                let _ = secrets::cleanup_secret_files(pid).await;
                self.state.observed_containers.remove(pid);
                self.backoff.remove(pid);
            }
        }

        // 2. Reconciliar cada ContainerSpec deseado
        for spec in &desired.containers {
            let current_list = by_replacement.remove(&spec.placement_id).unwrap_or_default();

            self.reconcile_placement(spec, current_list).await;
        }

        Ok(())
    }

    async fn reconcile_placement(
        &self,
        spec: &ContainerSpec,
        containers: Vec<ContainerSummary>,
    ) {
        let mut current_ver_container = None;
        let mut old_ver_containers = Vec::new();

        for c in containers {
            let ver = c
                .labels
                .as_ref()
                .and_then(|l| l.get(LABEL_CONFIG_VERSION))
                .and_then(|v| v.parse::<u32>().ok())
                .unwrap_or(0);

            if ver == spec.config_version {
                current_ver_container = Some(c);
            } else {
                old_ver_containers.push(c);
            }
        }

        // Caso A: No existe contenedor de la version actual -> crear uno
        let Some(target) = current_ver_container else {
            if !self.can_retry(&spec.placement_id) {
                return;
            }

            info!(placement_id = %spec.placement_id, version = spec.config_version, "Desplegando contenedor");
            match self.start_new_instance(spec).await {
                Ok((id, port)) => {
                    self.backoff.remove(&spec.placement_id);
                    self.update_observed(spec, &id, "running", HealthState::Starting, port)
                        .await;
                }
                Err(e) => {
                    error!(placement_id = %spec.placement_id, "Error arrancando contenedor: {e:?}");
                    self.register_failure(&spec.placement_id);
                }
            }
            return;
        };

        let container_id = target.id.clone().unwrap_or_default();
        let state_str = target.state.clone().unwrap_or_else(|| "unknown".to_string());

        // Caso B: El contenedor murio o salio con error -> limpiar para recrear en el siguiente ciclo
        if state_str != "running" {
            warn!(placement_id = %spec.placement_id, %state_str, "Contenedor detenido detectado; recreando");
            self.register_failure(&spec.placement_id);
            let _ = self.runtime.stop_and_remove(&container_id).await;
            self.health.forget(&container_id);
            self.state.observed_containers.remove(&spec.placement_id);
            return;
        }

        // Caso C: Contenedor corriendo -> sondear salud y metricas
        let port_key = format!("{}/tcp", spec.internal_port);
        let Ok(host_port) = self.runtime.get_assigned_port(&container_id, &port_key).await else {
            return;
        };

        let health_state = self
            .health
            .probe(&container_id, host_port, &spec.health_path)
            .await;

        if health_state == HealthState::Unhealthy {
            warn!(placement_id = %spec.placement_id, "Contenedor Unhealthy; reiniciando");
            self.register_failure(&spec.placement_id);
            let _ = self.runtime.stop_and_remove(&container_id).await;
            self.health.forget(&container_id);
            return;
        }

        // Si estaba en backoff y ya llego a Healthy, limpiar penalizacion
        if health_state == HealthState::Healthy {
            self.backoff.remove(&spec.placement_id);
        }

        let is_healthy = health_state == HealthState::Healthy;
        self.update_observed(spec, &container_id, "running", health_state, host_port)
            .await;

        // Caso D: Rolling Update -> si la version nueva ya es Healthy, drenar y eliminar versiones antiguas
        if is_healthy && !old_ver_containers.is_empty() {
            info!(
                placement_id = %spec.placement_id,
                "Nueva version Healthy; drenando version anterior"
            );
            tokio::time::sleep(Duration::from_secs(3)).await;
            for old in old_ver_containers {
                if let Some(old_id) = old.id {
                    let _ = self.runtime.stop_and_remove(&old_id).await;
                    self.health.forget(&old_id);
                }
            }
        }
    }

    async fn start_new_instance(&self, spec: &ContainerSpec) -> Result<(String, u16)> {
        // Sufijo con version en /dev/shm para no pisar secretos de v_old durante un Rolling Update
        let secret_scope = format!("{}-v{}", spec.placement_id, spec.config_version);
        let binds = secrets::prepare_secret_files(&secret_scope, &spec.secret_files).await?;
        self.runtime.spawn_container(spec, binds).await
    }

    async fn update_observed(
        &self,
        spec: &ContainerSpec,
        container_id: &str,
        state: &str,
        health: HealthState,
        host_port: u16,
    ) {
        let (cpu_percent, memory_mb) = self
            .telemetry
            .collect_container_stats(&self.runtime, container_id)
            .await;

        self.state.observed_containers.insert(
            spec.placement_id.clone(),
            ObservedContainer {
                placement_id: spec.placement_id.clone(),
                container_id: container_id.to_string(),
                app_id: spec.app_id.clone(),
                config_version: spec.config_version,
                state: state.to_string(),
                health_status: health.as_str().to_string(),
                host_port: host_port as u32,
                cpu_percent,
                memory_mb,
            },
        );
    }

    fn can_retry(&self, placement_id: &str) -> bool {
        match self.backoff.get(placement_id) {
            Some(entry) => Instant::now() >= entry.next_retry,
            None => true,
        }
    }

    fn register_failure(&self, placement_id: &str) {
        let mut entry = self
            .backoff
            .entry(placement_id.to_string())
            .or_insert(BackoffEntry {
                failures: 0,
                next_retry: Instant::now(),
            });

        entry.failures = entry.failures.saturating_add(1);
        let delay_secs = 2u64.pow(entry.failures.min(6)); // 2s, 4s, 8s, 16s, 32s, máx 64s
        entry.next_retry = Instant::now() + Duration::from_secs(delay_secs);
    }
}