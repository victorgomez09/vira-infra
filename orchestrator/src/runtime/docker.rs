use std::collections::HashMap;

use anyhow::{Error};
#[cfg(unix)]
use bollard::Docker;
use bollard::{plugin::{ContainerCreateBody, ContainerSummary}, query_parameters::{CreateContainerOptionsBuilder, CreateImageOptionsBuilder, ListContainersOptions, RemoveContainerOptions, StartContainerOptions, StopContainerOptions}};
use futures_util::StreamExt;

use crate::{sqlite, types, utils};

pub fn connect_to_docker() -> Result<Docker, Error> {
    let docker = Docker::connect_with_local_defaults().unwrap();

    Ok(docker)
}

pub fn _connect_to_podman() -> Result<Docker, anyhow::Error> {
    let podman = Docker::connect_with_podman_defaults().unwrap();

    Ok(podman)
}

pub async fn _pull_image(docker: &Docker, image: &str) -> Result<(), Error> {
    let options = CreateImageOptionsBuilder::default()
        .from_image(image)
        .build();

    let mut image_stream = docker.create_image(Some(options), None, None);
    while let Some(item) = image_stream.next().await {
        match item {
            Ok(info) => {
                println!("Pulled image info: {:?}", info);
            }
            Err(e) => {
                println!("Failed to pull image: {:?}", e);
            }
        }
    }

    Ok(())
}

pub async fn _create_container(docker: &Docker, container_options: types::CreateContainerSpec) -> Result<(), Error> {
    let image = &container_options.image;
    let cpu = container_options.cpu_min.map(|cpu_min| (cpu_min * 1024) as i64);
    let memory = container_options.memory_limit;
    let mut exposed_ports: Vec<String> = Vec::with_capacity(container_options.container_ports.len());
    let mut port_bindings: bollard::config::PortMap = HashMap::new();

    for (protocol, &port) in &container_options.container_ports {
        let container_port_key = format!("{}/{}", port, protocol);
        let random_port = utils::get_random_port();
        exposed_ports.push(container_port_key.clone());
        port_bindings.insert(
            container_port_key,
            Some(vec![bollard::config::PortBinding {
                host_ip: None,
                host_port: Some(random_port.to_string()),
            }]),
        );
    }

    let conn = sqlite::connect_to_sqlite().unwrap();
    sqlite::insert_app(
        &conn,
        &container_options.name,
        &image.clone(),
        container_options.replicas,
        &container_options.container_ports.iter().map(|(k, v)| format!("{}:{}", k, v)).collect::<Vec<String>>().join(","),
        cpu,
        memory,
        "1.0",
        &chrono::Utc::now().to_rfc3339(),
    ).unwrap();

    let mut labels: std::collections::HashMap<String, String> = std::collections::HashMap::new();
    labels.insert("io.vira.managed".to_string(), "true".to_string());
    labels.insert("io.vira.app.id".to_string(), sqlite::get_last_inserted_app_id(&conn).to_string());
    labels.insert("io.vira.app.name".to_string(), container_options.name.to_string());
    labels.insert("io.vira.version".to_string(), "1.0".to_string());

    let host_config = bollard::config::HostConfig {
        cpu_shares: cpu,
        memory: memory,
        port_bindings: Some(port_bindings),
        ..Default::default()
    };

    let options = CreateContainerOptionsBuilder::default()
        .name(&container_options.name)
        .build();

    let config = ContainerCreateBody {
        image: Some(image.clone()),
        env: container_options.env_vars,
        cmd: container_options.command,
        working_dir: container_options.working_dir,
        exposed_ports: Some(exposed_ports),
        host_config: Some(host_config),
        labels: Some(labels),
        ..Default::default()
    };

    let container_result = docker.create_container(Some(options), config).await;

    match container_result {
        Ok(_) => {
            println!("Container created successfully.");
            Ok(()) 
        },
        Err(e) => Err(Error::msg(format!("Failed to create container: {:?}", e))),
    }
}

pub async fn _start_container(docker: &Docker, container_name: &str, options: StartContainerOptions) -> Result<(), Error> {
    let start_result = docker.start_container(container_name, Some(options)).await;

    match start_result {
        Ok(_) => {
            println!("Container started successfully.");
            Ok(())
        },
        Err(e) => Err(Error::msg(format!("Failed to start container: {:?}", e))),
    }
}

pub async fn list_containers(docker: &Docker, options: ListContainersOptions) -> Result<Vec<ContainerSummary>, Error> {
    let mut filters = HashMap::new();
    filters.insert("label".to_string(), vec!["io.vira.managed=true".to_string()]);

    let list_result = docker.list_containers(Some(ListContainersOptions {
        all: true,
        filters: Some(filters),
        ..options
    })).await;

    match list_result {
        Ok(containers) => Ok(containers),
        Err(e) => Err(Error::msg(format!("Failed to list containers: {:?}", e))),
    }
}

pub async fn _stop_and_remove_container(docker: &Docker, container_name: &str, timeout_secs: i32) {
    let stop_result = docker.stop_container(container_name, Some(StopContainerOptions {
        t: Some(timeout_secs),
        ..Default::default()
    })).await;

    match stop_result {
        Ok(_) => println!("Container stopped successfully."),
        Err(e) => println!("Failed to stop container: {:?}", e),
    }

    let remove_result = docker.remove_container(container_name, Some(RemoveContainerOptions {
        force: true,
        ..Default::default()
    })).await;

    match remove_result {
        Ok(_) => println!("Container removed successfully."),
        Err(e) => println!("Failed to remove container: {:?}", e),
    }
}