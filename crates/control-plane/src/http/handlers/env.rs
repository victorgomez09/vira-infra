use laravel::model::create;
use laravel::str::Uuid;
use laravel::{container::Inject, http::Json, model::update, routing::Params, validation::Validate};
use serde::{Serialize, Deserialize};
use serde_json::{Value, json};

use crate::models::App;
use crate::{models::EnvVar, services::{ClusterHub, ScheduleEvent}};

#[derive(Deserialize, Validate)]
pub struct UpsertEnvPayload {
    pub key: String,
    pub value: String,
    pub is_secret: Option<bool>,
    pub is_file: Option<bool>,
    pub mount_path: Option<String>,
}

#[derive(Serialize)]
pub struct EnvVarDto {
    pub id: String,
    pub key: String,
    pub value: String,
    pub is_secret: bool,
    pub is_file: bool,
    pub mount_path: Option<String>,
}

pub struct EnvHandler;

impl EnvHandler {
    pub async fn find_all(Params(app_id): Params<String>, hub: Inject<ClusterHub>) -> Result<Json<Value>, laravel::Error> {
        let env_vars = EnvVar::query().filter(EnvVar::app_id.eq(app_id.clone())).get().await?;

        let mut dtos = Vec::with_capacity(env_vars.len());
        for v in env_vars {
            let display_value = if v.is_secret {
                "*********".to_string()
            } else {
                hub.vault.decrypt(&v.value_ciphertext, &v.nonce)
                .map(|bytes| String::from_utf8_lossy(&bytes).to_string())
                .unwrap_or_else(|_| "<error-decrypt>".to_string())
            };
            dtos.push(EnvVarDto {
                id: v.id,
                key: v.key,
                value: display_value,
                is_secret: v.is_secret,
                is_file: v.is_file,
                mount_path: v.mount_path,
            });
        }

        Ok(Json(json!({ "data": dtos })))
    }

    pub async fn upsert(Params(app_id): Params<String>, hub: Inject<ClusterHub>, Json(payload): Json<UpsertEnvPayload>) -> Result<Json<Value>, laravel::Error> {
        let _app = App::query().find(app_id.clone()).await?;

        let (ciphertext, nonce) = hub.vault.encrypt(payload.value.as_bytes())?;

        let existing_env_var = EnvVar::query().filter(EnvVar::app_id.eq(app_id.clone())).filter(EnvVar::key.eq(payload.key.clone())).first().await?;
        if existing_env_var.is_none() {
            create!(EnvVar {
                id: Uuid::new_v4().to_string(),
                app_id: app_id.clone(),
                key: payload.key.clone(),
                value_ciphertext: ciphertext,
                nonce,
                is_secret: payload.is_secret.unwrap_or(false),
                is_file: payload.is_file.unwrap_or(false),
                mount_path: payload.mount_path.clone(),
            }).await?;
        } else {
            update!(EnvVar::query().filter(EnvVar::app_id.eq(app_id.clone())).filter(EnvVar::key.eq(payload.key.clone())) {
                value_ciphertext: ciphertext,
                nonce,
                is_secret: payload.is_secret.unwrap_or(false),
                is_file: payload.is_file.unwrap_or(false),
                mount_path: payload.mount_path.clone(),
            }).await?;
        }
        
        // Incrementar config_version que dispara el Rolling Update en low Worker Agents
        update!(App::query().filter(App::id.eq(app_id.clone())) {
            config_version += 1,
        }).await?;

        hub.notify_scheduler(ScheduleEvent::AppUpdated(app_id)).await;

        Ok(Json(json!({ "status": "ok" })))
    }

    pub async fn destroy(Params((app_id, key)): Params<(String, String)>, hub: Inject<ClusterHub>) -> Result<Json<Value>, laravel::Error> {
        EnvVar::query().filter(EnvVar::app_id.eq(app_id.clone())).filter(EnvVar::key.eq(key.clone())).delete().await?;

        // Incrementar config_version que dispara el Rolling Update en low Worker Agents
        update!(App::query().filter(App::id.eq(app_id.clone())) {
            config_version += 1,
        }).await?;

        hub.notify_scheduler(ScheduleEvent::AppUpdated(app_id)).await;

        Ok(Json(json!({ "status": "ok" })))
    }
}