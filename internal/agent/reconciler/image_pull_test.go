package reconciler

import "testing"

func TestDeploymentPullsImageEvenWhenLocallyAvailable(t *testing.T) {
	e := newEnv(t)
	p := placement("refresh", 1)
	p.Spec.PullImage = true
	e.desire(p)
	e.reconcile()
	if e.rt.pullCalls != 1 || e.rt.runCalls != 1 {
		t.Fatalf("image was not refreshed before starting: pulls=%d starts=%d", e.rt.pullCalls, e.rt.runCalls)
	}
}
