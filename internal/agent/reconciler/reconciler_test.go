package reconciler

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/victorgomez09/vira-infra/internal/agent/health"
	"github.com/victorgomez09/vira-infra/internal/agent/runtime"
	"github.com/victorgomez09/vira-infra/internal/agent/secrets"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
)

type fakeRuntime struct {
	containers []runtime.ManagedContainer
	runErr     error
	removeErr  error
	statsErr   error
	runCalls   int
	pullCalls  int
	removed    []string
	nextPort   uint32
	cpu        float64
	memBytes   uint64
}

func (f *fakeRuntime) ListManaged(context.Context) ([]runtime.ManagedContainer, error) {
	return append([]runtime.ManagedContainer(nil), f.containers...), nil
}

func (f *fakeRuntime) EnsureImage(context.Context, string) error { return nil }
func (f *fakeRuntime) PullImage(context.Context, string) error {
	f.pullCalls++
	return nil
}

func (f *fakeRuntime) RunContainer(_ context.Context, p *pb.Placement, _ []secrets.VolumeBinding) (string, uint32, error) {
	f.runCalls++
	if f.runErr != nil {
		return "", 0, f.runErr
	}
	f.nextPort++
	id := "new-" + p.PlacementId + "-" + string(rune('0'+f.nextPort))
	f.containers = append(f.containers, runtime.ManagedContainer{
		ContainerID:   id,
		PlacementID:   p.PlacementId,
		AppID:         p.AppId,
		ConfigVersion: p.Spec.ConfigVersion,
		State:         "running",
		HostPort:      40000 + f.nextPort,
	})
	return id, 40000 + f.nextPort, nil
}

func (f *fakeRuntime) StopAndRemoveContainer(_ context.Context, id string) error {
	f.removed = append(f.removed, id)
	if f.removeErr != nil {
		return f.removeErr
	}
	for i, c := range f.containers {
		if c.ContainerID == id {
			f.containers = append(f.containers[:i], f.containers[i+1:]...)
			break
		}
	}
	return nil
}

func (f *fakeRuntime) GetContainerStats(context.Context, string) (float64, uint64, uint64, error) {
	return f.cpu, f.memBytes, 0, f.statsErr
}

func (f *fakeRuntime) has(id string) bool {
	for _, c := range f.containers {
		if c.ContainerID == id {
			return true
		}
	}
	return false
}

type fakeProber struct {
	status       map[string]string
	registered   map[string]health.Target
	unregistered []string
}

func newFakeProber() *fakeProber {
	return &fakeProber{status: map[string]string{}, registered: map[string]health.Target{}}
}

func (f *fakeProber) Register(t health.Target) { f.registered[t.PlacementId] = t }
func (f *fakeProber) RegisterIfAbsent(t health.Target) {
	if _, ok := f.registered[t.PlacementId]; !ok {
		f.registered[t.PlacementId] = t
	}
}
func (f *fakeProber) Unregister(t health.Target) {
	delete(f.registered, t.PlacementId)
	f.unregistered = append(f.unregistered, t.PlacementId)
}
func (f *fakeProber) GetStatus(t health.Target) string {
	if s, ok := f.status[t.PlacementId]; ok {
		return s
	}
	return health.StatusStarting
}

type env struct {
	r       *Reconciler
	rt      *fakeRuntime
	prober  *fakeProber
	secrets string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir()
	sec, err := secrets.NewManager(dir)
	if err != nil {
		t.Fatal(err)
	}
	rt := &fakeRuntime{}
	pr := newFakeProber()
	r := NewReconciler(nil, sec, nil)
	r.rt = rt
	r.prober = pr
	r.drainDelay = 0
	r.rolloutTimeout = 30 * time.Second
	return &env{r: r, rt: rt, prober: pr, secrets: dir}
}

func placement(id string, version uint32) *pb.Placement {
	return &pb.Placement{
		PlacementId: id,
		AppId:       "app-" + id,
		Spec:        &pb.PlacementSpec{Image: "img", ConfigVersion: version, InternalPort: 80, HealthPath: "/healthz"},
	}
}

func (e *env) desire(ps ...*pb.Placement) {
	e.r.SetDesiredState(&pb.DesiredStateUpdate{Placements: ps})
}

func container(id, placementID string, version uint32, state string, port uint32) runtime.ManagedContainer {
	return runtime.ManagedContainer{ContainerID: id, PlacementID: placementID, ConfigVersion: version, State: state, HostPort: port}
}

func (e *env) reconcile() { e.r.ReconcileOnce(context.Background()) }

func TestUDPReconciliationUsesContainerHealthPort(t *testing.T) {
	e := newEnv(t)
	p := placement("udp", 1)
	p.Spec.TransportProtocol = "udp"
	p.Spec.HealthPort = 8080
	p.Spec.HealthProtocol = "tcp"
	p.Spec.HealthPath = ""
	c := container("c1", "udp", 1, "running", 40001)
	c.ContainerIP = "10.246.0.2"
	e.rt.containers = []runtime.ManagedContainer{c}
	e.desire(p)
	e.reconcile()
	target, ok := e.prober.registered["udp"]
	if !ok || target.HostPort != 40001 || target.ProbeHost != c.ContainerIP || target.ProbePort != 8080 {
		t.Fatalf("incorrect health target: %+v", target)
	}
}

func TestSetDesiredStateIsKeyedByPlacementAndDropsRemoved(t *testing.T) {
	e := newEnv(t)
	e.desire(placement("p1", 1), placement("p2", 1))
	if len(e.r.desiredState) != 2 {
		t.Fatalf("expected 2 desired placements, got %d", len(e.r.desiredState))
	}
	e.desire(placement("p2", 2))
	if _, ok := e.r.desiredState["p1"]; ok {
		t.Fatal("p1 should have been removed")
	}
	if e.r.desiredState["p2"].Spec.ConfigVersion != 2 {
		t.Fatal("p2 should have been updated")
	}
}

func TestReconcileStartsOnlyMissingReplicaOfSameApp(t *testing.T) {
	e := newEnv(t)
	first, second := placement("p1", 1), placement("p2", 1)
	first.AppId, second.AppId = "app", "app"
	e.rt.containers = []runtime.ManagedContainer{container("existing", "p1", 1, "running", 40001)}
	e.desire(first, second)
	e.reconcile()
	e.reconcile()
	if e.rt.runCalls != 1 || len(e.rt.containers) != 2 || !e.rt.has("existing") || len(e.rt.removed) != 0 {
		t.Fatalf("expected to start only the missing replica: runs=%d containers=%+v removed=%v",
			e.rt.runCalls, e.rt.containers, e.rt.removed)
	}
}

func TestOrphanContainerIsRemovedOnlyAfterInitialSnapshot(t *testing.T) {
	e := newEnv(t)
	for _, name := range []string{"gone-v1", "gone-v1-v2"} {
		if err := os.Mkdir(filepath.Join(e.secrets, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	e.rt.containers = []runtime.ManagedContainer{container("c-orphan", "gone", 1, "running", 1111)}
	e.reconcile()
	if !e.rt.has("c-orphan") {
		t.Fatal("container should be kept until the control plane sends the first snapshot")
	}

	e.desire()
	e.reconcile()
	if e.rt.has("c-orphan") {
		t.Fatal("orphan container should be removed")
	}
	if _, err := os.Stat(filepath.Join(e.secrets, "gone-v1")); !os.IsNotExist(err) {
		t.Fatalf("secrets for the removed replica should be gone, stat returned %v", err)
	}
	if _, err := os.Stat(filepath.Join(e.secrets, "gone-v1-v2")); err != nil {
		t.Fatalf("secrets of a similarly named replica should remain: %v", err)
	}
	if len(e.prober.unregistered) != 1 || e.prober.unregistered[0] != "gone" {
		t.Fatalf("orphan should be unregistered, got %v", e.prober.unregistered)
	}
}

func TestFenceStopsContainersAndWaitsForFreshDesiredState(t *testing.T) {
	e := newEnv(t)
	e.desire(placement("p1", 1))
	e.rt.containers = []runtime.ManagedContainer{container("c1", "p1", 1, "running", 5555)}
	if err := e.r.Fence(t.Context()); err != nil {
		t.Fatal(err)
	}
	e.reconcile()
	if e.rt.has("c1") || e.rt.runCalls != 0 {
		t.Fatal("fencing must stop the container and prevent restarts without a fresh snapshot")
	}
	e.desire(placement("p1", 1))
	e.reconcile()
	if e.rt.runCalls != 1 {
		t.Fatal("a fresh snapshot must resume reconciliation")
	}
}

func TestFenceFailureKeepsReconciliationSuspended(t *testing.T) {
	e := newEnv(t)
	e.desire(placement("p1", 1))
	e.rt.containers = []runtime.ManagedContainer{container("c1", "p1", 1, "running", 5555)}
	e.rt.removeErr = errors.New("docker unavailable")
	if err := e.r.Fence(t.Context()); err == nil {
		t.Fatal("fencing must report container removal failures")
	}
	e.reconcile()
	if !e.rt.has("c1") || e.rt.runCalls != 0 {
		t.Fatal("failed fencing must not restart workloads")
	}
	e.rt.removeErr = nil
	if err := e.r.Fence(t.Context()); err != nil || e.rt.has("c1") {
		t.Fatalf("fencing retry must remove the container: %v", err)
	}
}

func TestRolloutPreservesOldSecretsWhenDockerCannotRemoveOldContainer(t *testing.T) {
	e := newEnv(t)
	for _, name := range []string{"p1-v1", "p1-v2"} {
		if err := os.Mkdir(filepath.Join(e.secrets, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	e.desire(placement("p1", 2))
	e.rt.containers = []runtime.ManagedContainer{
		container("old", "p1", 1, "running", 1111),
		container("new", "p1", 2, "running", 2222),
	}
	e.prober.status["p1"] = health.StatusHealthy
	e.rt.removeErr = errors.New("docker unavailable")
	e.reconcile()
	if !e.rt.has("old") {
		t.Fatal("old container unexpectedly removed")
	}
	if _, err := os.Stat(filepath.Join(e.secrets, "p1-v1")); err != nil {
		t.Fatalf("old secrets removed while old container still exists: %v", err)
	}
	e.rt.removeErr = nil
	e.reconcile()
	if e.rt.has("old") {
		t.Fatal("old container should be removed on retry")
	}
	if _, err := os.Stat(filepath.Join(e.secrets, "p1-v1")); !os.IsNotExist(err) {
		t.Fatalf("old secrets should be cleaned after removal: %v", err)
	}
}

func TestRoutedRolloutWaitsForProxyAndDrain(t *testing.T) {
	e := newEnv(t)
	p := placement("p1", 2)
	p.Spec.RouteManaged = true
	e.desire(p)
	e.rt.containers = []runtime.ManagedContainer{
		container("old", "p1", 1, "running", 1111),
		container("new", "p1", 2, "running", 2222),
	}
	e.prober.status["p1"] = health.StatusHealthy
	e.reconcile()
	if !e.rt.has("old") {
		t.Fatal("old container stopped before proxy approval")
	}
	status := e.r.BuildObservedPlacements(t.Context())[0].Status
	if len(status.PreviousBackends) != 1 || status.PreviousBackends[0].ContainerId != "old" {
		t.Fatalf("old backend not reported: %v", status)
	}
	p.Spec.RouteApprovedContainerId = "new"
	p.Spec.RouteApprovedRequestId = status.ReadyRequestId
	e.desire(p)
	e.reconcile()
	if !e.rt.has("old") {
		t.Fatal("old container stopped before drain delay")
	}
	e.prober.status["p1"] = health.StatusStarting
	e.reconcile()
	e.prober.status["p1"] = health.StatusHealthy
	e.reconcile()
	if !e.rt.has("old") {
		t.Fatal("stale approval was reused after a health transition")
	}
	next := e.r.BuildObservedPlacements(t.Context())[0].Status.ReadyRequestId
	if next == "" || next == p.Spec.RouteApprovedRequestId {
		t.Fatal("health transition did not create a new route request")
	}
	p.Spec.RouteApprovedRequestId = next
	e.desire(p)
	e.reconcile()
	drain := e.r.draining["p1"]
	drain.started = time.Now().Add(-routeDrainDelay)
	e.r.draining["p1"] = drain
	e.reconcile()
	if e.rt.has("old") || !e.rt.has("new") {
		t.Fatal("approved rollout did not retire only the old container")
	}
}

func TestFailedRoutedRolloutWaitsForProxyRollback(t *testing.T) {
	e := newEnv(t)
	p := placement("p1", 2)
	p.Spec.RouteManaged = true
	e.desire(p)
	e.rt.containers = []runtime.ManagedContainer{
		container("old", "p1", 1, "running", 1111),
		container("failed", "p1", 2, "exited", 2222),
	}
	e.prober.status["p1"] = health.StatusHealthy
	e.reconcile()
	if !e.rt.has("failed") {
		t.Fatal("failed container removed before proxy rollback")
	}
	status := e.r.BuildObservedPlacements(t.Context())[0].Status
	if status.RollbackContainerId != "failed" {
		t.Fatalf("failed container not reported for rollback: %v", status)
	}
	p.Spec.RouteRejectedContainerId = "failed"
	p.Spec.RouteRejectedRequestId = status.RollbackRequestId
	e.desire(p)
	e.reconcile()
	if !e.rt.has("failed") {
		t.Fatal("failed container removed before rollback drain delay")
	}
	drain := e.r.draining["p1"]
	drain.started = time.Now().Add(-routeDrainDelay)
	e.r.draining["p1"] = drain
	e.reconcile()
	if e.rt.has("failed") || !e.rt.has("old") {
		t.Fatal("rollback did not retain the old container")
	}
}

func TestRoutedUnhealthyContainerWaitsForProxyWithdrawal(t *testing.T) {
	e := newEnv(t)
	p := placement("p1", 1)
	p.Spec.RouteManaged = true
	e.desire(p)
	e.rt.containers = []runtime.ManagedContainer{container("unhealthy", "p1", 1, "running", 1111)}
	e.prober.status["p1"] = health.StatusUnhealthy
	e.reconcile()
	if !e.rt.has("unhealthy") {
		t.Fatal("container removed before proxy withdrawal")
	}
	status := e.r.BuildObservedPlacements(t.Context())[0].Status
	if got := status.RollbackContainerId; got != "unhealthy" {
		t.Fatalf("withdrawal request missing: %q", got)
	}
	p.Spec.RouteRejectedContainerId = "unhealthy"
	p.Spec.RouteRejectedRequestId = status.RollbackRequestId
	e.desire(p)
	e.reconcile()
	if !e.rt.has("unhealthy") {
		t.Fatal("container removed before drain delay")
	}
	drain := e.r.draining["p1"]
	drain.started = time.Now().Add(-routeDrainDelay)
	e.r.draining["p1"] = drain
	e.reconcile()
	if e.rt.has("unhealthy") {
		t.Fatal("container still present after proxy withdrawal")
	}
}

// Case 1
func TestNoContainerStartsAndRegistersProber(t *testing.T) {
	e := newEnv(t)
	e.desire(placement("p1", 1))
	e.reconcile()

	if e.rt.runCalls != 1 || len(e.rt.containers) != 1 {
		t.Fatalf("expected one container started, runCalls=%d", e.rt.runCalls)
	}
	got, ok := e.prober.registered["p1"]
	if !ok || got.HostPort != e.rt.containers[0].HostPort || got.HealthPath != "/healthz" {
		t.Fatalf("prober not registered correctly: %+v", got)
	}
	if _, ok := e.r.backoffs["p1"]; ok {
		t.Fatal("no backoff expected on success")
	}
}

func TestStartFailureAppliesExponentialBackoff(t *testing.T) {
	e := newEnv(t)
	e.rt.runErr = errors.New("boom")
	e.desire(placement("p1", 1))

	e.reconcile()
	b := e.r.backoffs["p1"]
	if b == nil || b.attempts != 1 || b.lastError != "boom" {
		t.Fatalf("unexpected backoff after first failure: %+v", b)
	}
	if d := time.Until(b.nextAllowedAt); d <= time.Second || d > 2*time.Second {
		t.Fatalf("first delay should be ~2s, got %v", d)
	}
	if _, ok := e.prober.registered["p1"]; ok {
		t.Fatal("prober must not be registered on failure")
	}

	// still in backoff: no new attempt
	e.reconcile()
	if e.rt.runCalls != 1 {
		t.Fatalf("start should be skipped during backoff, runCalls=%d", e.rt.runCalls)
	}

	// backoff elapsed: second failure doubles the delay
	b.nextAllowedAt = time.Now().Add(-time.Second)
	e.reconcile()
	if e.rt.runCalls != 2 || b.attempts != 2 {
		t.Fatalf("expected second attempt, runCalls=%d attempts=%d", e.rt.runCalls, b.attempts)
	}
	if d := time.Until(b.nextAllowedAt); d <= 3*time.Second || d > 4*time.Second {
		t.Fatalf("second delay should be ~4s, got %v", d)
	}

	// success clears the backoff
	e.rt.runErr = nil
	b.nextAllowedAt = time.Now().Add(-time.Second)
	e.reconcile()
	if _, ok := e.r.backoffs["p1"]; ok {
		t.Fatal("backoff should be cleared after success")
	}
	if _, ok := e.prober.registered["p1"]; !ok {
		t.Fatal("prober should be registered after success")
	}
}

func TestBackoffDelayIsCapped(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 20; i++ {
		e.r.recordFailure("p1", errors.New("x"))
	}
	if d := time.Until(e.r.backoffs["p1"].nextAllowedAt); d > backoffMax || d < backoffMax-time.Second {
		t.Fatalf("delay should be capped at %v, got %v", backoffMax, d)
	}
}

func TestSecretPrepareFailureCountsAsStartFailure(t *testing.T) {
	e := newEnv(t)
	p := placement("p1", 1)
	// a file in place of the version directory makes Prepare fail
	if err := os.WriteFile(filepath.Join(e.secrets, "p1-v1"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	p.Spec.SecretFiles = []*pb.SecretFile{{Filename: "a", Content: []byte("x"), MountPath: "/a"}}
	e.desire(p)
	e.reconcile()
	if e.rt.runCalls != 0 || e.r.backoffs["p1"] == nil {
		t.Fatalf("expected failure before running container, runCalls=%d backoff=%v", e.rt.runCalls, e.r.backoffs["p1"])
	}
}

// Healthy steady state
func TestRunningCurrentVersionIsLeftAloneAndRegistered(t *testing.T) {
	e := newEnv(t)
	e.rt.containers = []runtime.ManagedContainer{container("c1", "p1", 1, "running", 5555)}
	e.desire(placement("p1", 1))
	e.reconcile()

	if e.rt.runCalls != 0 || len(e.rt.removed) != 0 {
		t.Fatal("nothing should change")
	}
	if e.prober.registered["p1"].HostPort != 5555 {
		t.Fatalf("prober should track the running container: %+v", e.prober.registered["p1"])
	}
}

func TestObservedCPUIndicatesWhetherSampleIsValid(t *testing.T) {
	e := newEnv(t)
	e.rt.containers = []runtime.ManagedContainer{container("c1", "p1", 1, "running", 5555)}
	e.desire(placement("p1", 1))
	e.rt.memBytes = 32 * 1024 * 1024
	e.rt.statsErr = errors.New("CPU usage requires a previous sample")
	observed := e.r.BuildObservedPlacements(t.Context())
	if len(observed) != 1 || observed[0].Status.CpuSampleValid || observed[0].Status.MemorySampleValid || observed[0].Status.MemoryMb != 32 {
		t.Fatal("an unavailable sample must not be reported as valid zero CPU")
	}
	e.rt.statsErr = nil
	observed = e.r.BuildObservedPlacements(t.Context())
	if len(observed) != 1 || !observed[0].Status.CpuSampleValid || observed[0].Status.CpuPercent != 0 ||
		!observed[0].Status.MemorySampleValid || observed[0].Status.MemoryBytes != 32*1024*1024 {
		t.Fatal("a valid idle CPU sample must be distinguishable from an unavailable sample")
	}
}

func TestUnhealthyContainerIsRecreatedAfterBackoff(t *testing.T) {
	e := newEnv(t)
	e.rt.containers = []runtime.ManagedContainer{container("unhealthy", "p1", 1, "running", 5555)}
	e.desire(placement("p1", 1))
	e.prober.status["p1"] = health.StatusUnhealthy
	e.reconcile()
	if e.rt.has("unhealthy") || e.rt.runCalls != 0 || e.r.backoffs["p1"] == nil {
		t.Fatal("unhealthy container must be removed and its replacement delayed")
	}
	e.reconcile()
	if e.rt.runCalls != 0 {
		t.Fatal("restart must respect backoff")
	}
	e.r.backoffs["p1"].nextAllowedAt = time.Now().Add(-time.Second)
	delete(e.prober.status, "p1")
	e.reconcile()
	if e.rt.runCalls != 1 || len(e.rt.containers) != 1 || e.rt.containers[0].State != "running" {
		t.Fatal("unhealthy replica was not recreated after backoff")
	}
}

func TestUnhealthyContainerIsNotDuplicatedWhenRemovalFails(t *testing.T) {
	e := newEnv(t)
	e.rt.containers = []runtime.ManagedContainer{container("unhealthy", "p1", 1, "running", 5555)}
	e.rt.removeErr = errors.New("docker unavailable")
	e.desire(placement("p1", 1))
	e.prober.status["p1"] = health.StatusUnhealthy
	e.reconcile()
	if !e.rt.has("unhealthy") || e.rt.runCalls != 0 {
		t.Fatal("replacement must not start when the existing container cannot be removed")
	}
}

func TestUnhealthyNewVersionKeepsOldVersionDuringRollout(t *testing.T) {
	e := rolloutEnv(t)
	e.r.rollouts["p1"] = time.Now()
	e.prober.status["p1"] = health.StatusUnhealthy
	e.reconcile()
	if !e.rt.has("old") || !e.rt.has("new") || e.rt.runCalls != 0 {
		t.Fatal("an unhealthy rollout must preserve the old version while the rollout timeout has not elapsed")
	}
}

// Case 2
func TestDeadContainerIsRemovedAndRestarted(t *testing.T) {
	e := newEnv(t)
	e.rt.containers = []runtime.ManagedContainer{container("dead", "p1", 1, "exited", 0)}
	e.desire(placement("p1", 1))
	e.reconcile()

	if e.rt.has("dead") {
		t.Fatal("dead container should be removed")
	}
	if e.rt.runCalls != 1 || len(e.rt.containers) != 1 || e.rt.containers[0].State != "running" {
		t.Fatalf("expected restart, runCalls=%d", e.rt.runCalls)
	}
	if _, ok := e.prober.registered["p1"]; !ok {
		t.Fatal("prober should point at the new container")
	}
}

func TestReplicaLifecycleReportsRecoveryAndRollout(t *testing.T) {
	e := newEnv(t)
	e.desire(placement("p1", 1))
	assertObserved := func(state, healthStatus string, version uint32) *pb.PlacementStatus {
		t.Helper()
		ps := e.r.BuildObservedPlacements(t.Context())
		if len(ps) != 1 || ps[0].PlacementId != "p1" || ps[0].Spec != nil {
			t.Fatalf("unexpected heartbeat placements: %v", ps)
		}
		got := ps[0].Status
		if got.State != state || got.HealthStatus != healthStatus || got.ObservedConfigVersion != version {
			t.Fatalf("want %s/%s v%d, got %v", state, healthStatus, version, got)
		}
		return got
	}

	assertObserved("pending", "", 0)
	e.reconcile()
	first := assertObserved("running", health.StatusStarting, 1)
	e.prober.status["p1"] = health.StatusHealthy
	assertObserved("running", health.StatusHealthy, 1)

	e.rt.containers[0].State = "exited"
	assertObserved("restarting", "", 1)
	delete(e.prober.status, "p1")
	e.reconcile()
	recovered := assertObserved("running", health.StatusStarting, 1)
	if recovered.ContainerId == first.ContainerId || e.rt.has(first.ContainerId) {
		t.Fatal("crashed container was not replaced")
	}
	e.prober.status["p1"] = health.StatusHealthy
	assertObserved("running", health.StatusHealthy, 1)

	e.desire(placement("p1", 2))
	delete(e.prober.status, "p1")
	e.reconcile()
	assertObserved("running", health.StatusStarting, 2)
	if !e.rt.has(recovered.ContainerId) {
		t.Fatal("old version was removed before the new version was healthy")
	}
	e.prober.status["p1"] = health.StatusHealthy
	e.reconcile()
	assertObserved("running", health.StatusHealthy, 2)
	if e.rt.has(recovered.ContainerId) {
		t.Fatal("old version remained after the new version became healthy")
	}

	e.desire()
	e.reconcile()
	if observed := e.r.BuildObservedPlacements(t.Context()); len(observed) != 0 || len(e.rt.containers) != 0 {
		t.Fatalf("removed placement still present: observed=%v containers=%v", observed, e.rt.containers)
	}
}

func TestDeadContainerRestartRespectsBackoff(t *testing.T) {
	e := newEnv(t)
	e.rt.containers = []runtime.ManagedContainer{container("dead", "p1", 1, "exited", 0)}
	e.r.recordFailure("p1", errors.New("previous failure"))
	e.desire(placement("p1", 1))
	e.reconcile()

	if e.rt.has("dead") {
		t.Fatal("dead container should still be removed")
	}
	if e.rt.runCalls != 0 {
		t.Fatal("restart must wait for the backoff")
	}
}

func TestOnlyDeadOldVersionIsReplaced(t *testing.T) {
	e := newEnv(t)
	e.rt.containers = []runtime.ManagedContainer{container("old", "p1", 1, "exited", 0)}
	e.desire(placement("p1", 2))
	e.reconcile()

	if e.rt.has("old") || e.rt.runCalls != 1 {
		t.Fatalf("dead old version should be replaced, runCalls=%d", e.rt.runCalls)
	}
	if e.rt.containers[0].ConfigVersion != 2 {
		t.Fatal("new container should run the desired version")
	}
}

// Case 3: start of the rolling update
func TestRollingUpdateStartsNewWithoutStoppingOld(t *testing.T) {
	e := newEnv(t)
	e.rt.containers = []runtime.ManagedContainer{container("old", "p1", 1, "running", 5555)}
	e.prober.registered["p1"] = health.Target{PlacementId: "p1", HostPort: 5555}
	e.desire(placement("p1", 2))
	e.reconcile()

	if !e.rt.has("old") || len(e.rt.removed) != 0 {
		t.Fatal("old container must keep running")
	}
	if e.rt.runCalls != 1 || len(e.rt.containers) != 2 {
		t.Fatalf("new container should be started, runCalls=%d", e.rt.runCalls)
	}
	newPort := e.rt.containers[1].HostPort
	if e.prober.registered["p1"].HostPort != newPort {
		t.Fatalf("prober should point to the new port %d, got %+v", newPort, e.prober.registered["p1"])
	}
	if _, ok := e.r.rollouts["p1"]; !ok {
		t.Fatal("rollout start time should be tracked")
	}
}

func TestRollingUpdateFailureToStartKeepsOldAndBacksOff(t *testing.T) {
	e := newEnv(t)
	e.rt.containers = []runtime.ManagedContainer{container("old", "p1", 1, "running", 5555)}
	e.rt.runErr = errors.New("image pull failed")
	e.desire(placement("p1", 2))
	e.reconcile()

	if !e.rt.has("old") || len(e.rt.containers) != 1 {
		t.Fatal("old container must be untouched")
	}
	if e.r.backoffs["p1"] == nil {
		t.Fatal("failure should be recorded")
	}
	if _, ok := e.r.rollouts["p1"]; ok {
		t.Fatal("no rollout should be tracked when start failed")
	}

	// within the backoff the rollout is not retried
	e.reconcile()
	if e.rt.runCalls != 1 {
		t.Fatalf("rollout should wait for backoff, runCalls=%d", e.rt.runCalls)
	}
}

// Case 3: following cycles
func rolloutEnv(t *testing.T) *env {
	e := newEnv(t)
	e.rt.containers = []runtime.ManagedContainer{
		container("old", "p1", 1, "running", 5555),
		container("new", "p1", 2, "running", 6666),
	}
	e.desire(placement("p1", 2))
	for _, v := range []string{"p1-v1", "p1-v2"} {
		if err := os.MkdirAll(filepath.Join(e.secrets, v), 0700); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

func TestRolloutHealthyRemovesOldAndCleansSecrets(t *testing.T) {
	e := rolloutEnv(t)
	e.r.rollouts["p1"] = time.Now()
	e.r.recordFailure("p1", errors.New("old error"))
	e.prober.status["p1"] = health.StatusHealthy
	e.reconcile()

	if e.rt.has("old") || !e.rt.has("new") {
		t.Fatalf("old should be removed and new kept, removed=%v", e.rt.removed)
	}
	if _, err := os.Stat(filepath.Join(e.secrets, "p1-v1")); !os.IsNotExist(err) {
		t.Fatal("old secrets should be cleaned")
	}
	if _, err := os.Stat(filepath.Join(e.secrets, "p1-v2")); err != nil {
		t.Fatal("new secrets must be kept")
	}
	if _, ok := e.r.rollouts["p1"]; ok {
		t.Fatal("rollout should be finished")
	}
	if e.r.backoffs["p1"] != nil {
		t.Fatal("backoff should be cleared after a successful rollout")
	}
}

func TestRolloutStillStartingWithinTimeoutWaits(t *testing.T) {
	e := rolloutEnv(t)
	e.r.rollouts["p1"] = time.Now()
	e.prober.status["p1"] = health.StatusStarting
	e.reconcile()

	if len(e.rt.removed) != 0 {
		t.Fatalf("nothing should be removed yet, removed=%v", e.rt.removed)
	}
}

func TestRolloutWithoutTrackedStartTimeDoesNotAbortImmediately(t *testing.T) {
	e := rolloutEnv(t) // e.g. after an agent restart
	e.prober.status["p1"] = health.StatusUnhealthy
	e.reconcile()

	if len(e.rt.removed) != 0 {
		t.Fatal("rollout must get a full timeout window")
	}
	if _, ok := e.r.rollouts["p1"]; !ok {
		t.Fatal("start time should now be tracked")
	}
}

func TestRolloutTimeoutAbortsAndRestoresOldProbe(t *testing.T) {
	e := rolloutEnv(t)
	e.r.rollouts["p1"] = time.Now().Add(-time.Minute)
	e.prober.status["p1"] = health.StatusUnhealthy
	e.prober.registered["p1"] = health.Target{PlacementId: "p1", HostPort: 6666}
	e.reconcile()

	if e.rt.has("new") || !e.rt.has("old") {
		t.Fatalf("new should be removed and old kept, removed=%v", e.rt.removed)
	}
	if e.r.backoffs["p1"] == nil || e.r.backoffs["p1"].attempts != 1 {
		t.Fatal("failure should be recorded in backoffs")
	}
	if e.prober.registered["p1"].HostPort != 5555 {
		t.Fatalf("prober should be restored on the old container: %+v", e.prober.registered["p1"])
	}
	if _, err := os.Stat(filepath.Join(e.secrets, "p1-v2")); !os.IsNotExist(err) {
		t.Fatal("secrets of the aborted version should be cleaned")
	}
	if _, ok := e.r.rollouts["p1"]; ok {
		t.Fatal("rollout should be cleared")
	}
}

func TestRolloutAbortsWhenNewContainerDies(t *testing.T) {
	e := rolloutEnv(t)
	e.rt.containers[1].State = "exited"
	e.reconcile()

	if e.rt.has("new") || !e.rt.has("old") {
		t.Fatalf("dead new should be removed and old kept, removed=%v", e.rt.removed)
	}
	if e.r.backoffs["p1"] == nil {
		t.Fatal("failure should be recorded")
	}
	if e.prober.registered["p1"].HostPort != 5555 {
		t.Fatalf("prober should be restored on the old container: %+v", e.prober.registered["p1"])
	}
	if e.rt.runCalls != 0 {
		t.Fatal("no restart while the old version is still serving")
	}
}

func TestRolloutRetriedAfterAbortOnceBackoffElapses(t *testing.T) {
	e := newEnv(t)
	e.rt.containers = []runtime.ManagedContainer{container("old", "p1", 1, "running", 5555)}
	e.r.recordFailure("p1", errors.New("aborted"))
	e.desire(placement("p1", 2))

	e.reconcile()
	if e.rt.runCalls != 0 {
		t.Fatal("must wait for backoff")
	}

	e.r.backoffs["p1"].nextAllowedAt = time.Now().Add(-time.Second)
	e.reconcile()
	if e.rt.runCalls != 1 {
		t.Fatal("rollout should be retried")
	}
}

func TestBuildObservedPlacements(t *testing.T) {
	e := newEnv(t)
	e.rt.cpu = 12.5
	e.rt.memBytes = 64 * 1024 * 1024
	e.rt.containers = []runtime.ManagedContainer{
		container("run", "running", 3, "running", 7777),
		container("dead", "restarting", 1, "exited", 0),
		container("old", "rolling", 1, "running", 1000),
		container("new", "rolling", 2, "running", 2000),
	}
	e.rt.containers[0].ContainerIP = "10.246.0.2"
	e.prober.status["running"] = health.StatusHealthy
	e.r.recordFailure("pending", errors.New("pull failed"))
	e.desire(
		placement("running", 3),
		placement("restarting", 1),
		placement("pending", 1),
		placement("rolling", 2),
	)

	got := map[string]*pb.PlacementStatus{}
	for _, p := range e.r.BuildObservedPlacements(context.Background()) {
		if p.Spec != nil {
			t.Fatalf("Spec must be nil for %s", p.PlacementId)
		}
		got[p.PlacementId] = p.Status
	}
	if len(got) != 4 {
		t.Fatalf("expected 4 placements, got %d", len(got))
	}

	r := got["running"]
	if r.State != "running" || r.ContainerId != "run" || r.ObservedConfigVersion != 3 || r.HostPort != 7777 || r.ContainerIp != "10.246.0.2" ||
		r.HealthStatus != health.StatusHealthy || r.CpuPercent != 12.5 || r.MemoryMb != 64 {
		t.Fatalf("unexpected running status: %+v", r)
	}
	if s := got["restarting"]; s.State != "restarting" || s.ContainerId != "dead" {
		t.Fatalf("unexpected restarting status: %+v", s)
	}
	if s := got["pending"]; s.State != "pending" || s.ErrorMessage != "pull failed" || s.ContainerId != "" {
		t.Fatalf("unexpected pending status: %+v", s)
	}
	if s := got["rolling"]; s.ContainerId != "new" {
		t.Fatalf("should report the desired version during a rollout, got %+v", s)
	}
}
