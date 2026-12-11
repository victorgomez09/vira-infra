use crate::config::AgentConfig;
use crate::reconciler::AgentState;
use crate::runtime::ContainerRuntime;
use crate::telemetry::TelemetryCollector;
use anyhow::Result;
use bollard::container::LogOutput;
use dashmap::DashMap;
use futures_util::StreamExt;
use shared::proto::agent_to_control::Payload as AgentPayload;
use shared::proto::cluster_control_client::ClusterControlClient;
use shared::proto::control_to_agent::Payload as ControlPayload;
use shared::proto::{AgentToControl, Handshake, Heartbeat, LogChunk, LogStreamCommand};
use std::env;
use std::sync::Arc;
use std::time::Duration;
use tokio::sync::mpsc;
use tokio_stream::wrappers::ReceiverStream;
use tokio_util::sync::CancellationToken;
use tracing::{error, info, warn};

pub struct UplinkClient {
    config: AgentConfig,
    state: Arc<AgentState>,
    runtime: Arc<ContainerRuntime>,
    telemetry: Arc<TelemetryCollector>,
    active_log_streams: Arc<DashMap<String, CancellationToken>>,
}

impl UplinkClient {
    pub fn new(
        config: AgentConfig,
        state: Arc<AgentState>,
        runtime: Arc<ContainerRuntime>,
        telemetry: Arc<TelemetryCollector>,
    ) -> Self {
        Self {
            config,
            state,
            runtime,
            telemetry,
            active_log_streams: Arc::new(DashMap::new()),
        }
    }

    pub async fn run_forever(&self) {
        let mut backoff_secs = 2u64;

        loop {
            info!(url = %self.config.control_plane_url, "Conectando con el Control Plane...");

            match self.connect_and_sync().await {
                Ok(()) => {
                    warn!("El Control Plane cerró el stream gRPC; reconectando...");
                    backoff_secs = 2;
                }
                Err(e) => {
                    error!("Error en conexion con Control Plane: {e:?}. Reintentando en {backoff_secs}s");
                }
            }

            // Limpiar streams de logs activos de la sesion caida
            for entry in self.active_log_streams.iter() {
                entry.value().cancel();
            }
            self.active_log_streams.clear();

            tokio::time::sleep(Duration::from_secs(backoff_secs)).await;
            backoff_secs = (backoff_secs * 2).min(30);
        }
    }

    async fn connect_and_sync(&self) -> Result<()> {
        let mut client = ClusterControlClient::connect(self.config.control_plane_url.clone()).await?;

        let (tx_out, rx_out) = mpsc::channel::<AgentToControl>(256);

        // 1. Enviar Handshake inicial
        let hostname = env::var("HOSTNAME").unwrap_or_else(|_| "worker-node".to_string());
        let handshake = Handshake {
            node_id: self.config.node_id.clone(),
            join_token: self.config.join_token.clone(),
            hostname,
            wg_ip: self.config.wg_ip.clone(),
            arch: env::consts::ARCH.to_string(),
        };

        tx_out
            .send(AgentToControl {
                payload: Some(AgentPayload::Handshake(handshake)),
            })
            .await?;

        // 2. Abrir stream bidireccional
        let response = client.stream_sync(ReceiverStream::new(rx_out)).await?;
        let mut inbound = response.into_inner();
        info!("Tunel gRPC establecido con el Control Plane");

        // 3. Tarea concurrente: Envio de Heartbeats cada 5 segundos
        let tx_hb = tx_out.clone();
        let state_hb = self.state.clone();
        let telemetry_hb = self.telemetry.clone();

        let hb_task = tokio::spawn(async move {
            let mut interval = tokio::time::interval(Duration::from_secs(5));
            loop {
                interval.tick().await;

                let metrics = telemetry_hb.collect_node_metrics().await;
                let containers = state_hb
                    .observed_containers
                    .iter()
                    .map(|item| item.value().clone())
                    .collect();

                let msg = AgentToControl {
                    payload: Some(AgentPayload::Heartbeat(Heartbeat {
                        metrics: Some(metrics),
                        containers,
                    })),
                };

                if tx_hb.send(msg).await.is_err() {
                    break;
                }
            }
        });

        // 4. Bucle receptor de ordenes desde el Control Plane
        while let Some(msg) = inbound.message().await? {
            match msg.payload {
                Some(ControlPayload::DesiredState(desired)) => {
                    info!(
                        revision = desired.revision,
                        count = desired.containers.len(),
                        "Nuevo estado deseado recibido"
                    );
                    {
                        let mut guard = self.state.desired_state.write().unwrap();
                        *guard = Some(desired);
                    }
                    self.state.reconcile_notify.notify_one();
                }
                Some(ControlPayload::LogCommand(cmd)) => {
                    self.handle_log_command(cmd, tx_out.clone());
                }
                None => {}
            }
        }

        hb_task.abort();
        Ok(())
    }

    fn handle_log_command(&self, cmd: LogStreamCommand, tx_out: mpsc::Sender<AgentToControl>) {
        if !cmd.active {
            if let Some((_, token)) = self.active_log_streams.remove(&cmd.placement_id) {
                token.cancel();
            }
            return;
        }

        // Evitar duplicar streams si ya esta activo para ese placement
        if self.active_log_streams.contains_key(&cmd.placement_id) {
            return;
        }

        let Some(observed) = self.state.observed_containers.get(&cmd.placement_id) else {
            return;
        };
        let container_id = observed.container_id.clone();
        let placement_id = cmd.placement_id.clone();

        let token = CancellationToken::new();
        self.active_log_streams
            .insert(placement_id.clone(), token.clone());

        let runtime = self.runtime.clone();
        let streams_map = self.active_log_streams.clone();

        tokio::spawn(async move {
            let mut stream = runtime.stream_logs(&container_id, "100").await;

            loop {
                tokio::select! {
                    _ = token.cancelled() => break,
                    item = stream.next() => {
                        match item {
                            Some(Ok(output)) => {
                                let (stream_type, bytes) = match output {
                                    LogOutput::StdOut { message } => ("stdout", message),
                                    LogOutput::StdErr { message } => ("stderr", message),
                                    _ => continue,
                                };

                                let line = String::from_utf8_lossy(&bytes).trim_end().to_string();
                                let msg = AgentToControl {
                                    payload: Some(AgentPayload::LogChunk(LogChunk {
                                        placement_id: placement_id.clone(),
                                        stream_type: stream_type.to_string(),
                                        line,
                                    })),
                                };

                                if tx_out.send(msg).await.is_err() {
                                    break;
                                }
                            }
                            _ => break,
                        }
                    }
                }
            }

            streams_map.remove(&placement_id);
        });
    }
}