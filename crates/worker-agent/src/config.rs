use anyhow::{Context, Ok, Result};
use std::{env, fs, path::Path};
use uuid::Uuid;

#[derive(Debug, Clone)]
pub struct AgentConfig {
    pub node_id: String,
    pub control_plane_url: String,
    pub join_token: String,
    pub wg_ip: String,
    pub docker_socket: String,
}

impl AgentConfig {
    pub fn from_env() -> Result<Self> {
        let node_id = _load_or_create_node_id("/var/lib/paas/node_id")
            .unwrap_or_else(|_| Uuid::new_v4().to_string());

        Ok(Self {
            node_id,
            control_plane_url: env::var("CONTROL_PLANE_URL")
                .unwrap_or_else(|_| "http://127.0.0.1:50051".to_string()),
            join_token: env::var("JOIN_TOKEN").unwrap_or_else(|_| "dev-token".to_string()),
            wg_ip: env::var("WG_IP").unwrap_or_else(|_| "127.0.0.1".to_string()),
            docker_socket: env::var("DOCKER_SOCKET").unwrap_or_else(|_| "/var/run/docker.sock".to_string()),
        })
    }
}

fn _load_or_create_node_id(path_str: &str) -> Result<String> {
    let path = Path::new(path_str);
    if path.exists() {
        let id = fs::read_to_string(path)?.trim().to_string();
        if !id.is_empty() {
            return Ok(id);
        }
    }

    if let Some(parent) = path.parent() {
        fs::create_dir_all(parent).context("No se pudo crear directorio para node_id")?;
    }

    let new_id = Uuid::new_v4().to_string();
    fs::write(path, &new_id)?;
    Ok(new_id)
}