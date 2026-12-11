
use laravel::model::model;

#[model]
pub struct App {
    pub id: String,
    pub name: String,
    pub slug: String,
    pub image: String,
    pub replicas: i32,
    pub min_replicas: i32,
    pub max_replicas: i32,
    pub target_cpu_percent: f32,
    pub cpu_millicores: i64,
    pub memory_bytes: i64,
    pub internal_port: i32,
    pub health_path: String,
    pub config_version: i32,
}