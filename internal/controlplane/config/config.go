package config

import (
	"os"

	"github.com/victorgomez09/vira-infra/internal/envfile"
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
	AllowUnfencedNodes   string
	MeshNodeCIDR         string
	MeshContainerCIDR    string
	AppSecretsKey        string
	NodeTokens           string
	BuildRegistry        string
	SSHIdentityFile      string
	SSHKnownHostsFile    string
	RouteProxy           string
	ProxyAPIURL          string
	ProxyAPIToken        string
	TraefikProviderToken string
	TraefikCertResolver  string
	TraefikEntryPoint    string
	TraefikHTTPEntryPoint string
	TraefikInsecureHTTP  string
	TraefikLocalAllowedCIDRs string
	CaddyServerID        string
}

// Load reads an optional dotenv file; process environment variables take precedence.
func Load(path string) (Config, error) {
	return load(path, os.LookupEnv)
}

// LoadPreferred uses the legacy file only when the service-specific file is absent.
func LoadPreferred(path, legacy string) (Config, error) {
	values, exists, err := envfile.Read(path)
	if err != nil {
		return Config{}, err
	}
	if !exists {
		return Load(legacy)
	}
	return fromValues(values, os.LookupEnv), nil
}

func load(path string, lookup func(string) (string, bool)) (Config, error) {
	values, _, err := envfile.Read(path)
	if err != nil {
		return Config{}, err
	}
	return fromValues(values, lookup), nil
}

func fromValues(values map[string]string, lookup func(string) (string, bool)) Config {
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
		AllowUnfencedNodes:   get("ALLOW_UNFENCED_NODES", "false"),
		MeshNodeCIDR:         get("MESH_NODE_CIDR", "10.245.0.0/16"),
		MeshContainerCIDR:    get("MESH_CONTAINER_CIDR", "10.246.0.0/16"),
		AppSecretsKey:        get("APP_SECRETS_KEY", ""),
		NodeTokens:           get("NODE_TOKENS", ""),
		BuildRegistry:        get("BUILD_REGISTRY", ""),
		SSHIdentityFile:      get("SSH_IDENTITY_FILE", ""),
		SSHKnownHostsFile:    get("SSH_KNOWN_HOSTS_FILE", ""),
		RouteProxy:           get("ROUTE_PROXY", ""),
		ProxyAPIURL:          get("PROXY_API_URL", ""),
		ProxyAPIToken:        get("PROXY_API_TOKEN", ""),
		TraefikProviderToken: get("TRAEFIK_PROVIDER_TOKEN", ""),
		TraefikCertResolver:  get("TRAEFIK_CERT_RESOLVER", ""),
		TraefikEntryPoint:    get("TRAEFIK_ENTRYPOINT", "websecure"),
		TraefikHTTPEntryPoint: get("TRAEFIK_HTTP_ENTRYPOINT", "web"),
		TraefikInsecureHTTP:  get("TRAEFIK_INSECURE_HTTP", "false"),
		TraefikLocalAllowedCIDRs: get("TRAEFIK_LOCAL_ALLOWED_CIDRS", ""),
		CaddyServerID:        get("CADDY_SERVER_ID", "vira-ingress"),
	}
}
