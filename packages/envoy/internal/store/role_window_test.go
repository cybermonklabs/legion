package store

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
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
// and GET /v1/registry/<session_id> answer so. A read that waits for its own consumer to pass a
// barrier completes only once the consumer has delivered the claim, and the session holds its
// role. Every wait ends on its fact, bounded by the test binary's deadline alone (testwait).
func TestARoleClaimAnotherListenerStoredAsTheReadStartsIsHeldOnceTheReadCompletes(t *testing.T) {
	const sessionID, role = "ses_role_window", "planner"
	url := testnats.URL(t)
	open := func(whose string) *Registry {
		t.Helper()
		conn := testnats.Connect(t, url)
		t.Cleanup(conn.Close)
		reg, err := Open(t.Context(), conn, WithReplicas(1))
		if err != nil {
			t.Fatalf("open %s registry: %v", whose, err)
		}
		t.Cleanup(reg.StopWatch)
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
	reg.roleWatcher = reg.newRoleWatcher(bus.NewKeyValue(kv.Legacy(), window, kv.Streams()))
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
	lastSeq := func() uint64 {
		state, err := kv.ReadStreamState(t.Context())
		if err != nil {
			t.Fatalf("read the role claim bucket's stream: %v", err)
		}
		return state.LastSeq
	}
	claimed := lastSeq()
	window.Release()

	// The read either follows its bucket at its scan's end, or stores its barrier after the
	// claim and waits for its consumer to deliver both.
	watcher := reg.roleWatcher
	testwait.Until(t, "the read to follow its bucket or store its barrier", func() (bool, bool) {
		done := watcher.Following() || lastSeq() > claimed
		return done, done
	})
	if !watcher.Following() {
		window.LetThrough()
		testwait.Until(t, "the read to complete past its barrier", func() (bool, bool) {
			following := watcher.Following()
			return following, following
		})
	}
	roles, err := reg.RolesHeldBy(sessionID)
	if err != nil {
		t.Fatalf("the role claim view does not answer once its read completed: %v", err)
	}
	if !slices.Equal(roles, []string{role}) {
		t.Fatalf("the role claim view says %s holds %v once its read completed, want %s, which the bucket's claim names", sessionID, roles, role)
	}
}
