package listenerside

import (
	"cmp"
	"encoding/json"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/rolemovetest"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/rolelease"
)

func (f *fixture) handsOver(lane uint64, session string) uint64 {
	f.Helper()
	raw, err := f.js.GetMsg(bus.Stream, lane)
	if err != nil {
		f.Fatal(err)
	}
	stored := bus.StoredMessage{
		Subject: raw.Subject, Sequence: raw.Sequence, Time: raw.Time, Data: raw.Data, MsgID: raw.Header.Get(nats.MsgIdHdr), Keep: bus.KeepOf(raw.Subject, raw.Header),
	}
	item, err := bus.ReadKeptCopy(stored, reviewer.Key())
	if err != nil {
		f.Fatal(err)
	}
	item.DedupeKey = contracts.RoleForwardDedupeKey(item, session)
	subject, keep := contracts.LegacyAgentSubject(session), stored.Keep
	keep.Keyed, keep.Since = false, bus.KeptCopyStart(stored)
	ack, err := f.client.PublishStoredAckKeptFor(f.Context(), subject, item, bus.ForwardMsgID(item.EventID, subject), keep)
	if err != nil {
		f.Fatal(err)
	}
	return ack.Sequence
}

func TestAForwardOfAMoversCopyComesOnceToTheService(t *testing.T) {
	const before, between, after = "before the move", "between the first copy and the stop", "behind the last reading of the stop"
	for _, when := range []string{before, between, after} {
		for _, from := range sendersToTheService {
			t.Run(when+"/"+from.name, func(t *testing.T) {
				f := start(t)
				now := time.Now()
				clock := func() time.Time { return now }
				world := rolemovetest.New(clock)
				world.Group = bus.RoleGroupSmall
				for store := range 2 {
					world.Notes.Put(store, bus.RoleGroupSmall, roles.Group{Side: roles.GroupListener, Number: 5, Roles: []string{reviewer.Key()}})
				}
				taken := from.take(t, "publish.a")
				lane, handed := f.carries(taken, f.cut(logAt, 4, 0), 4), false
				hand := func() {
					handed = true
					f.handsOver(lane, "ses_holder")
					if when != after {
						f.mark(bus.KeptRoleCursor{Kept: lane})
					}
				}
				if when == before {
					hand()
				}
				mover := world.Mover(rolelease.SideService)
				mover.Listener = f.side

				var last rolemove.Decision
				for range 3000 {
					last = mover.Decide(t.Context(), clock)
					now = now.Add(50 * time.Millisecond)
					if last.Until.After(now) {
						now = last.Until
					}
					if last.End != "" {
						break
					}
					if len(last.Actions) > 0 {
						mover.Act(t.Context())
					}
					isCopied, isOpen := len(world.Service.Mail()) > 0, world.Notes.Group(bus.RoleGroupSmall).Side == roles.GroupService
					if !handed && (when == between && isCopied || when == after && isOpen) {
						hand()
					}
				}
				if last.End != rolemove.EndDone || !handed {
					t.Errorf("the mover ends with %q (%s) after %d stops, want %q; the copy was handed over: %v", last.End, last.Cause, last.State.Stops, rolemove.EndDone, handed)
				}
				mail := world.Service.Mail()
				if len(mail) != 1 {
					t.Errorf("the one message waits %d times at the service, want once", len(mail))
				}
				for _, m := range mail {
					if m.Name != taken.StoredID {
						t.Errorf("a copy at the service has the name %q and the sender %s, want the name %q that the service gave it", m.Name, named(m.Record.From), taken.StoredID)
					}
				}
			})
		}
	}
}

func TestAMoversCopyThatWaitsIsListedUnderItsName(t *testing.T) {
	for _, from := range sendersToTheService {
		t.Run(from.name, func(t *testing.T) {
			f := start(t)
			taken := from.take(t, "publish.a")
			sent := rolemove.Sent{Role: reviewer, ID: taken.StoredID}
			lane := f.carries(taken, f.cut(logAt, 4, 0), 4)
			waits := func(what string) {
				read := f.read()
				if len(read.Messages) != 1 || read.Messages[0].Name != sent.ID {
					t.Errorf("%s: the messages are %+v, want one with the name %s", what, read.Messages, sent.ID)
				}
				f.hasEnded(what, asks{}, sent, false)
			}
			waits("the copy and no forward")
			forwarded := f.handsOver(lane, "ses_holder")
			waits("the copy and its forward")
			f.mark(bus.KeptRoleCursor{Kept: lane})
			waits("the forward of a copy that is done")
			f.floors["ses_holder"] = forwarded
			f.owes(f.read())
			f.hasEnded("the forward was read", asks{}, sent, true)
		})
	}
}

func TestAForwardThatWasReadEndsItsMessageBeforeTheLaneSaysSo(t *testing.T) {
	for _, from := range sendersToTheService {
		t.Run(from.name, func(t *testing.T) {
			f := start(t)
			taken := from.take(t, "publish.a")
			f.floors["ses_holder"] = f.handsOver(f.carries(taken, f.cut(logAt, 4, 0), 4), "ses_holder")
			f.owes(f.read())
			f.hasEnded("the lane has no mark", asks{}, rolemove.Sent{Role: reviewer, ID: taken.StoredID}, true)
		})
	}
}

func TestAForwardHasTheNameOfItsOwnCopyAlone(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(item *contracts.Envelope)
		want   string
	}{
		{"the forward of the copy", func(*contracts.Envelope) {}, "name-a"},
		{"another event", func(item *contracts.Envelope) { item.EventID = "event-b" }, ""},
		{"another sender", func(item *contracts.Envelope) { item.SourceSession = "ses_other" }, ""},
		{"another role", func(item *contracts.Envelope) { item.Topic = contracts.RoleTopicPrefix + planner.Key() }, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := start(t)
			item := envelope("publish.a", "event-a")
			wrote := f.side.WriteCopy(t.Context(), rolemove.CopyWrite{Cutoff: f.cut(logAt, 4, 0), Message: rolemove.Message{
				Role: reviewer, ID: item.DedupeKey, Name: "name-a", StoredID: "move-copy-4", First: noon, Record: rolelease.CopyRecord{Move: 4}, Frame: must(json.Marshal(item)),
			}})
			f.mark(bus.KeptRoleCursor{Kept: wrote.Revision})
			row.change(&item)
			f.forward("ses_holder", item)
			read := f.side.Read(t.Context(), rolemove.ReadRequest{Small: []string{reviewer.Key(), planner.Key()}})
			if len(read.Messages) != 1 || read.Messages[0].Name != row.want {
				t.Errorf("the messages are %+v (%s), want one with the name %q", read.Messages, cmp.Or(read.Cause, "no cause"), row.want)
			}
		})
	}
}
