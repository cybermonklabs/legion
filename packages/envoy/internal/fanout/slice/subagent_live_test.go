//go:build natslive && unix

package slice

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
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

func TestAMoveTellsNoGapForItsSubagentsMail(t *testing.T) {
	for _, row := range []struct {
		name                 string
		before, stops, again bool
	}{
		{name: "mail on both sides of the move's number", before: true},
		{name: "mail after the move's number alone"},
		{name: "a new owner before the row tells of the move", before: true, stops: true},
		{name: "a new owner that reads the move again", before: true, again: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newRig(t)
			parent := rig.name(0)
			now := rig.identities(0, 0)
			held := make(chan struct{}, 1)
			run := rig.served(rig.take("first"), func(_ *Config, d *Dependencies) {
				if row.stops {
					d.State = heldRows{State: rig.states, held: held, holds: func(_ string, row native.FanoutRow) bool { return row.FromChange == 2 }}
				}
			})
			run.begin()
			if row.before {
				rig.publish(childOf(parent), "a reply that the old way delivers")
			}
			from := look.Known{LogID: now, Seq: rig.mail(rig.foreign(), "where the session moves")}
			reply := rig.publish(childOf(parent), "a reply after the move's number")
			rig.passed(reply)
			if noted, _ := rig.row(parent); noted.SubagentBeforeList == nil {
				t.Fatal("the place passed a reply from before the parent's list, and the row notes none")
			}
			rig.moved(parent, 2, from)
			if row.stops {
				testwait.Receive(t, "the held row of the move", held)
				run.stop()
				run = rig.served(rig.take("second"), nil)
				run.begin()
			}
			testwait.Until(t, "the row that tells of the move", func() (native.FanoutRow, bool) {
				row, _ := rig.row(parent)
				return row, row.FromChange == 2
			})
			rig.passed(rig.moved(parent, 2, from, topic))
			run.stop()
			if row.again {
				rig.putPlace(rig.placeAt(from.Seq))
			}
			rig.served(rig.take("last"), nil).begin()
			live := rig.publish(childOf(parent), "a reply after the move")
			rig.untilEntries(parent, jsonNumber(reply), jsonNumber(live))
			if row, _ := rig.row(parent); row.SubagentBeforeList != nil {
				t.Errorf("after the move the row still notes %+v", row.SubagentBeforeList)
			}
		})
	}
}

func TestAListThatIsNoFirstOneTellsItsGapWithoutWaitingForMail(t *testing.T) {
	for _, moved := range []bool{false, true} {
		t.Run("moved_"+strconv.FormatBool(moved), func(t *testing.T) {
			rig := newRig(t)
			parent := rig.name(0)
			from := look.Known{LogID: rig.logID, Seq: rig.mail(rig.foreign(), "where the session moves")}
			list := func() uint64 { return rig.list(parent) }
			if moved {
				list = func() uint64 { return rig.moved(parent, 2, from) }
			}
			run := rig.served(rig.take("first"), nil)
			run.begin()
			list()
			before := rig.mail(parent, "before the absence")
			rig.untilEntries(parent, jsonNumber(before))
			rig.passed(before)
			run.stop()
			row, _ := rig.row(parent)
			row.List.StoredAt = time.Now().Add(-73 * time.Hour).UnixNano()
			rig.put(rig.rowKey(parent), row)
			rig.keeping.Lock()
			for i := range rig.stored {
				rig.stored[i].Entry.StoredAt = row.List.StoredAt
			}
			rig.keeping.Unlock()
			rig.served(rig.take("second"), nil).begin()
			rig.passed(rig.publish(childOf(parent), "a reply while its agent is away"))
			if noted, _ := rig.row(parent); noted.SubagentBeforeList == nil {
				t.Fatal("the place passed a reply after the parent's list had ended, and the row notes none")
			}
			rig.passed(list())
			rig.untilEntries(parent, jsonNumber(before), native.FanoutGapRowLost, native.FanoutGapSubagentMailBeforeList)
		})
	}
}
