use std::env;
use anyhow::{anyhow, Context, Result};
use chacha20poly1305::{
    aead::{Aead, AeadCore, KeyInit, OsRng},
    ChaCha20Poly1305, Key, Nonce,
};

#[derive(Clone)]
pub struct SecretVault {
    cipher: ChaCha20Poly1305,
}

// Servicio para cifrar y descifrar los registros de EnvVar usando PAAS_MASTER_KEY del .env
impl SecretVault {
    pub fn from_env() -> Result<Self> {
        let key_hex = env::var("PAAS_MASTER_KEY")
            .context("Falta PAAS_MASTER_KEY en el archivo .env")?;

        let decoded = hex::decode(&key_hex.trim())?;
        let key_bytes: [u8; 32] = decoded
            .try_into()
            .map_err(|_| anyhow::anyhow!("La clave debe tener 32 bytes"))?;

        Ok(Self {
            cipher: ChaCha20Poly1305::new(Key::from_slice(&key_bytes))
        })
    }

    pub fn encrypt(&self, plaintext: &[u8]) -> Result<(Vec<u8>, Vec<u8>)> {
        let nonce = ChaCha20Poly1305::generate_nonce(&mut OsRng);
        let ciphertext = self
            .cipher
            .encrypt(&nonce, plaintext)
            .map_err(|e| anyhow!("Error cifrando secreto: {e}"))?;
        Ok((ciphertext, nonce.to_vec()))
    }

    pub fn decrypt(&self, ciphertext: &[u8], nonce_bytes: &[u8]) -> Result<Vec<u8>> {
        if nonce_bytes.len() != 12 {
            return Err(anyhow!("Nonce invalido (debe ser de 12 bytes)"));
        }
        self.cipher
            .decrypt(Nonce::from_slice(nonce_bytes), ciphertext)
            .map_err(|e| anyhow!("Error descifrando secreto: {e}"))
    }
}