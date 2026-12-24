package config

import (
	"fmt"
	"os"

	"github.com/joho/godotenv"
)

type Config struct {
	APIToken             string
	JoinToken            string
	SQLitePath           string
	HTTPAddr             string
	DashboardAddr        string
	GRPCAddr             string
	GRPCTLSCert          string
	GRPCTLSKey           string
	GRPCTLSAutoDir       string
	GRPCTLSServerName    string
	MeshEnabled          string
	MeshNodeCIDR         string
	MeshContainerCIDR    string
	AppSecretsKey        string
	NodeTokens           string
	SSHIdentityFile      string
	SSHKnownHostsFile    string
	RouteProxy           string
	ProxyAPIURL          string
	ProxyAPIToken        string
	TraefikProviderToken string
	TraefikCertResolver  string
	TraefikEntryPoint    string
	CaddyServerID        string
}

// Load reads an optional dotenv file; process environment variables take precedence.
func Load(path string) (Config, error) {
	return load(path, os.LookupEnv)
}

func load(path string, lookup func(string) (string, bool)) (Config, error) {
	var values map[string]string
	data, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			return Config{}, fmt.Errorf("load configuration file %q: %w", path, err)
		}
	} else {
		var parseErr error
		values, parseErr = godotenv.UnmarshalBytes(data)
		if parseErr != nil {
			return Config{}, fmt.Errorf("load configuration file %q: invalid dotenv syntax", path)
		}
	}
	get := func(key, fallback string) string {
		value, ok := lookup(key)
		if !ok {
			value = values[key]
		}
		if value == "" {
			return fallback
		}
		return value
	}
	return Config{
		APIToken:             get("API_TOKEN", ""),
		JoinToken:            get("JOIN_TOKEN", ""),
		SQLitePath:           get("SQLITE_PATH", "control-plane.db"),
		HTTPAddr:             get("HTTP_ADDR", "127.0.0.1:8080"),
		DashboardAddr:        get("DASHBOARD_ADDR", "127.0.0.1:8081"),
		GRPCAddr:             get("GRPC_ADDR", "127.0.0.1:50051"),
		GRPCTLSCert:          get("GRPC_TLS_CERT", ""),
		GRPCTLSKey:           get("GRPC_TLS_KEY", ""),
		GRPCTLSAutoDir:       get("GRPC_TLS_AUTO_DIR", ""),
		GRPCTLSServerName:    get("GRPC_TLS_SERVER_NAME", ""),
		MeshEnabled:          get("MESH_ENABLED", "false"),
		MeshNodeCIDR:         get("MESH_NODE_CIDR", "10.245.0.0/16"),
		MeshContainerCIDR:    get("MESH_CONTAINER_CIDR", "10.246.0.0/16"),
		AppSecretsKey:        get("APP_SECRETS_KEY", ""),
		NodeTokens:           get("NODE_TOKENS", ""),
		SSHIdentityFile:      get("SSH_IDENTITY_FILE", ""),
		SSHKnownHostsFile:    get("SSH_KNOWN_HOSTS_FILE", ""),
		RouteProxy:           get("ROUTE_PROXY", ""),
		ProxyAPIURL:          get("PROXY_API_URL", ""),
		ProxyAPIToken:        get("PROXY_API_TOKEN", ""),
		TraefikProviderToken: get("TRAEFIK_PROVIDER_TOKEN", ""),
		TraefikCertResolver:  get("TRAEFIK_CERT_RESOLVER", ""),
		TraefikEntryPoint:    get("TRAEFIK_ENTRYPOINT", "websecure"),
		CaddyServerID:        get("CADDY_SERVER_ID", "vira-ingress"),
	}, nil
}
