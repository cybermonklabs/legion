//go:build natslive

package markcheck

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Scratch diagnostic, never committed to the shared tree: does a daemon message reach a context
// that names a second owner, with and without that owner's mark first?
func TestZZDiagSecondOwnerCopy(t *testing.T) {
	const gone = "gone"
	r := StartRig(t, RigOptions{Owners: []string{gone}})
	f := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, f)
	ctx := testnats.Context(t)
	goneOwner := fanouttest.NewOwner(t, r.Rig, 1, fanouttest.OwnerOptions{Token: gone})
	for _, row := range []struct {
		sid, owner string
		mark       bool
	}{
		{"ses_diag_rig", nativeaccounts.RigOwner, false},
		{"ses_diag_gone", gone, false},
		{"ses_diag_rig_marked", nativeaccounts.RigOwner, true},
		{"ses_diag_gone_marked", gone, true},
	} {
		c := r.Heads.ContextOf(row.sid, native.NewContextAuthority(native.ProjectScopePerson, false, []string{Project}, row.owner, 1))
		c.Register()
		r.AwaitItems(t, "the registration", c, native.MarkerRegistration)
		if row.mark {
			owner := r.Owner
			if row.owner == gone {
				owner = goneOwner
			}
			answer, err := owner.Suspend(ctx, row.sid, 1, 1)
			t.Logf("%s: suspend answered %+v, %v; agent %s", row.sid, answer, err, owner.Agent(row.sid))
		}
		mail, err := r.Senders.Daemon(ctx, row.sid, []byte(`{"test":"diag"}`))
		if err != nil {
			t.Fatalf("%s: daemon: %v", row.sid, err)
		}
		t.Logf("%s: daemon message at %d", row.sid, mail)
		var last []string
		got := false
		for until := time.Now().Add(40 * time.Second); time.Now().Before(until); time.Sleep(500 * time.Millisecond) {
			items := r.Items(t, c)
			if !slices.Equal(items, last) {
				value, ok := r.ContextValue(t, c)
				rec, recOK := r.Record(t, row.sid)
				t.Logf("%s at %s: items %v; value %+v (found %t); checkpoint %d; record %+v (found %t)", row.sid, time.Now().Format("15:04:05.000"), items, value, ok, r.Checkpoint(t, 0), rec, recOK)
				last = items
			}
			if slices.Contains(items, CopyOf(mail)) {
				got = true
				break
			}
		}
		if !got {
			value, ok := r.ContextValue(t, c)
			t.Errorf("%s (owner %s, marked %t): no copy of %d within 40 s; items %v; value %+v (found %t); checkpoint %d", row.sid, row.owner, row.mark, mail, last, value, ok, r.Checkpoint(t, 0))
		}
	}
}
