use crate::models::{Node, Placement};
use crate::http::handlers::log::LogSubscriptions;
use crate::services::secret_vault::{SecretVault};
use dashmap::DashMap;
use laravel::context::Context;
use laravel::model::{Columns, row, update};
use shared::proto::agent_to_control::Payload as AgentPayload;
use shared::proto::cluster_control_server::{ClusterControl, ClusterControlServer};
use shared::proto::{AgentToControl, ControlToAgent};
use std::env;
use std::pin::Pin;
use std::sync::Arc;
use std::time::{SystemTime, UNIX_EPOCH};
use tokio::sync::{broadcast, mpsc};
use tokio_stream::{wrappers::ReceiverStream, Stream, StreamExt};
use tonic::{transport::Server, Request, Response, Status, Streaming};
use tracing::{error, info, warn};

#[derive(Debug, Clone)]
pub enum ScheduleEvent {
    AppUpdated(String),
    NodeOnline(String),
    NodeOffline(String)
}

#[derive(Debug, Clone, serde::Serialize)]
pub struct LiveLogEvent {
    pub placement_id: String,
    pub stream_type: String,
    pub line: String,
}

pub struct ClusterHub {
    pub vault: SecretVault,
    pub active_nodes: DashMap<String, mpsc::Sender<ControlToAgent>>,
    pub scheduler_tx: mpsc::Sender<ScheduleEvent>,
    pub log_broadcast: broadcast::Sender<LiveLogEvent>,
    pub(crate) log_subscriptions: LogSubscriptions,
    join_token: String
}

impl ClusterHub {
    pub fn new(scheduler_tx: mpsc::Sender<ScheduleEvent>) -> anyhow::Result<Arc<Self>> {
        let (log_broadcast, _) = broadcast::channel(1024);

        Ok(Arc::new(Self {
            vault: SecretVault::from_env()?,
            active_nodes: DashMap::new(),
            scheduler_tx,
            log_broadcast,
            log_subscriptions: LogSubscriptions::default(),
            join_token: env::var("JOIN_TOKEN").unwrap_or_else(|_| "dev-token".to_string())
        }))
    }

    pub async fn notify_scheduler(&self, event: ScheduleEvent) {
        let _ = self.scheduler_tx.send(event).await.unwrap();
    }

    // Arrancar el servidor gRPC Tonic en paralelo al servidor HTTP de Laravel
    pub fn spawn_grpc_server(self: Arc<Self>) {
        let context = Context::current().expect("El servidor gRPC requiere un contexto de Laravel");
        let addr = env::var("GRPC_ADDR")
            .unwrap_or_else(|_| "0.0.0.0:50051".to_string())
            .parse()
            .expect("GRPC_ADDR no valido");

        tokio::spawn(async move {
            info!(%addr, "Iniciando servidor gRPC para Worker Agents");
            if let Err(e) = Server::builder()
                .add_service(ClusterControlServer::new(GrpcHandler { hub: self, context }))
                .serve(addr)
                .await
            {
                error!("Fallo critico en servidor gRPC: {e:?}");
            }
        });
    }
}

struct GrpcHandler {
    hub: Arc<ClusterHub>,
    context: Context,
}

struct NodeRegistrationColumns;

impl Columns<Node> for NodeRegistrationColumns {
    fn names(self) -> Vec<&'static str> {
        let mut names = (
            Node::hostname,
            Node::wg_ip,
            Node::arch,
            Node::status,
            Node::cpu_cores,
            Node::cpu_used_percent,
        )
            .names();
        names.extend(
            (
                Node::ram_total_mb,
                Node::ram_free_mb,
                Node::disk_free_gb,
                Node::temp_celsius,
                Node::last_seen,
            )
                .names(),
        );
        names
    }
}

type SyncResponseStream =
    Pin<Box<dyn Stream<Item = Result<ControlToAgent, Status>> + Send + 'static>>;

#[tonic::async_trait]
impl ClusterControl for GrpcHandler {
    type StreamSyncStream = SyncResponseStream;

    async fn stream_sync(
        &self,
        request: Request<Streaming<AgentToControl>>,
    ) -> Result<Response<Self::StreamSyncStream>, Status> {
        self.context.clone().scope(self.handle_stream_sync(request)).await
    }
}

impl GrpcHandler {
    async fn handle_stream_sync(
        &self,
        request: Request<Streaming<AgentToControl>>,
    ) -> Result<Response<SyncResponseStream>, Status> {
        let mut inbound = request.into_inner();

        // 1. Validar Handshake inicial
        let first_msg = inbound
            .next()
            .await
            .ok_or_else(|| Status::invalid_argument("Stream cerrado antes del Handshake"))?
            .map_err(|e| Status::internal(e.to_string()))?;

        let handshake = match first_msg.payload {
            Some(AgentPayload::Handshake(hs)) => hs,
            _ => return Err(Status::invalid_argument("Se esperaba Handshake inicial")),
        };

        if handshake.join_token != self.hub.join_token {
            warn!(node_id = %handshake.node_id, "Intento de conexion con JOIN_TOKEN invalido");
            return Err(Status::unauthenticated("JOIN_TOKEN invalido"));
        }

        let node_id = handshake.node_id.clone();
        let now = unix_now();

        // 2. Registrar o actualizar nodo en SQLite
        let node = row!(Node {
            id: node_id.clone(),
            hostname: handshake.hostname,
            wg_ip: handshake.wg_ip,
            arch: handshake.arch,
            status: "online".to_string(),
            cpu_cores: 0,
            cpu_used_percent: 0.0,
            ram_total_mb: 0,
            ram_free_mb: 0,
            disk_free_gb: 0,
            temp_celsius: 0.0,
            last_seen: now,
        });
        Node::upsert(
            [node],
            [Node::id],
            NodeRegistrationColumns,
        )
        .await
        .map_err(|e| {
            error!(%node_id, error = %e, "No se pudo registrar el nodo");
            Status::internal("No se pudo registrar el nodo")
        })?;

        // 3. Crear canal de envio hacia el agente y registrarlo en memoria
        let (tx_out, rx_out) = mpsc::channel::<ControlToAgent>(128);
        self.hub.active_nodes.insert(node_id.clone(), tx_out);
        self.hub
            .notify_scheduler(ScheduleEvent::NodeOnline(node_id.clone()))
            .await;

        info!(%node_id, "Worker Agent conectado al Control Plane");

        // 4. Procesar Heartbeats y LogChunks en segundo plano
        let hub = self.hub.clone();
        let tracked_node_id = node_id.clone();

        laravel::task::spawn(async move {
            while let Some(Ok(msg)) = inbound.next().await {
                match msg.payload {
                    Some(AgentPayload::Heartbeat(hb)) => {
                        if let Some(m) = hb.metrics {
                            if let Err(e) = update!(Node::query().filter(Node::id.eq(&tracked_node_id)) {
                                status: "online",
                                cpu_cores: m.cpu_cores as i32,
                                cpu_used_percent: m.cpu_used_percent,
                                ram_total_mb: m.ram_total_mb as i64,
                                ram_free_mb: m.ram_free_mb as i64,
                                disk_free_gb: m.disk_free_gb as i64,
                                temp_celsius: m.temp_celsius,
                                last_seen: unix_now(),
                            }).await {
                                error!(node_id = %tracked_node_id, error = %e, "No se pudieron actualizar las metricas del nodo");
                            }
                        }

                        for c in hb.containers {
                            if let Err(e) = update!(Placement::query().filter(Placement::id.eq(&c.placement_id)) {
                                container_id: c.container_id,
                                host_port: c.host_port as i32,
                                config_version: c.config_version as i32,
                                state: c.state,
                                health_status: c.health_status,
                                cpu_percent: c.cpu_percent,
                                memory_mb: c.memory_mb as i64,
                            }).await {
                                error!(placement_id = %c.placement_id, error = %e, "No se pudo actualizar el placement");
                            }
                        }
                    }
                    Some(AgentPayload::LogChunk(chunk)) => {
                        let _ = hub.log_broadcast.send(LiveLogEvent {
                            placement_id: chunk.placement_id,
                            stream_type: chunk.stream_type,
                            line: chunk.line,
                        });
                    }
                    _ => {}
                }
            }

            // Limpieza al desconectarse el agente
            warn!(node_id = %tracked_node_id, "Worker Agent desconectado");
            hub.active_nodes.remove(&tracked_node_id);
            if let Err(e) = update!(Node::query().filter(Node::id.eq(&tracked_node_id)) {
                status: "offline",
            }).await {
                error!(node_id = %tracked_node_id, error = %e, "No se pudo marcar el nodo como desconectado");
            }
            hub.notify_scheduler(ScheduleEvent::NodeOffline(tracked_node_id))
                .await;
        });

        Ok(Response::new(Box::pin(ReceiverStream::new(rx_out).map(Ok))))
    }
}

fn unix_now() -> i64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .unwrap_or_default()
        .as_secs() as i64
}