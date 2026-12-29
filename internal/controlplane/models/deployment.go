package models

import "time"

type DeploymentManifest struct {
	Source AppBuild `json:"source"`
}

type DeploymentTarget struct {
	Config    AppConfig
	Version   uint32
	Automatic bool
	Deleting  bool
}

type NewDeployment struct {
	ID              string
	AppID           string
	Slug            string
	Manifest        DeploymentManifest
	Image           string
	Registry        string
	Arch            string
	Status          string
	Artifact        string
	ExpectedVersion uint32
	Build           bool
	CreatedAt       time.Time
}

type Deployment struct {
	ID          string
	AppID       string
	Status      string
	Image       string
	Error       string
	Build       bool
	CreatedAt   time.Time
	PublishedAt *time.Time
}

type PublishedDeployment struct {
	ID              string
	Artifact        string
	AppID           *string
	ExpectedVersion *uint32
}

type QueuedBuild struct {
	ID         string
	Repository string
	Revision   string
	Image      string
	Manifest   DeploymentManifest
}

type DashboardUser struct {
	Username string
	Role     string
	Salt     []byte
	Hash     []byte
}
