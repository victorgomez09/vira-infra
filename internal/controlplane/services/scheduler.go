package services

import (
	"context"
	"fmt"
	"log"
	"math"
	"sort"
	"time"
	"uuid"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
)

const (
	scheduleInterval  = 5 * time.Second
	failoverAfter     = JobNodeLostAfter
	scaleUpCooldown   = 60 * time.Second
	scaleDownCooldown = 180 * time.Second
)

// SchedulerTx exposes the state one reconciliation reads and changes atomically.
type SchedulerTx interface {
	CronTx
	MarkLostJobsUncertain(ctx context.Context, cutoff, now time.Time) error
	Apps(context.Context) ([]models.App, error)
	Nodes(context.Context) (map[string]*models.SchedulerNode, error)
	Replicas(context.Context) ([]models.ScheduledReplica, error)
	JobReservations(context.Context) ([]models.JobReservation, error)
	QueuedJobs(context.Context) ([]models.PendingJob, error)
	AssignJob(ctx context.Context, id, nodeID string, now time.Time) (bool, error)
	MigrationBlocked(ctx context.Context, appID string, version uint32) (bool, error)
	LastScale(ctx context.Context, appID string) (time.Time, error)
	SetDesiredReplicas(ctx context.Context, appID string, desired int, now time.Time) error
	MovePlacement(ctx context.Context, id, nodeID string) error
	ResumePlacement(ctx context.Context, id string) error
	CreatePlacement(ctx context.Context, id, nodeID, appID string, version uint32) error
	DrainPlacement(ctx context.Context, id string) error
	DeletePlacement(ctx context.Context, id string) error
	StartRollout(ctx context.Context, id string, version, previous uint32) error
	CompleteRollout(ctx context.Context, id string) error
	BumpNodes(ctx context.Context, ids ...string) error
}

type SchedulerRepository interface {
	// Reconcile runs fn in one transaction and reports whether it changed anything.
	Reconcile(context.Context, func(SchedulerTx) error) (bool, error)
	CronTransaction(context.Context, func(CronTx) error) error
}

// Signals connects the scheduler with state changes made elsewhere.
type Signals interface {
	SchedulerSignal() <-chan struct{}
	NotifyAgents()
}

type Scheduler struct {
	repo          SchedulerRepository
	secrets       SecretService
	signals       Signals
	allowUnfenced bool
}

func NewScheduler(repo SchedulerRepository, secrets SecretService, signals Signals) *Scheduler {
	return &Scheduler{repo: repo, secrets: secrets, signals: signals}
}

func (s *Scheduler) AllowUnfencedNodes(allow bool) {
	s.allowUnfenced = allow
}

func (s *Scheduler) Run(ctx context.Context) {
	ticker := time.NewTicker(scheduleInterval)
	defer ticker.Stop()
	for {
		if err := s.ResetCronCursors(ctx, time.Now()); err == nil {
			break
		} else if ctx.Err() == nil {
			log.Printf("reset cron cursors: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
	for {
		if err := s.Reconcile(ctx, time.Now()); err != nil && ctx.Err() == nil {
			log.Printf("scheduler reconciliation failed: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-s.signals.SchedulerSignal():
		case <-ticker.C:
		}
	}
}

func (s *Scheduler) Reconcile(ctx context.Context, now time.Time) error {
	changed, err := s.repo.Reconcile(ctx, func(tx SchedulerTx) error {
		if err := tx.MarkLostJobsUncertain(ctx, now.Add(-failoverAfter), now); err != nil {
			return err
		}
		if err := enqueueDueCronJobs(ctx, tx, now); err != nil {
			return err
		}
		apps, err := tx.Apps(ctx)
		if err != nil {
			return err
		}
		nodes, err := tx.Nodes(ctx)
		if err != nil {
			return err
		}
		replicas, err := reserveReplicaResources(ctx, tx, nodes)
		if err != nil {
			return err
		}
		if err := reserveJobResources(ctx, tx, nodes); err != nil {
			return err
		}
		for _, app := range apps {
			if app.Autoscaling == nil || app.Deleting || app.Image == "" {
				continue
			}
			if err := s.reconcileApp(ctx, tx, app, nodes, replicas[app.ID], now); err != nil {
				return fmt.Errorf("schedule app %s: %w", app.ID, err)
			}
		}
		return s.assignQueuedJobs(ctx, tx, nodes, now)
	})
	if err != nil {
		return err
	}
	if changed {
		s.signals.NotifyAgents()
	}
	return nil
}

// reserveReplicaResources accounts every placement on its node and groups the managed ones by app.
func reserveReplicaResources(ctx context.Context, tx SchedulerTx, nodes map[string]*models.SchedulerNode) (map[string][]models.ScheduledReplica, error) {
	replicas, err := tx.Replicas(ctx)
	if err != nil {
		return nil, err
	}
	byApp := make(map[string][]models.ScheduledReplica)
	reserve := func(n *models.SchedulerNode, cpu, memory uint64) error {
		if math.MaxUint64-n.ReservedCPU < cpu || math.MaxUint64-n.ReservedMemory < memory {
			return fmt.Errorf("resource reservations overflow for node %s", n.ID)
		}
		n.ReservedCPU += cpu
		n.ReservedMemory += memory
		return nil
	}
	for _, p := range replicas {
		n := nodes[p.Node]
		if n == nil {
			return nil, fmt.Errorf("placement %s has missing node %s", p.ID, p.Node)
		}
		if err := reserve(n, p.CPU, p.Memory); err != nil {
			return nil, err
		}
		if p.Rollout {
			if err := reserve(n, p.OldCPU, p.OldMemory); err != nil {
				return nil, err
			}
		}
		if p.App != "" {
			byApp[p.App] = append(byApp[p.App], p)
		}
	}
	return byApp, nil
}

func (s *Scheduler) reconcileApp(ctx context.Context, tx SchedulerTx, app models.App, nodes map[string]*models.SchedulerNode, replicas []models.ScheduledReplica, now time.Time) error {
	policy := app.Autoscaling
	desired := policy.DesiredReplicas
	migrationBlocked, err := tx.MigrationBlocked(ctx, app.ID, app.RuntimeVersion)
	if err != nil {
		return err
	}
	lastScale, err := tx.LastScale(ctx, app.ID)
	if err != nil {
		return err
	}
	if app.Autoscaling.IsEnabled() {
		if next, ok := autoscaleCount(app, replicas, nodes, now, lastScale); ok && next != desired {
			if err := tx.SetDesiredReplicas(ctx, app.ID, next, now); err != nil {
				return err
			}
			desired = next
		}
	}

	for i := range replicas {
		p := &replicas[i]
		if p.Draining {
			continue
		}
		old := nodes[p.Node]
		if now.Sub(old.LastSeen) <= failoverAfter {
			continue
		}
		requirements := app
		requirements.CPUMillicores, requirements.MemoryBytes, requirements.TargetArch = p.CPU, p.Memory, p.Arch
		target := s.selectNode(requirements, nodes, replicas, now)
		if target == nil {
			continue
		}
		if err := tx.MovePlacement(ctx, p.ID, target.ID); err != nil {
			return err
		}
		if err := tx.BumpNodes(ctx, old.ID, target.ID); err != nil {
			return err
		}
		old.ReservedCPU -= p.CPU + p.OldCPU
		old.ReservedMemory -= p.Memory + p.OldMemory
		target.ReservedCPU = saturatingAdd(target.ReservedCPU, p.CPU)
		target.ReservedMemory = saturatingAdd(target.ReservedMemory, p.Memory)
		p.Node, p.Status, p.Rollout, p.OldCPU, p.OldMemory = target.ID, nil, false, 0, 0
	}

	active := 0
	for i := range replicas {
		if !replicas[i].Draining {
			active++
		}
	}
	for i := range replicas {
		p := &replicas[i]
		if active >= desired || !p.Draining {
			continue
		}
		if err := tx.ResumePlacement(ctx, p.ID); err != nil {
			return err
		}
		p.Draining = false
		active++
	}
	for active < desired && !migrationBlocked {
		target := s.selectNode(app, nodes, replicas, now)
		if target == nil {
			break
		}
		id := uuid.New().String()
		if err := tx.CreatePlacement(ctx, id, target.ID, app.ID, app.RuntimeVersion); err != nil {
			return err
		}
		if err := tx.BumpNodes(ctx, target.ID); err != nil {
			return err
		}
		replicas = append(replicas, models.ScheduledReplica{ID: id, Node: target.ID, App: app.ID, Version: app.RuntimeVersion, CPU: app.CPUMillicores, Memory: app.MemoryBytes})
		active++
		target.ReservedCPU = saturatingAdd(target.ReservedCPU, app.CPUMillicores)
		target.ReservedMemory = saturatingAdd(target.ReservedMemory, app.MemoryBytes)
	}
	for active > desired {
		index := len(replicas) - 1
		for replicas[index].Draining {
			index--
		}
		p := replicas[index]
		if app.Routed() {
			if err := tx.DrainPlacement(ctx, p.ID); err != nil {
				return err
			}
			replicas[index].Draining = true
			active--
			continue
		}
		if err := tx.DeletePlacement(ctx, p.ID); err != nil {
			return err
		}
		if err := tx.BumpNodes(ctx, p.Node); err != nil {
			return err
		}
		n := nodes[p.Node]
		n.ReservedCPU -= p.CPU + p.OldCPU
		n.ReservedMemory -= p.Memory + p.OldMemory
		replicas = append(replicas[:index], replicas[index+1:]...)
		active--
	}
	if migrationBlocked {
		log.Printf("scheduler: app %s (%s) v%d blocked by pending/failed/uncertain migration", app.Slug, app.ID, app.RuntimeVersion)
		return nil
	}
	return advanceRollout(ctx, tx, app, desired, nodes, replicas, now)
}

func (s *Scheduler) selectNode(app models.App, nodes map[string]*models.SchedulerNode, replicas []models.ScheduledReplica, now time.Time) *models.SchedulerNode {
	counts := make(map[string]int)
	for _, p := range replicas {
		counts[p.Node]++
	}
	candidates := make([]*models.SchedulerNode, 0, len(nodes))
	requiresPrivate := !s.allowUnfenced || len(app.Secrets) > 0 || app.Routed()
	for _, n := range nodes {
		private := s.secrets.HasNodeToken(n.ID)
		if (!n.Fencing && (!s.allowUnfenced || app.Routed())) || (requiresPrivate && !private) || (app.Routed() && !n.RouteSupport) ||
			(app.HealthProtocol == "tcp" && !n.TCPHealth) || !canFit(n, app, now) {
			continue
		}
		candidates = append(candidates, n)
	}
	sort.Slice(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if counts[a.ID] != counts[b.ID] {
			return counts[a.ID] < counts[b.ID]
		}
		if a.ReservedCPU != b.ReservedCPU {
			return a.ReservedCPU < b.ReservedCPU
		}
		return a.ID < b.ID
	})
	if len(candidates) == 0 {
		return nil
	}
	return candidates[0]
}

func autoscaleCount(app models.App, replicas []models.ScheduledReplica, nodes map[string]*models.SchedulerNode, now, lastScale time.Time) (int, bool) {
	if !app.Autoscaling.IsEnabled() || app.CPUMillicores == 0 || app.MemoryBytes == 0 ||
		app.Autoscaling.TargetCPUPercent <= 0 || app.Autoscaling.TargetMemoryPercent <= 0 ||
		len(replicas) == 0 || len(replicas) != app.Autoscaling.DesiredReplicas {
		return 0, false
	}
	cpuTotal, memoryTotal := 0.0, 0.0
	for _, p := range replicas {
		n := nodes[p.Node]
		if p.Draining || n == nil || now.Sub(n.LastSeen) > OfflineAfter || p.Status == nil ||
			p.Status.State != "running" || p.Status.HealthStatus != "healthy" ||
			p.Status.ObservedConfigVersion != p.Version || p.Version != app.RuntimeVersion || p.Status.RolloutInProgress || !p.Status.CpuSampleValid || !p.Status.MemorySampleValid ||
			math.IsNaN(float64(p.Status.CpuPercent)) || math.IsInf(float64(p.Status.CpuPercent), 0) || p.Status.CpuPercent < 0 {
			return 0, false
		}
		cpuTotal += float64(p.Status.CpuPercent) * 1000 / float64(app.CPUMillicores)
		memoryTotal += float64(p.Status.MemoryBytes) * 100 / float64(app.MemoryBytes)
	}
	raw := math.Ceil(max(cpuTotal/float64(app.Autoscaling.TargetCPUPercent),
		memoryTotal/float64(app.Autoscaling.TargetMemoryPercent)))
	next := app.Autoscaling.MaxReplicas
	if raw < float64(next) {
		next = max(app.Autoscaling.MinReplicas, int(raw))
	}
	if next > len(replicas) && now.Sub(lastScale) < scaleUpCooldown ||
		next < len(replicas) && now.Sub(lastScale) < scaleDownCooldown {
		return 0, false
	}
	return next, true
}

func advanceRollout(ctx context.Context, tx SchedulerTx, app models.App, desired int, nodes map[string]*models.SchedulerNode, replicas []models.ScheduledReplica, now time.Time) error {
	var next *models.ScheduledReplica
	var unhealthyNext *models.ScheduledReplica
	for i := range replicas {
		p := &replicas[i]
		if p.Draining {
			continue
		}
		n := nodes[p.Node]
		online := n != nil && now.Sub(n.LastSeen) <= OfflineAfter
		ready := online && p.Status != nil && p.Status.State == "running" &&
			p.Status.HealthStatus == "healthy" && p.Status.ObservedConfigVersion == p.Version && !p.Status.RolloutInProgress
		if p.Version == app.RuntimeVersion {
			if !ready {
				return nil
			}
			if p.Rollout {
				if err := tx.CompleteRollout(ctx, p.ID); err != nil {
					return err
				}
				n.ReservedCPU -= p.OldCPU
				n.ReservedMemory -= p.OldMemory
				p.Rollout = false
			}
			continue
		}
		if p.Status != nil && p.Status.RolloutInProgress {
			return nil
		}
		if !ready && unhealthyNext == nil {
			unhealthyNext = p
		} else if next == nil {
			next = p
		}
	}
	if unhealthyNext != nil {
		next = unhealthyNext
	}
	if next == nil {
		return nil
	}
	node := nodes[next.Node]
	if node == nil || (app.PullImage && !node.ImagePull) || !canFit(node, app, now) {
		return nil
	}
	if err := tx.StartRollout(ctx, next.ID, app.RuntimeVersion, next.Version); err != nil {
		return err
	}
	node.ReservedCPU = saturatingAdd(node.ReservedCPU, app.CPUMillicores)
	node.ReservedMemory = saturatingAdd(node.ReservedMemory, app.MemoryBytes)
	return tx.BumpNodes(ctx, next.Node)
}

func canFit(n *models.SchedulerNode, app models.App, now time.Time) bool {
	return n.HasMetrics && now.Sub(n.LastSeen) <= OfflineAfter &&
		(!app.PullImage || n.ImagePull) &&
		(!app.RequiresL4() || n.L4Services) &&
		(app.HealthProtocol != "tcp" || n.TCPHealth) &&
		(app.TargetArch == "" || n.Arch == app.TargetArch) && n.Metrics.TempCelsius <= 80 &&
		n.Metrics.CpuCores > 0 && uint64(n.Metrics.CpuCores)*1000 >= n.ReservedCPU &&
		uint64(n.Metrics.CpuCores)*1000-n.ReservedCPU >= app.CPUMillicores &&
		n.Metrics.RamFreeMb >= ceilMB(app.MemoryBytes) &&
		math.MaxUint64-n.ReservedMemory >= app.MemoryBytes &&
		n.Metrics.RamTotalMb >= ceilMB(n.ReservedMemory+app.MemoryBytes)
}

func ceilMB(bytes uint64) uint64 {
	const mb = 1024 * 1024
	return bytes/mb + boolInt(bytes%mb != 0)
}

func boolInt(b bool) uint64 {
	if b {
		return 1
	}
	return 0
}

func saturatingAdd(a, b uint64) uint64 {
	if math.MaxUint64-a < b {
		return math.MaxUint64
	}
	return a + b
}
