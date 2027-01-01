//go:build natslive

package notice

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/legionagents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/presence"
)

const (
	publicLane   = "notifications.legion.infra.wake"
	privateLane  = "private.SECRET.notifications.legion.wake"
	privateLanes = "private.*.notifications.legion.wake"
)

type liveSlice struct {
	*Projects
	mu                   sync.Mutex
	owed, done, accepted []string
	lists                []native.FanoutListID
	failed               []error
}

func (s *liveSlice) note(to *[]string, session string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	*to = append(*to, session)
}

func (s *liveSlice) End(_ context.Context, mailbox string) (string, error) { return mailbox, nil }

func (s *liveSlice) Unread(_ context.Context, mailbox string) (string, bool, error) {
	return mailbox, true, nil
}

func (s *liveSlice) PrivateProjects() ([]string, error) { return []string{"SECRET"}, nil }

func (s *liveSlice) WakeOwed(cause Copy) { s.note(&s.owed, cause.Session) }

func (s *liveSlice) WakeDone(cause Copy) { s.note(&s.done, cause.Session) }

func (s *liveSlice) ReadyAccepted(session string, list native.FanoutListID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.accepted, s.lists = append(s.accepted, session), append(s.lists, list)
}

func (s *liveSlice) Failed(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failed = append(s.failed, err)
}

func (s *liveSlice) read(of *[]string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Sorted(slices.Values(*of))
}

func (s *liveSlice) hasFailed(what string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.ContainsFunc(s.failed, func(err error) bool { return strings.Contains(err.Error(), what) })
}

type liveRig struct {
	cluster  *testnats.Cluster
	conn     *nats.Conn
	js       jetstream.JetStream
	leader   nats.JetStreamContext
	presence nats.KeyValue
	agents   nats.KeyValue
	stream   nats.StreamConfig
	slice    *liveSlice
}

func startLive(t *testing.T, subjects ...string) *liveRig {
	t.Helper()
	r := &liveRig{cluster: testnats.StartCluster(t, 3)}
	r.conn = testnats.Connect(t, r.cluster.URL())
	t.Cleanup(r.conn.Close)
	r.stream = nats.StreamConfig{Name: bus.Stream, Subjects: subjects, Replicas: 3, Duplicates: contracts.DeliveryDuplicateWindow}
	r.cluster.CreateStream(t, r.stream)
	r.presence = r.cluster.CreateKeyValue(t, r.conn, &nats.KeyValueConfig{Bucket: native.PresenceBucket, Replicas: 3})
	r.agents = r.cluster.CreateKeyValue(t, r.conn, &nats.KeyValueConfig{Bucket: bus.LegionAgentBucket, Replicas: 3})
	r.leader = r.cluster.JetStream(t)
	var err error
	if r.js, err = jetstream.New(r.conn, testnats.RequestTimeout(t)); err != nil {
		t.Fatal(err)
	}
	r.slice = &liveSlice{Projects: NewProjects(r.js)}
	return r
}

func (r *liveRig) registers(t *testing.T, session, project string) {
	t.Helper()
	entry, err := json.Marshal(legionagents.Entry{SessionID: session, LegionProject: project})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.agents.Put("session."+session, entry); err != nil {
		t.Fatal(err)
	}
}

func (r *liveRig) own(t *testing.T, js Publisher, border time.Time, clock *clocktest.Fake) *Notices {
	t.Helper()
	return New(js, Config{Presences: NewReader(r.js), Slice: r.slice, Border: border, Clock: clock})
}

func runUntilStopped(t *testing.T, n *Notices) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(testnats.Context(t))
	ended := make(chan error, 1)
	go func() { ended <- n.Run(ctx) }()
	stop = sync.OnceFunc(func() {
		cancel()
		if err := <-ended; !errors.Is(err, context.Canceled) {
			t.Errorf("Run ended with %v, want its context's end", err)
		}
	})
	t.Cleanup(stop)
	return stop
}

func (n *Notices) waitsWith(tasks int) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.schedule.queue) == tasks && n.schedule.queue[0].at.After(n.clock.Now())
}

func (r *liveRig) stored(t *testing.T, lane string) []contracts.Envelope {
	t.Helper()
	info, err := r.leader.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	var stored []contracts.Envelope
	for seq := info.State.FirstSeq; seq <= info.State.LastSeq; seq++ {
		message, err := r.leader.GetMsg(bus.Stream, seq)
		if err != nil {
			t.Fatal(err)
		}
		if message.Subject != lane {
			continue
		}
		var envelope contracts.Envelope
		if err := json.Unmarshal(message.Data, &envelope); err != nil {
			t.Fatal(err)
		}
		if err := envelope.Validate(); err != nil || envelope.Source != "envoy" || envelope.Topic != lane {
			t.Fatalf("envelope %+v on %s: %v", envelope, lane, err)
		}
		stored = append(stored, envelope)
	}
	return stored
}

func (r *liveRig) wantWake(t *testing.T, lane, session string, at time.Time) {
	t.Helper()
	stored := r.stored(t, lane)
	if len(stored) != 1 {
		t.Fatalf("%d messages on %s, want the one wake of %s", len(stored), lane, session)
	}
	var report wakeReport
	if err := json.Unmarshal([]byte(stored[0].Payload), &report); err != nil {
		t.Fatal(err)
	}
	if want := (wakeReport{Kind: "agent_message", Session: session, At: at.UnixMilli()}); report != want {
		t.Fatalf("on %s: %+v, want %+v", lane, report, want)
	}
}

func TestLiveAbsentSessionsAreWokenOnTheirProjectsLanesAlone(t *testing.T) {
	r := startLive(t, "notifications.>")
	r.registers(t, "ses_absent", "infra")
	r.registers(t, "ses_private", "secret")
	ctx := testnats.Context(t)
	if _, err := presence.Write(ctx, r.conn, "ses_live", native.Presence{SessionID: "ses_live", ClientInstanceID: "4f1c2b7e-8a7f-4b63-9f0b-0d2f5c1f7a10"}); err != nil {
		t.Fatal(err)
	}
	clock := clocktest.New(testwait.Now().Add(-time.Hour).Truncate(time.Millisecond))

	former := r.own(t, r.js, time.Time{}, clock)
	former.Copied(Copy{Session: "ses_absent", LogID: "log", LogSeq: 1})
	stopFormer := runUntilStopped(t, former)
	stopFormer()

	n := r.own(t, r.js, time.Time{}, clock)
	n.TakeUp(Copy{Session: "ses_absent", LogID: "log", LogSeq: 1})
	n.Copied(Copy{Session: "ses_private", LogID: "log", LogSeq: 2})
	n.Copied(Copy{Session: "ses_live", LogID: "log", LogSeq: 3})
	n.Copied(Copy{Session: "no.session.id", LogID: "log", LogSeq: 4})
	runUntilStopped(t, n)
	clock.Advance(firstLook)
	testwait.Eventually(t, "the looks without a record of the presences' writer", func() bool { return n.waitsWith(4) })
	if owed := r.slice.read(&r.slice.owed); len(owed) != 0 {
		t.Fatalf("woke %q though the presences are not known", owed)
	}

	record, err := native.EncodeReadServiceRecord(native.ReadServiceRecord{Since: testwait.Now().Add(-2 * time.Hour), Previous: testwait.Now().Add(-30 * time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.presence.Put(native.ReadServiceKey, record); err != nil {
		t.Fatal(err)
	}
	clock.Advance(lookAgain)
	testwait.Eventually(t, "one wake accepted, the private one refused and one look failed", func() bool {
		return n.waitsWith(5) && len(r.slice.read(&r.slice.done)) > 0 &&
			r.slice.hasFailed("send wake of ses_private") && r.slice.hasFailed("look at no.session.id")
	})
	r.wantWake(t, bus.LegionWakeTopic, "ses_absent", clock.Now())
	r.wantWake(t, publicLane, "ses_absent", clock.Now())
	if done := r.slice.read(&r.slice.done); !slices.Equal(done, []string{"ses_absent"}) {
		t.Fatalf("done %q, want ses_absent alone while the wake of ses_private is refused", done)
	}

	r.stream.Subjects = append(r.stream.Subjects, privateLanes)
	if _, err := r.leader.UpdateStream(&r.stream); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the refused wake to be accepted", func() bool {
		if len(r.slice.read(&r.slice.done)) == 2 {
			return true
		}
		if n.waitsWith(5) {
			clock.Advance(retryAfter)
		}
		return false
	})
	if owed, done := r.slice.read(&r.slice.owed), r.slice.read(&r.slice.done); !slices.Equal(owed, []string{"ses_absent", "ses_private"}) || !slices.Equal(done, owed) {
		t.Fatalf("owed %q and done %q, want each absent session once", owed, done)
	}
	if stored := r.stored(t, privateLane); len(stored) != 1 || !strings.Contains(stored[0].Payload, `"ses_private"`) {
		t.Fatalf("%+v on the private lane, want the one wake of ses_private", stored)
	}
	for _, lane := range []string{bus.LegionWakeTopic, publicLane} {
		if stored := r.stored(t, lane); len(stored) != 1 {
			t.Fatalf("%d messages on %s, want the one of ses_absent", len(stored), lane)
		}
	}
}

func TestTheWritersRecordIsReadAgainWhereOneReadMissesIt(t *testing.T) {
	r := startLive(t, "notifications.>")
	want := native.ReadServiceRecord{Since: testwait.Now().Add(-2 * time.Hour).Truncate(time.Second), Previous: testwait.Now().Truncate(time.Second)}
	record, err := native.EncodeReadServiceRecord(want)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.presence.Put(native.ReadServiceKey, record); err != nil {
		t.Fatal(err)
	}
	conn, missed := r.js.Conn(), 0
	relay, err := conn.Subscribe("missed.>", func(m *nats.Msg) {
		api := "$JS.API" + strings.TrimPrefix(m.Subject, "missed")
		if missed == 0 && strings.HasPrefix(api, "$JS.API.STREAM.MSG.GET.") {
			missed++
			_ = m.Respond([]byte(`{"type":"io.nats.jetstream.api.v1.stream_msg_get_response","error":{"code":404,"err_code":10037,"description":"no message found"}}`))
			return
		}
		if answer, err := conn.Request(api, m.Data, 10*time.Second); err == nil {
			_ = m.Respond(answer.Data)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = relay.Unsubscribe() })
	js, err := jetstream.NewWithAPIPrefix(conn, "missed")
	if err != nil {
		t.Fatal(err)
	}
	got, err := NewReader(js).ReadService(testnats.Context(t))
	if err != nil || missed != 1 || !got.Since.Equal(want.Since) || !got.Previous.Equal(want.Previous) {
		t.Fatalf("after %d reads that missed it, the writer's record is %+v (%v), want %+v", missed, got, err, want)
	}
}

func TestTheProjectOfASessionIsReadFromLegionsAgentRegistry(t *testing.T) {
	r := startLive(t, "notifications.>")
	r.registers(t, "ses_agent", "infra")
	r.registers(t, "ses_deleted", "infra")
	if err := r.agents.Delete("session.ses_deleted"); err != nil {
		t.Fatal(err)
	}
	for session, broken := range map[string]string{
		"ses_no_json":    "not an entry",
		"ses_no_project": `{"session_id":"ses_no_project"}`,
		"ses_other":      `{"session_id":"ses_agent","legion_project":"infra"}`,
	} {
		if _, err := r.agents.Put("session."+session, []byte(broken)); err != nil {
			t.Fatal(err)
		}
	}
	wants := func(session, want string, isRead bool) {
		t.Helper()
		if project, err := r.slice.Project(testnats.Context(t), session); project != want || (err == nil) != isRead {
			t.Errorf("the project of %s is %q (%v), want %q and a read that succeeds: %t", session, project, err, want, isRead)
		}
	}
	wants("ses_agent", "infra", true)
	wants("ses_without_an_entry", "", true)
	wants("ses_deleted", "", true)
	wants("ses_no_json", "", false)
	wants("ses_no_project", "", false)
	wants("ses_other", "", false)
	if err := r.leader.DeleteKeyValue(bus.LegionAgentBucket); err != nil {
		t.Fatal(err)
	}
	wants("ses_agent", "", false)
	wants("ses_without_an_entry", "", false)
}

type lostAnswer struct {
	Publisher
	once sync.Once
}

func (l *lostAnswer) PublishMsg(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	ack, err := l.Publisher.PublishMsg(ctx, msg, opts...)
	l.once.Do(func() { ack, err = nil, context.DeadlineExceeded })
	return ack, err
}

func (r *liveRig) logged(t *testing.T) *nats.RawStreamMsg {
	t.Helper()
	ack, err := r.leader.Publish("notifications.test.log", []byte("mail"))
	if err != nil {
		t.Fatal(err)
	}
	stored, err := r.leader.GetMsg(bus.Stream, ack.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	return stored
}

func TestLiveReadyWaitsForAMessageStoredAtTheBorder(t *testing.T) {
	r := startLive(t, "notifications.>", privateLanes)
	r.registers(t, "ses_private", "secret")
	list := r.logged(t)
	border := list.Time.Add(time.Nanosecond)
	clock := clocktest.New(border.Add(time.Hour))

	former := r.own(t, r.js, border, clock)
	row := native.FanoutRow{LogID: "log", ReadyOwed: former.OweReady("ses_private", native.FanoutListID{LogSeq: list.Sequence, WriteID: strings.Repeat("ab", 16)})}
	raw, err := row.Encode()
	if err != nil {
		t.Fatal(err)
	}
	stopFormer := runUntilStopped(t, former)
	former.Passed(list.Sequence, list.Time.UnixNano())
	former.Copied(Copy{Session: "ses_private", LogID: "log", LogSeq: list.Sequence})
	clock.AwaitArmedAt(t, "the look at the ordinary copy", clock.Now().Add(firstLook))
	stopFormer()
	if stored := r.stored(t, privateLane); len(stored) != 0 {
		t.Fatalf("%+v before a message at the border passed, want nothing", stored)
	}

	if row, err = native.DecodeFanoutRow(raw); err != nil || row.ReadyOwed == nil {
		t.Fatalf("the row %s owes no ready: %v", raw, err)
	}
	n := r.own(t, &lostAnswer{Publisher: r.js}, border, clock)
	n.Passed(list.Sequence, list.Time.UnixNano())
	n.OweReady("ses_private", *row.ReadyOwed)
	runUntilStopped(t, n)
	atBorder := r.logged(t)
	n.Passed(atBorder.Sequence, atBorder.Time.UnixNano())
	testwait.Eventually(t, "the next try of the unanswered notice", func() bool { return n.waitsWith(1) })
	if accepted := r.slice.read(&r.slice.accepted); len(accepted) != 0 {
		t.Fatalf("the row of %q may lose its notice before an answer came", accepted)
	}
	clock.Advance(retryAfter)
	testwait.Eventually(t, "the notice to be accepted", func() bool { return len(r.slice.read(&r.slice.accepted)) > 0 })
	if !slices.Equal(r.slice.lists, []native.FanoutListID{*row.ReadyOwed}) {
		t.Fatalf("accepted %+v, want what the row owes, %+v", r.slice.lists, *row.ReadyOwed)
	}
	stored := r.stored(t, privateLane)
	if len(stored) != 1 {
		t.Fatalf("%d notices on the private lane, want one", len(stored))
	}
	report, err := listenerwire.DecodeDeliveryReady(stored[0].Payload)
	if want := (listenerwire.DeliveryReady{Kind: listenerwire.DeliveryReadyKind, At: clock.Now().Add(-retryAfter).UnixMilli(), Path: listenerwire.DeliveryReadyPathNew, Session: "ses_private"}); err != nil || report != want {
		t.Fatalf("notice %+v, %v, want %+v", report, err, want)
	}
	if stored := r.stored(t, publicLane); len(stored) != 0 {
		t.Fatalf("%+v on the public lane of a private project, want nothing", stored)
	}
}
