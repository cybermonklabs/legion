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
			type suspended struct {
				answer native.MarkAnswer
				err    error
			}
			done := make(chan suspended, 1)
			began := time.Now()
			go func() {
				answer, err := owner.Suspend(ctx, row.sid, 1, 1)
				done <- suspended{answer, err}
			}()
			seen := 0
		waiting:
			for {
				select {
				case got := <-done:
					t.Logf("%s: suspend answered %+v, %v after %s; agent %s", row.sid, got.answer, got.err, time.Since(began), owner.Agent(row.sid))
					break waiting
				case <-time.After(time.Second):
				}
				answers := r.AnswersOf(t, row.owner, row.sid)
				if seen == 0 && len(answers) > 0 {
					subject, _ := native.SessionMailboxSubject(c.SID, c.Ctx)
					for _, msg := range r.Messages(t, native.MailboxStream, subject) {
						t.Logf("%s: raw mailbox message at %d: headers %v, %d body bytes", row.sid, msg.Sequence, msg.Header, len(msg.Data))
					}
				}
				for _, a := range answers[seen:min(len(answers), seen+3)] {
					t.Logf("%s: answer at %d stored %s: echo %+v applied %+v refused %+v stale %+v ended %+v; mailbox %v", row.sid, a.Seq, a.Time.Format("15:04:05.000"), a.Echo, a.Applied, a.Refused, a.Stale, a.Ended, r.Items(t, c))
				}
				seen = len(answers)
				if time.Since(began) > 4*time.Minute {
					t.Errorf("%s: suspend still waiting after 4 min; mailbox %v", row.sid, r.Items(t, c))
					break
				}
			}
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
