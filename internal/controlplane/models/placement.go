package models

import pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"

type Placement struct {
	ID     string `json:"placement_id"`
	NodeID string `json:"node_id"`
}

type NodeSnapshot struct {
	Update  *pb.DesiredStateUpdate
	Secrets map[SecretVersion][]EncryptedSecret
	Managed map[string]SecretVersion
}
