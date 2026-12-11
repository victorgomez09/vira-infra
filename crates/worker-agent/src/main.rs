mod config;
mod health;
mod reconciler;
mod runtime;
mod secrets;
mod telemetry;
mod uplink;

use anyhow::Result;
use config::AgentConfig;
use runtime::ContainerRuntime;
use shared::proto::{ContainerSpec, DesiredStateUpdate, SecretFile};
use std::{collections::HashMap, sync::Arc, time::Duration};
use tracing::info;

use crate::{
    health::HealthChecker, reconciler::{AgentState, Reconciler}, telemetry::TelemetryCollector, uplink::UplinkClient,
};

#[tokio::main]
async fn main() -> Result<()> {
    tracing_subscriber::fmt::init();

    let cfg = AgentConfig::from_env()?;
    let runtime = Arc::new(ContainerRuntime::connect(Some(&cfg.docker_socket.to_string())).await?);
    let health = Arc::new(HealthChecker::new());
    let telemetry = Arc::new(TelemetryCollector::new());
    let state = Arc::new(AgentState::new());

    let metrics = telemetry.collect_node_metrics().await;
    info!(
        node_id = %cfg.node_id,
        cores = metrics.cpu_cores,
        ram_free_mb = metrics.ram_free_mb,
        temp_c = metrics.temp_celsius,
        "Telemetría inicial del nodo lista"
    );

    // Simulación de estado inicial (v1)
    let mut env_vars = HashMap::new();
    env_vars.insert("APP_ENV".to_string(), "production".to_string());

    let spec_v1 = ContainerSpec {
        placement_id: "test-placement-001".to_string(),
        app_id: "app-001".to_string(),
        app_slug: "nginx-demo".to_string(),
        image: "nginx:alpine".to_string(),
        config_version: 1,
        internal_port: 80,
        health_path: "/".to_string(),
        cpu_millicores: 250,
        memory_bytes: 64 * 1024 * 1024,
        env_vars,
        secret_files: vec![SecretFile {
            filename: "api_secret.txt".to_string(),
            mount_path: "/etc/secrets/api_secret.txt".to_string(),
            content: b"secreto-v1".to_vec(),
        }],
    };

    {
        let mut desired = state.desired_state.write().unwrap();
        *desired = Some(DesiredStateUpdate {
            revision: 1,
            containers: vec![spec_v1],
        });
    }

    let reconciler = Reconciler::new(state.clone(), runtime.clone(), health, telemetry.clone());

    let uplink = UplinkClient::new(cfg, state, runtime, telemetry);

    // Ambos bucles corren concurrentemente de forma indefinida
    tokio::join!(reconciler.run_loop(), uplink.run_forever());
    
    Ok(())
}
