package listenerside

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

var (
	sessionSends = rolelease.Sender{Kind: rolelease.CallerSession, Session: "ses_sender"}
	nobodySends  = rolelease.Sender{Kind: rolelease.CallerUnnamed}
)

func sentBy(from rolelease.Sender, messageID string) rolemove.Sent {
	return rolemove.Sent{Role: reviewer, ID: rolelease.CopyID(from, messageID, reviewer)}
}

type asks struct {
	place rolelease.Place
	after []rolemove.OwnCutoff
}

func (f *fixture) hasEnded(what string, with asks, sent rolemove.Sent, want bool) {
	f.Helper()
	request := rolemove.ReadRequest{Small: []string{reviewer.Key()}, Place: with.place, After: with.after, Sent: []rolemove.Sent{sent}}
	for _, by := range []struct {
		name string
		side *Side
	}{{"the side that goes on", f.side}, {"a new side", f.newSide()}} {
		read := by.side.Read(f.Context(), request)
		if read.State != rolemove.ReadFound {
			f.Fatalf("%s: the reading of %s is %d: %s", what, by.name, read.State, read.Cause)
		}
		if got := slices.Equal(read.Ended, []string{sent.ID}); got != want || !want && len(read.Ended) != 0 {
			f.Errorf("%s: for %s the ended messages are %q, want the one: %v", what, by.name, read.Ended, want)
		}
	}
}

const nonceOfTheNotice = "0123456789abcdef0123456789abcdef"

func beganOf(nonce string) bus.NoticeIdentity {
	return bus.NoticeIdentity{Nonce: nonce, EventID: nonce, DedupeKey: bus.PublishDedupePrefix + nonce}
}

func (f *fixture) notice(nonce string, seq uint64) uint64 {
	f.Helper()
	letter, _ := rolenotice.ListenerDeadLetter(rolenotice.Notice{
		Role: reviewer.Key(), Copy: envelope("publish.a", "event-a"), Key: "a", KeptAt: noon, DroppedAt: noon, Drop: rolenotice.Drop{Reason: rolenotice.Expired},
	}, seq, "")
	id, err := native.NoticeKeptMessageID(nonce)
	if err != nil {
		f.Fatal(err)
	}
	subject, err := native.NoticeSubject(contracts.NoProject, sessionSends.Session)
	if err != nil {
		f.Fatal(err)
	}
	return f.store(subject, id, nil, letter)
}

func (f *fixture) ends(seq uint64) uint64 {
	f.Helper()
	nonce := fmt.Sprintf("%032x", seq)
	f.mark(bus.KeptRoleCursor{Kept: seq - 1, Claiming: seq, DeadLetter: string(rolenotice.Expired), Notice: beganOf(nonce)})
	f.notice(nonce, seq)
	return f.mark(bus.KeptRoleCursor{Kept: seq})
}

func TestOnlyItsNoticeShowsThatAMessageHasEnded(t *testing.T) {
	refused := func(first, _ uint64) any {
		return bus.KeptRoleCursor{Claiming: first, DeadLetter: string(rolenotice.RecipientRefused), Notice: beganOf(nonceOfTheNotice)}
	}
	expiredInAGap := func(first, second uint64) any {
		return bus.KeptRoleCursor{Kept: second, Gaps: []bus.KeptGap{
			{From: first, Through: first, Unconfirmed: first, DeadLetter: string(rolenotice.Expired), Notice: beganOf(nonceOfTheNotice)},
		}}
	}
	another := func(_, second uint64) any {
		return bus.KeptRoleCursor{Claiming: second, DeadLetter: string(rolenotice.Expired), Notice: beganOf(nonceOfTheNotice)}
	}
	done := func(first, _ uint64) any { return bus.KeptRoleCursor{Kept: first} }
	bothDone := func(_, second uint64) any { return bus.KeptRoleCursor{Kept: second} }
	for _, row := range []struct {
		name  string
		marks []func(first, second uint64) any
		told  bool
		want  bool
	}{
		{"a mark that says it is done", []func(first, second uint64) any{done}, false, false},
		{"a refusal that was told", []func(first, second uint64) any{refused}, true, true},
		{"a refusal that was told and a mark behind it", []func(first, second uint64) any{refused, done}, true, true},
		{"a refusal that nobody was told of", []func(first, second uint64) any{refused}, false, false},
		{"a refusal that nobody was told of and a mark behind it", []func(first, second uint64) any{refused, done}, false, false},
		{"an end by age in a gap that was told", []func(first, second uint64) any{expiredInAGap, bothDone}, true, true},
		{"an end by age in a gap that nobody was told of", []func(first, second uint64) any{expiredInAGap, bothDone}, false, false},
		{"the end of another message", []func(first, second uint64) any{another, bothDone}, true, false},
		{"a notice that no mark names", []func(first, second uint64) any{done}, true, false},
		{"no mark", nil, false, false},
		{"a handover without an answer", []func(first, second uint64) any{func(first, _ uint64) any { return bus.KeptRoleCursor{Claiming: first} }}, false, false},
		{"a mark that nobody can read behind an end that was told", []func(first, second uint64) any{refused, func(_, _ uint64) any { return []byte("junk") }}, true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := start(t)
			first, second := f.keep(envelope("publish.a", "event-a")), f.keep(envelope("publish.b", "event-b"))
			f.hasEnded("before the mark", asks{}, sentBy(sessionSends, "publish.a"), false)
			for _, mark := range row.marks {
				f.store(bus.KeptRoleCursorSubject(reviewer.Key()), "", nil, mark(first, second))
			}
			if row.told {
				f.notice(nonceOfTheNotice, first)
			}
			f.hasEnded("behind the mark", asks{}, sentBy(sessionSends, "publish.a"), row.want)
		})
	}
}

func TestTheNoticeToDispatchAndToADaemonNamesItsMessage(t *testing.T) {
	daemon, dispatch := envelope("publish.a", "event-a"), envelope("publish.a", "event-a")
	daemon.SourceSession = contracts.LegionDaemonSessionPrefix + "acme"
	dispatch.Source, dispatch.SourceSession, dispatch.SourceEventID = "dispatch", "", "7"
	for _, row := range []struct {
		name   string
		item   contracts.Envelope
		header nats.Header
		from   rolelease.Sender
		tell   func(f *fixture, seq uint64) error
	}{
		{"the daemon", daemon, nats.Header{bus.KeptReceiptsHeader: {"true"}}, rolelease.Sender{Kind: rolelease.CallerDaemon, Principal: "acme", Session: daemon.SourceSession}, func(f *fixture, seq uint64) error {
			letter, id := rolenotice.ListenerDeadLetter(rolenotice.Notice{Role: reviewer.Key(), Copy: daemon, KeptAt: noon, DroppedAt: noon}, seq, bus.LegionReportSubject("acme"))
			return f.client.PublishOwnNotice(f.Context(), letter.Topic, letter, id)
		}},
		{"Dispatch", dispatch, nil, rolelease.Sender{Kind: rolelease.CallerDispatch, Principal: "dispatch-test"}, func(f *fixture, seq uint64) error {
			return f.client.PublishKeptCopyExpiry(f.Context(), bus.KeptCopyExpiry{Role: reviewer.Key(), Attempt: 1, Sequence: seq})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := start(t)
			sent := sentBy(row.from, "publish.a")
			kept := f.store(bus.KeptRoleSubject(reviewer.Key()), bus.KeptMsgID("publish.a", reviewer.Key()), row.header, row.item)
			f.mark(bus.KeptRoleCursor{Kept: kept})
			f.hasEnded("nobody was told", asks{}, sent, false)
			if err := row.tell(f, kept+100); err != nil {
				t.Fatal(err)
			}
			f.hasEnded("the notice is about another message", asks{}, sent, false)
			if err := row.tell(f, kept); err != nil {
				t.Fatal(err)
			}
			f.hasEnded("it was told", asks{}, sent, true)
		})
	}
}

func TestTheMoversOwnNoticeShowsTheEndToo(t *testing.T) {
	f := start(t)
	kept := f.keep(envelope("publish.a", "event-a"))
	f.mark(bus.KeptRoleCursor{Claiming: kept, DeadLetter: string(rolenotice.Expired), Notice: beganOf(nonceOfTheNotice)})
	mine := f.cut(logAt, 7, 0)
	sent, stop := sentBy(sessionSends, "publish.a"), asks{after: []rolemove.OwnCutoff{mine}}
	f.hasEnded("the end has begun", stop, sent, false)
	said := f.read(mine).Messages[0]
	notice, _ := rolelease.NoticeOf(said.Record, rolelease.EndExpired)
	if wrote := f.side.WriteNotice(t.Context(), rolemove.NoticeWrite{Cutoff: mine, Message: said, Notice: notice}); wrote.State != rolemove.WriteDone {
		t.Fatalf("the notice gives %+v", wrote)
	}
	f.hasEnded("the mover has told the sender", stop, sent, true)
}

func TestAForwardThatWasReadEndsItsMessageUnderAKeyOfItsOwn(t *testing.T) {
	f := start(t)
	item, sent := envelope("publish.a", "event-a"), sentBy(sessionSends, "publish.a")
	item.MentionDedupeKeys = map[string]string{"ses_holder": "publish.mention"}
	kept := f.keep(item)
	forwarded := f.forward("ses_holder", item)
	f.mark(bus.KeptRoleCursor{Kept: kept})
	f.hasEnded("the session has not read it", asks{}, sent, false)
	f.floors["ses_holder"] = forwarded
	f.hasEnded("the session has read it", asks{}, sent, true)
}

func TestWhatAnEarlierMoveTookAlongHasNotEndedHere(t *testing.T) {
	f := start(t)
	kept := f.keep(envelope("publish.a", "event-a"))
	f.ends(kept)
	soon, sent := time.Now().Add(time.Minute), sentBy(sessionSends, "publish.a")
	for _, row := range []struct {
		name  string
		place rolelease.Place
		want  bool
	}{
		{"no place", rolelease.Place{}, true},
		{"a place before the message", rolelease.Place{Number: kept - 1, At: soon}, true},
		{"a place of a log that was made again", rolelease.Place{Number: kept, At: soon.Add(-time.Hour)}, true},
		{"a place behind the message", rolelease.Place{Number: kept, At: soon}, false},
		{"a void copy", rolelease.Place{Void: []string{bus.KeptMsgID("publish.a", reviewer.Key())}}, false},
	} {
		f.hasEnded(row.name, asks{place: row.place}, sent, row.want)
	}
	back := asks{place: rolelease.Place{Number: kept, At: soon}}
	f.copied(f.cut(logAt, 8, 0), envelope("publish.a", "event-a"), 8)
	f.hasEnded("the copy that came back waits", back, sent, false)
	f.ends(f.read().Positions[logAt.Number].Sequence)
	f.hasEnded("the copy that came back has ended", back, sent, true)
}

func TestWhatWasStoredForTheRoleServiceHasNotEndedHere(t *testing.T) {
	for _, row := range []struct {
		name   string
		header nats.Header
		want   bool
	}{
		{"a forward of the listeners", nil, true},
		{"a forward for the role service", nats.Header{bus.RoleCopyHeader: {"a-copy-in-the-mailbox"}}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := start(t)
			item := envelope("publish.a", "event-a")
			item.DedupeKey = contracts.RoleForwardDedupeKey(item, "ses_holder")
			f.floors["ses_holder"] = f.store(contracts.LegacyAgentSubject("ses_holder"), "forward-a", row.header, item)
			f.hasEnded("the session has read it", asks{}, sentBy(sessionSends, "publish.a"), row.want)
		})
	}
}

func TestAMessageWithACopyThatWaitsHasNotEnded(t *testing.T) {
	mentioned := envelope("publish.a", "event-a")
	mentioned.MentionDedupeKeys = map[string]string{"ses_holder": "publish.mention"}
	forwarded := func(f *fixture) (read func()) {
		seq := f.forward("ses_holder", mentioned)
		return func() { f.floors["ses_holder"] = seq }
	}
	otherLane := func(event string) func(f *fixture) (read func()) {
		return func(f *fixture) func() {
			seq := f.store(bus.KeptRoleForSubject(time.Hour, reviewer.Key()), "another-lane", nil, envelope("publish.a", event))
			return func() {
				f.store(bus.KeptRoleForCursorSubject(time.Hour, reviewer.Key()), "", nil, bus.KeptRoleCursor{Kept: seq})
			}
		}
	}
	for _, row := range []struct {
		name   string
		second func(f *fixture) (read func())
	}{
		{"a forward under a key of its own", forwarded},
		{"a forward", func(f *fixture) func() {
			seq := f.forward("ses_holder", envelope("publish.a", "event-a"))
			return func() { f.floors["ses_holder"] = seq }
		}},
		{"the copy of a mover", func(f *fixture) func() {
			f.copied(f.cut(logAt, 8, 0), envelope("publish.a", "event-a"), 8)
			return func() { f.mark(bus.KeptRoleCursor{Kept: f.read().Positions[logAt.Number].Sequence}) }
		}},
		{"the copy of a mover behind a forward that was read", func(f *fixture) func() {
			forwarded(f)()
			f.copied(f.cut(logAt, 8, 0), mentioned, 8)
			return func() { f.mark(bus.KeptRoleCursor{Kept: f.read().Positions[logAt.Number].Sequence}) }
		}},
		{"a copy in a lane with a time of its own", otherLane("event-a")},
		{"the sender's own repeat, which is an event of its own", otherLane("event-b")},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := start(t)
			sent := sentBy(sessionSends, "publish.a")
			f.ends(f.keep(envelope("publish.a", "event-a")))
			f.hasEnded("with one copy, which has ended", asks{}, sent, true)
			read := row.second(f)
			f.hasEnded("with a second copy, which waits", asks{}, sent, false)
			read()
			f.hasEnded("with both copies done", asks{}, sent, true)
		})
	}
}

func TestAMessageThatWasHandedOnEndsWithTheCopyOfItsNewHolder(t *testing.T) {
	f := start(t)
	item, sent := envelope("publish.a", "event-a"), sentBy(sessionSends, "publish.a")
	const key = "publish.a"
	forwarded, handed := f.forward("ses_old", item), item
	handed.DedupeKey = bus.TakenFrameDedupeKey(key, item.Source, forwarded)
	kept := f.store(bus.KeptRoleSubject(reviewer.Key()), bus.TakenFrameMsgID(key, reviewer.Key(), forwarded), nil, handed)
	record := bus.TakeoverRecord{Role: reviewer.Key(), Previous: "ses_old", ClaimedAt: 1, Finished: true}
	if err := f.client.WriteTakeoverRecord(t.Context(), bus.TakeoverSubject(reviewer.Key(), "ses_old", "attempt1"), record); err != nil {
		t.Fatal(err)
	}
	f.hasEnded("the new holder has not had it", asks{}, sent, false)
	f.ends(kept)
	f.hasEnded("the copy of the new holder has ended", asks{}, sent, true)
}

func TestWhatTheLogDoesNotHoldHasNotEnded(t *testing.T) {
	f := start(t)
	kept := f.keep(envelope("publish.a", "event-a"))
	f.ends(kept)
	sent := sentBy(sessionSends, "publish.a")
	f.hasEnded("another id", asks{}, sentBy(sessionSends, "publish.b"), false)
	f.hasEnded("another sender", asks{}, sentBy(rolelease.Sender{Kind: rolelease.CallerSession, Session: "ses_other"}, "publish.a"), false)
	f.hasEnded("another role", asks{}, rolemove.Sent{Role: planner, ID: sent.ID}, false)
	f.hasEnded("the message itself", asks{}, sent, true)
	if err := f.js.PurgeStream(bus.Stream, &nats.StreamPurgeRequest{Sequence: kept + 1}); err != nil {
		t.Fatal(err)
	}
	f.hasEnded("a message that has left the log", asks{}, sent, false)
}

func (f *fixture) carries(m rolemove.Message, over rolemove.OwnCutoff, move uint64) (copied uint64) {
	f.Helper()
	return f.carriesAs(fmt.Sprintf("move-copy-%d", move), m, over, move)
}

func (f *fixture) carriesAs(stored string, m rolemove.Message, over rolemove.OwnCutoff, move uint64) (copied uint64) {
	f.Helper()
	m.Name = rolelease.CopyID(m.Record.From, m.ID, m.Role)
	m.StoredID, m.Record.Move = stored, move
	wrote := f.side.WriteCopy(f.Context(), rolemove.CopyWrite{Cutoff: over, Message: m})
	if wrote.State != rolemove.WriteDone {
		f.Fatalf("the copy of move %d gives %+v", move, wrote)
	}
	return wrote.Revision
}

func TestEachKindOfSenderHasItsMessageUnderTheNameOfTheService(t *testing.T) {
	for _, from := range sendersToTheService {
		t.Run(from.name, func(t *testing.T) {
			f := start(t)
			taken := from.take(t, "publish.a")
			sent := rolemove.Sent{Role: reviewer, ID: taken.StoredID}
			copied := f.carries(taken, f.cut(logAt, 8, 0), 8)
			if read := f.read(); len(read.Messages) != 1 || read.Messages[0].Name != taken.StoredID {
				t.Fatalf("the copy reads as %+v, want it under the name %s", read.Messages, taken.StoredID)
			}
			f.hasEnded("the copy waits", asks{}, sent, false)
			f.mark(bus.KeptRoleCursor{Kept: copied})
			f.hasEnded("the lane is done with the copy", asks{}, sent, false)
			var item contracts.Envelope
			if err := json.Unmarshal(taken.Frame, &item); err != nil {
				t.Fatal(err)
			}
			forwarded := f.forward("ses_holder", item)
			f.hasEnded("the holder has not read it", asks{}, sent, false)
			f.floors["ses_holder"] = forwarded
			f.hasEnded("the holder has read it", asks{}, sent, true)
		})
	}
}

func TestAMessageThatBeganInTheLogKeepsItsNameOnBothWays(t *testing.T) {
	daemon := rolelease.Sender{Kind: rolelease.CallerDaemon, Principal: "acme", Session: contracts.LegionDaemonSessionPrefix + "ACME"}
	for _, row := range []struct {
		name, source string
		from         rolelease.Sender
		header       nats.Header
	}{
		{"a session", "agent", sessionSends, nil},
		{"Dispatch", "dispatch", rolelease.Sender{Kind: rolelease.CallerDispatch, Principal: "dispatch-test"}, nil},
		{"the daemon", "agent", daemon, nats.Header{bus.KeptReceiptsHeader: {"true"}}},
		{"a sender without a name", "agent", nobodySends, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := start(t)
			sent := sentBy(row.from, "publish.a")
			item := envelope("publish.a", "event-a")
			item.Source, item.SourceSession = row.source, row.from.Session
			kept := f.store(bus.KeptRoleSubject(reviewer.Key()), bus.KeptMsgID("publish.a", reviewer.Key()), row.header, item)
			waiting := f.read().Messages[0]
			soon := time.Now().Add(time.Minute)
			before, back := asks{place: rolelease.Place{Number: kept - 1, At: soon}}, asks{place: rolelease.Place{Number: kept, At: soon}}
			f.hasEnded("it waits", asks{}, sent, false)
			f.hasEnded("it waits behind the place", before, sent, false)
			f.ends(kept)
			f.hasEnded("it has ended", asks{}, sent, true)
			f.hasEnded("it has ended behind the place", before, sent, true)
			f.hasEnded("the place is behind it", back, sent, false)
			copied := f.carries(waiting, f.cut(logAt, 8, 0), 8)
			f.hasEnded("it came back and waits", back, sent, false)
			f.ends(copied)
			f.hasEnded("it came back and has ended", back, sent, true)
		})
	}
}

func TestTwoSendersWithOneIDHaveTwoMessages(t *testing.T) {
	f := start(t)
	operator := sendsToTheService{source: "agent", by: rolelease.Caller{Kind: rolelease.CallerOperator, Principal: "operator-1"}}
	taken := operator.take(t, "publish.a")
	f.ends(f.carries(taken, f.cut(logAt, 8, 0), 8))
	read := f.side.Read(t.Context(), rolemove.ReadRequest{
		Small: []string{reviewer.Key()}, Sent: []rolemove.Sent{sentBy(nobodySends, "publish.a"), {Role: reviewer, ID: taken.StoredID}},
	})
	if !slices.Equal(read.Ended, []string{taken.StoredID}) {
		t.Errorf("the ended messages are %q, want the operator's %s alone", read.Ended, taken.StoredID)
	}
}

func TestANameCountsOnlyInTheCopyOfAMover(t *testing.T) {
	waits := sentBy(rolelease.Sender{Kind: rolelease.CallerOperator, Principal: "operator-1"}, "publish.a")
	lane := bus.KeptRoleSubject(reviewer.Key())
	named, numbered := nats.Header{native.RoleMoveNameHeader: {waits.ID}}, nats.Header{native.RoleMoveHeader: {"8"}}
	both := nats.Header{native.RoleMoveNameHeader: {waits.ID}, native.RoleMoveHeader: {"8"}}
	for _, row := range []struct {
		name, subject string
		header        nats.Header
		want          string
	}{
		{"both headers in a lane", lane, both, waits.ID},
		{"a name without the number of a move", lane, named, ""},
		{"the number of a move without a name", lane, numbered, ""},
		{"both headers on the subject of a session", contracts.LegacyAgentSubject("ses_holder"), both, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := start(t)
			stored := f.store(row.subject, "stored", row.header, envelope("publish.b", "event-b"))
			if read := f.read(); len(read.Messages) != 1 || read.Messages[0].Name != row.want {
				t.Errorf("the message reads as %+v, want the name %q", read.Messages, row.want)
			}
			f.ends(stored)
			f.floors["ses_holder"] = stored
			f.hasEnded("it was read or has ended", asks{}, waits, row.want != "")
		})
	}
}

func TestACopyWithoutANameStillHoldsItsMessageBack(t *testing.T) {
	f := start(t)
	sent := sentBy(sessionSends, "publish.a")
	f.ends(f.keep(envelope("publish.a", "event-a")))
	f.hasEnded("the message of the sender has ended", asks{}, sent, true)
	f.store(bus.KeptRoleSubject(reviewer.Key()), "stored", nats.Header{native.RoleMoveHeader: {"8"}}, envelope("publish.a", "event-a"))
	f.hasEnded("a copy without a name waits", asks{}, sent, false)
}

func TestACopyOfAMoverIsKnownByItsStoredIDToo(t *testing.T) {
	f := start(t)
	item := envelope("publish.a", "event-a")
	item.SourceSession = ""
	message := rolemove.Message{Role: reviewer, ID: item.DedupeKey, First: noon.Add(-time.Hour), Frame: must(json.Marshal(item)),
		Record: rolelease.CopyRecord{From: rolelease.Sender{Kind: rolelease.CallerOperator, Principal: "operator-1"}}}
	stored := rolemove.Sent{Role: reviewer, ID: "move-copy-8"}
	copied := f.carries(message, f.cut(logAt, 8, 0), 8)
	f.hasEnded("the copy waits", asks{}, stored, false)
	f.ends(copied)
	f.hasEnded("the copy has ended", asks{}, stored, true)
	f.hasEnded("the copy is void", asks{place: rolelease.Place{Void: []string{stored.ID}}}, stored, false)
	f.hasEnded("the id of another role's copy", asks{}, rolemove.Sent{Role: planner, ID: stored.ID}, false)
	forwarded := f.forward("ses_holder", item)
	f.hasEnded("its forward waits", asks{}, stored, false)
	f.floors["ses_holder"] = forwarded
	f.hasEnded("its forward was read", asks{}, stored, true)

	own := envelope("publish.b", "event-b")
	f.ends(f.keep(own))
	f.hasEnded("the message of a sender by its id in the log", asks{}, rolemove.Sent{Role: reviewer, ID: bus.KeptMsgID(own.DedupeKey, reviewer.Key())}, false)
	forged := envelope("publish.c", "event-c")
	f.floors["ses_other"] = f.store(contracts.LegacyAgentSubject("ses_other"), "move-copy-9", nats.Header{native.RoleMoveHeader: {"9"}}, forged)
	f.hasEnded("a message of a session with the number of a move", asks{}, rolemove.Sent{Role: reviewer, ID: "move-copy-9"}, false)
}

func TestARepeatOfTheSenderHoldsTheStoredIDBackToo(t *testing.T) {
	f := start(t)
	name, stored := sentBy(sessionSends, "publish.a"), rolemove.Sent{Role: reviewer, ID: "move-copy-8"}
	f.copied(f.cut(logAt, 8, 0), envelope("publish.a", "event-a"), 8)
	f.ends(f.read().Positions[logAt.Number].Sequence)
	for _, sent := range []rolemove.Sent{name, stored} {
		f.hasEnded("the copy is done", asks{}, sent, true)
	}
	repeat := f.store(bus.KeptRoleForSubject(time.Hour, reviewer.Key()), "repeat", nil, envelope("publish.a", "event-b"))
	for _, sent := range []rolemove.Sent{name, stored} {
		f.hasEnded("the sender's repeat waits", asks{}, sent, false)
	}
	f.store(bus.KeptRoleForCursorSubject(time.Hour, reviewer.Key()), "", nil, bus.KeptRoleCursor{Kept: repeat})
	for _, sent := range []rolemove.Sent{name, stored} {
		f.hasEnded("the repeat is done", asks{}, sent, true)
	}
}

func TestAVoidCopyIsNowhere(t *testing.T) {
	f := start(t)
	message := rolemove.Message{Role: reviewer, ID: "publish.a", First: noon, Record: rolelease.CopyRecord{From: sessionSends}, Frame: must(json.Marshal(envelope("publish.a", "event-a")))}
	name, stored := sentBy(sessionSends, "publish.a"), rolemove.Sent{Role: reviewer, ID: "move-copy-7"}
	seven := f.cut(logAt, 7, 0)
	first := f.carries(message, seven, 7)
	void := asks{place: rolelease.Place{Void: []string{stored.ID}}}
	nowhere := func(what string) {
		f.Helper()
		f.owes(f.side.Read(t.Context(), rolemove.ReadRequest{Small: []string{reviewer.Key()}, Place: void.place}))
		f.hasEnded(what+", by its name", void, name, false)
		f.hasEnded(what+", by its id", void, stored, false)
	}
	nowhere("a void copy without a mark")
	f.hasEnded("a copy that is not void waits", asks{}, name, false)
	f.ends(first)
	nowhere("a void copy that has ended")
	f.hasEnded("a copy that is not void has ended", asks{}, name, true)

	second := f.carries(message, f.cut(logAt, 8, seven.Revision), 8)
	f.ends(second)
	f.mark(bus.KeptRoleCursor{Kept: second, Gaps: []bus.KeptGap{{From: first, Through: first}}})
	f.hasEnded("a void copy in a gap beside one that is done", void, name, true)
	f.hasEnded("the same gap without the word of the place", asks{}, name, false)
}

func TestACopyIsWrittenOnlyWithAName(t *testing.T) {
	f := start(t)
	m := sendersToTheService[0].take(t, "publish.a")
	m.Record.Move = 8
	wrote := f.side.WriteCopy(t.Context(), rolemove.CopyWrite{Cutoff: f.cut(logAt, 8, 0), Message: m})
	if wrote.State != rolemove.WriteRefused || !strings.Contains(wrote.Cause, "name") {
		t.Errorf("a copy without a name gives %+v", wrote)
	}
	f.owes(f.read())
}

func TestASideThatBeginsAnewStillKnowsWhatHasEnded(t *testing.T) {
	f := start(t)
	kept, other := f.keep(envelope("publish.a", "event-a")), f.keep(envelope("publish.b", "event-b"))
	f.ends(kept)
	sent := sentBy(sessionSends, "publish.a")
	f.hasEnded("the first reading", asks{}, sent, true)
	if err := f.js.DeleteMsg(bus.Stream, other); err != nil {
		t.Fatal(err)
	}
	request := rolemove.ReadRequest{Small: []string{reviewer.Key()}, Sent: []rolemove.Sent{sent}}
	if read := f.side.Read(t.Context(), request); read.State != rolemove.ReadUnknown || read.Ended != nil {
		t.Errorf("a log that lost a message reads as %d (%s) with the ended %q, want no answer", read.State, read.Cause, read.Ended)
	}
	f.hasEnded("the reading after it", asks{}, sent, true)
}

func TestAReadingWithoutAnAnswerNamesNoEnd(t *testing.T) {
	f := start(t)
	f.ends(f.keep(envelope("publish.a", "event-a")))
	sent := sentBy(sessionSends, "publish.a")
	f.hasEnded("with an answer", asks{}, sent, true)
	f.intercept(func(string, string) (*nats.Msg, error) { return nil, nats.ErrTimeout })
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	read := f.side.Read(ctx, rolemove.ReadRequest{Small: []string{reviewer.Key()}, Sent: []rolemove.Sent{sent}})
	if read.State != rolemove.ReadUnknown || read.Cause == "" || read.Ended != nil {
		t.Errorf("a log without an answer reads as %d (%s) with the ended %q", read.State, read.Cause, read.Ended)
	}
}

type movingFloor struct {
	listeners
	at *atomic.Uint64
}

func (m movingFloor) SessionReadFloorAsItStands(context.Context, string) (uint64, bool, error) {
	return m.at.Load(), true, nil
}

func TestWhatIsReadDuringAReadingIsInOneOfTheLists(t *testing.T) {
	f := start(t)
	f.read()
	var question, at atomic.Int64
	var floor atomic.Uint64
	var item atomic.Pointer[contracts.Envelope]
	var sequence atomic.Uint64
	f.side.bus = movingFloor{f.client, &floor}
	f.intercept(func(string, string) (*nats.Msg, error) {
		if question.Add(1) == at.Load() {
			forward := *item.Load()
			forward.DedupeKey = contracts.RoleForwardDedupeKey(forward, "ses_holder")
			ack, err := f.js.Publish(contracts.LegacyAgentSubject("ses_holder"), must(json.Marshal(forward)))
			if err != nil {
				t.Error(err)
				return nil, nil
			}
			if _, err := f.js.Publish(bus.KeptRoleCursorSubject(reviewer.Key()), must(json.Marshal(bus.KeptRoleCursor{Kept: sequence.Load()}))); err != nil {
				t.Error(err)
			}
			floor.Store(ack.Sequence)
		}
		return nil, nil
	})
	listed, ended := 0, 0
	for i := int64(1); question.Load() >= at.Load(); i++ {
		id := fmt.Sprintf("publish.%d", i)
		sends := envelope(id, "event-"+id)
		item.Store(&sends)
		sequence.Store(f.keep(sends))
		question.Store(0)
		at.Store(i)
		sent := sentBy(sessionSends, id)
		read := f.side.Read(t.Context(), rolemove.ReadRequest{Small: []string{reviewer.Key()}, Sent: []rolemove.Sent{sent}})
		isListed, hasEnded := slices.Contains(ids(read), id), slices.Contains(read.Ended, sent.ID)
		if read.State != rolemove.ReadFound || isListed == hasEnded {
			t.Errorf("read at the question %d: the reading is %d (%s), the message is listed: %v, it has ended: %v", i, read.State, read.Cause, isListed, hasEnded)
		}
		if isListed {
			listed++
		}
		if hasEnded {
			ended++
		}
	}
	if listed == 0 || ended == 0 {
		t.Errorf("%d messages were listed and %d had ended, want some of both", listed, ended)
	}
}

func TestTheNamesOfARequestCostNoQuestion(t *testing.T) {
	f := start(t)
	const many = 5000
	var all []rolemove.Sent
	for i := range many {
		all = append(all, sentBy(sessionSends, fmt.Sprintf("publish.%d", i)))
	}
	f.ends(f.keep(envelope("publish.4999", "event-a")))
	f.read()
	var questions atomic.Int64
	f.intercept(func(string, string) (*nats.Msg, error) {
		questions.Add(1)
		return nil, nil
	})
	asked := func(sent []rolemove.Sent) (ended []string, cost int64) {
		questions.Store(0)
		read := f.side.Read(t.Context(), rolemove.ReadRequest{Small: []string{reviewer.Key()}, Sent: sent})
		return read.Ended, questions.Load()
	}
	_, none := asked(nil)
	ended, with := asked(slices.Concat(all, all))
	if want := []string{all[many-1].ID}; !slices.Equal(ended, want) || with != none || none == 0 {
		t.Errorf("%d names give %q with %d questions, want %q with the %d of a reading without names", many, ended, with, want, none)
	}
}

func TestACopyOfTheDaemonsStillAsksForItsReceipt(t *testing.T) {
	for _, from := range sendersToTheService {
		t.Run(from.name, func(t *testing.T) {
			f := start(t)
			copied := f.carries(from.take(t, "publish.a"), f.cut(logAt, 8, 0), 8)
			stored, err := f.js.GetMsg(bus.Stream, copied)
			if err != nil {
				t.Fatal(err)
			}
			if got, want := bus.KeepOf(stored.Subject, stored.Header).Receipts, from.by.Kind == rolelease.CallerDaemon; got != want {
				t.Errorf("the copy asks for a receipt: %v, want %v", got, want)
			}
		})
	}
}
