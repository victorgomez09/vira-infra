package tlsidentity

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	bundleName = "identity.json"
	CAFile     = "ca.crt"
)

type bundle struct {
	CA         []byte `json:"ca"`
	CAKey      []byte `json:"ca_key"`
	ServerCert []byte `json:"server_cert"`
	ServerKey  []byte `json:"server_key"`
}

// LoadOrCreate persists the cluster CA and server identity without replacing existing trust.
func LoadOrCreate(dir, serverName string) (tls.Certificate, error) {
	if err := validateName(serverName); err != nil {
		return tls.Certificate{}, err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return tls.Certificate{}, fmt.Errorf("create TLS identity directory: %w", err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("stat TLS identity directory: %w", err)
	}
	if !info.IsDir() || info.Mode().Perm()&0022 != 0 {
		return tls.Certificate{}, errors.New("TLS identity directory must not be writable by group or others")
	}

	path := filepath.Join(dir, bundleName)
	data, err := readPrivate(path)
	if errors.Is(err, os.ErrNotExist) {
		if _, caErr := os.Lstat(filepath.Join(dir, CAFile)); caErr == nil {
			data, err = readPrivate(path)
			if errors.Is(err, os.ErrNotExist) {
				return tls.Certificate{}, errors.New("public CA exists without TLS identity; refusing to replace cluster trust")
			}
		} else if !errors.Is(caErr, os.ErrNotExist) {
			return tls.Certificate{}, fmt.Errorf("inspect public CA: %w", caErr)
		} else {
			generated, genErr := generate(serverName, time.Now())
			if genErr != nil {
				return tls.Certificate{}, genErr
			}
			data, genErr = json.Marshal(generated)
			if genErr != nil {
				return tls.Certificate{}, fmt.Errorf("encode TLS identity: %w", genErr)
			}
			if err := createFile(path, data, 0600); err != nil && !errors.Is(err, os.ErrExist) {
				return tls.Certificate{}, fmt.Errorf("persist TLS identity: %w", err)
			}
			data, err = readPrivate(path)
		}
	}
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("read TLS identity: %w", err)
	}
	var identity bundle
	if err := json.Unmarshal(data, &identity); err != nil {
		return tls.Certificate{}, fmt.Errorf("decode TLS identity: %w", err)
	}
	cert, err := validate(identity, serverName)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("invalid TLS identity: %w", err)
	}
	caPath := filepath.Join(dir, CAFile)
	if err := createFile(caPath, identity.CA, 0644); err != nil && !errors.Is(err, os.ErrExist) {
		return tls.Certificate{}, fmt.Errorf("publish public CA: %w", err)
	}
	caInfo, err := os.Lstat(caPath)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("inspect public CA: %w", err)
	}
	if !caInfo.Mode().IsRegular() || caInfo.Mode().Perm()&0022 != 0 {
		return tls.Certificate{}, errors.New("public CA must be a regular file not writable by group or others")
	}
	published, err := os.ReadFile(caPath)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("read public CA: %w", err)
	}
	if !bytes.Equal(published, identity.CA) {
		return tls.Certificate{}, errors.New("public CA does not match persisted TLS identity")
	}
	return cert, nil
}

func validateName(name string) error {
	if ip := net.ParseIP(name); ip != nil {
		if ip.IsUnspecified() {
			return errors.New("TLS server name must not be an unspecified IP")
		}
		return nil
	}
	if len(name) == 0 || len(name) > 253 {
		return errors.New("TLS server name must be a DNS name or IP address")
	}
	for _, label := range strings.Split(name, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return errors.New("invalid TLS server DNS name")
		}
		for _, c := range label {
			if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' {
				return errors.New("invalid TLS server DNS name")
			}
		}
	}
	return nil
}

func generate(name string, now time.Time) (bundle, error) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return bundle{}, fmt.Errorf("generate CA key: %w", err)
	}
	caSerial, err := serial()
	if err != nil {
		return bundle{}, err
	}
	caTemplate := &x509.Certificate{
		SerialNumber: caSerial, Subject: pkix.Name{CommonName: "vira-infra cluster CA"},
		NotBefore: now.Add(-time.Minute), NotAfter: now.AddDate(10, 0, 0),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, caKey.Public(), caKey)
	if err != nil {
		return bundle{}, fmt.Errorf("create CA certificate: %w", err)
	}
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		return bundle{}, fmt.Errorf("parse generated CA: %w", err)
	}
	serverKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return bundle{}, fmt.Errorf("generate server key: %w", err)
	}
	serverSerial, err := serial()
	if err != nil {
		return bundle{}, err
	}
	server := &x509.Certificate{
		SerialNumber: serverSerial, Subject: pkix.Name{CommonName: name},
		NotBefore: now.Add(-time.Minute), NotAfter: now.AddDate(1, 0, 0),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if ip := net.ParseIP(name); ip != nil {
		server.IPAddresses = []net.IP{ip}
	} else {
		server.DNSNames = []string{name}
	}
	serverDER, err := x509.CreateCertificate(rand.Reader, server, ca, serverKey.Public(), caKey)
	if err != nil {
		return bundle{}, fmt.Errorf("create server certificate: %w", err)
	}
	caKeyDER, err := x509.MarshalPKCS8PrivateKey(caKey)
	if err != nil {
		return bundle{}, fmt.Errorf("encode CA key: %w", err)
	}
	serverKeyDER, err := x509.MarshalPKCS8PrivateKey(serverKey)
	if err != nil {
		return bundle{}, fmt.Errorf("encode server key: %w", err)
	}
	return bundle{
		CA:         pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}),
		CAKey:      pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: caKeyDER}),
		ServerCert: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: serverDER}),
		ServerKey:  pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: serverKeyDER}),
	}, nil
}

func serial() (*big.Int, error) {
	n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, fmt.Errorf("generate certificate serial: %w", err)
	}
	return n.Add(n, big.NewInt(1)), nil
}

func validate(b bundle, name string) (tls.Certificate, error) {
	caBlock, _ := pem.Decode(b.CA)
	keyBlock, _ := pem.Decode(b.CAKey)
	if caBlock == nil || keyBlock == nil {
		return tls.Certificate{}, errors.New("missing CA certificate or key")
	}
	ca, err := x509.ParseCertificate(caBlock.Bytes)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("parse CA: %w", err)
	}
	key, err := x509.ParsePKCS8PrivateKey(keyBlock.Bytes)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("parse CA key: %w", err)
	}
	signer, ok := key.(crypto.Signer)
	if !ok {
		return tls.Certificate{}, errors.New("CA key cannot sign")
	}
	pub, ok := ca.PublicKey.(interface{ Equal(crypto.PublicKey) bool })
	if !ok || !pub.Equal(signer.Public()) || !ca.IsCA {
		return tls.Certificate{}, errors.New("CA certificate and key do not match")
	}
	cert, err := tls.X509KeyPair(b.ServerCert, b.ServerKey)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("parse server certificate: %w", err)
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("parse server certificate: %w", err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: name, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}); err != nil {
		return tls.Certificate{}, fmt.Errorf("verify server certificate: %w", err)
	}
	cert.Leaf = leaf
	return cert, nil
}

func readPrivate(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("TLS identity file must be regular and private (0600)")
	}
	return os.ReadFile(path)
}

func createFile(path string, data []byte, mode os.FileMode) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".tls-identity-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err := file.Chmod(mode); err != nil {
		file.Close()
		return err
	}
	if _, err := file.Write(data); err != nil {
		file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Link(file.Name(), path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
