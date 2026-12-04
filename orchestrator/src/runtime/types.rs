pub struct CreateContainerSpec {
    pub name: String,
    pub image: String,
    pub env_vars: Option<Vec<String>>,
    pub command: Option<Vec<String>>,
    pub working_dir: Option<String>,
    pub cpu_min: Option<i64>,
    pub memory_limit: Option<i64>,
    pub container_ports: std::collections::HashMap<String, u16>,
    pub replicas: i32,
}