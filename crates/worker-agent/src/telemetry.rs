use shared::proto::NodeMetrics;
use sysinfo::{Disks, System};
use tokio::{fs, sync::Mutex};

use crate::runtime::ContainerRuntime;

pub struct TelemetryCollector {
    sys: Mutex<System>,
    disks: Mutex<Disks>,
}

impl TelemetryCollector {
    pub fn new() -> Self {
        let mut sys = System::new_all();
        sys.refresh_all();

        let disks = Disks::new_with_refreshed_list();

        Self {
            sys: Mutex::new(sys),
            disks: Mutex::new(disks),
        }
    }

    pub async fn collect_node_metrics(&self) -> NodeMetrics {
        let (cpu_cores, cpu_used_percent, ram_total_mb, ram_free_mb) = {
            let mut sys = self.sys.lock().await;
            sys.refresh_cpu_usage();
            sys.refresh_memory();

            (
                sys.cpus().len() as u32,
                sys.global_cpu_usage(),
                sys.total_memory() / 1_048_576,
                sys.available_memory() / 1_048_576,
            )
        };

        let (disk_total_gb, disk_free_gb) = {
            let mut disks = self.disks.lock().await;
            disks.refresh(true);

            disks
                .list()
                .iter()
                .find(|d| d.mount_point().to_str() == Some("/"))
                .map(|d| {
                    (
                        d.total_space() / 1_073_741_824,
                        d.available_space() / 1_073_741_824,
                    )
                })
                .unwrap_or((0, 0))
        };

        let temp_celsius = read_soc_temperature().await;
        let uptime_seconds = System::uptime();

        NodeMetrics {
            cpu_cores,
            cpu_used_percent,
            ram_total_mb,
            ram_free_mb,
            disk_total_gb,
            disk_free_gb,
            temp_celsius,
            uptime_seconds,
        }
    }

    pub async fn collect_container_stats(
        &self,
        runtime: &ContainerRuntime,
        container_id: &str,
    ) -> (f32, u64) {
        runtime.get_container_stats(container_id).await.unwrap_or((0.0, 0))
    }
}

async fn read_soc_temperature() -> f32 {
    match fs::read_to_string("/sys/class/thermal/thermal_zone0/temp").await {
        Ok(raw) => raw.trim().parse::<f32>().map(|v| v / 1000.0).unwrap_or(0.0),
        Err(_) => 0.0,
    }
}