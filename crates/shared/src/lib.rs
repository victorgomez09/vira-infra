pub mod proto {
    tonic::include_proto!("cluster");
}

pub const LABEL_MANAGED: &str = "paas.managed";
pub const LABEL_APP_ID: &str = "paas.app.id";
pub const LABEL_PLACEMENT_ID: &str = "paas.placement.id";
pub const LABEL_CONFIG_VERSION: &str = "paas.config.version";