package reconciler

import (
	"context"
	"fmt"
	"log"
	"maps"
	"sync"
	"time"

	"github.com/victorgomez09/vira-infra/internal/agent/health"
	"github.com/victorgomez09/vira-infra/internal/agent/runtime"
	"github.com/victorgomez09/vira-infra/internal/agent/secrets"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
)

// backoffState keeps track of the number of retry attempts for a backoff mechanism.
const (
	backoffBase           = 2 * time.Second
	backoffMax            = 60 * time.Second
	defaultRolloutTimeout = 30 * time.Second
	defaultDrainDelay     = 2 * time.Second
)

// containerRuntime is the subset of runtime.DockerRuntime used by the reconciler.
type containerRuntime interface {
	ListManaged(ctx context.Context) ([]runtime.ManagedContainer, error)
	EnsureImage(ctx context.Context, imageRef string) error
	RunContainer(ctx context.Context, placement *pb.Placement, secretMounts []secrets.VolumeBinding) (string, uint32, error)
	StopAndRemoveContainer(ctx context.Context, containerID string) error
	GetContainerStats(ctx context.Context, containerID string) (float64, uint64, uint64, error)
}

// healthProber is the subset of health.Prober used by the reconciler.
type healthProber interface {
	Register(target health.Target)
	Unregister(target health.Target)
	GetStatus(target health.Target) string
}

type backoffState struct {
	attempts      int
	nextAllowedAt time.Time
	lastError     string
}

type Reconciler struct {
	mu           sync.RWMutex
	desiredState map[string]*pb.Placement
	backoffMu    sync.Mutex // protects backoffs: read by BuildObservedPlacements from other goroutines
	backoffs     map[string]*backoffState
	rollouts     map[string]time.Time // placementID -> when the new version started its rolling update; only used by the reconcile loop
	triggerCh    chan struct{}        // Channel to trigger instantaneous reconciliation when DesiredStateUpdate arrives
	rt           containerRuntime
	sec          *secrets.Manager
	prober       healthProber

	rolloutTimeout time.Duration // how long a new version may take to become healthy
	drainDelay     time.Duration // grace period before removing the old version
}

func NewReconciler(rt *runtime.DockerRuntime, sec *secrets.Manager, prober *health.Prober) *Reconciler {
	return &Reconciler{
		desiredState: make(map[string]*pb.Placement),
		backoffs:     make(map[string]*backoffState),
		rollouts:     make(map[string]time.Time),
		triggerCh:    make(chan struct{}, 1),
		rt:           rt,
		sec:          sec,
		prober:       prober,

		rolloutTimeout: defaultRolloutTimeout,
		drainDelay:     defaultDrainDelay,
	}
}

func (r *Reconciler) SetDesiredState(update *pb.DesiredStateUpdate) {
	r.mu.Lock()
	defer r.mu.Unlock()

	// 1. rebuild the desired state map based on the update
	for _, placement := range update.Placements {
		r.desiredState[placement.PlacementId] = placement
	}

	// 2. clean up any placements that are no longer desired
	for placementId := range r.desiredState {
		found := false
		for _, placement := range update.Placements {
			if placement.PlacementId == placementId {
				found = true
				break
			}
		}
		if !found {
			delete(r.desiredState, placementId)
		}
	}

	// 3. trigger instantaneous reconciliation
	select {
	case r.triggerCh <- struct{}{}:
	default:
	}
}

func (r *Reconciler) Start(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.ReconcileOnce(ctx)
		case <-r.triggerCh:
			r.ReconcileOnce(ctx)
		}
	}
}

func (r *Reconciler) ReconcileOnce(ctx context.Context) {
	// 1. photo of desired state
	r.mu.RLock()
	desired := make(map[string]*pb.Placement, len(r.desiredState))
	for k, v := range r.desiredState {
		desired[k] = v
	}
	r.mu.RUnlock()

	// 2. inventory of managed containers
	managed, err := r.rt.ListManaged(ctx)
	if err != nil {
		log.Printf("failed to list managed containers: %v", err)
		return
	}

	// 3 clear orphaned containers (placementID is not in desired state)
	for _, container := range managed {
		if _, ok := desired[container.PlacementID]; !ok {
			r.prober.Unregister(health.Target{PlacementId: container.PlacementID})
			err = r.rt.StopAndRemoveContainer(ctx, container.ContainerID)
			if err != nil {
				log.Printf("failed to stop and remove container %s: %v", container.ContainerID, err)
			}
		}
	}

	// 4. reconcile desired placements
	byPlacement := make(map[string][]runtime.ManagedContainer)
	for _, c := range managed {
		byPlacement[c.PlacementID] = append(byPlacement[c.PlacementID], c)
	}

	for id, p := range desired {
		if ctx.Err() != nil {
			return
		}
		r.reconcilePlacement(ctx, id, p, byPlacement[id])
	}

	// forget state of placements that are no longer desired
	r.backoffMu.Lock()
	for id := range r.backoffs {
		if _, ok := desired[id]; !ok {
			delete(r.backoffs, id)
		}
	}
	r.backoffMu.Unlock()
	for id := range r.rollouts {
		if _, ok := desired[id]; !ok {
			delete(r.rollouts, id)
		}
	}
}

// BuildObservedPlacements reports the observed status of every desired placement (Spec is left nil).
func (r *Reconciler) BuildObservedPlacements(ctx context.Context) []*pb.Placement {
	r.mu.RLock()
	desired := make(map[string]*pb.Placement, len(r.desiredState))
	maps.Copy(desired, r.desiredState)
	r.mu.RUnlock()

	managed, err := r.rt.ListManaged(ctx)
	if err != nil {
		log.Printf("failed to list managed containers: %v", err)
	}
	byPlacement := make(map[string][]runtime.ManagedContainer)
	for _, c := range managed {
		byPlacement[c.PlacementID] = append(byPlacement[c.PlacementID], c)
	}

	observed := make([]*pb.Placement, 0, len(desired))
	for id, p := range desired {
		status := &pb.PlacementStatus{State: "pending", ErrorMessage: r.lastError(id)}

		if c := pickObserved(byPlacement[id], p.Spec.ConfigVersion); c != nil {
			status.ContainerId = c.ContainerID
			status.ObservedConfigVersion = c.ConfigVersion
			status.HostPort = c.HostPort

			if c.State == "running" {
				status.State = "running"
				status.HealthStatus = r.prober.GetStatus(health.Target{PlacementId: id})
				cpu, mem, _, err := r.rt.GetContainerStats(ctx, c.ContainerID)
				if err != nil {
					log.Printf("failed to get stats of container %s: %v", c.ContainerID, err)
				} else {
					status.CpuPercent = float32(cpu)
					status.MemoryMb = mem / 1024 / 1024
				}
			} else {
				status.State = "restarting"
			}
		}

		observed = append(observed, &pb.Placement{PlacementId: id, Status: status})
	}
	return observed
}

// pickObserved prefers the running container of the desired version, then any running one, then any container.
func pickObserved(containers []runtime.ManagedContainer, desiredVersion uint32) *runtime.ManagedContainer {
	var best *runtime.ManagedContainer
	bestScore := -1
	for i := range containers {
		score := 0
		if containers[i].State == "running" {
			score += 2
		}
		if containers[i].ConfigVersion == desiredVersion {
			score++
		}
		if score > bestScore {
			best, bestScore = &containers[i], score
		}
	}
	return best
}

func (r *Reconciler) reconcilePlacement(ctx context.Context, id string, p *pb.Placement, containers []runtime.ManagedContainer) {
	var current *runtime.ManagedContainer // container with the desired config version
	var olds []runtime.ManagedContainer   // containers with any other version
	for i, c := range containers {
		if c.ConfigVersion == p.Spec.ConfigVersion {
			current = &containers[i]
		} else {
			olds = append(olds, c)
		}
	}
	oldRunning := firstRunning(olds)

	switch {
	// Case 1: no container at all
	case len(containers) == 0:
		r.startWithBackoff(ctx, id, p)

	// Current version running
	case current != nil && current.State == "running":
		if len(olds) == 0 {
			delete(r.rollouts, id)
			r.prober.Register(targetFor(p, current.HostPort))
			return
		}
		r.progressRollout(ctx, id, p, current, olds)

	// Case 2: current version is down. If an old version is still serving, the rollout failed.
	case current != nil:
		r.removeContainer(ctx, current.ContainerID)
		if oldRunning != nil {
			r.abortRollout(ctx, id, p, *oldRunning, "new container is not running")
			return
		}
		r.removeAll(ctx, olds)
		r.prober.Unregister(health.Target{PlacementId: id})
		r.startWithBackoff(ctx, id, p)

	// Case 3: only an old version is running -> rolling update, keep the old one alive
	case oldRunning != nil:
		if !r.backoffElapsed(id) {
			return
		}
		r.rollouts[id] = time.Now()
		if !r.startWithBackoff(ctx, id, p) {
			delete(r.rollouts, id)
		}

	// Case 2: only dead old versions
	default:
		r.removeAll(ctx, olds)
		r.prober.Unregister(health.Target{PlacementId: id})
		r.startWithBackoff(ctx, id, p)
	}
}

// progressRollout runs while the new and old containers coexist.
func (r *Reconciler) progressRollout(ctx context.Context, id string, p *pb.Placement, current *runtime.ManagedContainer, olds []runtime.ManagedContainer) {
	started, ok := r.rollouts[id]
	if !ok {
		started = time.Now()
		r.rollouts[id] = started
	}

	switch r.prober.GetStatus(health.Target{PlacementId: id}) {
	case health.StatusHealthy:
		// Short drain margin so in-flight requests on the old container can finish
		select {
		case <-ctx.Done():
			return
		case <-time.After(r.drainDelay):
		}
		r.removeAll(ctx, olds)
		if err := r.sec.CleanupOldVersions(id, p.Spec.ConfigVersion); err != nil {
			log.Printf("failed to clean up old secrets for %s: %v", id, err)
		}
		delete(r.rollouts, id)
		r.clearBackoff(id)
	default:
		if time.Since(started) < r.rolloutTimeout {
			return
		}
		oldRunning := firstRunning(olds)
		r.removeContainer(ctx, current.ContainerID)
		if oldRunning == nil {
			r.prober.Unregister(health.Target{PlacementId: id})
			delete(r.rollouts, id)
			r.recordFailure(id, fmt.Errorf("new version did not become healthy"))
			return
		}
		r.abortRollout(ctx, id, p, *oldRunning, "new version did not become healthy in time")
	}
}

// abortRollout drops the new version, records the failure and points the prober back to the old container.
func (r *Reconciler) abortRollout(_ context.Context, id string, p *pb.Placement, old runtime.ManagedContainer, reason string) {
	log.Printf("rollout of %s aborted: %s", id, reason)
	delete(r.rollouts, id)
	r.recordFailure(id, fmt.Errorf("%s", reason))
	if err := r.sec.CleanupOldVersions(id, old.ConfigVersion); err != nil {
		log.Printf("failed to clean up secrets of aborted rollout for %s: %v", id, err)
	}
	r.prober.Register(health.Target{PlacementId: id, HostPort: old.HostPort, HealthPath: p.Spec.HealthPath})
}

// startWithBackoff starts the placement unless it is in backoff. It returns true on success.
func (r *Reconciler) startWithBackoff(ctx context.Context, id string, p *pb.Placement) bool {
	if !r.backoffElapsed(id) {
		return false
	}

	hostPort, err := r.startPlacement(ctx, p)
	if err != nil {
		log.Printf("failed to start placement %s: %v", id, err)
		r.recordFailure(id, err)
		return false
	}

	r.clearBackoff(id)
	r.prober.Register(targetFor(p, hostPort))
	return true
}

func (r *Reconciler) startPlacement(ctx context.Context, p *pb.Placement) (uint32, error) {
	if err := r.rt.EnsureImage(ctx, p.Spec.Image); err != nil {
		return 0, err
	}
	mounts, err := r.sec.Prepare(p.PlacementId, p.Spec.ConfigVersion, p.Spec.SecretFiles)
	if err != nil {
		return 0, err
	}
	_, hostPort, err := r.rt.RunContainer(ctx, p, mounts)
	return hostPort, err
}

func (r *Reconciler) clearBackoff(id string) {
	r.backoffMu.Lock()
	defer r.backoffMu.Unlock()
	delete(r.backoffs, id)
}

func (r *Reconciler) lastError(id string) string {
	r.backoffMu.Lock()
	defer r.backoffMu.Unlock()
	if b, ok := r.backoffs[id]; ok {
		return b.lastError
	}
	return ""
}

func (r *Reconciler) backoffElapsed(id string) bool {
	r.backoffMu.Lock()
	defer r.backoffMu.Unlock()
	b, ok := r.backoffs[id]
	return !ok || !time.Now().Before(b.nextAllowedAt)
}

// recordFailure increments attempts and schedules the next try with delay min(2s * 2^(attempts-1), 60s).
func (r *Reconciler) recordFailure(id string, err error) {
	r.backoffMu.Lock()
	defer r.backoffMu.Unlock()
	b, ok := r.backoffs[id]
	if !ok {
		b = &backoffState{}
		r.backoffs[id] = b
	}
	b.attempts++
	delay := backoffMax
	if b.attempts < 7 { // 2s * 2^6 already exceeds the cap
		delay = min(backoffBase*time.Duration(1<<(b.attempts-1)), backoffMax)
	}
	b.nextAllowedAt = time.Now().Add(delay)
	b.lastError = err.Error()
}

func (r *Reconciler) removeContainer(ctx context.Context, containerID string) {
	if err := r.rt.StopAndRemoveContainer(ctx, containerID); err != nil {
		log.Printf("failed to stop and remove container %s: %v", containerID, err)
	}
}

func (r *Reconciler) removeAll(ctx context.Context, containers []runtime.ManagedContainer) {
	for _, c := range containers {
		r.removeContainer(ctx, c.ContainerID)
	}
}

func firstRunning(containers []runtime.ManagedContainer) *runtime.ManagedContainer {
	for i := range containers {
		if containers[i].State == "running" {
			return &containers[i]
		}
	}
	return nil
}

func targetFor(p *pb.Placement, hostPort uint32) health.Target {
	return health.Target{PlacementId: p.PlacementId, HostPort: hostPort, HealthPath: p.Spec.HealthPath}
}
