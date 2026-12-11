use laravel::{container::Inject, http::{Json, StatusCode}, model::{create, update}, routing::Params, str::Uuid, validation::Validate};
use serde::Deserialize;
use serde_json::{json, Value};

use crate::{models::{App, Placement}, services::{ClusterHub, ScheduleEvent}};

#[derive(Deserialize, Validate)]
pub struct CreateAppPayload {
    pub name: String,
    pub slug: String,
    pub image: String,
    pub replicas: Option<i32>,
    pub min_replicas: Option<i32>,
    pub max_replicas: Option<i32>,
    pub target_cpu_percent: Option<f32>,
    pub cpu_millicores: Option<i64>,
    pub memory_bytes: Option<i64>,
    pub internal_port: Option<i32>,
    pub health_path: Option<String>,
}

#[derive(Deserialize, Validate)]
pub struct UpdateAppPayload {
    pub image: Option<String>,
    pub replicas: Option<i32>,
    pub min_replicas: Option<i32>,
    pub max_replicas: Option<i32>,
    pub target_cpu_percent: Option<f32>,
    pub cpu_millicores: Option<i64>,
    pub memory_bytes: Option<i64>,
    pub health_path: Option<String>,
}

pub struct AppHandler;

impl AppHandler {
    pub async fn find_all() -> Result<Json<serde_json::Value>, laravel::Error> {
        let apps = App::query().order_by(App::name.asc()).get().await?;

        Ok(Json(json!({ "data": apps })))
    }

    pub async fn find_by_id(Params(id): Params<String>) -> Result<Json<serde_json::Value>, laravel::Error> {
        let app = App::query().find(&id).await?;
        let placements = Placement::query().filter(Placement::app_id.eq(id)).get().await?;

        Ok(Json(json!({ "data": {
            "app": app,
            "placements": placements
        } })))
    }

    pub async fn store(hub: Inject<ClusterHub>, Json(payload): Json<CreateAppPayload>) -> Result<(StatusCode, Json<Value>), laravel::Error> {
        let app_id = Uuid::new_v4().to_string();
        let replicas = payload.replicas.unwrap_or(1).max(0);

        let app = create!(App {
            id: app_id.clone(),
            name: payload.name,
            slug: payload.slug,
            image: payload.image,
            replicas,
            min_replicas: payload.min_replicas.unwrap_or(replicas),
            max_replicas: payload.max_replicas.unwrap_or(replicas),
            target_cpu_percent: payload.target_cpu_percent.unwrap_or(75.0),
            cpu_millicores: payload.cpu_millicores.unwrap_or(500),
            memory_bytes: payload.memory_bytes.unwrap_or(256 * 1024 * 1024),
            internal_port: payload.internal_port.unwrap_or(80),
            health_path: payload.health_path.unwrap_or_else(|| "/".to_string()),
            config_version: 1,
        }).await?;

        hub.notify_scheduler(ScheduleEvent::AppUpdated(app_id)).await;

        return Ok((StatusCode::CREATED, Json(json!({ "data": app }))));
    }

    pub async fn update(Params(id): Params<String>, hub: Inject<ClusterHub>, Json(payload): Json<UpdateAppPayload>) -> Result<(StatusCode, Json<Value>), laravel::Error> {
        let app = App::query().find_or_fail(&id).await?;

        // Si cambia imagen, CPU, RAM o health_path, incrementamos config_version para disparar Rolling Update
        let triggers_rollout = payload.image.is_some()
            || payload.cpu_millicores.is_some()
            || payload.memory_bytes.is_some()
            || payload.health_path.is_some();
        
        let next_version = if triggers_rollout {
            app.config_version + 1
        } else {
            app.config_version
        };

        update!(App::query().filter(App::id.eq(&id)) {
            image: payload.image.unwrap_or(app.image),
            replicas: payload.replicas.unwrap_or(app.replicas),
            min_replicas: payload.min_replicas.unwrap_or(app.min_replicas),
            max_replicas: payload.max_replicas.unwrap_or(app.max_replicas),
            target_cpu_percent: payload.target_cpu_percent.unwrap_or(app.target_cpu_percent),
            cpu_millicores: payload.cpu_millicores.unwrap_or(app.cpu_millicores),
            memory_bytes: payload.memory_bytes.unwrap_or(app.memory_bytes),
            health_path: payload.health_path.unwrap_or(app.health_path),
            config_version: next_version,
        }).await?;

        hub.notify_scheduler(ScheduleEvent::AppUpdated(id.clone())).await;

        Ok((StatusCode::OK, Json(json!({ "data": App::query().find(&id).await? }))))
    }

    pub async fn destroy(Params(id): Params<String>, hub: Inject<ClusterHub>) -> Result<StatusCode, laravel::Error> {
        App::query().filter(App::id.eq(id.clone())).delete().await?;

        hub.notify_scheduler(ScheduleEvent::AppUpdated(id)).await;
        
        Ok(StatusCode::NO_CONTENT)
    }
}