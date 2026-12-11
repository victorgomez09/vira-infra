use anyhow::{Context, Result};
use shared::proto::SecretFile;
use std::os::unix::fs::PermissionsExt;
use std::path::PathBuf;
use tokio::fs;

const SHM_BASE_DIR: &str = "/dev/shm/paas";

pub async fn prepare_secret_files(
    placement_id: &str,
    files: &[SecretFile],
) -> Result<Vec<String>> {
    // Limpiar restos previos de este placement_id para evitar colisión con permisos 0o400
    cleanup_secret_files(placement_id).await?;

    if files.is_empty() {
        return Ok(Vec::new());
    }

    let base_dir = PathBuf::from(SHM_BASE_DIR).join(placement_id);
    fs::create_dir_all(&base_dir)
        .await
        .context("Error creando directorio tmpfs para secretos")?;

    // Restringir el directorio padre solo al usuario del agente (rwx------)
    fs::set_permissions(&base_dir, std::fs::Permissions::from_mode(0o700)).await?;

    let mut bind_mounts = Vec::with_capacity(files.len());

    for file in files {
        let safe_name = PathBuf::from(&file.filename)
            .file_name()
            .context("Nombre de archivo secreto inválido")?
            .to_os_string();

        let host_path = base_dir.join(&safe_name);
        fs::write(&host_path, &file.content)
            .await
            .with_context(|| format!("Error escribiendo secreto {:?}", safe_name))?;

        let perms = std::fs::Permissions::from_mode(0o400);
        fs::set_permissions(&host_path, perms).await?;

        let bind = format!("{}:{}:ro", host_path.display(), file.mount_path);
        bind_mounts.push(bind);
    }

    Ok(bind_mounts)
}

pub async fn cleanup_secret_files(placement_id: &str) -> Result<()> {
    let base_dir = PathBuf::from(SHM_BASE_DIR).join(placement_id);
    if base_dir.exists() {
        fs::remove_dir_all(&base_dir).await?;
    }
    Ok(())
}