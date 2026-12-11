use laravel::model::model;

#[model]
pub struct Node {
    pub id: String,
    pub hostname: String,
    pub wg_ip: String,
    pub arch: String,
    pub status: String,
    pub cpu_cores: i32,
    pub cpu_used_percent: f32,
    pub ram_total_mb: i64,
    pub ram_free_mb: i64,
    pub disk_free_gb: i64,
    pub temp_celsius: f32,
    pub last_seen: i64,
}