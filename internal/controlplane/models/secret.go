package models

type SecretRef struct {
	Filename  string `json:"filename"`
	MountPath string `json:"mount_path"`
}

type SecretInput struct {
	SecretRef
	Content []byte `json:"content_base64"`
}

type EncryptedSecret struct {
	SecretRef
	Ciphertext []byte
}

type SecretVersion struct {
	AppID   string
	Version uint32
}
