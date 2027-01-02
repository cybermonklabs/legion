package listenerside

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/rolemovetest"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/listenerwire/native"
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

var sendersWithOneID = []struct {
	name string
	from [2]sendsToTheService
}{
	{"an operator and a sender without a name", [2]sendsToTheService{sendersToTheService[3], sendersToTheService[5]}},
	{"a session and an operator for it", [2]sendsToTheService{
		{"the session", "agent", "ses_named", rolelease.Caller{Kind: rolelease.CallerSession, Principal: "person-1", Session: "ses_named"}}, sendersToTheService[4],
	}},
}

func (f *fixture) carriesBoth(from [2]sendsToTheService) (names []string, lanes []uint64) {
	f.Helper()
	cutoff := f.cut(logAt, 4, 0)
	for i, sender := range from {
		taken := sender.take(f.T, "publish.a")
		names, lanes = append(names, taken.StoredID), append(lanes, f.carriesAs(fmt.Sprintf("move-copy-4-%d", i), taken, cutoff, 4))
	}
	if names[0] == names[1] {
		f.Fatalf("the service gives both messages the name %s", names[0])
	}
	return names, lanes
}

func (f *fixture) holds(what string, names, waiting, done []string) {
	f.Helper()
	request := rolemove.ReadRequest{Small: []string{reviewer.Key()}}
	for _, name := range names {
		request.Sent = append(request.Sent, rolemove.Sent{Role: reviewer, ID: name})
	}
	for _, side := range []*Side{f.side, f.newSide()} {
		read := side.Read(f.Context(), request)
		if read.State != rolemove.ReadFound {
			f.Fatalf("%s: the reading is %d: %s", what, read.State, read.Cause)
		}
		var listed []string
		for _, m := range read.Messages {
			listed = append(listed, cmp.Or(m.Name, rolelease.CopyID(m.Record.From, m.ID, m.Role)))
		}
		slices.Sort(listed)
		if want := slices.Sorted(slices.Values(waiting)); !slices.Equal(listed, want) || !slices.Equal(read.Ended, done) {
			f.Errorf("%s: %q wait and %q have ended, want %q and %q", what, listed, read.Ended, want, done)
		}
	}
}

func TestTwoSendersWithOneIDHaveTwoCopiesInOneMove(t *testing.T) {
	for _, row := range sendersWithOneID {
		t.Run(row.name, func(t *testing.T) {
			f := start(t)
			names, lanes := f.carriesBoth(row.from)
			f.holds("both copies wait", names, names, nil)
			first := f.handsOver(lanes[0], "ses_holder")
			f.holds("the first was handed over", names, names, nil)
			f.floors["ses_holder"] = first
			f.holds("the first was read", names, names[1:], names[:1])
			second := f.handsOver(lanes[1], "ses_holder")
			f.mark(bus.KeptRoleCursor{Kept: lanes[1]})
			f.holds("the second was handed over", names, names[1:], names[:1])
			f.floors["ses_holder"] = second
			f.holds("both were read", names, nil, names)
		})
	}
}

func TestACopyAndAMessageOfTheLogWithOneIDAreTwo(t *testing.T) {
	for _, row := range []struct {
		name          string
		copied        bool
		waiting, done int
	}{{"the copy was read", true, 0, 1}, {"the message of the log was read", false, 1, 0}} {
		t.Run(row.name, func(t *testing.T) {
			f := start(t)
			item, operator := envelope("publish.a", "event-of-the-log"), sendersToTheService[3].take(t, "publish.a")
			item.SourceSession = ""
			names := []string{sentBy(nobodySends, "publish.a").ID, operator.StoredID}
			f.store(bus.KeptRoleForSubject(time.Hour, reviewer.Key()), "of-the-log", nil, item)
			copied := f.carries(operator, f.cut(logAt, 4, 0), 4)
			f.holds("both wait", names, names, nil)
			if row.copied {
				f.floors["ses_holder"] = f.handsOver(copied, "ses_holder")
			} else {
				f.floors["ses_holder"] = f.forward("ses_holder", item)
			}
			f.holds(row.name, names, names[row.waiting:row.waiting+1], names[row.done:row.done+1])
		})
	}
}

func TestAForwardOfACopyWithoutANameCountsWithIt(t *testing.T) {
	f := start(t)
	item := envelope("publish.a", "event-a")
	f.store(bus.KeptRoleSubject(reviewer.Key()), "stored", nats.Header{native.RoleMoveHeader: {"8"}}, item)
	forwarded := f.forward("ses_holder", item)
	f.ofMoves(f.read(), 8)
	f.floors["ses_holder"] = forwarded
	f.ofMoves(f.read())
}

func TestACopyWithoutANameIsNotTheOneWithAName(t *testing.T) {
	f := start(t)
	item := envelope("publish.a", "event-a")
	f.store(bus.KeptRoleSubject(reviewer.Key()), "stored", nats.Header{native.RoleMoveHeader: {"8"}}, item)
	f.copied(f.cut(logAt, 8, 0), item, 8)
	f.ofMoves(f.read(), 8, 8)
}

func TestTwoMessagesWithOneIDBothComeToTheService(t *testing.T) {
	for _, row := range sendersWithOneID {
		t.Run(row.name, func(t *testing.T) {
			f := start(t)
			now := time.Now()
			clock := func() time.Time { return now }
			world := rolemovetest.New(clock)
			world.Group = bus.RoleGroupSmall
			for store := range 2 {
				world.Notes.Put(store, bus.RoleGroupSmall, roles.Group{Side: roles.GroupListener, Number: 5, Roles: []string{reviewer.Key()}})
			}
			names, _ := f.carriesBoth(row.from)
			mover := world.Mover(rolelease.SideService)
			mover.Listener = f.side
			var last rolemove.Decision
			for range 3000 {
				if last = mover.Decide(t.Context(), clock); last.End != "" {
					break
				}
				now = now.Add(50 * time.Millisecond)
				if last.Until.After(now) {
					now = last.Until
				}
				if len(last.Actions) > 0 {
					mover.Act(t.Context())
				}
			}
			if last.End != rolemove.EndDone {
				t.Errorf("the mover ends with %q (%s), want %q", last.End, last.Cause, rolemove.EndDone)
			}
			var came []string
			for _, m := range world.Service.Mail() {
				came = append(came, m.Name)
			}
			slices.Sort(came)
			if slices.Sort(names); !slices.Equal(came, names) {
				t.Errorf("the service holds %q, want both messages %q", came, names)
			}
		})
	}
}
