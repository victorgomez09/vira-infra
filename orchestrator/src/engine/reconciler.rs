use std::time::Duration;

use bollard::plugin::ContainerSummaryStateEnum;

use crate::{docker, sqlite, types};


pub fn reconcile(docker: &bollard::Docker) {
    let interval = tokio::time::interval(Duration::from_secs(5));
    
    let docker = docker.clone();
    tokio::spawn(async move {
        let mut interval = interval;
        loop {
            interval.tick().await;
            let conn = sqlite::connect_to_sqlite().unwrap();
            let apps = sqlite::list_apps(&conn).unwrap();
            println!("Apps: {:?}", apps);

            let containers = docker::list_containers(&docker, bollard::query_parameters::ListContainersOptions { all: true, limit: None, size: false, filters: None }).await.unwrap();

            // Reconcile apps with running containers, ensuring each app has the desired number of replicas running and apply CrashLoopBackOff
            if !apps.is_empty() {
                for app in apps {
                // check if the container number match with the app number, if match check if status is up and compare with desired replicas
                let running_containers: Vec<_> = containers.iter().filter(|c| c.labels.as_ref().map_or(false, |labels| labels.get("io.vira.app.id").map_or(false, |id| id == &app.0.to_string()))).collect();
                if running_containers.len() as i32 != app.3 {
                    println!("App {} has a mismatch in desired vs running containers: {}/{}", app.1, running_containers.len(), app.3);
                    // run additional containers to match the desired replicas
                    for index in 0..(app.3 - running_containers.len() as i32) {
                        // map app.4 (ports) to a HashMap<String, u16>
                        let ports: std::collections::HashMap<String, u16> = app.4.split(',').map(|p| {
                            let parts: Vec<&str> = p.split(':').collect();
                            (parts[0].to_string(), parts[1].parse::<u16>().unwrap())
                        }).collect();
                        docker::_create_container(&docker, types::CreateContainerSpec {
                            name: format!("{}-{}", app.1.clone(), index),
                            image: app.2.clone(),
                            replicas: 1,
                            container_ports: ports,
                            cpu_min: app.5,
                            memory_limit: app.6,
                            env_vars: None,
                            command: None,
                            working_dir: None,
                        }).await.unwrap();
                    }
                } else {
                    let all_up = running_containers.iter().all(|c| c.state.as_ref().map_or(false, |state| state == &ContainerSummaryStateEnum::RUNNING));
                    if !all_up {
                        println!("App {} has containers not in running state", app.1);
                    }
                }
                }
            }
        }
    });
}