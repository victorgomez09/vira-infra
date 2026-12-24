package models

type AppConfig struct {
	Slug          string            `json:"slug"`
	Image         string            `json:"image"`
	InternalPort  uint32            `json:"internal_port"`
	HealthPath    string            `json:"health_path"`
	CPUMillicores uint64            `json:"cpu_millicores"`
	MemoryBytes   uint64            `json:"memory_bytes"`
	EnvVars       map[string]string `json:"env_vars,omitempty"`
	Volumes       []AppVolume       `json:"volumes,omitempty"`
	TargetArch    string            `json:"target_arch,omitempty"`
	Domain        string            `json:"domain,omitempty"`
}

type AppVolume struct {
	Name          string `json:"name"`
	ContainerPath string `json:"container_path"`
	ReadOnly      bool   `json:"read_only,omitempty"`
}

type Autoscaling struct {
	MinReplicas      int `json:"min_replicas"`
	MaxReplicas      int `json:"max_replicas"`
	TargetCPUPercent int `json:"target_cpu_percent"`
	DesiredReplicas  int `json:"desired_replicas,omitempty"`
}

type App struct {
	AppConfig
	ID            string       `json:"app_id"`
	ConfigVersion uint32       `json:"config_version"`
	Replicas      []Placement  `json:"replicas"`
	Secrets       []SecretRef  `json:"secrets"`
	Autoscaling   *Autoscaling `json:"autoscaling,omitempty"`
	Deleting      bool         `json:"deleting,omitempty"`
}

type AppMutation struct {
	App           App
	Create        bool
	Secrets       *[]EncryptedSecret
	SecretChanges *SecretChanges
	HasNodeToken  map[string]bool
}
