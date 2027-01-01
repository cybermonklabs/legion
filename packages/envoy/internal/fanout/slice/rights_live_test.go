//go:build natslive && unix

package slice

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/fanouttest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func (r *rig) mailboxUnder(session string, rights rightsOf) string {
	r.t.Helper()
	subject, err := native.SessionMailboxSubject(session, rights.context)
	if err != nil {
		r.t.Fatal(err)
	}
	return subject
}

func (r *rig) heldBy(session string, contexts map[string]rightsOf) []string {
	r.t.Helper()
	var held []string
	for _, c := range r.copies(session) {
		raw, err := r.raw.GetMsg(native.MailboxStream, c.seq, nats.Context(r.ctx))
		if err != nil {
			r.t.Fatal(err)
		}
		under := "an unknown context"
		for name, rights := range contexts {
			if raw.Subject == r.mailboxUnder(session, rights) {
				under = name
			}
		}
		kind := c.header.Kind
		if kind == native.SessionMailCopyKindProjectRemoved {
			word, err := native.DecodeRemovalBody(raw.Data)
			if err != nil {
				r.t.Fatalf("the word at %d holds %q: %v", c.seq, raw.Data, err)
			}
			kind += " " + word.OriginProject
		}
		held = append(held, fmt.Sprintf("%s of %d by list %d under %s", kind, c.header.LogSeq, c.header.ListSeq, under))
	}
	return held
}

func (r *rig) twoRights(session string) (both, one rightsOf, names map[string]rightsOf) {
	both = rightsOf{context: fanouttest.FixtureContext(session + " with both projects"), projects: []string{"ACME", "BETA"}}
	one = rightsOf{context: fanouttest.FixtureContext(session + " with one project"), projects: []string{"ACME"}}
	return both, one, map[string]rightsOf{"both": both, "one": one}
}

func (r *running) holdFirstAnswer() (held <-chan struct{}, give func()) {
	reached, given := make(chan struct{}), make(chan struct{})
	var first, giving sync.Once
	r.holds.afterCopy = func(string, uint64) {
		first.Do(func() {
			close(reached)
			<-given
		})
	}
	return reached, func() { giving.Do(func() { close(given) }) }
}

func TestARemovedProjectIsToldOnceBeforeLaterCopies(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	session := rig.name(0)
	both, one, names := rig.twoRights(session)
	first := rig.listWith(session, both)
	run := rig.runner(rig.take("first"), byProjects)
	run.begin()
	shown := rig.issueEvent("BETA")
	removing := rig.listWith(session, one)
	rig.issueEvent("BETA")
	later := rig.issueEvent("ACME")
	rig.passed(later)
	want := []string{
		fmt.Sprintf("message of %d by list %d under both", shown, first),
		fmt.Sprintf("project_removed BETA of %d by list %d under one", removing, removing),
		fmt.Sprintf("message of %d by list %d under one", later, removing),
	}
	if got := rig.heldBy(session, names); !slices.Equal(got, want) {
		t.Fatalf("after a project was taken away the mailbox holds\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestAStopBeforeTheWordOfARemovedProjectLeavesItOwed(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	session := rig.name(0)
	both, one, names := rig.twoRights(session)
	first := rig.listWith(session, both)
	former := rig.runner(rig.take("first"), byProjects)
	held, give := former.holdFirstAnswer()
	defer give()
	former.begin()
	shown := rig.issueEvent("BETA")
	testwait.Receive(t, "the answer to the first copy", held)
	removing := rig.listWith(session, one)
	row := testwait.Until(t, "the row to name the removing list", func() (native.FanoutRow, bool) {
		row, _ := rig.row(session)
		return row, row.List != nil && row.List.LogSeq == removing
	})
	if row.RemovalSeq != 0 {
		t.Fatalf("the row tells of the word of entry %d before the mailbox holds one", row.RemovalSeq)
	}
	former.stop()
	give()
	next := rig.runner(rig.take("second"), byProjects)
	next.begin()
	rig.issueEvent("BETA")
	later := rig.issueEvent("ACME")
	rig.passed(later)
	want := []string{
		fmt.Sprintf("message of %d by list %d under both", shown, first),
		fmt.Sprintf("project_removed BETA of %d by list %d under one", removing, removing),
		fmt.Sprintf("message of %d by list %d under one", later, removing),
	}
	if got := rig.heldBy(session, names); !slices.Equal(got, want) {
		t.Fatalf("after a stop before the word the mailbox holds\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if row, _ := rig.row(session); row.RemovalSeq != removing {
		t.Fatalf("the row tells of the word of entry %d, want %d", row.RemovalSeq, removing)
	}
}

func TestACopyThatWaitsKeepsTheListThatJudgedIt(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	session := rig.name(0)
	both, one, names := rig.twoRights(session)
	first := rig.listWith(session, both)
	run := rig.runner(rig.take("first"), byProjects)
	held, give := run.holdFirstAnswer()
	defer give()
	run.begin()
	shown := rig.issueEvent("BETA")
	testwait.Receive(t, "the answer to the first copy", held)
	waiting := rig.issueEvent("BETA")
	removing := rig.listWith(session, one)
	testwait.Until(t, "the row to name the narrower list", func() (native.FanoutRow, bool) {
		row, _ := rig.row(session)
		return row, row.List != nil && row.List.LogSeq == removing
	})
	give()
	rig.passed(removing)
	want := []string{
		fmt.Sprintf("message of %d by list %d under both", shown, first),
		fmt.Sprintf("message of %d by list %d under both", waiting, first),
		fmt.Sprintf("project_removed BETA of %d by list %d under one", removing, removing),
	}
	if got := rig.heldBy(session, names); !slices.Equal(got, want) {
		t.Fatalf("a copy that waited over a narrower list: the mailbox holds\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
