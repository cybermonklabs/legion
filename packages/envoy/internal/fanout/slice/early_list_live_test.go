//go:build natslive && unix

package slice

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A list entry holds the slice's place until the session's row names it, so the row names it before the mail below it is
// copied. An owner that stops then leaves a row from which the list of that mail cannot be told.
func TestANewOwnerCopiesMailBelowTheListThatTheRowNames(t *testing.T) {
	for _, narrower := range []bool{false, true} {
		t.Run(fmt.Sprintf("narrower-rights-%t", narrower), func(t *testing.T) {
			rig := newRig(t)
			rig.begun()
			session := rig.name(0)
			both := rightsOf{context: fanouttest.FixtureContext(session + " with both projects"), projects: []string{"ACME", "BETA"}}
			then := both
			if narrower {
				then = rightsOf{context: fanouttest.FixtureContext(session + " with one project"), projects: []string{"ACME"}}
			}
			earlier := rig.listWith(session, both, "notifications.dispatch.issue.BETA.>")
			held := make(chan route.Copy, 8)
			first := rig.runner(rig.take("first"), func(cfg *Config, d *Dependencies) {
				byProjects(cfg, d)
				d.Writer = heldWriter{Writer: d.Writer, held: held, holds: func(route.Copy) bool { return true }}
			})
			first.begin()
			owed := []uint64{rig.issueEvent("BETA"), rig.issueEvent("BETA")}
			testwait.Receive(t, "the first copy to be under way", held)
			rig.issueEvent("ACME")
			later := rig.listWith(session, then, "notifications.dispatch.issue.ACME.>")
			row := testwait.Until(t, "the row to name the later list", func() (native.FanoutRow, bool) {
				row, _ := rig.row(session)
				return row, row.List != nil && row.List.LogSeq == later
			})
			first.stop()
			if copies, place := rig.copies(session), rig.place().LogSeq; row.Copy != 0 || len(copies) != 0 || place >= owed[0] {
				t.Fatalf("the first owner stopped with the row %+v, the copies %v and the place %d, want no copy and the place below message %d", row, copies, place, owed[0])
			}

			second := rig.runner(rig.take("second"), byProjects)
			second.begin()
			last := rig.issueEvent("ACME")
			rig.passed(last)
			want := []string{
				fmt.Sprintf("message of %d by list %d under %s", owed[0], earlier, both.context),
				fmt.Sprintf("message of %d by list %d under %s", owed[1], earlier, both.context),
				fmt.Sprintf("message of %d by list %d under %s", last, later, then.context),
			}
			if narrower {
				want = slices.Insert(want, 2, fmt.Sprintf("project_removed of %d by list %d under %s", later, later, then.context))
			}
			copies := rig.copies(session)
			var got []string
			for _, c := range copies {
				raw, err := rig.raw.GetMsg(native.MailboxStream, c.seq, nats.Context(rig.ctx))
				if err != nil {
					t.Fatal(err)
				}
				under := strings.TrimPrefix(raw.Subject, native.SessionMailboxPrefix+session+".")
				got = append(got, fmt.Sprintf("%s of %d by list %d under %s", c.header.Kind, c.header.LogSeq, c.header.ListSeq, under))
			}
			if !slices.Equal(got, want) {
				t.Fatalf("the mailbox holds\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
			if row, _ := rig.row(session); row.Copy != copies[len(copies)-1].seq || row.LogSeq != last || row.List == nil || row.List.LogSeq != later {
				t.Fatalf("the row ends as %+v, want copy %d of message %d and list %d", row, copies[len(copies)-1].seq, last, later)
			}
		})
	}
}
