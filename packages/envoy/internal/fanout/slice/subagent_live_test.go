//go:build natslive && unix

package slice

import (
	"encoding/json"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/fanouttest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func (r *rig) originOf(copy storedCopy) string {
	r.t.Helper()
	raw, err := r.raw.GetMsg(native.MailboxStream, copy.seq, nats.Context(r.ctx))
	if err != nil {
		r.t.Fatal(err)
	}
	var body struct {
		OriginSubject string `json:"origin_subject"`
	}
	if err := json.Unmarshal(raw.Data, &body); err != nil {
		r.t.Fatal(err)
	}
	return body.OriginSubject
}

func TestASubagentsMailGoesToTheEndOfItsParentsChain(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	running, ended, replaced, successor := rig.name(0), rig.name(1), rig.name(2), rig.name(3)
	for _, session := range []string{running, ended, replaced, successor} {
		rig.list(session)
	}
	rig.entry(fanouttest.FixtureListEntry{Session: ended, Kind: route.EntryOwnEnd, Change: 1}, nil)
	rig.handover(replaced, successor, nil)
	run := rig.runner(rig.take("first"), nil)
	run.begin()
	want := map[string]string{running: childOf(running), ended: childOf(ended), successor: childOf(replaced)}
	for _, parent := range []string{running, ended, replaced} {
		rig.passed(rig.publish(childOf(parent), "a reply to a child of "+parent))
	}
	for session, subject := range want {
		copies := rig.copies(session)
		if len(copies) != 1 {
			t.Errorf("a reply to a child gave %s %d copies, want 1", session, len(copies))
			continue
		}
		if got := rig.originOf(copies[0]); got != subject {
			t.Errorf("the copy of %s names %s as its subject, want the child's own %s", session, got, subject)
		}
	}
	if got := rig.copies(replaced); len(got) != 0 {
		t.Errorf("a replaced parent got %d copies in its own mailbox", len(got))
	}
}

func TestSubagentMailBeforeTheParentsListIsToldAndHidesNoDirectMail(t *testing.T) {
	for _, stop := range []string{"refusal", "takeover"} {
		t.Run(stop, func(t *testing.T) {
			rig := newRig(t)
			parent := rig.name(0)
			run := rig.served(rig.take("first"), nil)
			held := make(chan route.Copy, 8)
			if stop == "takeover" {
				run.d.Writer = heldWriter{Writer: run.d.Writer, held: held, holds: func(c route.Copy) bool { return c.Kind == native.SessionMailCopyKindMessage }}
				run.core.d.Writer = run.d.Writer
			} else {
				rig.capMailboxes(1)
			}
			run.begin()
			direct := rig.mail(parent, "waits before the reply")
			reply := rig.publish(childOf(parent), "a reply before the parent's list")
			later := rig.publish(childOf(parent), "a later reply")
			rig.passed(later)
			noted, _ := rig.row(parent)
			note := noted.SubagentBeforeList
			if note == nil || note.LogSeq != reply {
				t.Fatalf("the place passed a reply from before the parent's list, and the row notes %+v, want message %d", note, reply)
			}
			rig.list(parent)
			told := testwait.Until(t, "the row of the gap", func() (native.FanoutRow, bool) {
				row, _ := rig.row(parent)
				return row, row.Gap
			})
			if told.LogSeq != 0 || told.SubagentBeforeList != nil {
				t.Errorf("the gap left the row at message %d with the note %+v, want no number and no note", told.LogSeq, told.SubagentBeforeList)
			}
			if stop == "takeover" {
				testwait.Receive(t, "the direct mail to be under way", held)
				run.stop()
				run = rig.served(rig.take("second"), nil)
				run.begin()
			} else {
				rig.markOf(parent)
				testwait.Until(t, "the refused copy to be marked", func() (int64, bool) {
					marks := run.Counts().Marks
					return marks, marks > 0
				})
				rig.capMailboxes(-1)
			}
			last := rig.mail(parent, "after its first list")
			rig.untilEntries(parent, native.FanoutGapSubagentMailBeforeList, jsonNumber(direct), jsonNumber(reply), jsonNumber(later), jsonNumber(last))
			gaps := gapsOf(t, rig, parent)
			if len(gaps) != 1 || gaps[0].LastLostLogSeq != 0 || gaps[0].Since != uint64(note.StoredAt/1e6) {
				t.Errorf("the gaps are %+v, want one without a number that counts from the first reply", gaps)
			}
		})
	}
}
