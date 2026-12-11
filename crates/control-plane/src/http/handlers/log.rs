use std::{collections::HashSet, sync::Arc};

use dashmap::{DashMap, mapref::entry::Entry};
use laravel::{
    container::Inject,
    http::{
        Json,
        sse::{Event, EventStream},
    },
    routing::Params,
};
use shared::proto::{ControlToAgent, LogStreamCommand, control_to_agent::Payload as ControlPayload};
use tokio::sync::{broadcast::error::RecvError, mpsc};
use tracing::warn;

use crate::{models::Placement, services::ClusterHub};

#[derive(Default)]
pub(crate) struct LogSubscriptions {
    placements: DashMap<String, Subscription>,
}

struct Subscription {
    sender: mpsc::Sender<ControlToAgent>,
    count: usize,
}

impl LogSubscriptions {
    fn subscribe(&self, placement_id: &str, sender: &mpsc::Sender<ControlToAgent>) -> bool {
        let entry = self.placements.entry(placement_id.to_owned());
        match entry {
            Entry::Occupied(mut entry) if entry.get().sender.same_channel(sender) => {
                entry.get_mut().count += 1;
            }
            entry => {
                if let Err(error) = sender.try_send(log_command(placement_id, true)) {
                    warn!(%placement_id, %error, "No se pudo iniciar el stream de logs");
                    return false;
                }
                entry.insert(Subscription {
                    sender: sender.clone(),
                    count: 1,
                });
            }
        }
        true
    }

    fn unsubscribe(&self, placement_id: &str, sender: &mpsc::Sender<ControlToAgent>) {
        if let Entry::Occupied(mut entry) = self.placements.entry(placement_id.to_owned()) {
            if !entry.get().sender.same_channel(sender) {
                return;
            }
            if entry.get().count > 1 {
                entry.get_mut().count -= 1;
            } else {
                if let Err(error) = sender.try_send(log_command(placement_id, false)) {
                    warn!(%placement_id, %error, "No se pudo detener el stream de logs");
                }
                entry.remove();
            }
        }
    }
}

fn log_command(placement_id: &str, active: bool) -> ControlToAgent {
    ControlToAgent {
        payload: Some(ControlPayload::LogCommand(LogStreamCommand {
            placement_id: placement_id.to_owned(),
            active,
        })),
    }
}

pub struct LogHandler;

impl LogHandler {
    pub async fn stream(
        Params(app_id): Params<String>,
        hub: Inject<ClusterHub>,
    ) -> Result<EventStream, laravel::Error> {
        let placements = Placement::query().filter(Placement::app_id.eq(app_id)).get().await?;
        if placements.is_empty() {
            return Err(laravel::Error::msg("No se encontraron placements para la app"));
        }
    
        let mut rx = hub.log_broadcast.subscribe();
        let mut placement_ids = HashSet::with_capacity(placements.len());
        let mut cleanup = StreamCleanupGuard {
            hub: hub.clone().into(),
            targets: Vec::with_capacity(placements.len()),
        };

        for placement in placements {
            placement_ids.insert(placement.id.clone());
            if let Some(sender) = hub
                .active_nodes
                .get(&placement.node_id)
                .map(|entry| entry.value().clone())
            {
                if hub.log_subscriptions.subscribe(&placement.id, &sender) {
                    cleanup.targets.push((placement.id, sender));
                }
            }
        }

        Ok(EventStream::channel(move |sse| async move {
            let _cleanup = cleanup;
            loop {
                match rx.recv().await {
                    Ok(event) if placement_ids.contains(&event.placement_id) => {
                        println!("Sending log event for placement_id: {}", event.placement_id);
                        sse.send(Event::message(Json(event))).await?;
                    }
                    Err(RecvError::Lagged(skipped)) => {
                        warn!(skipped, "Cliente SSE de logs rezagado; omitiendo mensajes antiguos");
                    }
                    Err(RecvError::Closed) => break,
                    _ => {}
                }
            }
            Ok(())
        }))
    }
}

struct StreamCleanupGuard {
    hub: Arc<ClusterHub>,
    targets: Vec<(String, mpsc::Sender<ControlToAgent>)>,
}

impl Drop for StreamCleanupGuard {
    fn drop(&mut self) {
        for (placement_id, sender) in self.targets.drain(..) {
            self.hub.log_subscriptions.unsubscribe(&placement_id, &sender);
        }
    }
}
