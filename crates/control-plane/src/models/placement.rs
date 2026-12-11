use laravel::model::model;

#[model]
pub struct Placement {
    pub id: String,
    pub app_id: String,
    pub node_id: String,
    pub container_id: Option<String>,
    pub host_port: i32,
    pub config_version: i32,
    pub state: String,
    pub health_status: String,
    pub cpu_percent: f32,
    pub memory_mb: i64,
}