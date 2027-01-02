package roleservice_test

import (
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// The holder may see the event, and one detail of it names a project that nobody can judge at the moment.
func TestZZAReceiptWhileOnlyADetailCannotBeJudged(t *testing.T) {
	for what, end := range map[string]func(*scene, rolelease.Caller) native.RoleEndAnswer{"receipt": (*scene).receipt, "refusal": (*scene).refuse} {
		t.Run(what, func(t *testing.T) {
			s, by := plainScene(t), agent(sessionA)
			s.holds(by)
			s.send(dispatch, "m-1", eventIn(t, "m-1", "ACME-2", "issue.updated", `{"blocked_by":["SECRET-7","ACME-1"]}`))
			s.world.Private("SECRET", rolelease.No)
			s.read(by)
			if len(s.copies) != 1 {
				t.Fatalf("the holder reads %d copies, want 1", len(s.copies))
			}
			s.world.Private("SECRET", rolelease.Unknown)
			during, left := end(s, by), waiting(t, s)
			t.Logf("FACT while nobody can judge the detail, the %s hears %+v and %d copies wait", what, during, left)
			if during.Result == native.RoleEndResultDone && left != 0 {
				t.Errorf("the %s hears done and the copy stays", what)
			}
			s.world.Private("SECRET", rolelease.No)
			if after, left := end(s, by), waiting(t, s); after.Result != native.RoleEndResultDone || left != 0 {
				t.Errorf("once the project can be judged, the %s hears %+v and %d copies wait", what, after, left)
			}
		})
	}
}
