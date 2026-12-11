use laravel::model::model;

#[model]
pub struct EnvVar {
    pub id: String,
    pub app_id: String,
    pub key: String,
    #[serde(skip_serializing)] // Nunca serializar el ciphertext bruto por accidente
    pub value_ciphertext: Vec<u8>,
    #[serde(skip_serializing)]
    pub nonce: Vec<u8>,
    pub is_secret: bool,
    pub is_file: bool,
    pub mount_path: Option<String>,
}