package models

import (
	"time"

	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
)

// SchedulerNode is the capacity and capability view of a node during one reconciliation.
type SchedulerNode struct {
	ID             string
	Arch           string
	LastSeen       time.Time
	Fencing        bool
	RouteSupport   bool
	TCPHealth      bool
	L4Services     bool
	Jobs           bool
	ImagePull      bool
	JobBusy        bool
	Metrics        pb.NodeMetrics
	HasMetrics     bool
	ReservedCPU    uint64
	ReservedMemory uint64
}

// Placement rows with an empty App are manual: they reserve resources but are not scheduled.
type ScheduledReplica struct {
	ID        string
	Node      string
	App       string
	Version   uint32
	Status    *pb.PlacementStatus
	CPU       uint64
	Memory    uint64
	Arch      string
	OldCPU    uint64
	OldMemory uint64
	Rollout   bool
	Draining  bool
}

type CronCursor struct {
	ID       string
	Schedule string
	Spec     []byte
	Next     int64
}

type PendingJob struct {
	ID   string
	Spec JobSpec
}

type JobReservation struct {
	ID     string
	NodeID string
	Status string
	Spec   JobSpec
}

type RouteBackend struct {
	Placement, Node, Container string
	Version                    uint32
	Address                    string
	Approve                    bool
	ApprovalContainer          string
	ApprovalVersion            uint32
	ApprovalRequest            string
	Rejected                   bool
}

type RouteDrain struct {
	Placement, Node string
}

type Route struct {
	ID, Domain  string
	Protocol    string
	PublicPort  uint32
	Backends    []RouteBackend
	Draining    []RouteDrain
	Withdrawals []RouteBackend
	Deleting    bool
}

// RouteRow is one application/placement pair of a publicly routed application.
type RouteRow struct {
	AppID       string
	Config      AppConfig
	PlacementID string
	NodeID      string
	NodeIP      string
	Version     uint32
	HasVersion  bool
	Status      *pb.PlacementStatus
	LastSeen    time.Time
	Draining    bool
	Deleting    bool
}

// ServiceRow is one application/placement pair of an internally named application.
type ServiceRow struct {
	Name       string
	NodeID     string
	Status     []byte
	LastSeen   time.Time
	Allocation int
	Allocated  bool
	Draining   bool
}

type MeshPeerRecord struct {
	NodeID     string
	Allocation int
	PublicKey  string
	Endpoint   string
}
