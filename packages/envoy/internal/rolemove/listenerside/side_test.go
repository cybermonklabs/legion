package listenerside

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/testnatsstream"
)

var (
	reviewer = rolelease.Role{Project: "ACME", Name: "reviewer"}
	planner  = rolelease.Role{Project: "ACME", Name: "planner"}
	logAt    = rolemove.Store{Kind: rolemove.StoreLog, Number: numberOf(reviewer)}
	claimsAt = rolemove.Store{Kind: rolemove.StoreClaims}
	noon     = time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
)

type floors struct {
	listeners
	at map[string]uint64
}

func (f *floors) SessionReadFloorAsItStands(_ context.Context, sessionID string) (uint64, bool, error) {
	floor, known := f.at[sessionID]
	return floor, known, nil
}

type fixture struct {
	*testing.T
	side   *Side
	client *bus.Client
	js     nats.JetStreamContext
	floors map[string]uint64
	freeze func()
}

func start(t *testing.T) *fixture {
	t.Helper()
	t.Parallel()
	server, url := testnats.Start(t)
	bustest.ProvisionURL(t, url, 1)
	stream := bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	client := bustest.Client(t, url)
	js, err := client.Connection().JetStream()
	if err != nil {
		t.Fatal(err)
	}
	stream.Subjects = append(stream.Subjects, native.NoticePrefix+">")
	if _, err := js.UpdateStream(&stream); err != nil {
		t.Fatal(err)
	}
	if _, err := js.KeyValue(bus.RoleClaimBucket); errors.Is(err, nats.ErrBucketNotFound) {
		if _, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bus.RoleClaimBucket}); err != nil {
			t.Fatal(err)
		}
	}
	f := &fixture{T: t, client: client, js: js, floors: map[string]uint64{}, freeze: func() { server.Freeze(t) }}
	f.side = f.newSide()
	return f
}

func (f *fixture) newSide() *Side {
	f.Helper()
	side, err := New(f.Context(), f.client, rolemove.SideOptions{
		Group: contracts.CutoffSmall, Dispatch: "dispatch-test", Now: func() time.Time { return noon },
		Private: func(context.Context) ([]string, error) { return []string{reviewer.Project}, nil },
	})
	if err != nil {
		f.Fatal(err)
	}
	side.bus = &floors{listeners: f.client, at: f.floors}
	return side
}

func envelope(key, event string) contracts.Envelope {
	return contracts.Envelope{
		EventID: event, Source: "agent", SourceSession: "ses_sender", Topic: contracts.RoleTopicPrefix + reviewer.Key(), DedupeKey: key,
		IssuedAt: noon.UnixMilli(), PayloadSummary: "a summary", Payload: "a text", TraceID: event,
	}
}

func (f *fixture) store(subject, id string, header nats.Header, body any) uint64 {
	f.Helper()
	data, raw := body.([]byte)
	if !raw {
		var err error
		if data, err = json.Marshal(body); err != nil {
			f.Fatal(err)
		}
	}
	message := &nats.Msg{Subject: subject, Data: data, Header: nats.Header{}}
	maps.Copy(message.Header, header)
	if id != "" {
		message.Header.Set(nats.MsgIdHdr, id)
	}
	ack, err := f.js.PublishMsg(message, nats.Context(f.Context()))
	if err != nil {
		f.Fatalf("store on %s: %v", subject, err)
	}
	return ack.Sequence
}

func (f *fixture) keep(item contracts.Envelope) uint64 {
	f.Helper()
	return f.store(bus.KeptRoleSubject(reviewer.Key()), bus.KeptMsgID(item.DedupeKey, reviewer.Key()), nil, item)
}

func (f *fixture) copied(cutoff rolemove.OwnCutoff, item contracts.Envelope, move uint64) {
	f.Helper()
	wrote := f.side.WriteCopy(f.Context(), rolemove.CopyWrite{Cutoff: cutoff, Message: rolemove.Message{
		Role: reviewer, ID: item.DedupeKey, Name: sentBy(sessionSends, item.DedupeKey).ID, StoredID: fmt.Sprintf("move-copy-%d", move), First: noon.Add(-time.Hour),
		Record: rolelease.CopyRecord{Move: move}, Frame: must(json.Marshal(item)),
	}})
	if wrote.State != rolemove.WriteDone {
		f.Fatalf("the copy of move %d gives %+v", move, wrote)
	}
}

func (f *fixture) ofMoves(read rolemove.SideRead, want ...uint64) {
	f.Helper()
	var moves []uint64
	for _, m := range read.Messages {
		moves = append(moves, m.Record.Move)
	}
	slices.Sort(moves)
	if !slices.Equal(moves, want) {
		f.Errorf("the listed messages are of the moves %d, want %d", moves, want)
	}
	if at := read.Positions[numberOf(reviewer)]; at.Listed != len(want) || at.Read != len(want) {
		f.Errorf("the position is %+v, want %d messages listed and read", at, len(want))
	}
}

func (f *fixture) forward(session string, item contracts.Envelope) uint64 {
	f.Helper()
	item.DedupeKey = contracts.RoleForwardDedupeKey(item, session)
	return f.store(contracts.LegacyAgentSubject(session), item.DedupeKey+session, nil, item)
}

func (f *fixture) mark(cursor bus.KeptRoleCursor) uint64 {
	f.Helper()
	return f.store(bus.KeptRoleCursorSubject(reviewer.Key()), "", nil, cursor)
}

func (f *fixture) read(after ...rolemove.OwnCutoff) rolemove.SideRead {
	f.Helper()
	read := f.side.Read(f.Context(), rolemove.ReadRequest{Small: []string{reviewer.Key()}, After: after})
	if read.State != rolemove.ReadFound {
		f.Fatalf("the reading is %d: %s", read.State, read.Cause)
	}
	return read
}

func (f *fixture) cut(at rolemove.Store, number, over uint64) rolemove.OwnCutoff {
	f.Helper()
	wrote := f.side.WriteCutoff(f.Context(), rolemove.CutoffWrite{Store: at, Number: number, Over: over})
	if wrote.State != rolemove.WriteDone {
		f.Fatalf("the cutoff %d is not written: %+v", number, wrote)
	}
	return rolemove.OwnCutoff{Store: at, Number: number, Revision: wrote.Revision}
}

func ids(read rolemove.SideRead) (ids []string) {
	for _, m := range read.Messages {
		ids = append(ids, m.ID)
	}
	return ids
}

func (f *fixture) owes(read rolemove.SideRead, want ...string) {
	f.Helper()
	if got := ids(read); !slices.Equal(got, want) {
		f.Fatalf("unread are %q, want %q", got, want)
	}
}

func TestACutoffGoesOverTheLastValueAlone(t *testing.T) {
	f := start(t)
	for _, at := range []rolemove.Store{logAt, claimsAt} {
		first := f.cut(at, 7, 0)
		if again := f.side.WriteCutoff(t.Context(), rolemove.CutoffWrite{Store: at, Number: 8}); again.State != rolemove.WriteRefused || again.Failure != "" {
			t.Errorf("a cutoff over none, where one stands, gives %+v", again)
		}
		f.cut(at, 0, first.Revision)
	}
	read := f.read()
	if len(read.Cutoffs) != 5 || read.Cutoffs[4].Store != claimsAt || read.Cutoffs[numberOf(reviewer)].Store != logAt {
		t.Fatalf("the cutoffs are %+v, want four of the log and then the one of the holders", read.Cutoffs)
	}
	for number, cutoff := range read.Cutoffs[:4] {
		at := rolemove.Store{Kind: rolemove.StoreLog, Number: uint8(number)}
		if cutoff.Store != at || at != logAt && (len(cutoff.Values) != 0 || cutoff.Keeps != 1) {
			t.Errorf("the cutoff %d of the log reads as %+v, want it listed without a value", number, cutoff)
		}
	}
	for _, at := range []uint8{numberOf(reviewer), 4} {
		if values := read.Cutoffs[at].Values; len(values) != 1 || values[0].Number != 0 || values[0].Foreign || values[0].Revision == 0 || read.Cutoffs[at].Keeps != 1 {
			t.Errorf("the cutoff %+v does not show its last value, an empty one", read.Cutoffs[at])
		}
	}
	f.store(claimSubjects+contracts.CutoffKey(contracts.CutoffSmall), "", nil, []byte("junk"))
	f.store(contracts.KeptCutoffSubject(contracts.CutoffSmall, uint64(logAt.Number)), "", nil, []byte("junk"))
	read = f.read()
	for _, at := range []uint8{logAt.Number, 4} {
		if value := read.Cutoffs[at].Values[0]; !value.Foreign {
			t.Errorf("a value of nobody's making shows as %+v in the cutoff %d", value, at)
		}
	}
	if other := f.side.WriteCutoff(t.Context(), rolemove.CutoffWrite{Store: rolemove.Store{Kind: rolemove.StoreMailbox}, Number: 9}); other.Failure != rolemove.FailureWrongSide {
		t.Errorf("the cutoff of a mailbox gives %+v", other)
	}
}

func TestACopyAndAHolderGoOnTheMoversOwnCutoffAlone(t *testing.T) {
	f := start(t)
	mine, holders := f.cut(logAt, 7, 0), f.cut(claimsAt, 7, 0)
	sent := rolemove.Message{
		Role: reviewer, ID: "publish.a", Name: "name-a", StoredID: "move-copy-a", First: noon.Add(-time.Hour), Record: rolelease.CopyRecord{Origin: "notifications.role.ACME.reviewer", Move: 7},
		Frame: must(json.Marshal(envelope("publish.a", "event-a"))),
	}
	held := rolemove.Holder{
		Lease:     rolelease.Lease{Role: reviewer, Epoch: 1_800_000_000_000_001, Holder: &rolelease.Holder{Session: "ses_holder", Process: "process-1", ClaimedAt: noon}},
		RenewedAt: noon.Add(time.Minute), NoProcess: true, HandedBack: true,
	}
	if wrote := f.side.WriteCopy(t.Context(), rolemove.CopyWrite{Cutoff: mine, Message: sent}); wrote.State != rolemove.WriteDone {
		t.Fatalf("the copy gives %+v", wrote)
	}
	f.store(claimSubjects+reviewer.Key(), "", nil, []byte(`{"holder_session_id":"ses_before"}`))
	if wrote := f.side.WriteHolder(t.Context(), rolemove.HolderWrite{Cutoff: holders, Holder: held}); wrote.State != rolemove.WriteDone {
		t.Fatalf("the holder gives %+v, and another record of the role stood there", wrote)
	}
	read := f.read(mine, holders)
	f.owes(read, "publish.a")
	if got := read.Messages[0]; got.Record.Move != 7 || !got.First.Equal(sent.First) || got.StoredID != sent.StoredID || got.Record.Origin != sent.Record.Origin || got.Subject != bus.KeptRoleSubject(reviewer.Key()) {
		t.Errorf("the copy reads as %+v", got)
	}
	if len(read.Holders) != 1 || !reflect.DeepEqual(read.Holders[0], withUnknown(held)) {
		t.Errorf("the holder reads as %+v, want %+v", read.Holders, held)
	}

	f.cut(logAt, 8, mine.Revision)
	f.cut(claimsAt, 8, holders.Revision)
	sent.StoredID, sent.ID = "move-copy-b", "publish.b"
	if late := f.side.WriteCopy(t.Context(), rolemove.CopyWrite{Cutoff: mine, Message: sent}); late.State != rolemove.WriteRefused {
		t.Errorf("a copy behind a newer cutoff gives %+v", late)
	}
	if late := f.side.WriteHolder(t.Context(), rolemove.HolderWrite{Cutoff: holders, Holder: rolemove.Holder{Lease: rolelease.Lease{Role: planner, Epoch: 5}}}); late.State != rolemove.WriteRefused {
		t.Errorf("a holder behind a newer cutoff gives %+v", late)
	}
	f.owes(f.read(), "publish.a")
}

func withUnknown(held rolemove.Holder) rolemove.Holder {
	holder := *held.Lease.Holder
	holder.ClaimedAt = time.UnixMilli(holder.ClaimedAt.UnixMilli())
	held.Lease.Holder, held.RenewedAt = &holder, time.UnixMilli(held.RenewedAt.UnixMilli())
	return held
}

func must(data []byte, err error) []byte {
	if err != nil {
		panic(err)
	}
	return data
}

func TestARoleWithoutAHolderKeepsItsEpoch(t *testing.T) {
	f := start(t)
	mine := f.cut(claimsAt, 7, 0)
	if wrote := f.side.WriteHolder(t.Context(), rolemove.HolderWrite{Cutoff: mine, Holder: rolemove.Holder{Lease: rolelease.Lease{Role: reviewer, Epoch: 42}}}); wrote.State != rolemove.WriteDone {
		t.Fatalf("the mark of a release gives %+v", wrote)
	}
	read := f.read(mine)
	if len(read.Holders) != 1 || read.Holders[0].Lease.Holder != nil || read.Holders[0].Lease.Epoch != 42 {
		t.Errorf("the role reads as %+v, want one without a holder and with the epoch 42", read.Holders)
	}
	kv, err := f.js.KeyValue(bus.RoleClaimBucket)
	if err != nil {
		t.Fatal(err)
	}
	if entry, err := kv.Get(reviewer.Key()); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Errorf("a listener finds %v, %v, and not a released role", entry, err)
	}
}

func TestACopyOfThisMoveIsListedBesideOlderOnes(t *testing.T) {
	type older func(f *fixture, item contracts.Envelope, cutoff rolemove.OwnCutoff)
	for _, row := range []struct {
		name  string
		older older
		want  []uint64
	}{
		{"the copy of a move that died", func(f *fixture, item contracts.Envelope, cutoff rolemove.OwnCutoff) {
			f.copied(cutoff, item, 7)
		}, []uint64{7, 8}},
		{"the message of the sender", func(f *fixture, item contracts.Envelope, _ rolemove.OwnCutoff) { f.keep(item) }, []uint64{0, 8}},
		{"the message of the sender and its forward", func(f *fixture, item contracts.Envelope, _ rolemove.OwnCutoff) {
			f.keep(item)
			f.forward("ses_gone", item)
		}, []uint64{0, 8}},
		{"a forward alone", func(f *fixture, item contracts.Envelope, _ rolemove.OwnCutoff) { f.forward("ses_gone", item) }, []uint64{0, 8}},
		{"a forward alone and the copy of a move that died", func(f *fixture, item contracts.Envelope, cutoff rolemove.OwnCutoff) {
			f.forward("ses_gone", item)
			f.copied(cutoff, item, 7)
		}, []uint64{0, 7, 8}},
		{"a forward that was read", func(f *fixture, item contracts.Envelope, _ rolemove.OwnCutoff) {
			f.floors["ses_holder"] = f.forward("ses_holder", item)
		}, []uint64{8}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := start(t)
			item, earlier := envelope("publish.a", "event-a"), f.cut(logAt, 7, 0)
			row.older(f, item, earlier)
			mine := f.cut(logAt, 8, earlier.Revision)
			f.copied(mine, item, 8)
			f.ofMoves(f.read(mine), row.want...)
			for _, m := range f.side.log.mail {
				m.text = nil
			}
			f.ofMoves(f.read(mine), row.want...)
		})
	}
}

func TestAForwardCountsWithTheCopyThatItWasMadeFrom(t *testing.T) {
	f := start(t)
	item := envelope("publish.a", "event-a")
	f.copied(f.cut(logAt, 7, 0), item, 7)
	forwarded := f.forward("ses_holder", item)
	f.ofMoves(f.read(), 7)
	f.floors["ses_holder"] = forwarded
	f.ofMoves(f.read())
}

func TestAMessageInTwoPlacesCountsOnce(t *testing.T) {
	f := start(t)
	a, b := envelope("publish.a", "event-a"), envelope("publish.b", "event-b")
	f.keep(a)
	forwarded := f.forward("ses_holder", a)
	f.forward("ses_gone", b)
	f.store(contracts.LegacyAgentSubject("ses_holder"), "other", nil, contracts.Envelope{EventID: "event-x", Topic: contracts.LegacyAgentSubject("ses_holder"), DedupeKey: "agent.x"})
	read := f.read()
	f.owes(read, "publish.a", "publish.b")
	if read.Messages[0].Subject != bus.KeptRoleSubject(reviewer.Key()) {
		t.Errorf("of the two places %s was taken, want the lane", read.Messages[0].Subject)
	}
	var said contracts.Envelope
	if err := json.Unmarshal(read.Messages[1].Frame, &said); err != nil || said.DedupeKey != "publish.b" {
		t.Errorf("the forward goes on under the key %q (%v), want that of its sender", said.DedupeKey, err)
	}
	f.floors["ses_holder"] = forwarded
	f.owes(f.read(), "publish.b")
	for _, at := range read.Positions {
		if at.Listed != at.Read {
			t.Errorf("position %+v misses a message", at)
		}
	}
}

func TestASessionHasReadWhatItsConsumerConfirmed(t *testing.T) {
	for _, row := range []struct {
		name, consumer string
		recorded       bool
	}{
		{"a fixed name", "s-ses_holder", false},
		{"a fresh name in the session's record", "s-fresh-1", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := start(t)
			f.side.bus = f.client
			names := "KV_" + consumernames.SessionBucket
			if row.recorded {
				if _, err := f.js.CreateKeyValue(&nats.KeyValueConfig{Bucket: consumernames.SessionBucket}); err != nil {
					t.Fatal(err)
				}
				if _, err := f.client.SelectionStore().Write(t.Context(), "ses_holder", consumernames.Record{Key: "ses_holder", Current: row.consumer}, 0); err != nil {
					t.Fatal(err)
				}
			}
			f.forward("ses_holder", envelope("publish.a", "event-a"))
			f.forward("ses_holder", envelope("publish.b", "event-b"))
			mail, err := f.js.PullSubscribe(contracts.LegacyAgentSubject("ses_holder"), row.consumer, nats.BindStream(bus.Stream))
			if err != nil {
				t.Fatal(err)
			}
			f.owes(f.read(), "publish.a", "publish.b")
			got, err := mail.Fetch(1)
			if err != nil {
				t.Fatal(err)
			}
			if err := got[0].AckSync(); err != nil {
				t.Fatal(err)
			}
			f.owes(f.read(), "publish.b")
			if row.recorded {
				if info, err := f.js.StreamInfo(names); err != nil || info.State.LastSeq != 1 {
					t.Errorf("the records of the consumers stand at %+v (%v), want nothing written", info, err)
				}
			}
		})
	}
}

func TestWhatATakeoverCarriedIsNotUnreadOnTheOldSubject(t *testing.T) {
	f := start(t)
	f.forward("ses_old", envelope("publish.a", "event-a"))
	f.owes(f.read(), "publish.a")
	if err := f.client.WriteTakeoverRecord(t.Context(), bus.TakeoverSubject(reviewer.Key(), "ses_old", "attempt1"), bus.TakeoverRecord{Role: reviewer.Key(), Previous: "ses_old", ClaimedAt: 1, Finished: true}); err != nil {
		t.Fatal(err)
	}
	f.owes(f.read())
	f.forward("ses_old", envelope("publish.b", "event-b"))
	f.owes(f.read(), "publish.b")
}

func TestOnlyAMarkBeforeTheCutoffCounts(t *testing.T) {
	f := start(t)
	first := f.keep(envelope("publish.a", "event-a"))
	second := f.keep(envelope("publish.b", "event-b"))
	f.mark(bus.KeptRoleCursor{Kept: first})
	mine := f.cut(logAt, 7, 0)
	late := f.mark(bus.KeptRoleCursor{Kept: second})
	f.owes(f.read(mine), "publish.b")
	read := f.read()
	f.owes(read)
	if len(read.Lanes) != 1 || read.Lanes[0].Revision != late || read.Lanes[0].Through != second || read.Lanes[0].Open {
		t.Fatalf("the lanes are %+v, want the last mark %d", read.Lanes, late)
	}
	lane := read.Lanes[0]
	if wrote := f.side.MarkLane(t.Context(), rolemove.LaneWrite{Role: lane.Role, Subject: lane.Subject, Revision: first, Through: second + 9}); wrote.State != rolemove.WriteRefused {
		t.Errorf("a mark over an older one gives %+v", wrote)
	}
	if wrote := f.side.MarkLane(t.Context(), rolemove.LaneWrite{Role: lane.Role, Subject: lane.Subject, Revision: late, Through: second + 9}); wrote.State != rolemove.WriteDone {
		t.Errorf("the mark of the lane gives %+v", wrote)
	}
	if got := f.read().Lanes[0].Through; got != second+9 {
		t.Errorf("the lane is done up to %d, want %d", got, second+9)
	}
}

func TestAGapOfALaneIsUnread(t *testing.T) {
	f := start(t)
	first := f.keep(envelope("publish.a", "event-a"))
	second := f.keep(envelope("publish.b", "event-b"))
	f.mark(bus.KeptRoleCursor{Kept: second, Gaps: []bus.KeptGap{{From: first, Through: first}}})
	read := f.read()
	f.owes(read, "publish.a")
	if want := (rolemove.Gap{Role: reviewer, Stream: bus.Stream, First: first, Last: first, State: rolemove.ReadFound}); len(read.Gaps) != 1 || read.Gaps[0] != want || !read.Lanes[0].Open {
		t.Errorf("the gaps are %+v of %+v, want %+v", read.Gaps, read.Lanes, want)
	}
	f.mark(bus.KeptRoleCursor{Kept: second, Gaps: []bus.KeptGap{{Through: first, Cursor: 1}}})
	read = f.read()
	if len(read.Gaps) != 1 || read.Gaps[0].State == rolemove.ReadFound {
		t.Errorf("a gap of which nobody knows the start reads as %+v", read.Gaps)
	}
	if at := read.Positions[numberOf(reviewer)]; at.Listed != at.Read+1 {
		t.Errorf("the position %+v hides a message of which nobody knows whether it is done", at)
	}
}

func TestANoticeOfABegunEndRepeatsTheListeners(t *testing.T) {
	f := start(t)
	kept := f.keep(envelope("publish.a", "event-a"))
	nonce, event := strings.Repeat("a", 32), strings.Repeat("b", 32)
	marked := f.mark(bus.KeptRoleCursor{Claiming: kept, DeadLetter: "expired_unconfirmed", Notice: bus.NoticeIdentity{Nonce: nonce, EventID: event, DedupeKey: "publish.notice"}})
	mine := f.cut(logAt, 7, 0)
	read := f.read(mine)
	f.owes(read, "publish.a")
	m := read.Messages[0]
	if m.End == nil || *m.End != (rolemove.End{Reason: "expired_unconfirmed", Store: logAt, Sequence: marked}) || m.Record.NoticeID != nonce || m.Record.NoticeEventID != event {
		t.Fatalf("the begun end reads as %+v of %+v", m.End, m.Record)
	}
	notice, reads := rolelease.NoticeOf(m.Record, rolelease.EndExpired)
	if !reads {
		t.Fatal("the sender hears nothing")
	}
	first := f.side.WriteNotice(t.Context(), rolemove.NoticeWrite{Cutoff: mine, Message: m, Notice: notice})
	again := f.side.WriteNotice(t.Context(), rolemove.NoticeWrite{Cutoff: mine, Message: m, Notice: notice})
	if first.State != rolemove.WriteDone || again != first {
		t.Fatalf("the notice gives %+v, and its repeat %+v", first, again)
	}
	stored, err := f.js.GetMsg(bus.Stream, first.Revision)
	if err != nil {
		t.Fatal(err)
	}
	var letter contracts.Envelope
	if err := json.Unmarshal(stored.Data, &letter); err != nil {
		t.Fatal(err)
	}
	subject, _ := native.NoticeSubject(contracts.NoProject, "ses_sender")
	id, _ := native.NoticeKeptMessageID(nonce)
	if stored.Subject != subject || stored.Header.Get(nats.MsgIdHdr) != id || letter.EventID != event || letter.DedupeKey != "publish.notice" || !strings.Contains(letter.Payload, reviewer.Key()) {
		t.Errorf("the notice lies on %s under %s as %+v", stored.Subject, stored.Header.Get(nats.MsgIdHdr), letter)
	}
	f.cut(logAt, 8, mine.Revision)
	m.StoredID = "another"
	if late := f.side.WriteNotice(t.Context(), rolemove.NoticeWrite{Cutoff: mine, Message: rolemove.Message{Role: reviewer, Record: m.Record, Frame: m.Frame}, Notice: rolelease.Notice{Subject: subject, ID: "another", EventID: event, Reason: rolelease.EndExpired}}); late.State != rolemove.WriteRefused {
		t.Errorf("a notice behind a newer cutoff gives %+v", late)
	}
}

func TestTheLogDropsTheListenersOwnNoticeBehindTheMovers(t *testing.T) {
	daemon, dispatch := envelope("publish.a", "event-a"), envelope("dispatch.7.reviewer", "event-b")
	daemon.SourceSession = contracts.LegionDaemonSessionPrefix + "acme"
	dispatch.Source, dispatch.SourceSession, dispatch.SourceEventID = "dispatch", "", "7"
	for _, row := range []struct {
		name, subject string
		sent          contracts.Envelope
		header        nats.Header
		listeners     func(f *fixture, kept uint64, body []byte) error
	}{
		{"the daemon", bus.LegionReportSubject("acme"), daemon, nats.Header{bus.KeptReceiptsHeader: {"true"}}, func(f *fixture, kept uint64, body []byte) error {
			var letter contracts.Envelope
			if err := json.Unmarshal(body, &letter); err != nil {
				return err
			}
			return f.client.PublishOwnNotice(f.Context(), bus.LegionReportSubject("acme"), letter, fmt.Sprintf("%s%s.%d", rolenotice.KeyPrefix, reviewer.Key(), kept))
		}},
		{"Dispatch", bus.KeptExpiredSubject(reviewer.Key()), dispatch, nil, func(f *fixture, kept uint64, _ []byte) error {
			return f.client.PublishKeptCopyExpiry(f.Context(), bus.KeptCopyExpiry{Role: reviewer.Key(), Attempt: 1, Sequence: kept})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := start(t)
			kept := f.store(bus.KeptRoleSubject(reviewer.Key()), bus.KeptMsgID(row.sent.DedupeKey, reviewer.Key()), row.header, row.sent)
			f.mark(bus.KeptRoleCursor{Claiming: kept, DeadLetter: "expired"})
			mine := f.cut(logAt, 7, 0)
			read := f.read(mine)
			f.owes(read, row.sent.DedupeKey)
			wrote := f.side.WriteNotice(t.Context(), rolemove.NoticeWrite{Cutoff: mine, Message: read.Messages[0]})
			if wrote.State != rolemove.WriteDone {
				t.Fatalf("the notice gives %+v", wrote)
			}
			stored, err := f.js.GetMsg(bus.Stream, wrote.Revision)
			if err != nil {
				t.Fatal(err)
			}
			if stored.Subject != row.subject {
				t.Errorf("the notice lies on %s, want %s", stored.Subject, row.subject)
			}
			if err := row.listeners(f, kept, stored.Data); err != nil {
				t.Fatal(err)
			}
			if info, err := f.js.StreamInfo(bus.Stream); err != nil || info.State.LastSeq != wrote.Revision {
				t.Errorf("the log goes on to %+v (%v) after the listener's own notice, want nothing behind %d", info.State, err, wrote.Revision)
			}
		})
	}
}

func TestAMessageOfDispatchStopsAStackWithoutDispatch(t *testing.T) {
	f := start(t)
	f.side.dispatch = ""
	f.keep(envelope("publish.a", "event-a"))
	f.owes(f.read(), "publish.a")
	sent := envelope("dispatch.7.reviewer", "event-b")
	sent.Source, sent.SourceSession, sent.SourceEventID = "dispatch", "", "7"
	kept := f.keep(sent)
	read := f.readToItsEnd()
	if read.State != rolemove.ReadUnknown || !strings.Contains(read.Cause, fmt.Sprintf("message %d on %s", kept, bus.KeptRoleSubject(reviewer.Key()))) || !strings.Contains(read.Cause, "ENVOY_DISPATCH_IDENTITY") || len(read.Messages) != 0 {
		t.Errorf("the reading gives %d (%s) with %d messages, want a side that is not read, the message's name and the setting's", read.State, read.Cause, len(read.Messages))
	}
	options := rolemove.SideOptions{Group: contracts.CutoffSmall, Private: f.side.private, Now: f.side.now}
	if _, err := New(t.Context(), f.client, options); err != nil {
		t.Errorf("a side for a stack without Dispatch gives %v", err)
	}
	options.Now = nil
	if _, err := New(t.Context(), f.client, options); err == nil {
		t.Error("a side without a clock is made")
	}
}

func TestASessionHasThePrincipalThatTheServiceGivesIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, recorded string
		broker         bool
		scope          native.CanonicalScope
	}{
		{"no token", ciphertoken.IdentityPrincipal("who"), false, native.CanonicalScope{Scope: native.RoleScopePublic, Projects: []string{}, OnBehalfOf: "oidc:who"}},
		{
			"a token", ciphertoken.Caller{Person: "who", ProjectScope: native.RoleScopeNamed, Projects: []string{"A"}}.Principal(), true,
			native.CanonicalScope{Scope: native.RoleScopeNamed, Projects: []string{"A"}, OnBehalfOf: "person:who"},
		},
		{"nobody verified", ciphertoken.IdentityPrincipal(""), false, native.CanonicalScope{Scope: native.RoleScopePublic, Projects: []string{}, OnBehalfOf: native.RoleUnverified}},
	} {
		record := session.KnownSession{Principal: row.recorded, PrincipalRecorded: true, Scope: session.NewKnownScope(row.recorded, session.TokenProjects{}).WithCredential(row.broker)}
		if got, want := registrationOf(record).principal, roleservice.PrincipalOf(row.scope); got != want || (got == "") != (row.recorded == "") {
			t.Errorf("%s: the principal of %q is %q, want %q", row.name, row.recorded, got, want)
		}
	}
}

func (f *fixture) register(sessionID, person string) {
	f.Helper()
	principal := ciphertoken.IdentityPrincipal(person)
	f.store("$KV."+bus.KnownSessionBucket+"."+sessionID, "", nil, session.KnownSession{
		SessionID: sessionID, LastSeen: noon.UnixMilli(), Principal: principal, PrincipalRecorded: true,
		Scope: session.NewKnownScope(principal, session.TokenProjects{}).WithCredential(false),
	})
}

func TestThePersonOfAHolderIsTheOneThatWasRecordedLast(t *testing.T) {
	f := start(t)
	f.store(claimSubjects+reviewer.Key(), "", nil, []byte(`{"holder_session_id":"ses_holder"}`))
	person := func(read rolemove.SideRead) string {
		if len(read.Holders) != 1 || read.Holders[0].Lease.Holder == nil {
			t.Fatalf("the holders read as %+v, want one", read.Holders)
		}
		return read.Holders[0].Lease.Holder.Principal
	}
	if got := person(f.read()); got != "" {
		t.Errorf("a session that nobody registered has the person %q", got)
	}
	mine, holders := f.cut(logAt, 7, 0), f.cut(claimsAt, 7, 0)
	for _, who := range []string{"first", "second"} {
		f.register("ses_other", "other")
		f.register("ses_holder", who)
		if got, want := person(f.read(mine, holders)), rolelease.PrincipalDigest(ciphertoken.IdentityPrincipal(who)); got != want {
			t.Errorf("behind the cutoff the holder's person is %q, want that of %s, %q", got, who, want)
		}
	}
	f.register("ses_holder", "third")
	if got, want := person(f.read()), rolelease.PrincipalDigest(ciphertoken.IdentityPrincipal("third")); got != want {
		t.Errorf("before a stop the holder's person is %q, want %q", got, want)
	}
}

func TestASideNeedsTheKnownSessionsOnlyToRead(t *testing.T) {
	stream := "KV_" + bus.KnownSessionBucket
	for _, row := range []struct {
		name, state string
		want        rolemove.ReadState
		cause       string
	}{
		{"no store", "", rolemove.ReadMissing, stream},
		{"a store that cannot be opened", `{"state":{"last_seq":1}}`, rolemove.ReadUnknown, "open the registrations of the sessions: "},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := start(t)
			f.store(claimSubjects+reviewer.Key(), "", nil, []byte(`{"holder_session_id":"ses_holder"}`))
			made, err := f.js.StreamInfo(stream)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.js.DeleteStream(stream); err != nil {
				t.Fatal(err)
			}
			f.side = f.newSide()
			through := f.side.known.from.request
			if row.state != "" {
				f.side.known.from.request = func(context.Context, *nats.Msg) (*nats.Msg, error) { return answerWith(row.state) }
			}
			if read := f.readToItsEnd(); read.State != row.want || !strings.Contains(read.Cause, row.cause) {
				t.Errorf("the reading gives %d (%s), want %d and %q", read.State, read.Cause, row.want, row.cause)
			}
			f.side.known.from.request = through
			if _, err := f.js.AddStream(&made.Config); err != nil {
				t.Fatal(err)
			}
			f.register("ses_holder", "who")
			read := f.read()
			if len(read.Holders) != 1 || read.Holders[0].Lease.Holder.Principal != rolelease.PrincipalDigest(ciphertoken.IdentityPrincipal("who")) {
				t.Errorf("once the store is there the holders read as %+v, want one with its person", read.Holders)
			}
		})
	}
}

func answerWith(body string) (*nats.Msg, error) { return &nats.Msg{Data: []byte(body)}, nil }

const noMessageFound = `{"error":{"code":404,"err_code":10037,"description":"no message found"}}`

func (f *fixture) intercept(answer func(subject, question string) (*nats.Msg, error)) (lift func()) {
	through := f.side.request
	asked := func(ctx context.Context, message *nats.Msg) (*nats.Msg, error) {
		if said, err := answer(message.Subject, string(message.Data)); said != nil || err != nil {
			return said, err
		}
		return through(ctx, message)
	}
	f.side.request, f.side.log.from.request, f.side.claims.from.request = asked, asked, asked
	return func() {
		f.side.request, f.side.log.from.request, f.side.claims.from.request = through, through, through
	}
}

func (f *fixture) readSoon(after ...rolemove.OwnCutoff) rolemove.SideRead {
	ctx, cancel := context.WithTimeout(f.Context(), 200*time.Millisecond)
	defer cancel()
	return f.side.Read(ctx, rolemove.ReadRequest{Small: []string{reviewer.Key()}, After: after})
}

func (f *fixture) readToItsEnd() rolemove.SideRead {
	return f.side.Read(f.Context(), rolemove.ReadRequest{Small: []string{reviewer.Key()}})
}

func TestAFormerLeaderLeavesTheSideUnread(t *testing.T) {
	for _, row := range []struct{ name, stream string }{{"the holder records", "KV_" + bus.RoleClaimBucket}, {"the log", bus.Stream}} {
		t.Run(row.name, func(t *testing.T) {
			f := start(t)
			f.read()
			mine, holders := f.cut(logAt, 7, 0), f.cut(claimsAt, 7, 0)
			lift := f.intercept(func(subject, _ string) (*nats.Msg, error) {
				if subject == "$JS.API.STREAM.MSG.GET."+row.stream {
					return answerWith(noMessageFound)
				}
				return nil, nil
			})
			if read := f.readSoon(mine, holders); read.State != rolemove.ReadUnknown || read.Cause == "" {
				t.Errorf("the store without the cutoff gives %d (%s), want a side that is not read", read.State, read.Cause)
			}
			lift()
			f.read(mine, holders)
		})
	}
}

func TestWhatALeaderCountsAndCannotReadStopsTheMove(t *testing.T) {
	f := start(t)
	kept := f.keep(envelope("publish.a", "event-a"))
	lift := f.intercept(func(subject, question string) (*nats.Msg, error) {
		if subject == "$JS.API.STREAM.MSG.GET."+bus.Stream && question == fmt.Sprintf(`{"seq":%d}`, kept) {
			return answerWith(noMessageFound)
		}
		return nil, nil
	})
	read := f.read()
	if at := read.Positions[numberOf(reviewer)]; at.Read != 0 || at.Listed != 1 {
		t.Errorf("the position is %+v, want one message that the leader lists and the reading lacks", at)
	}
	if want := []rolemove.Gap{{Role: reviewer, Stream: bus.Stream, First: kept, Last: kept}}; !slices.Equal(read.Gaps, want) {
		t.Errorf("the gaps are %+v, want %+v, so that a person finds the message", read.Gaps, want)
	}
	lift()
	f.owes(f.read(), "publish.a")

	f.store(claimSubjects+planner.Key(), "", nil, []byte(`{"holder_session_id":"ses_a"}`))
	f.intercept(func(subject, _ string) (*nats.Msg, error) {
		if subject == "$JS.API.STREAM.MSG.GET.KV_"+bus.RoleClaimBucket {
			return answerWith(noMessageFound)
		}
		return nil, nil
	})
	if read := f.readToItsEnd(); read.State != rolemove.ReadUnknown || !strings.Contains(read.Cause, bus.RoleClaimBucket) {
		t.Errorf("a holder record that cannot be read gives %d (%s), want a side that is not read", read.State, read.Cause)
	}
}

func TestACutoffThatItsLeaderCannotReadLeavesTheSideUnread(t *testing.T) {
	for _, at := range []rolemove.Store{logAt, claimsAt} {
		t.Run(fmt.Sprint(at.Kind), func(t *testing.T) {
			f := start(t)
			f.store(claimSubjects+reviewer.Key(), "", nil, []byte(`{"holder_session_id":"ses_holder"}`))
			wrote := f.cut(at, 7, 0)
			stream := map[rolemove.StoreKind]string{rolemove.StoreLog: bus.Stream, rolemove.StoreClaims: "KV_" + bus.RoleClaimBucket}[at.Kind]
			lift := f.intercept(func(subject, question string) (*nats.Msg, error) {
				if subject == "$JS.API.STREAM.MSG.GET."+stream && strings.Contains(question, fmt.Sprintf(`"seq":%d`, wrote.Revision)) {
					return answerWith(noMessageFound)
				}
				return nil, nil
			})
			if read := f.readToItsEnd(); read.State != rolemove.ReadUnknown || !strings.Contains(read.Cause, "the leader of "+stream+" holds ") {
				t.Errorf("the reading is %d (%s), want a side that is not read", read.State, read.Cause)
			}
			lift()
			if got := f.read().Cutoffs; !slices.ContainsFunc(got, func(c rolemove.CutoffRead) bool {
				return c.Store == at && len(c.Values) == 1 && c.Values[0].Number == 7
			}) {
				t.Errorf("the cutoffs read as %+v once their leader answers again", got)
			}
		})
	}
}

func TestAnUnreadableMessageOfASessionIsNamed(t *testing.T) {
	f := start(t)
	deleted := f.forward("ses_gone", envelope("publish.a", "event-a"))
	broken := f.forward("ses_gone", envelope("publish.b", "event-b"))
	f.forward("ses_gone", envelope("publish.c", "event-c"))
	if err := f.js.DeleteMsg(bus.Stream, deleted); err != nil {
		t.Fatal(err)
	}
	f.intercept(func(subject, question string) (*nats.Msg, error) {
		if subject == "$JS.API.STREAM.MSG.GET."+bus.Stream && question == fmt.Sprintf(`{"seq":%d}`, broken) {
			return answerWith(noMessageFound)
		}
		return nil, nil
	})
	if read := f.readToItsEnd(); read.State != rolemove.ReadUnknown || !strings.Contains(read.Cause, contracts.LegacyAgentSubject("ses_gone")) || !strings.Contains(read.Cause, fmt.Sprintf("[%d]", broken)) {
		t.Errorf("the reading is %d: %s, want the subject and message %d alone", read.State, read.Cause, broken)
	}
	f.floors["ses_gone"] = broken
	f.owes(f.read(), "publish.c")
}

func TestOnlyWhatIsUnreadStaysInMemory(t *testing.T) {
	f := start(t)
	first := f.keep(envelope("publish.a", "event-a"))
	second := f.keep(envelope("publish.b", "event-b"))
	for i := range readChunk {
		if _, err := f.js.PublishAsync(contracts.LegacyAgentSubject("ses_other"), fmt.Appendf(nil, `{"event_id":"other-%d"}`, i)); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case <-f.js.PublishAsyncComplete():
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	f.mark(bus.KeptRoleCursor{Kept: first})
	mine := f.cut(logAt, 7, 0)
	f.mark(bus.KeptRoleCursor{Kept: second})
	texts := func() (held []uint64) {
		for _, m := range f.side.log.mail {
			if m.text != nil {
				held = append(held, m.seq)
			}
		}
		return held
	}
	f.owes(f.read())
	if held := texts(); len(held) != 0 {
		t.Errorf("the texts of %d stay, and each message is read", held)
	}
	read := f.read(mine)
	f.owes(read, "publish.b")
	if held := texts(); !slices.Equal(held, []uint64{second}) || !strings.Contains(string(read.Messages[0].Frame), "a text") {
		t.Errorf("the texts of %d stay and the message is %s, want that of %d and its text", held, read.Messages[0].Frame, second)
	}
}

func TestWhatBecomesOfAWrite(t *testing.T) {
	f := start(t)
	write := func(ctx context.Context) rolemove.WriteResult {
		return f.side.WriteCutoff(ctx, rolemove.CutoffWrite{Store: logAt, Number: 7})
	}
	for _, row := range []struct {
		name   string
		answer func() (*nats.Msg, error)
		want   rolemove.WriteResult
	}{
		{"no answer", func() (*nats.Msg, error) { return nil, context.DeadlineExceeded }, rolemove.WriteResult{State: rolemove.WriteUnknown}},
		{"busy", func() (*nats.Msg, error) {
			return answerWith(`{"error":{"code":400,"err_code":10164,"description":"wrong last sequence"}}`)
		}, rolemove.WriteResult{State: rolemove.WriteRefused, Failure: rolemove.FailureCutoffBusy}},
		{"moved", func() (*nats.Msg, error) {
			return answerWith(`{"error":{"code":400,"err_code":10071,"description":"wrong last sequence: 9"}}`)
		}, rolemove.WriteResult{State: rolemove.WriteRefused}},
		{"no stream", func() (*nats.Msg, error) { return nil, nats.ErrNoResponders }, rolemove.WriteResult{State: rolemove.WriteRefused}},
		{"no number", func() (*nats.Msg, error) { return answerWith(`{}`) }, rolemove.WriteResult{State: rolemove.WriteUnknown}},
	} {
		lift := f.intercept(func(string, string) (*nats.Msg, error) { return row.answer() })
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		got := write(ctx)
		cancel()
		lift()
		if got.Cause == "" {
			t.Errorf("%s: no cause is given", row.name)
		}
		if got.Cause = ""; got != row.want {
			t.Errorf("%s gives %+v, want %+v", row.name, got, row.want)
		}
	}
	elected := time.Now().Add(100 * time.Millisecond)
	lift := f.intercept(func(string, string) (*nats.Msg, error) {
		if time.Now().Before(elected) {
			return nil, nats.ErrNoResponders
		}
		return nil, nil
	})
	stored := write(t.Context())
	if stored.State != rolemove.WriteDone {
		t.Errorf("a write in an election gives %+v, want it stored by the next leader", stored)
	}
	lift()
	ended, end := context.WithCancel(t.Context())
	end()
	if got := write(ended); got.State != rolemove.WriteRefused {
		t.Errorf("a write that was never sent gives %+v", got)
	}
	large := rolemove.CopyWrite{Cutoff: f.cut(logAt, 7, stored.Revision), Message: rolemove.Message{
		Role: reviewer, Name: "name-large", StoredID: "large", First: noon, Record: rolelease.CopyRecord{Move: 7}, Frame: make([]byte, f.client.Connection().MaxPayload()+1),
	}}
	if got := f.side.WriteCopy(t.Context(), large); got.State != rolemove.WriteRefused || got.Cause == "" {
		t.Errorf("a copy that is larger than the server takes gives %+v, and it was never sent", got)
	}
	f.intercept(func(subject, _ string) (*nats.Msg, error) {
		t.Errorf("a call for the other side sends %s", subject)
		return nil, nil
	})
	if got := f.side.Delete(t.Context(), rolemove.MailDelete{}); got.State != rolemove.WriteRefused || got.Failure != rolemove.FailureWrongSide {
		t.Errorf("a deletion gives %+v", got)
	}
	if got := f.side.EndUnread(t.Context(), rolemove.Unreadable{}); got.State != rolemove.WriteRefused || got.Failure != rolemove.FailureWrongSide {
		t.Errorf("the end of an unreadable message gives %+v", got)
	}
}

func TestWhatASessionSees(t *testing.T) {
	t.Parallel()
	scope := func(broker bool) *session.KnownScope {
		return session.NewKnownScope("who", session.TokenProjects{Named: []string{"B", "A", "B", "C"}, Refused: []string{"C"}}).WithCredential(broker)
	}
	for _, row := range []struct {
		name      string
		record    session.KnownSession
		sees      rolelease.Visibility
		principal string
	}{
		{"a token", session.KnownSession{Principal: "who", PrincipalRecorded: true, Scope: scope(true)}, rolelease.Visibility{Known: true, Projects: []string{"A", "B"}}, "who"},
		{"no token", session.KnownSession{Principal: "who", PrincipalRecorded: true, Scope: scope(false)}, rolelease.Visibility{Known: true}, "who"},
		{"an older listener", session.KnownSession{Principal: "who", PrincipalRecorded: true, Scope: session.NewKnownScope("who", session.TokenProjects{})}, rolelease.Visibility{}, ""},
		{"no scope", session.KnownSession{Principal: "who", PrincipalRecorded: true}, rolelease.Visibility{}, ""},
	} {
		if got := registrationOf(row.record); !reflect.DeepEqual(got, registered{principal: rolelease.PrincipalDigest(row.principal), sees: row.sees}) {
			t.Errorf("%s: %+v", row.name, got)
		}
	}
}
