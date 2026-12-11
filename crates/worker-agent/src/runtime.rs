use anyhow::{Context, Result, anyhow};
use bollard::container::{
    Config, CreateContainerOptions, ListContainersOptions, RemoveContainerOptions,
    StartContainerOptions, StopContainerOptions,
};
use bollard::image::CreateImageOptions;
use bollard::secret::HostConfigLogConfig;
use bollard::service::{ContainerSummary, HostConfig, PortBinding};
use bollard::{API_DEFAULT_VERSION, Docker};
use futures_util::StreamExt;
use shared::proto::ContainerSpec;
use shared::{LABEL_APP_ID, LABEL_CONFIG_VERSION, LABEL_MANAGED, LABEL_PLACEMENT_ID};
use std::collections::HashMap;
use std::env;
use tracing::{info, warn};

pub struct ContainerRuntime {
    docker: Docker,
}

impl ContainerRuntime {
    pub async fn connect(custom_socket: Option<&str>) -> Result<Self> {
        let docker = if let Some(path) = custom_socket {
            Docker::connect_with_unix(path, 120, API_DEFAULT_VERSION)?
        } else if let Ok(default_docker) = Docker::connect_with_socket_defaults() {
            if default_docker.ping().await.is_ok() {
                default_docker
            } else {
                return Err(anyhow::anyhow!("Failed to connect to Docker"));
            }
        } else {
            Self::connect_podman_rootless()?
        };

        docker
            .ping()
            .await
            .context("No se pudo conectar con el daemon de Docker ni Podman")?;

        info!("Conectado correctamente al motor de contenedores");
        Ok(Self { docker })
    }

    fn connect_podman_rootless() -> Result<Docker> {
        let runtime_dir = env::var("XDG_RUNTIME_DIR").unwrap_or_else(|_| "/run/user/1000".into());
        let podman_sock = format!("{}/podman/podman.sock", runtime_dir);
        Docker::connect_with_unix(&podman_sock, 120, API_DEFAULT_VERSION)
            .context("Fallo conectando al socket rootless de Podman")
    }

    pub async fn pull_image(&self, image: &str) -> Result<()> {
        let force_pull = image.ends_with(":latest") || !image.contains(":");
        if !force_pull && self.docker.inspect_image(image).await.is_ok() {
            return Ok(());
        }

        info!(%image, "Pulling image");
        let options = Some(CreateImageOptions {
            from_image: image,
            ..Default::default()
        });

        let mut stream = self.docker.create_image(options, None, None);
        while let Some(chunk) = stream.next().await {
            let info = chunk.context("Error de red descargando imagen")?;
            if let Some(err) = info.error {
                return Err(anyhow!("Error del registro Docker: {}", err));
            }
        }
        Ok(())
    }

    pub async fn spawn_container(
        &self,
        spec: &ContainerSpec,
        secret_binds: Vec<String>,
    ) -> Result<(String, u16)> {
        self.pull_image(&spec.image).await?;

        let container_name = format!(
            "paas-{}-{}-{}",
            spec.app_slug,
            &spec.placement_id.chars().take(8).collect::<String>(),
            spec.config_version
        );

        let mut labels = HashMap::new();
        labels.insert(LABEL_MANAGED.to_string(), true.to_string());
        labels.insert(LABEL_APP_ID.to_string(), spec.app_id.clone());
        labels.insert(LABEL_PLACEMENT_ID.to_string(), spec.placement_id.clone());
        labels.insert(
            LABEL_CONFIG_VERSION.to_string(),
            spec.config_version.to_string(),
        );

        let env_vec: Vec<String> = spec
            .env_vars
            .iter()
            .map(|(k, v)| format!("{}={}", k, v))
            .collect();
        let port_key = format!("{}/tcp", spec.internal_port);
        let mut exposed_ports = HashMap::new();
        exposed_ports.insert(port_key.clone(), HashMap::new());

        let mut port_bindings = HashMap::new();
        port_bindings.insert(
            port_key.clone(),
            Some(vec![PortBinding {
                host_ip: Some("0.0.0.0".into()),
                host_port: Some("0".to_string()), // Puerto dinamico libre
            }]),
        );

        let mut log_opts = HashMap::new();
        log_opts.insert("max-size".to_string(), "10m".to_string());
        log_opts.insert("max-file".to_string(), "3".to_string());

        let mem_bytes = spec.memory_bytes as i64;
        let host_config = HostConfig {
            port_bindings: Some(port_bindings),
            binds: if secret_binds.is_empty() {
                None
            } else {
                Some(secret_binds)
            },
            nano_cpus: Some((spec.cpu_millicores * 1_000_000) as i64),
            memory: Some(mem_bytes),
            memory_swap: Some(mem_bytes), // Desactiva swap en el contenedor
            pids_limit: Some(256),
            log_config: Some(HostConfigLogConfig {
                typ: Some("json-file".to_string()),
                config: Some(log_opts),
            }),
            ..Default::default()
        };

        let config = Config {
            image: Some(spec.image.clone()),
            env: Some(env_vec),
            labels: Some(labels),
            exposed_ports: Some(exposed_ports),
            host_config: Some(host_config),
            ..Default::default()
        };

        let create_opts = Some(CreateContainerOptions {
            name: container_name,
            platform: None,
        });

        let created = self.docker.create_container(create_opts, config).await?;
        self.docker
            .start_container(&created.id, None::<StartContainerOptions<String>>)
            .await?;

        let host_port = self.get_assigned_port(&created.id, &port_key).await?;
        info!(id = %created.id, port = host_port, "Contenedor iniciado");

        Ok((created.id, host_port))
    }

    pub async fn get_assigned_port(&self, container_id: &str, port_key: &str) -> Result<u16> {
        let inspect = self.docker.inspect_container(container_id, None).await?;
        let port_str = inspect
            .network_settings
            .and_then(|ns| ns.ports)
            .and_then(|ports| ports.get(port_key).cloned())
            .flatten()
            .and_then(|bindings| bindings.first().cloned())
            .and_then(|b| b.host_port)
            .context("No se encontró puerto asignado por el host")?;

        port_str
            .parse::<u16>()
            .context("Puerto de host inválido devuelto por Docker")
    }

    pub async fn list_managed(&self) -> Result<Vec<ContainerSummary>> {
        let mut filters = HashMap::new();
        filters.insert("label".to_string(), vec![format!("{}=true", LABEL_MANAGED)]);

        let options = Some(ListContainersOptions {
            all: true,
            filters,
            ..Default::default()
        });

        Ok(self.docker.list_containers(options).await?)
    }

    pub async fn stop_and_remove(&self, container_id: &str) -> Result<()> {
        if let Err(e) = self
            .docker
            .stop_container(container_id, Some(StopContainerOptions { t: 15 }))
            .await
        {
            warn!(%container_id, "Aviso deteniendo contenedor (puede estar ya detenido): {e}");
        }

        self.docker
            .remove_container(
                container_id,
                Some(RemoveContainerOptions {
                    force: true,
                    v: true,
                    ..Default::default()
                }),
            )
            .await?;

        Ok(())
    }

    pub async fn get_container_stats(&self, container_id: &str) -> Result<(f32, u64)> {
        use bollard::container::StatsOptions;

        let mut stream = self.docker.stats(
            container_id,
            Some(StatsOptions {
                stream: false,
                one_shot: true,
            }),
        );

        if let Some(Ok(stats)) = stream.next().await {
            let cpu_delta = stats
                .cpu_stats
                .cpu_usage
                .total_usage
                .saturating_sub(stats.precpu_stats.cpu_usage.total_usage)
                as f64;

            let system_delta = stats
                .cpu_stats
                .system_cpu_usage
                .unwrap_or(0)
                .saturating_sub(stats.precpu_stats.system_cpu_usage.unwrap_or(0))
                as f64;

            let online_cpus = stats.cpu_stats.online_cpus.unwrap_or(1) as f64;
            let cpu_percent = if system_delta > 0.0 {
                ((cpu_delta / system_delta) * online_cpus * 100.0) as f32
            } else {
                0.0
            };

            let mem_mb = stats.memory_stats.usage.unwrap_or(0) / 1_048_576;
            return Ok((cpu_percent, mem_mb));
        }

        Ok((0.0, 0))
    }

    pub async fn stream_logs(
        &self,
        container_id: &str,
        tail: &str) -> impl futures_util::Stream<Item = Result<bollard::container::LogOutput, bollard::errors::Error>> {

        use bollard::container::LogsOptions;

        self.docker.logs(
            container_id,
            Some(LogsOptions {
                follow: true,
                stdout: true,
                stderr: true,
                tail,
                ..Default::default()
            }),
        )
    }    
}
