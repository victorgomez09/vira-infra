
use tonic_prost_build::configure;

fn main() -> Result<(), Box<dyn std::error::Error>> {
    configure()
        .build_server(true)
        .build_client(true)
        .compile_protos(
            &[
                "proto/cluster.proto",
            ],
            &["proto"],
        )?;

    Ok(())
}
