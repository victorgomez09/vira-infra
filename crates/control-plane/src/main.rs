use std::{ffi::OsString, process::ExitCode};

use app::services::cluster_hub::ClusterHub;
use tokio::sync::mpsc;
use tracing::info;

// mimalloc handles a server's many small, short-lived allocations across threads faster than the system allocator...
#[global_allocator]
static GLOBAL: mimalloc::MiMalloc = mimalloc::MiMalloc;

fn main() -> ExitCode {
    let serve = starts_server(std::env::args_os().skip(1));

    app::configure()
        .with_services(|services| {
            services.singleton_as(|_| async {
                let (scheduler_tx, mut scheduler_rx) = mpsc::channel(256);
                let hub = ClusterHub::new(scheduler_tx)?;

                tokio::spawn(async move {
                    while let Some(message) = scheduler_rx.recv().await {
                        info!(?message, "Evento recibido para el scheduler");
                    }
                });

                Ok(hub)
            });
        })
        .booted(move |container| async move {
            if serve {
                container.resolve::<ClusterHub>().await?.spawn_grpc_server();
            }
            Ok(())
        })
        .run()
}

fn starts_server(args: impl IntoIterator<Item = OsString>) -> bool {
    let args: Vec<OsString> = args.into_iter().collect();
    if args.iter().any(|arg| matches!(arg.to_str(), Some("-h" | "--help" | "-V" | "--version"))) {
        return false;
    }

    args.iter()
        .find(|arg| {
            !matches!(
                arg.to_str(),
                Some("-q" | "--quiet" | "-n" | "--no-interaction" | "-v" | "-vv" | "-vvv" | "--verbose")
            )
        })
        .is_none_or(|arg| arg == "serve" || arg.to_str().is_some_and(|s| s.starts_with('-')))
}
