use laravel::prelude::*;
use serde_json::{json};
use crate::{models::Node, services::ClusterHub};

pub struct NodeHandler;

impl NodeHandler {
    pub async fn find_all(_req: Request) -> Result<Json<serde_json::Value>, laravel::Error> {
        let nodes = Node::query().order_by(Node::hostname.asc()).get().await?;
       
        Ok(Json(json!({ "data": nodes })))
    }

    pub async fn find_by_id(Params(id): Params<String>) -> Result<Json<serde_json::Value>, laravel::Error> {
        let node = Node::query().find(&id).await?;
       
        Ok(Json(json!({ "data": node })))
    }

    pub async fn delete(Params(id): Params<String>, hub: Inject<ClusterHub>) -> Result<Json<serde_json::Value>, laravel::Error> {
        if hub.active_nodes.contains_key(&id) {
            return Ok(Json(json!({
                "status": 409,
                "error": "No se puede eliminar un nodo que sigue conectado al clúster"
            })));
        }

        Node::query().filter(Node::id.eq(id)).delete().await?;

        Ok(Json(json!({ "status": 200 })))
    }
}