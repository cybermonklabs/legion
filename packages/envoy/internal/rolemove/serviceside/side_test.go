package serviceside

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/rolemailbox/jsstore"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/rolemove/atleader"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

var (
	reviewer = rolelease.Role{Project: "ACME", Name: "reviewer"}
	planner  = rolelease.Role{Project: "ACME", Name: "planner"}
	number   = topology.RoleMailStreamOf(reviewer.Project, reviewer.Name)
	mailAt   = rolemove.Store{Kind: rolemove.StoreMailbox, Number: uint8(number)}
	leasesAt = rolemove.Store{Kind: rolemove.StoreLeases}
	noon     = time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	moved    = rolelease.CopyRecord{
		Origin: "notifications.role.ACME.reviewer", Digest: strings.Repeat("ab", 32), Mentions: rolelease.Mentions{Projects: []string{"ACME"}, Placed: true},
		From: rolelease.Sender{Kind: rolelease.CallerSession, Session: "ses_sender"}, NoticeTo: "notifications.envoy.notice.ACME.ses_sender",
		NoticeID: strings.Repeat("1", 32), NoticeEventID: strings.Repeat("2", 32), Move: 7,
	}
)

type leaderFault func(ask atleader.Request, ctx context.Context, message *nats.Msg) (*nats.Msg, error)

type fixture struct {
	*testing.T
	conn   *nats.Conn
	js     nats.JetStreamContext
	side   *Side
	fault  atomic.Pointer[leaderFault]
	public rolelease.Answer
}

func start(t *testing.T) *fixture {
	t.Helper()
	t.Parallel()
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{T: t, conn: conn, js: js, public: rolelease.Yes}
	f.stream(nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.agent.*", "notifications.envoy.notice.*.*", "notifications.envoy.kept.>"}})
	for n := range topology.RoleMailStreams {
		metadata := n.Metadata()
		metadata[bus.StreamIDMetadataKey] = n.Name() + "-identity"
		f.stream(nats.StreamConfig{
			Name: n.Name(), Subjects: []string{n.Prefix() + ">"}, Discard: nats.DiscardNew, MaxMsgsPerSubject: 1, DiscardNewPerSubject: true, MaxBytes: 64 << 20, Metadata: metadata,
		})
	}
	for bucket, keeps := range map[string]uint8{bus.RoleLeasesBucket: 3, bus.RoleOutcomesBucket: 1, bus.RoleGroupsBucket: 3, bus.RoleGroupsCopyBucket: 3} {
		if _, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, History: keeps}); err != nil {
			t.Fatal(err)
		}
	}
	f.side = f.newSide("dispatch-test")
	return f
}

func (f *fixture) stream(config nats.StreamConfig) {
	f.Helper()
	if _, err := f.js.AddStream(&config); err != nil {
		f.Fatal(err)
	}
}

func (f *fixture) newSide(dispatch string) *Side {
	f.Helper()
	ask := atleader.On(f.conn)
	side, err := newSide(func(ctx context.Context, message *nats.Msg) (*nats.Msg, error) {
		if fault := f.fault.Load(); fault != nil {
			return (*fault)(ask, ctx, message)
		}
		return ask(ctx, message)
	}, ask, rolemove.SideOptions{
		Group: contracts.CutoffSmall, Dispatch: dispatch, Now: func() time.Time { return noon }, Private: f.private,
	})
	if err != nil {
		f.Fatal(err)
	}
	return side
}

func (f *fixture) private(context.Context) ([]string, error) {
	switch f.public {
	case rolelease.Yes:
		return nil, nil
	case rolelease.No:
		return []string{reviewer.Project}, nil
	}
	return nil, errors.New("no answer")
}

func (f *fixture) store(subject string, header nats.Header, body []byte) uint64 {
	f.Helper()
	ack, err := f.js.PublishMsg(&nats.Msg{Subject: subject, Header: header, Data: body})
	if err != nil {
		f.Fatalf("store on %s: %v", subject, err)
	}
	return ack.Sequence
}

func (f *fixture) ask(after ...rolemove.OwnCutoff) rolemove.ReadRequest {
	return rolemove.ReadRequest{Small: []string{reviewer.Key()}, After: after}
}

func (f *fixture) read(after ...rolemove.OwnCutoff) rolemove.SideRead {
	f.Helper()
	read := f.side.Read(f.Context(), f.ask(after...))
	if read.State != rolemove.ReadFound {
		f.Fatalf("the reading is %d: %s", read.State, read.Cause)
	}
	return read
}

func (f *fixture) unread(what string, state rolemove.ReadState, cause string, after ...rolemove.OwnCutoff) {
	f.Helper()
	ctx, cancel := context.WithTimeout(f.Context(), time.Second)
	defer cancel()
	if read := f.side.Read(ctx, f.ask(after...)); read.State != state || !strings.Contains(read.Cause, cause) || read.Messages != nil {
		f.Fatalf("%s: the reading is %d with the cause %q, want %d and %q", what, read.State, read.Cause, state, cause)
	}
}

func (f *fixture) done(what string, wrote rolemove.WriteResult) uint64 {
	f.Helper()
	if wrote.State != rolemove.WriteDone {
		f.Fatalf("%s is not done: %+v", what, wrote)
	}
	return wrote.Revision
}

func (f *fixture) refused(what string, wrote rolemove.WriteResult, failure rolemove.WriteFailure, cause string) {
	f.Helper()
	if wrote.State != rolemove.WriteRefused || wrote.Failure != failure || !strings.Contains(wrote.Cause, cause) {
		f.Fatalf("%s: %+v, want a refusal %q with the cause %q", what, wrote, failure, cause)
	}
}

func (f *fixture) cut(at rolemove.Store, number, over uint64) rolemove.OwnCutoff {
	f.Helper()
	return rolemove.OwnCutoff{Store: at, Number: number, Revision: f.done(
		fmt.Sprintf("the cutoff %d in %s", number, at), f.side.WriteCutoff(f.Context(), rolemove.CutoffWrite{Store: at, Number: number, Over: over}))}
}

func text(key string) []byte {
	body, err := json.Marshal(contracts.Envelope{
		EventID: "event-" + key, Source: "agent", SourceEventID: "source-" + key, SourceSession: "ses_sender", Topic: contracts.RoleTopicPrefix + reviewer.Key(), DedupeKey: key,
		IssuedAt: noon.UnixMilli(), PayloadSummary: "a summary", Payload: "a text", TraceID: "trace",
	})
	if err != nil {
		panic(err)
	}
	return body
}

func nameOf(id string) string { return rolelease.CopyID(moved.From, id, reviewer) }

func copyOf(id string) rolemove.Message {
	return rolemove.Message{Role: reviewer, ID: id, Name: nameOf(id), First: noon.Add(-time.Hour), Record: moved, StoredID: "copy-" + id, Frame: text(id)}
}

func (f *fixture) copies(cutoff rolemove.OwnCutoff, names ...string) {
	f.Helper()
	for _, id := range names {
		f.done("the copy "+id, f.side.WriteCopy(f.Context(), rolemove.CopyWrite{Cutoff: cutoff, Message: copyOf(id)}))
	}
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

func leaseFor(session string) rolelease.Lease {
	return rolelease.Lease{Role: reviewer, Epoch: 9, Holder: &rolelease.Holder{Session: session, Process: "process", ClaimedAt: noon}}
}

func (f *fixture) lease(l rolelease.Lease) uint64 {
	f.Helper()
	value, err := rolelease.EncodeLease(l)
	if err != nil {
		f.Fatal(err)
	}
	return f.store(leaseSubjects+l.Role.Key(), nil, value)
}

func TestACutoffGoesOverTheLastValueAlone(t *testing.T) {
	f := start(t)
	for _, at := range []rolemove.Store{mailAt, leasesAt} {
		empty := f.cut(at, 0, 0)
		f.refused("a cutoff over none", f.side.WriteCutoff(t.Context(), rolemove.CutoffWrite{Store: at, Number: 7}), "", "wrong last sequence")
		own := f.cut(at, 8, empty.Revision)
		read := f.read(own)
		for _, cutoff := range read.Cutoffs {
			var numbers []uint64
			for _, value := range cutoff.Values {
				numbers = append(numbers, value.Number)
				if value.Foreign || value.Revision == 0 || value.At.IsZero() {
					t.Errorf("a value in %s is %+v", cutoff.Store, value)
				}
			}
			if want := []uint64{0, 8}; cutoff.Store == at && !slices.Equal(numbers, want) {
				t.Errorf("%s holds the cutoffs %d, want %d", at, numbers, want)
			}
		}
	}
	read := f.read()
	if got := read.Cutoffs[len(read.Cutoffs)-1]; got.Store != leasesAt || got.Keeps != 3 || len(read.Cutoffs) != int(topology.RoleMailStreams)+1 {
		t.Errorf("the last of %d cutoffs is %+v", len(read.Cutoffs), got)
	}
	f.refused("a cutoff of the log", f.side.WriteCutoff(t.Context(), rolemove.CutoffWrite{Store: rolemove.Store{Kind: rolemove.StoreLog}, Number: 7}), rolemove.FailureWrongSide, "")
}

func TestAValueThatNoMoverWroteIsForeign(t *testing.T) {
	f := start(t)
	f.store(contracts.RoleMailboxCutoffSubject(uint64(number), contracts.CutoffSmall, uint64(number), 5), nil, contracts.CutoffValue(5))
	f.store(leaseSubjects+contracts.CutoffKey(contracts.CutoffSmall), nil, []byte(`{"type":"io.nats.jetstream.api.v1.stream_info_response"}`))
	for _, cutoff := range f.read().Cutoffs {
		for _, value := range cutoff.Values {
			if !value.Foreign || value.Number != 0 {
				t.Errorf("a value of nobody's in %s is %+v", cutoff.Store, value)
			}
		}
	}
}

func TestAWriteAfterTheNextCutoffIsRefused(t *testing.T) {
	f := start(t)
	mail, leases := f.cut(mailAt, 7, 0), f.cut(leasesAt, 7, 0)
	f.copies(mail, "in-time")
	holder := rolemove.HolderWrite{Cutoff: leases, Holder: rolemove.Holder{Lease: leaseFor("ses_holder")}}
	f.done("the holder", f.side.WriteHolder(t.Context(), holder))
	f.cut(mailAt, 8, mail.Revision)
	f.cut(leasesAt, 8, leases.Revision)
	f.refused("a late copy", f.side.WriteCopy(t.Context(), rolemove.CopyWrite{Cutoff: mail, Message: copyOf("late")}), "", "wrong last sequence")
	f.refused("a late holder", f.side.WriteHolder(t.Context(), holder), "", "wrong last sequence")
	f.owes(f.read(), "in-time")
}

func TestAWriteNamesTheCutoffOfItsOwnStore(t *testing.T) {
	f := start(t)
	mail, leases := f.cut(mailAt, 7, 0), f.cut(leasesAt, 7, 0)
	other := mail
	other.Store.Number = (other.Store.Number + 1) % uint8(topology.RoleMailStreams)
	for what, cutoff := range map[string]rolemove.OwnCutoff{"another stream's": other, "the leases'": leases, "none": {Store: mailAt}} {
		f.refused("a copy with "+what, f.side.WriteCopy(t.Context(), rolemove.CopyWrite{Cutoff: cutoff, Message: copyOf("a")}), "", "no cutoff of its own")
	}
	f.refused("a holder with the mail's", f.side.WriteHolder(t.Context(), rolemove.HolderWrite{Cutoff: mail, Holder: rolemove.Holder{Lease: leaseFor("ses_a")}}), "", "no cutoff of its own")
	for what, change := range map[string]func(*rolemove.Message){
		"no id": func(m *rolemove.Message) { m.ID = "" }, "no name": func(m *rolemove.Message) { m.Name = "" }, "no move": func(m *rolemove.Message) { m.Record.Move = 0 }, "no first time": func(m *rolemove.Message) { m.First = time.Time{} },
	} {
		m := copyOf("a")
		change(&m)
		f.refused("a copy with "+what, f.side.WriteCopy(t.Context(), rolemove.CopyWrite{Cutoff: mail, Message: m}), "", "the copy needs the name")
	}
	for _, id := range []string{"", "a.b", "*", "a b"} {
		m := copyOf("a")
		m.StoredID = id
		f.refused("a copy under "+id, f.side.WriteCopy(t.Context(), rolemove.CopyWrite{Cutoff: mail, Message: m}), "", "is no id of a copy")
	}
	f.owes(f.read())
}

func TestACopyComesBackAsItWentIn(t *testing.T) {
	f := start(t)
	cutoff := f.cut(mailAt, 7, 0)
	for i, id := range []string{"publish.b", "a key with\r\na line", "c"} {
		m := copyOf(id)
		m.StoredID, m.First = fmt.Sprintf("copy%d", i), noon.Add(-time.Duration(i)*time.Minute)
		if i == 2 {
			m.Frame = []byte("no envelope")
		}
		f.done("the copy", f.side.WriteCopy(t.Context(), rolemove.CopyWrite{Cutoff: cutoff, Message: m}))
	}
	read := f.read(cutoff)
	f.owes(read, "c", "a key with\r\na line", "publish.b")
	for i, m := range read.Messages {
		if want := noon.Add(-time.Duration(2-i) * time.Minute); !m.First.Equal(want) {
			t.Errorf("message %q was first stored at %s, want %s", m.ID, m.First, want)
		}
		if !reflect.DeepEqual(m.Record, moved) || m.Name != nameOf(m.ID) || m.Role != reviewer || m.Store != mailAt || m.Mailbox != number.Name()+"-identity" || m.Sequence == 0 || m.At.IsZero() {
			t.Errorf("the message came back as %+v", m)
		}
	}
	if got := string(read.Messages[0].Frame); got != "no envelope" {
		t.Errorf("the text came back as %q", got)
	}
}

// TestTheServiceAndTheMoverReadEachOthersCopies stores one message as the role service does and one as the mover does.
func TestTheServiceAndTheMoverReadEachOthersCopies(t *testing.T) {
	f := start(t)
	box := jsstore.New(f.conn)
	by := rolelease.Caller{Kind: rolelease.CallerSession, Session: "ses_sender"}
	sent, err := roleservice.CopyOf(by, roleservice.SendRequest{
		Role: reviewer.Name, Project: reviewer.Project, ID: "sent", Origin: "notifications.role.ACME.reviewer", Envelope: text("sent"),
	}, func(string) rolelease.Answer { return rolelease.Yes })
	if err != nil {
		t.Fatal(err)
	}
	if err := box.Put(t.Context(), reviewer.Mailbox()+"."+string(sent.ID), sent.Meta, sent.Body, rolemailbox.Cutoff{Group: contracts.CutoffSmall}); err != nil {
		t.Fatal(err)
	}
	f.copies(f.cut(mailAt, 7, 0), "moved")
	read := f.read()
	f.owes(read, "moved", "sent")
	m := read.Messages[1]
	if named := rolelease.CopyID(m.Record.From, m.ID, m.Role); m.StoredID != named || m.Record.Move != 0 {
		t.Errorf("the send is stored as %s with the move %d, and its sender and id name %s", m.StoredID, m.Record.Move, named)
	}
	subjects, err := box.Subjects(t.Context(), rolemailbox.Name(reviewer.Mailbox()))
	if err != nil || len(subjects) != 2 {
		t.Fatalf("the service lists %q: %v", subjects, err)
	}
	cutoff, err := box.Cutoff(t.Context(), rolemailbox.Name(reviewer.Mailbox()), contracts.CutoffSmall)
	if err != nil || cutoff.Number != 7 {
		t.Errorf("the service reads the cutoff %+v: %v", cutoff, err)
	}
}

func TestACopyIsDeletedOnceAndASecondTimeWithoutHarm(t *testing.T) {
	f := start(t)
	old := f.cut(mailAt, 7, 0)
	f.copies(old, "a", "b")
	f.cut(mailAt, 8, old.Revision)
	subject := number.Prefix() + reviewer.Key() + ".copy-a"
	for range 2 {
		f.done("the deletion", f.side.Delete(t.Context(), rolemove.MailDelete{Store: mailAt, Subject: subject}))
	}
	f.owes(f.read(), "b")
	f.done("the deletion of an older cutoff", f.side.Delete(t.Context(), rolemove.MailDelete{
		Store: mailAt, Subject: contracts.RoleMailboxCutoffSubject(uint64(number), contracts.CutoffSmall, uint64(number), 7),
	}))
	if values := f.read().Cutoffs[number].Values; len(values) != 1 || values[0].Number != 8 {
		t.Errorf("the cutoffs are %+v, want the one with the number 8", values)
	}
	for _, other := range []string{number.Prefix() + reviewer.Key() + ".*", number.Prefix() + ">", number.HoldBarrier(), "notifications.agent.ses_a", ""} {
		f.refused("the deletion of "+other, f.side.Delete(t.Context(), rolemove.MailDelete{Store: mailAt, Subject: other}), "", "no copy and no cutoff")
	}
	f.refused("the deletion of a lease", f.side.Delete(t.Context(), rolemove.MailDelete{Store: leasesAt, Subject: leaseSubjects + "a"}), rolemove.FailureWrongSide, "")
	f.owes(f.read(), "b")
}

func TestOnlyWhatBelongsToTheGroupIsRead(t *testing.T) {
	f := start(t)
	f.copies(f.cut(mailAt, 7, 0), "ours")
	m := copyOf("theirs")
	m.Role = planner
	at := topology.RoleMailStreamOf(planner.Project, planner.Name)
	rest := f.newSide("dispatch-test")
	rest.group = contracts.CutoffRest
	theirs := rolemove.Store{Kind: rolemove.StoreMailbox, Number: uint8(at)}
	revision := f.done("the other cutoff", rest.WriteCutoff(t.Context(), rolemove.CutoffWrite{Store: theirs, Number: 3}))
	f.done("the other copy", rest.WriteCopy(t.Context(), rolemove.CopyWrite{Cutoff: rolemove.OwnCutoff{Store: theirs, Number: 3, Revision: revision}, Message: m}))
	f.store(number.Prefix()+reviewer.Key()+".foreign", nil, []byte("a text of the server"))
	f.store(number.HoldBarrier(), nil, nil)
	f.store(leaseSubjects+"hold.barrier", nil, nil)
	f.lease(leaseFor("ses_holder"))
	other := leaseFor("ses_other")
	other.Role = planner
	f.lease(other)

	read := f.read()
	f.owes(read, "ours")
	if len(read.Holders) != 1 || read.Holders[0].Lease.Holder.Session != "ses_holder" {
		t.Errorf("the holders are %+v", read.Holders)
	}
	if p := read.Positions[number]; p.Read != 1 || p.Listed != 1 {
		t.Errorf("the position is %+v", p)
	}
	if read := rest.Read(t.Context(), f.ask()); !slices.Equal(ids(read), []string{"theirs"}) || len(read.Holders) != 1 {
		t.Errorf("the other group has %q and the holders %+v: %s", ids(read), read.Holders, read.Cause)
	}
}

func TestALeaseIsReadAsTheServiceReadsIt(t *testing.T) {
	f := start(t)
	f.lease(leaseFor("ses_holder"))
	f.store(leaseSubjects+reviewer.Key(), nil, []byte("an answer of the server"))
	if holders := f.read().Holders; len(holders) != 1 || holders[0].Lease.Holder.Session != "ses_holder" {
		t.Errorf("behind a spoiled value the holders are %+v", holders)
	}
	f.store(leaseSubjects+reviewer.Key(), nil, []byte("another"))
	f.store(leaseSubjects+reviewer.Key(), nil, []byte("a third"))
	f.unread("a lease without a good value", rolemove.ReadUnknown, "spoiled")
	released := rolelease.Lease{Role: reviewer, Epoch: 9, ReleasedAt: noon}
	f.lease(released)
	if holders := f.read().Holders; len(holders) != 1 || !reflect.DeepEqual(holders[0].Lease.Epoch, released.Epoch) || holders[0].Lease.Holder != nil {
		t.Errorf("after a release the holders are %+v", holders)
	}
	f.store(leaseSubjects+reviewer.Key(), nats.Header{"KV-Operation": {"DEL"}}, nil)
	if holders := f.read().Holders; len(holders) != 0 {
		t.Errorf("after a deletion the holders are %+v", holders)
	}
}

func TestAHolderComesBackAsItWentIn(t *testing.T) {
	f := start(t)
	cutoff := f.cut(leasesAt, 7, 0)
	held := leaseFor("ses_holder")
	held.Holder.Principal, held.Holder.HandedBackAt = "person@example.com", noon.Add(time.Minute)
	held.Holder.Sees = rolelease.Visibility{Known: true, Projects: []string{"ACME"}}
	for _, lease := range []rolelease.Lease{held, {Role: reviewer, Epoch: 9, ReleasedAt: noon}} {
		f.done("the holder", f.side.WriteHolder(t.Context(), rolemove.HolderWrite{Cutoff: cutoff, Holder: rolemove.Holder{Lease: lease}}))
		if read := f.read(cutoff); len(read.Holders) != 1 || !reflect.DeepEqual(read.Holders[0].Lease, lease) {
			t.Errorf("the holders are %+v, want %+v", read.Holders, lease)
		}
	}
	f.refused("a lease without a holder or a release", f.side.WriteHolder(t.Context(), rolemove.HolderWrite{
		Cutoff: cutoff, Holder: rolemove.Holder{Lease: rolelease.Lease{Role: reviewer, Epoch: 9}},
	}), "", "")
}

func noMessageFound() *nats.Msg {
	return &nats.Msg{Data: []byte(`{"error":{"code":404,"err_code":10037,"description":"no message found"}}`)}
}

// TestAReadingWaitsForTheCutoffsThatItIsAskedFor has a former leader that has not heard of the mover's last writes.
func TestAReadingWaitsForTheCutoffsThatItIsAskedFor(t *testing.T) {
	for name, at := range map[string]rolemove.Store{"mail": mailAt, "leases": leasesAt} {
		t.Run(name, func(t *testing.T) {
			f := start(t)
			own := f.cut(at, 7, 0)
			f.copies(f.cut(mailAt, 8, map[rolemove.Store]uint64{mailAt: own.Revision}[at]), "a")
			own.Revision = map[rolemove.Store]uint64{mailAt: own.Revision + 1, leasesAt: own.Revision}[at]
			asks := "$JS.API.STREAM.MSG.GET." + map[rolemove.Store]string{mailAt: number.Name(), leasesAt: "KV_" + bus.RoleLeasesBucket}[at]
			var former atomic.Int64
			former.Store(1 << 30)
			var fault leaderFault = func(ask atleader.Request, ctx context.Context, message *nats.Msg) (*nats.Msg, error) {
				if message.Subject == asks && former.Add(-1) >= 0 {
					return noMessageFound(), nil
				}
				return ask(ctx, message)
			}
			f.fault.Store(&fault)
			f.unread("before the leader shows the cutoff", rolemove.ReadUnknown, "shows nothing of a cutoff", own)
			former.Store(40)
			f.owes(f.read(own), "a")
		})
	}
}

func (f *fixture) hides(subject string) {
	var fault leaderFault = func(ask atleader.Request, ctx context.Context, message *nats.Msg) (*nats.Msg, error) {
		var question struct {
			Last string `json:"last_by_subj"`
			Next string `json:"next_by_subj"`
			Seq  uint64 `json:"seq"`
		}
		if !strings.Contains(message.Subject, "MSG.GET") || json.Unmarshal(message.Data, &question) != nil {
			return ask(ctx, message)
		}
		if question.Last == subject {
			return noMessageFound(), nil
		}
		for {
			reply, err := ask(ctx, message)
			var said struct {
				Message struct {
					Subject string `json:"subject"`
					Seq     uint64 `json:"seq"`
				} `json:"message"`
			}
			if err != nil || json.Unmarshal(reply.Data, &said) != nil || said.Message.Subject != subject {
				return reply, err
			}
			body, _ := json.Marshal(map[string]any{"seq": said.Message.Seq + 1, "next_by_subj": question.Next})
			message = &nats.Msg{Subject: message.Subject, Data: body}
		}
	}
	f.fault.Store(&fault)
}

func (f *fixture) noteOutcome(id string, o rolelease.Outcome) uint64 {
	f.Helper()
	value, err := rolelease.EncodeOutcome(o)
	if err != nil {
		f.Fatal(err)
	}
	return f.store(outcomeSubjects+id, nil, value)
}

func stored(key string) rolelease.Outcome {
	sent := moved.Sent(key, "")
	return rolelease.Outcome{Answer: rolelease.SendAnswer{Result: rolelease.SendStored, EventID: "event-" + key}, Mailbox: number.Name() + "-identity", Sent: &sent}
}

func TestACopyThatNobodyCanReadIsNamed(t *testing.T) {
	f := start(t)
	f.copies(f.cut(mailAt, 7, 0), "a", "b")
	f.noteOutcome("copy-b", stored("b"))
	f.hides(number.Prefix() + reviewer.Key() + ".copy-b")
	read := f.read()
	f.owes(read, "a")
	want := []rolemove.Unreadable{{
		Role: reviewer, StoredID: "copy-b", ID: "b", From: "ses_sender", Store: mailAt, Sequence: 1, Subject: number.Prefix() + reviewer.Key() + ".copy-b",
	}}
	if !reflect.DeepEqual(read.Unreadable, want) {
		t.Errorf("unreadable are %+v, want %+v", read.Unreadable, want)
	}
	if p := read.Positions[number]; p.Listed != 2 || p.Read != 1 {
		t.Errorf("the position is %+v", p)
	}
	f.refused("the deletion of a copy that the server cannot open", f.side.Delete(t.Context(), rolemove.MailDelete{Store: mailAt, Subject: "x"}), "", "no copy")
}

func TestAStoreWhoseListAndCountDifferIsUnread(t *testing.T) {
	f := start(t)
	f.copies(f.cut(mailAt, 7, 0), "a")
	var fault leaderFault = func(ask atleader.Request, ctx context.Context, message *nats.Msg) (*nats.Msg, error) {
		reply, err := ask(ctx, message)
		if err != nil || message.Subject != "$JS.API.STREAM.INFO."+number.Name() {
			return reply, err
		}
		var said map[string]any
		if err := json.Unmarshal(reply.Data, &said); err != nil {
			return nil, err
		}
		state := said["state"].(map[string]any)
		state["messages"] = state["messages"].(float64) + 1
		body, err := json.Marshal(said)
		return &nats.Msg{Data: body}, err
	}
	f.fault.Store(&fault)
	f.unread("one message more than the list", rolemove.ReadUnknown, "counts 3 messages, and its list has 2")
	f.fault.Store(nil)
	f.owes(f.read(), "a")
}

func TestAStoreThatIsNotThereIsMissing(t *testing.T) {
	f := start(t)
	if err := f.js.DeleteStream(number.Name()); err != nil {
		t.Fatal(err)
	}
	f.unread("no stream of role mail", rolemove.ReadMissing, number.Name())
}

func TestAMessageOfDispatchNeedsItsName(t *testing.T) {
	f := start(t)
	m := copyOf("item")
	m.Record.From, m.Record.NoticeTo = rolelease.Sender{Kind: rolelease.CallerDispatch, Principal: "dispatch-test"}, "notifications.envoy.kept.expired."+reviewer.Key()
	f.done("the copy", f.side.WriteCopy(t.Context(), rolemove.CopyWrite{Cutoff: f.cut(mailAt, 7, 0), Message: m}))
	f.owes(f.read(), "item")
	f.side = f.newSide("")
	f.unread("a stack without Dispatch", rolemove.ReadUnknown, "ENVOY_DISPATCH_IDENTITY")
}

func (f *fixture) letters(subject string) (letters []contracts.Envelope) {
	f.Helper()
	info, err := f.js.StreamInfo(bus.Stream)
	if err != nil {
		f.Fatal(err)
	}
	for seq := info.State.FirstSeq; seq > 0 && seq <= info.State.LastSeq; seq++ {
		m, err := f.js.GetMsg(bus.Stream, seq)
		if err != nil {
			f.Fatal(err)
		}
		var letter contracts.Envelope
		if err := json.Unmarshal(m.Data, &letter); err != nil {
			f.Fatal(err)
		}
		if m.Subject == subject {
			letters = append(letters, letter)
		}
	}
	return letters
}

func (f *fixture) logged() uint64 {
	f.Helper()
	info, err := f.js.StreamInfo(bus.Stream)
	if err != nil {
		f.Fatal(err)
	}
	return info.State.Msgs
}

func (f *fixture) unreadable(id string) rolemove.Unreadable {
	f.Helper()
	f.copies(f.cut(mailAt, 7, 0), id)
	f.hides(number.Prefix() + reviewer.Key() + ".copy-" + id)
	read := f.read()
	if len(read.Unreadable) != 1 {
		f.Fatalf("unreadable are %+v", read.Unreadable)
	}
	return read.Unreadable[0]
}

func TestTheEndOfAnUnreadableCopyIsWrittenAndTold(t *testing.T) {
	for _, row := range []struct {
		name, holders string
		public        rolelease.Answer
	}{
		{"public", "notifications.agent.ses_holder", rolelease.Yes},
		{"private", "notifications.envoy.notice.ACME.ses_holder", rolelease.No},
		{"unknown", "notifications.envoy.notice.ACME.ses_holder", rolelease.Unknown},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := start(t)
			f.public = row.public
			f.lease(leaseFor("ses_former"))
			f.lease(leaseFor("ses_holder"))
			f.noteOutcome("copy-a", stored("a"))
			gone := f.unreadable("a")
			f.done("the end", f.side.EndUnread(t.Context(), gone))

			if letters := f.letters(moved.NoticeTo); len(letters) != 1 || !strings.Contains(letters[0].Payload, "No server can read") || letters[0].EventID != moved.NoticeEventID || strings.Contains(letters[0].Payload, "72 hours") {
				t.Errorf("the sender reads %+v", letters)
			}
			if letters := f.letters(row.holders); len(letters) != 1 || !strings.Contains(letters[0].Payload, reviewer.Key()) || strings.Contains(letters[0].Payload, "ses_sender") {
				t.Errorf("the holder reads %+v", letters)
			}
			read := f.read()
			if len(read.Unreadable) != 1 || !read.Unreadable[0].Ended {
				t.Fatalf("after the end unreadable are %+v", read.Unreadable)
			}
			f.done("the end again", f.side.EndUnread(t.Context(), gone))
			if told := f.logged(); told != 2 {
				t.Errorf("the log has %d letters, want 2", told)
			}
			noted, err := f.side.outcome(t.Context(), "copy-a")
			if err != nil || noted.outcome.Ended != rolelease.EndExpired || noted.outcome.Answer.EventID != "event-a" || noted.outcome.EndFor(number.Name()+"-identity", 4) != rolelease.CopyAgain {
				t.Errorf("the outcome is %+v: %v", noted.outcome, err)
			}
		})
	}
}

func TestAnEndThatStandsStays(t *testing.T) {
	f := start(t)
	f.lease(leaseFor("ses_holder"))
	ended := stored("a")
	ended.Ended, ended.Sequence, ended.EndedAt = rolelease.EndConfirmed, 2, noon
	revision := f.noteOutcome("copy-a", ended)
	gone := f.unreadable("a")
	if !gone.Ended {
		t.Errorf("the copy is %+v", gone)
	}
	if wrote := f.side.EndUnread(t.Context(), gone); wrote.State != rolemove.WriteDone || wrote.Revision != revision {
		t.Errorf("the end is %+v, want the one at %d", wrote, revision)
	}
	if told := f.logged(); told != 0 {
		t.Errorf("%d people hear of an end that stood already", told)
	}
}

func TestAnEndLosesAgainstAnOutcomeThatChanges(t *testing.T) {
	f := start(t)
	f.noteOutcome("copy-a", stored("a"))
	gone := f.unreadable("a")
	hides := *f.fault.Load()
	var fault leaderFault = func(ask atleader.Request, ctx context.Context, message *nats.Msg) (*nats.Msg, error) {
		if message.Subject == outcomeSubjects+"copy-a" {
			ended := stored("a")
			ended.Ended, ended.Sequence, ended.EndedAt = rolelease.EndConfirmed, 2, noon
			f.noteOutcome("copy-a", ended)
		}
		return hides(ask, ctx, message)
	}
	f.fault.Store(&fault)
	f.refused("the second end", f.side.EndUnread(t.Context(), gone), "", "wrong last sequence")
	if noted, err := f.side.outcome(t.Context(), "copy-a"); err != nil || noted.outcome.Ended != rolelease.EndConfirmed {
		t.Errorf("the outcome is %+v: %v", noted.outcome, err)
	}
}

func TestAnEndWithoutAnOutcomeAndAHolderTellsNobody(t *testing.T) {
	f := start(t)
	gone := f.unreadable("a")
	if gone.ID != "" || gone.From != "" {
		t.Errorf("without an outcome the copy names %+v", gone)
	}
	f.done("the end", f.side.EndUnread(t.Context(), gone))
	if told := f.logged(); told != 0 {
		t.Errorf("%d people are told", told)
	}
	if read := f.read(); !read.Unreadable[0].Ended {
		t.Errorf("the end is not noted: %+v", read.Unreadable)
	}
}

func TestAnEndThatIsNotToldIsNotWritten(t *testing.T) {
	f := start(t)
	f.noteOutcome("copy-a", stored("a"))
	gone := f.unreadable("a")
	if err := f.js.DeleteStream(bus.Stream); err != nil {
		t.Fatal(err)
	}
	f.refused("an end without a log", f.side.EndUnread(t.Context(), gone), "", "is not told")
	if read := f.read(); read.Unreadable[0].Ended {
		t.Error("the end is noted, and its sender never hears of it")
	}
}

func TestTheSideRefusesWhatLiesInTheLog(t *testing.T) {
	f := start(t)
	f.refused("a notice", f.side.WriteNotice(t.Context(), rolemove.NoticeWrite{}), rolemove.FailureWrongSide, "")
	f.refused("a lane", f.side.MarkLane(t.Context(), rolemove.LaneWrite{}), rolemove.FailureWrongSide, "")
	f.unread("a cutoff of the log", rolemove.ReadUnknown, "does not have", rolemove.OwnCutoff{Store: rolemove.Store{Kind: rolemove.StoreLog}, Revision: 1})
}

func TestTheConnectionsAreReachedAtTheStart(t *testing.T) {
	f := start(t)
	options := rolemove.SideOptions{Group: contracts.CutoffSmall, Private: func(context.Context) ([]string, error) { return nil, nil }, Now: time.Now}
	side, err := New(t.Context(), f.conn, f.conn, options)
	if err != nil {
		t.Fatal(err)
	}
	if read := side.Read(t.Context(), f.ask()); read.State != rolemove.ReadFound {
		t.Errorf("the reading is %+v", read)
	}
	gone, err := nats.Connect(f.conn.ConnectedUrl())
	if err != nil {
		t.Fatal(err)
	}
	gone.Close()
	if _, err := New(t.Context(), gone, f.conn, options); err == nil {
		t.Error("the stores are not connected, and that is no error")
	}
	if _, err := New(t.Context(), f.conn, gone, options); err == nil {
		t.Error("the log is not connected, and that is no error")
	}
	if _, err := NewNotes(t.Context(), gone); err == nil {
		t.Error("the groups' records are not connected, and that is no error")
	}
}

func TestTheOptionsAreWhole(t *testing.T) {
	t.Parallel()
	whole := rolemove.SideOptions{Group: contracts.CutoffRest, Private: func(context.Context) ([]string, error) { return nil, nil }, Now: time.Now}
	if _, err := newSide(nil, nil, whole); err != nil {
		t.Errorf("without Dispatch: %v", err)
	}
	for what, change := range map[string]func(*rolemove.SideOptions){
		"group": func(o *rolemove.SideOptions) { o.Group = "" }, "public": func(o *rolemove.SideOptions) { o.Private = nil }, "now": func(o *rolemove.SideOptions) { o.Now = nil },
	} {
		options := whole
		change(&options)
		if _, err := newSide(nil, nil, options); err == nil {
			t.Errorf("no %s is no error", what)
		}
	}
}
