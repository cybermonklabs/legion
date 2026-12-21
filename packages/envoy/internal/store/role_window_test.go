package store

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Another listener's registry claims a role after this registry's read of the role claim bucket
// made its consumer and before the read began. The bucket then holds the claim, and nothing writes
// it into this registry's copy of the claims (roleCache), whose read the role claim repair sweeps
// at its completion (roleClaimRepair.sweep). The read's scan does not deliver the claim, since
// nothing was pending when its consumer was made, and every delivery after the scan's end is
// held. A read that completes at its scan's end leaves the copy without the claim, so RolesHeldBy,
// which answers once that copy can be served, says the session holds no role, and GET /v1/sessions
// and GET /v1/registry/<session_id> answer so. A read that waits, once its scan has ended, for its
// consumer to deliver the newest record its bucket held then (kvwatch's completeRead) completes
// only once the consumer has delivered the claim, and the session holds its role. Every wait ends
// on its fact, bounded by the test binary's deadline alone (testwait).
func TestARoleClaimAnotherListenerStoredAsTheReadStartsIsHeldOnceTheReadCompletes(t *testing.T) {
	t.Parallel()
	const sessionID, role = "ses_role_window", "planner"
	url := testnats.URL(t)
	open := func(whose string) *Registry {
		t.Helper()
		conn := bustest.Connect(t, url)
		t.Cleanup(conn.Close)
		reg, err := openOnScanClock(t, t.Context(), conn, WithReplicas(1))
		if err != nil {
			t.Fatalf("open %s registry: %v", whose, err)
		}
		testwait.Until(t, whose+" role claim view to answer", func() (error, bool) {
			err := reg.RoleViewErr()
			return err, err == nil
		})
		return reg
	}
	reg := open("this listener's")
	other := open("the other listener's")

	reg.roleWatcher.End(t.Context())
	kv := reg.roleWatcher.KV()
	window := kvwatchtest.NewWindowWatch(kv.WatchHandle())
	waits := &kvwatchtest.ReadWait{}
	reg.roleWatcher = reg.newRoleWatcher(bus.NewKeyValue(kv.Legacy(), window, kv.Streams()), waits.Option())
	t.Cleanup(window.LetThrough)
	reg.roleWatcher.Start()

	testwait.Receive(t, "the read's consumer to be made", window.Made())
	if _, err := other.SetRole(sessionID, "m1", role, false); err != nil {
		t.Fatalf("claim %s through the other listener's registry: %v", role, err)
	}
	reg.holdersMu.RLock()
	_, held := reg.roleHolders.Get(role)
	reg.holdersMu.RUnlock()
	if held {
		t.Fatal("this registry's copy of the claims holds the other listener's claim before its read began: the order this row forces did not hold")
	}
	window.Release()

	// The read either follows its bucket at its scan's end, or waits past it for its consumer to
	// deliver the claim.
	watcher := reg.roleWatcher
	testwait.Until(t, "the read's scan to end: the read completes, or waits past it", func() (bool, bool) {
		ended := watcher.Following() || waits.Waiting()
		return ended, ended
	})
	if !watcher.Following() {
		window.LetThrough()
	}
	kvwatchtest.AwaitFollowing(t, "the read to complete", watcher)
	roles, err := reg.RolesHeldBy(sessionID)
	if err != nil {
		t.Fatalf("the role claim view does not answer once its read completed: %v", err)
	}
	if !slices.Equal(roles, []string{role}) {
		t.Fatalf("the role claim view says %s holds %v once its read completed, want %s, which the bucket's claim names", sessionID, roles, role)
	}
}
