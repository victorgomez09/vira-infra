use bollard::query_parameters::StartContainerOptions;

#[path = "runtime/docker.rs"]
mod docker;
#[path = "runtime/types.rs"]
mod types;
#[path = "runtime/utils.rs"]
mod utils;
#[path = "db/sqlite.rs"]
mod sqlite;
#[path = "engine/reconciler.rs"]
mod reconciler;

#[tokio::main]
async fn main() {
    let conn = sqlite::connect_to_sqlite().unwrap();
    sqlite::apply_migrations(&conn).unwrap();
    
    match docker::connect_to_docker() {
        Ok(docker) => {
            reconciler::reconcile(&docker);
            let version = docker.version().await.unwrap();
            println!("Connected to Docker successfully: {:?}", version.components.unwrap().first());

            docker::_stop_and_remove_container(&docker, "pruebas", 10).await;
            docker::_create_container(&docker, types::CreateContainerSpec {name:"pruebas".to_string(),image:"nginx:latest".to_string(),container_ports: std::iter::once(("tcp".to_string(), 80)).collect(), replicas: 1, env_vars: None, command: None, working_dir: None, cpu_min: None, memory_limit: None }).await.unwrap();
            docker::_start_container(&docker, "pruebas", StartContainerOptions::default()).await.unwrap();
            let containers = docker::list_containers(&docker, bollard::query_parameters::ListContainersOptions::default()).await.unwrap();
            containers.iter().for_each(|c| println!("container managed: {}", c.names.as_ref().unwrap_or(&vec![]).join(", ")));
        }
        Err(e) => {
            println!("Failed to connect to Docker: {:?}", e);
        }
    }

    // match docker::connect_to_podman() {
    //     Ok(podman) => {
    //         let version = podman.version().await.unwrap();
    //         println!("Connected to Podman successfully: {:?}", version.components.unwrap().first());
    //     }
    //     Err(e) => {
    //         println!("Failed to connect to Podman: {:?}", e);
    //     }
    // }

    shutdown_signal().await;
    println!("Shutdown signal received, exiting.");
}

async fn shutdown_signal() {
    let ctrl_c = async {
        tokio::signal::ctrl_c()
            .await
            .expect("No se pudo registrar handler de Ctrl+C");
    };

    #[cfg(unix)]
    let terminate = async {
        tokio::signal::unix::signal(tokio::signal::unix::SignalKind::terminate())
            .expect("No se pudo registrar handler de SIGTERM")
            .recv()
            .await;
    };

    #[cfg(not(unix))]
    let terminate = std::future::pending::<()>();

    tokio::select! {
        _ = ctrl_c => {},
        _ = terminate => {},
    }
}