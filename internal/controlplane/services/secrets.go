package services

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"github.com/victorgomez09/vira-infra/internal/controlplane/validation"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
)

type SecretService struct {
	cipher     cipher.AEAD
	nodeTokens map[string][32]byte
}

func NewSecretService(key, tokensJSON, apiToken, joinToken string) (SecretService, error) {
	var s SecretService
	if key != "" {
		raw, err := base64.StdEncoding.DecodeString(key)
		if err != nil || len(raw) != 32 {
			return s, errors.New("APP_SECRETS_KEY must contain 32 base64-encoded bytes")
		}
		block, err := aes.NewCipher(raw)
		clear(raw)
		if err != nil {
			return s, err
		}
		s.cipher, err = cipher.NewGCMWithRandomNonce(block)
		if err != nil {
			return s, err
		}
	}
	if tokensJSON != "" {
		var tokens map[string]string
		if err := json.Unmarshal([]byte(tokensJSON), &tokens); err != nil || tokens == nil {
			return s, errors.New("NODE_TOKENS must be a JSON object mapping node IDs to tokens")
		}
		seen := map[string]bool{apiToken: true, joinToken: true}
		s.nodeTokens = make(map[string][32]byte, len(tokens))
		for nodeID, token := range tokens {
			if !validation.Identifier.MatchString(nodeID) || len(token) < 32 || seen[token] {
				return s, fmt.Errorf("invalid or reused token for node %q; use a unique token of at least 32 characters", nodeID)
			}
			seen[token] = true
			s.nodeTokens[nodeID] = sha256.Sum256([]byte(token))
		}
	}
	return s, nil
}

func (s SecretService) Authenticate(nodeID, token string, shared [32]byte) (private, accepted bool) {
	if expected, protected := s.nodeTokens[nodeID]; protected {
		ok := validation.MatchesToken(token, expected)
		return ok, ok
	}
	return false, validation.MatchesToken(token, shared)
}

func (s SecretService) HasNodeToken(nodeID string) bool {
	_, ok := s.nodeTokens[nodeID]
	return ok
}

func (s SecretService) Seal(appID string, inputs []models.SecretInput) ([]models.EncryptedSecret, error) {
	if len(inputs) > 0 && s.cipher == nil {
		return nil, models.ErrSecretsUnavailable
	}
	files, mounts := make(map[string]bool), make(map[string]bool)
	sealed := make([]models.EncryptedSecret, 0, len(inputs))
	var size int
	for _, secret := range inputs {
		size += len(secret.Content)
		if !validation.Identifier.MatchString(secret.Filename) || secret.MountPath == "/" || !path.IsAbs(secret.MountPath) ||
			path.Clean(secret.MountPath) != secret.MountPath || strings.ContainsAny(secret.MountPath, "\x00:\r\n") ||
			files[secret.Filename] || mounts[secret.MountPath] || secret.Content == nil || size > 256<<10 {
			return nil, models.ErrInvalidSecret
		}
		files[secret.Filename], mounts[secret.MountPath] = true, true
		sealed = append(sealed, models.EncryptedSecret{
			SecretRef: secret.SecretRef, Ciphertext: s.cipher.Seal(nil, nil, secret.Content, secretAAD(appID, secret.SecretRef)),
		})
	}
	return sealed, nil
}

func (s SecretService) Open(appID string, sealed []models.EncryptedSecret) ([]*pb.SecretFile, error) {
	if len(sealed) > 0 && s.cipher == nil {
		return nil, models.ErrSecretsUnavailable
	}
	files := make([]*pb.SecretFile, 0, len(sealed))
	for _, secret := range sealed {
		content, err := s.Decrypt(appID, secret)
		if err != nil {
			return nil, fmt.Errorf("decrypt secret %q for application %q: %w", secret.Filename, appID, err)
		}
		files = append(files, &pb.SecretFile{Filename: secret.Filename, MountPath: secret.MountPath, Content: content})
	}
	return files, nil
}

func (s SecretService) Decrypt(appID string, secret models.EncryptedSecret) ([]byte, error) {
	if s.cipher == nil {
		return nil, models.ErrSecretsUnavailable
	}
	return s.cipher.Open(nil, nil, secret.Ciphertext, secretAAD(appID, secret.SecretRef))
}

func secretAAD(appID string, secret models.SecretRef) []byte {
	return []byte(appID + "\x00" + secret.Filename + "\x00" + secret.MountPath)
}
