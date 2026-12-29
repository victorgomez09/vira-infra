package models

import "time"

// JobSpec is an immutable snapshot for one execution.
type JobSpec struct {
	Image         string            `json:"image"`
	Command       []string          `json:"command"`
	EnvVars       map[string]string `json:"env_vars,omitempty"`
	Volumes       []AppVolume       `json:"volumes,omitempty"`
	CPUMillicores uint64            `json:"cpu_millicores"`
	MemoryBytes   uint64            `json:"memory_bytes"`
	TargetArch    string            `json:"target_arch,omitempty"`
	PullImage     bool              `json:"pull_image,omitempty"`
}

type JobRun struct {
	ID          string    `json:"run_id"`
	Kind        string    `json:"kind"`
	SerialKey   *string   `json:"serial_key,omitempty"`
	ScheduledAt *int64    `json:"scheduled_at,omitempty"`
	AppID       *string   `json:"app_id,omitempty"`
	AppVersion  *uint32   `json:"app_version,omitempty"`
	Spec        JobSpec   `json:"spec"`
	SecretOwner string    `json:"-"`
	Status      string    `json:"status"`
	NodeID      *string   `json:"node_id,omitempty"`
	ExitCode    *int      `json:"exit_code,omitempty"`
	Resolution  *string   `json:"resolution,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type CronJob struct {
	ID        string      `json:"cron_id"`
	Schedule  string      `json:"schedule"`
	Spec      JobSpec     `json:"spec"`
	Secrets   []SecretRef `json:"secrets"`
	NextAt    time.Time   `json:"next_at"`
	CreatedAt time.Time   `json:"created_at"`
}
