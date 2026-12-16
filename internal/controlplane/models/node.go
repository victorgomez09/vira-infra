package models

import (
	"encoding/json"
	"time"
)

type Node struct {
	ID              string          `json:"node_id"`
	Hostname        string          `json:"hostname"`
	WGIP            string          `json:"wg_ip"`
	Arch            string          `json:"arch"`
	Status          string          `json:"status"`
	LastHeartbeatAt time.Time       `json:"last_heartbeat_at"`
	Metrics         json.RawMessage `json:"metrics"`
}
