use laravel::prelude::*;
use serde_json::json;

use crate::http::handlers::{app::AppHandler, env::EnvHandler, log::LogHandler, node::NodeHandler};

pub fn routes(route: &mut Router) {
    route.get("/version", async || Json(json!({ "laravel": laravel::VERSION })));
    
    // Nodos del cluster
    route.prefix("/nodes").group(|route| {
        route.get("/", NodeHandler::find_all);
        route.get("/{id}", NodeHandler::find_by_id);
        route.delete("/{id}", NodeHandler::delete);
    });

    route.prefix("/apps").group(|route| {
        route.get("/", AppHandler::find_all);
        route.get("/{id}", AppHandler::find_by_id);
        route.get("/{id}/logs", LogHandler::stream);
        route.post("/", AppHandler::store);
        route.put("/{id}", AppHandler::update);
        route.delete("/{id}", AppHandler::destroy);
    });

    route.prefix("/env").group(|route| {
        route.get("/{app_id}", EnvHandler::find_all);
        route.post("/{app_id}", EnvHandler::upsert);
        route.delete("/{app_id}/{key}", EnvHandler::destroy);
    });
}
