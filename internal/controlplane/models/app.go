package models

type AppConfig struct {
	Slug              string            `json:"slug"`
	Image             string            `json:"image"`
	InternalPort      uint32            `json:"internal_port"`
	HealthPath        string            `json:"health_path"`
	HealthProtocol    string            `json:"health_protocol,omitempty"`
	HealthPort        uint32            `json:"health_port,omitempty"`
	TransportProtocol string            `json:"transport_protocol,omitempty"`
	PublicPort        uint32            `json:"public_port,omitempty"`
	InternalName      string            `json:"internal_name,omitempty"`
	CPUMillicores     uint64            `json:"cpu_millicores"`
	MemoryBytes       uint64            `json:"memory_bytes"`
	EnvVars           map[string]string `json:"env_vars,omitempty"`
	Volumes           []AppVolume       `json:"volumes,omitempty"`
	TargetArch        string            `json:"target_arch,omitempty"`
	Domain            string            `json:"domain,omitempty"`
	MigrationCommand  []string          `json:"migration_command,omitempty"`
	Build             *AppBuild         `json:"build,omitempty"`
	PullImage         bool              `json:"pull_image,omitempty"`
}

type AppBuild struct {
	Repository string `json:"repository"`
	Revision   string `json:"revision,omitempty"`
	Branch     string `json:"branch,omitempty"`
	Path       string `json:"path,omitempty"`
	Image      string `json:"image"`
}

func (a AppConfig) Routed() bool { return a.Domain != "" || a.PublicPort != 0 }

func (a AppConfig) RequiresL4() bool {
	return a.PublicPort != 0 || a.TransportProtocol == "udp" || a.HealthPort != 0
}

type AppVolume struct {
	Name          string `json:"name"`
	ContainerPath string `json:"container_path"`
	ReadOnly      bool   `json:"read_only,omitempty"`
}

type Autoscaling struct {
	Enabled             *bool `json:"enabled,omitempty"`
	MinReplicas         int   `json:"min_replicas,omitempty"`
	MaxReplicas         int   `json:"max_replicas,omitempty"`
	TargetCPUPercent    int   `json:"target_cpu_percent,omitempty"`
	TargetMemoryPercent int   `json:"target_memory_percent,omitempty"`
	DesiredReplicas     int   `json:"desired_replicas,omitempty"`
}

func (a *Autoscaling) IsEnabled() bool {
	return a != nil && (a.Enabled == nil || *a.Enabled)
}

type App struct {
	AppConfig
	ID             string       `json:"app_id"`
	ConfigVersion  uint32       `json:"config_version"`
	RuntimeVersion uint32       `json:"-"`
	Replicas       []Placement  `json:"replicas"`
	ReplicaCount   int          `json:"replica_count"`
	Secrets        []SecretRef  `json:"secrets"`
	Autoscaling    *Autoscaling `json:"autoscaling,omitempty"`
	Deleting       bool         `json:"deleting,omitempty"`
}

type AppMutation struct {
	App             App
	Create          bool
	ExpectedVersion *uint32
	Secrets         *[]EncryptedSecret
	SecretChanges   *SecretChanges
	HasNodeToken    map[string]bool
	DeploymentID    string
}
