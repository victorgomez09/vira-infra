use std::time::Duration;

use dashmap::DashMap;
use reqwest::{Client, redirect::Policy};

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum HealthState {
    Starting,
    Healthy,
    Unhealthy
}

impl HealthState {
    pub fn as_str(&self) -> &'static str {
        match self {
            HealthState::Starting => "starting",
            HealthState::Healthy => "healthy",
            HealthState::Unhealthy => "unhealthy",
        }
    }
}

#[derive(Debug, Clone)]
struct ProbeRecord {
    consecutive_ok: u8,
    consecutive_fail: u8,
    state: HealthState,
}

pub struct HealthChecker {
    client: Client,
    records: DashMap<String, ProbeRecord>,
}

impl HealthChecker {
    pub fn new() -> Self {
        let client = Client::builder()
            .timeout(Duration::from_secs(2))
            .redirect(Policy::none())
            .build()
            .expect("No se pudo construir el cliente HTTP de health check");

        Self {
            client,
            records: DashMap::new(),
        }
    }

    pub async fn probe(&self, container_id: &str, host_port: u16, health_path: &str) -> HealthState {
        if health_path.is_empty() {
            self.records.insert(
                container_id.to_string(),
                ProbeRecord { consecutive_ok: 2, consecutive_fail: 0, state: HealthState::Healthy }
            );

            return HealthState::Healthy;
        }

        let path = if health_path.starts_with('/') {
            health_path.to_string()
        } else {
            format!("/{}", health_path)
        };

        let url = format!("http://127.0.0.1:{}{}", host_port, path);
        let is_ok = match self.client.get(&url).send().await {
            Ok(resp) => resp.status().is_success(),
            Err(_) => false,
        };

        let mut entry = self.records
            .entry(container_id.to_string())
            .or_insert(ProbeRecord { consecutive_ok: 0, consecutive_fail: 0, state: HealthState::Starting });

        if is_ok {
            entry.consecutive_ok = entry.consecutive_ok.saturating_add(1);
            entry.consecutive_fail = 0;
            if entry.consecutive_ok >= 2 {
                entry.state = HealthState::Healthy;
            }
        } else {
            entry.consecutive_fail = entry.consecutive_fail.saturating_add(1);
            entry.consecutive_ok = 0;
            if entry.consecutive_fail >= 3 {
                entry.state = HealthState::Unhealthy;
            }
        }

        entry.state.clone()
    }

    pub fn current_state(&self, container_id: &str) -> HealthState {
        self.records
            .get(container_id)
            .map(|r| r.state.clone())
            .unwrap_or(HealthState::Starting)
    }

    pub fn forget(&self, container_id: &str) {
        self.records.remove(container_id);
    }
}