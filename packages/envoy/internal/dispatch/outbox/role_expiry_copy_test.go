package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/roleresolution"
	"github.com/sjawhar/envoy/testnatsstream"
)

func TestANoticeThatNamesNoCopyOfItsEventIsPassedOver(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "expiry-notice-copy"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	first := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	second := rig.routedEvent(t, "T-2", role, model.Actor{Kind: "user", ID: "alice"})
	outbox := holding(t, rig.deps())
	outbox.scan(ctx, unfenced{})
	firstCopy, secondCopy := newestCopyOf(t, rig, role, first.ID), newestCopyOf(t, rig, role, second.ID)
	published, err := rig.client.NextStoredMessage(ctx, "notifications.dispatch.>", 1)
	if err != nil {
		t.Fatalf("read the issue topic message the scan published: %v", err)
	}
	undecodable, err := rig.client.JS().Publish(envoybustest.KeptRoleSubject(role), []byte("{not an envelope"))
	if err != nil {
		t.Fatalf("store a message no read can decode on role %s's kept lane: %v", role, err)
	}
	removed, err := rig.client.JS().Publish(envoybustest.KeptExpiredSubject("expiry-notice-elsewhere"), []byte("removed below"))
	if err != nil {
		t.Fatalf("store the message the test removes: %v", err)
	}
	if err := rig.client.JS().DeleteMsg(testnatsstream.NotificationsStream, removed.Sequence); err != nil {
		t.Fatalf("remove the message at %d: %v", removed.Sequence, err)
	}

	for _, forged := range []struct {
		what     string
		sequence uint64
	}{
		{"another event's copy", secondCopy.Sequence},
		{"a message no read can decode", undecodable.Sequence},
		{"a message of another subject", published.Sequence},
		{"a sequence no message stands at", removed.Sequence},
	} {
		notice := expiryNoticeOf(t, role, firstCopy)
		notice.Sequence = forged.sequence
		data, err := json.Marshal(notice)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rig.client.JS().Publish(bus.KeptNoticeExpiredSubject(role), data, natsgo.MsgId("forged: "+forged.what)); err != nil {
			t.Fatalf("store the notice naming %s: %v", forged.what, err)
		}
	}
	info, err := rig.client.JS().StreamInfo(testnatsstream.NotificationsStream)
	if err != nil {
		t.Fatalf("read the stream's last sequence: %v", err)
	}
	early := expiryNoticeOf(t, role, firstCopy)
	early.Sequence = info.State.LastSeq + 1000
	data, err := json.Marshal(early)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.client.JS().Publish(bus.KeptNoticeExpiredSubject(role), data, natsgo.MsgId("forged: a sequence the stream never stored")); err != nil {
		t.Fatalf("store the notice naming a sequence the stream never stored: %v", err)
	}
	expire(t, rig.client, role, secondCopy)
	last, err := lastKeptNotice(ctx, rig.client, bus.KeptNoticeExpiredSubject(role))
	if err != nil {
		t.Fatalf("read the last notice back: %v", err)
	}

	outbox.passKeptExpiries(ctx, unfenced{})

	if rows := expiryRows(t, rig.database, first.ID, role); len(rows) != 0 {
		t.Fatalf("the outbox recorded %+v for event %d, whose copy no notice named, want nothing", rows, first.ID)
	}
	if rows := expiryRows(t, rig.database, second.ID, role); len(rows) != 1 || rows[0].outcome == nil || *rows[0].outcome != expiryKept {
		t.Fatalf("the outbox recorded %+v for event %d, want its one real notice kept again", rows, second.ID)
	}
	if cursor := keptNoticesAckedTo(t, rig.client, last.Sequence); cursor != last.Sequence {
		t.Fatalf("Dispatch's durable acknowledged the notices through %d, want it at the last notice's sequence %d", cursor, last.Sequence)
	}
	if lane := keptLane(t, rig.client, role); len(lane) != 4 {
		t.Fatalf("role %s's kept lane holds %d messages, want the scan's two copies, the one the test stored and the second event's keep again", role, len(lane))
	}
}

func TestANoticeOfACopyTheStreamNoLongerHoldsKeepsItsEventAgain(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "expiry-copy-retention"
	outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
	event := expiredOnce(t, rig, outbox, role)
	notice, err := lastKeptNotice(ctx, rig.client, bus.KeptNoticeExpiredSubject(role))
	if err != nil {
		t.Fatalf("read the notice back: %v", err)
	}
	info, err := rig.client.JS().StreamInfo(testnatsstream.NotificationsStream)
	if err != nil {
		t.Fatalf("read the stream's last sequence: %v", err)
	}
	if err := rig.client.JS().PurgeStream(testnatsstream.NotificationsStream, &natsgo.StreamPurgeRequest{Sequence: info.State.LastSeq + 1}); err != nil {
		t.Fatalf("purge the stream through its last sequence %d, the copy the notice at %d names among them: %v", info.State.LastSeq, notice.Sequence, err)
	}
	if lane := keptLane(t, rig.client, role); len(lane) != 0 {
		t.Fatalf("role %s's kept lane holds %d copies after the purge, want none", role, len(lane))
	}

	outbox.passKeptExpiries(ctx, unfenced{})

	rows := expiryRows(t, rig.database, event.ID, role)
	if len(rows) != 1 || rows[0].outcome == nil || *rows[0].outcome != expiryKept {
		t.Fatalf("event %d's expiries are %+v, want its one row settled kept", event.ID, rows)
	}
	key := fmt.Sprintf("dispatch-%d", event.ID)
	if lane := keptLane(t, rig.client, role); len(lane) != 1 || lane[0].MsgID != envoybustest.KeptAttemptMsgID(key, role, 2) {
		t.Fatalf("role %s's kept lane holds %d copies (last id %q), want the event's second keep alone", role, len(lane), lastMsgID(lane))
	}
	if comments := undeliveredRecords(t, rig.database, "T-1"); len(comments) != 0 {
		t.Fatalf("T-1 holds the undelivered comments %+v, want none of an event kept again", comments)
	}
}

func TestAnExpiredCopyOfAnEventWithAnUnreadablePayloadIsKeptAgain(t *testing.T) {
	for _, written := range []struct {
		name   string
		marked bool
	}{
		{"a marked event", true},
		{"an event with no mark", false},
	} {
		t.Run(written.name, func(t *testing.T) {
			ctx := context.Background()
			rig := newRoleRig(t)
			if !written.marked {
				rig.broker.LeaveRecipients()
			}
			const role = "expiry-copy-unreadable"
			rig.silent(t, contracts.RoleTopicPrefix+role)
			event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
			outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
			outbox.scan(ctx, unfenced{})
			kept := keptLane(t, rig.client, role)
			if len(kept) != 1 {
				t.Fatalf("role %s's kept lane holds %d copies of the event that goes to it, want one", role, len(kept))
			}
			makePayloadUnreadable(t, rig.database, event.ID)
			expire(t, rig.client, role, kept[0])

			outbox.passKeptExpiries(ctx, unfenced{})

			if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 1 || rows[0].outcome == nil || *rows[0].outcome != expiryKept {
				t.Fatalf("event %d's expiries are %+v, want its one row settled kept", event.ID, rows)
			}
			key := fmt.Sprintf("dispatch-%d", event.ID)
			if lane := keptLane(t, rig.client, role); len(lane) != 2 || lane[1].MsgID != envoybustest.KeptAttemptMsgID(key, role, 2) {
				t.Fatalf("role %s's kept lane holds %d copies (last id %q), want the scan's and the event's second keep", role, len(lane), lastMsgID(lane))
			}
		})
	}
}

func TestAnExpiredCopyWhoseSequenceHoldsAnotherCopyKeepsItsOwnEventAgain(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "expiry-copy-replaced"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	first := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	second := rig.routedEvent(t, "T-2", role, model.Actor{Kind: "user", ID: "alice"})
	outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
	outbox.scan(ctx, unfenced{})
	firstCopy, secondCopy := newestCopyOf(t, rig, role, first.ID), newestCopyOf(t, rig, role, second.ID)
	if _, err := rig.database.Pool.Exec(ctx, `
		insert into outbox_role_copy_expiries (event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at)
		values ($1, $2, 1, $3, $4, now() - interval '1 hour', now())
	`, first.ID, role, int64(secondCopy.Sequence), envelopeOf(t, firstCopy).DedupeKey); err != nil {
		t.Fatalf("record event %d's expiry at the second copy's sequence: %v", first.ID, err)
	}

	outbox.passKeptExpiries(ctx, unfenced{})

	if rows := expiryRows(t, rig.database, first.ID, role); len(rows) != 1 || rows[0].outcome == nil || *rows[0].outcome != expiryKept {
		t.Fatalf("event %d's expiries are %+v, want its one row settled kept", first.ID, rows)
	}
	if comments := undeliveredRecords(t, rig.database, "T-1"); len(comments) != 0 {
		t.Fatalf("T-1 holds the undelivered comments %+v, want none of an event kept again", comments)
	}
	if lane := keptLane(t, rig.client, role); len(lane) != 3 || envelopeOf(t, lane[2]).SourceEventID != fmt.Sprint(first.ID) {
		t.Fatalf("role %s's kept lane holds %d copies (last id %q), want the scan's two and event %d's second keep", role, len(lane), lastMsgID(lane), first.ID)
	}
	if rows := expiryRows(t, rig.database, second.ID, role); len(rows) != 0 {
		t.Fatalf("the outbox recorded %+v for event %d, want nothing", rows, second.ID)
	}
}

type noIdentity struct{ KeptLaneReader }

func (noIdentity) StreamEnd(context.Context) (string, uint64, uint64, time.Time, error) {
	return "", 0, 0, time.Time{}, envoybustest.ErrNoStreamID
}

func TestAStreamWithNoIdentityHasNoNoticeRead(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "expiry-no-identity"
	deps := rig.deps()
	deps.KeptLanes = noIdentity{rig.client}
	blind := holding(t, deps)
	event := expiredOnce(t, rig, blind, role)

	if _, failed := blind.passKeptExpiries(ctx, unfenced{}); !failed {
		t.Fatal("the pass over a stream with no identity did not report failed")
	}
	if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 0 {
		t.Fatalf("the outbox recorded %+v from a stream with no identity, want nothing", rows)
	}
	if acked := keptNoticesAcked(t, rig.client); acked != 0 {
		t.Fatalf("Dispatch's durable acknowledged the notices through %d after the pass over a stream with no identity, want none", acked)
	}

	seeing := holding(t, rig.deps())
	seeing.passKeptExpiries(ctx, unfenced{})
	if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 1 || rows[0].outcome == nil || *rows[0].outcome != expiryKept {
		t.Fatalf("event %d's expiries are %+v once the reader answers the identity, want its notice recorded and kept again", event.ID, rows)
	}
}

type uncreatableDurable struct{ KeptLaneReader }

func (uncreatableDurable) TakeKeptNotices(context.Context, int) ([]bus.CIMessage, error) {
	return nil, natsgo.ErrNoResponders
}

func (uncreatableDurable) EnsureKeptNoticesDurable(context.Context) error {
	return fmt.Errorf("%w: %w", bus.ErrKeptNoticesDurableUncreatable, natsgo.ErrNoResponders)
}

type lockedLog struct {
	mu   sync.Mutex
	text strings.Builder
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

// TestAMissingDurableDispatchCannotCreateIsReportedOnceNamingTheTopologyJob takes the kept notices
// three times while Dispatch's durable is missing and its create gets no answer, as under the
// containment layout, where the stream is in STORE and only the topology Job makes the durable.
// Each pass fails, and one ERROR line, the first, names the topology Job: the outbox does not
// retry in silence and does not repeat the report on every pass. It does not run in parallel, since
// it reads the process's default logger.
func TestAMissingDurableDispatchCannotCreateIsReportedOnceNamingTheTopologyJob(t *testing.T) {
	logs := &lockedLog{}
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })
	rig := newRoleRig(t)
	deps := rig.deps()
	deps.KeptLanes = uncreatableDurable{rig.client}
	blind := holding(t, deps)
	for pass := range 3 {
		if _, failed := blind.takeKeptNotices(context.Background(), unfenced{}); !failed {
			t.Fatalf("take %d of the kept notices while Dispatch's durable is missing and cannot be created did not report failed", pass+1)
		}
	}
	if reports := strings.Count(logs.String(), "run the topology Job"); reports != 1 {
		t.Fatalf("three takes while Dispatch's durable is missing and cannot be created logged %d lines naming the topology Job, want one:\n%s", reports, logs.String())
	}
}

func lanesReadThrough(t *testing.T, rig *roleRig) (*envoybustest.UnreadableReads, Deps) {
	t.Helper()
	reads := envoybustest.StartUnreadableReads(t, rig.url)
	client, err := envoybustest.Connect([]string{reads.URL()}, envoybustest.WithLogger(envoybustest.Logger(t)))
	if err != nil {
		t.Fatalf("connect the outbox's lane reader through the relay: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
	deps := rig.deps()
	deps.KeptLanes = client
	return reads, deps
}

func TestANoticeWhoseCopyTheServerCannotReadIsReadAgain(t *testing.T) {
	for _, lane := range []struct {
		name    string
		keepFor time.Duration
	}{
		{"a default post's copy", 0},
		{"a timed post's copy", 2 * time.Hour},
	} {
		t.Run(lane.name, func(t *testing.T) {
			ctx := context.Background()
			rig := newRoleRig(t)
			const role = "expiry-copy-unreadable"
			seedIssue(t, rig.database, "T-1", nil)
			post := seedRolePost(t, rig.database, listenerwire.DispatchPostComment, role)
			kept := keepDeliveryFor(t, rig, role, post, lane.keepFor)
			keepDeliveryFor(t, rig, role, seedRolePost(t, rig.database, listenerwire.DispatchPostComment, role), lane.keepFor)
			carried := roleAttempt{
				attempt: 1, delivery: "aside", session: sqlNull, envelope: envelopeOf(t, kept).EventID,
				state: model.DeliveryStateQueued, failure: sqlNull,
			}
			seedRoleAttempts(t, rig.database, post, role, carried)
			reads, deps := lanesReadThrough(t, rig)
			outbox := holding(t, rig.withIssueMessages(t, deps))
			subscription, unsubscribe := rig.broker.Subscribe()
			defer unsubscribe()
			expire(t, rig.client, role, kept)
			notice := lastNotice(t, rig, bus.KeptNoticeExpiredSubject(role))

			reads.FailAt(kept.Sequence, -1)
			if _, failed := outbox.passKeptExpiries(ctx, unfenced{}); !failed {
				t.Fatal("the pass over a notice whose copy the server cannot read did not report failed")
			}
			checkKeptDeliverySettled(t, rig, subscription, post, role, []roleAttempt{carried}, nil)
			if acked := keptNoticesAcked(t, rig.client); acked != 0 {
				t.Fatalf("Dispatch's durable acknowledged the notices through %d, want the notice at %d left to the next pass", acked, notice)
			}

			reads.Heal()
			passExpiries(t, outbox)
			checkKeptDeliverySettled(t, rig, subscription, post, role, []roleAttempt{expiredAttempt(carried)}, []roleAttempt{carried})
			if acked := keptNoticesAckedTo(t, rig.client, notice); acked != notice {
				t.Fatalf("Dispatch's durable acknowledged the notices through %d once the server reads the copy, want it at the notice's sequence %d", acked, notice)
			}
		})
	}
}

func newRoleRigOfItsOwnServer(t *testing.T) (*testnats.Server, *roleRig) {
	t.Helper()
	server, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	client, err := envoybustest.Connect([]string{url}, envoybustest.WithLogger(envoybustest.Logger(t)))
	if err != nil {
		t.Fatalf("connect the outbox's client: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
	conn := testnats.Connect(t, url, func(options *natsgo.Options) error {
		options.AllowReconnect, options.MaxReconnect, options.ReconnectWait = true, -1, 10*time.Millisecond
		return nil
	})
	return server, newRoleRigOn(t, url, client, conn)
}

func (r *roleRig) flipStored(t *testing.T, server *testnats.Server, body []byte) {
	t.Helper()
	previous := r.client.Connection()
	before, own := previous.Stats().Reconnects, r.conn.Stats().Reconnects
	server.FlipStored(t, testnatsstream.NotificationsStream, body)
	testwait.Until(t, "the outbox's client to connect to the server that started again", func() (uint64, bool) {
		connected, reconnects := r.client.ConnectedConn(), previous.Stats().Reconnects
		return reconnects, connected != nil && connected.IsConnected() && (connected != previous || reconnects > before)
	})
	testwait.Until(t, "the rig's own connection to come back", func() (uint64, bool) {
		reconnects := r.conn.Stats().Reconnects
		return reconnects, reconnects > own && r.conn.IsConnected()
	})
}

func TestAnExpiredCopyTheServerCannotReadKeepsItsEventAgain(t *testing.T) {
	ctx := context.Background()
	server, rig := newRoleRigOfItsOwnServer(t)
	const role = "expiry-owed-unreadable"
	outbox := holding(t, rig.deps())
	event := expiredOnce(t, rig, outbox, role)
	kept := newestCopyOf(t, rig, role, event.ID)
	if _, failed := outbox.takeKeptNotices(ctx, unfenced{}); failed {
		t.Fatal("the take of the notice of a copy that is whole failed")
	}

	rig.flipStored(t, server, kept.Data)
	outbox.passKeptExpiries(ctx, unfenced{})
	if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 1 || rows[0].outcome == nil || *rows[0].outcome != expiryKept {
		t.Fatalf("event %d's expiries are %+v while the server cannot read its expired copy, want its one row settled kept", event.ID, rows)
	}
}

func TestANoticeIsTakenWhereNoMessageUpToItsCopyReads(t *testing.T) {
	server, rig := newRoleRigOfItsOwnServer(t)
	const role = "expiry-damaged-oldest"
	publish := func(body string) uint64 {
		t.Helper()
		ack, err := rig.client.JS().Publish(envoybustest.KeptRoleSubject(role), []byte(body), natsgo.Context(testwait.Context(t)))
		if err != nil {
			t.Fatalf("store %s: %v", body, err)
		}
		return ack.Sequence
	}
	const damaged = `{"is":"the oldest message"}`
	oldest, left, _ := publish(damaged), publish(`{"is":"the copy that left"}`), publish("{}")
	rig.flipStored(t, server, []byte(damaged))
	if err := rig.client.JS().DeleteMsg(testnatsstream.NotificationsStream, left, natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("remove the message at %d: %v", left, err)
	}
	for _, row := range []struct {
		name     string
		sequence uint64
		unread   error
	}{
		{name: "the copy left after the damaged oldest message", sequence: left},
		{name: "the copy is the damaged oldest message", sequence: oldest, unread: envoybustest.ErrUnreadableSubject},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			notice := envoybustest.KeptCopyExpiry{Role: role, SourceEventID: "1", DedupeKey: "dispatch-1", EventID: "dispatch-1", Sequence: row.sequence}
			if reason, err := noticedCopy(ctx, rig.client, notice); reason != "" || err != nil {
				t.Errorf("the notice of the copy at %d is refused %q, %v; want it taken", row.sequence, reason, err)
			}
			held, err := laneCopyAt(ctx, rig.client, role, row.sequence, envoybustest.KeptCopyOutbox, "1", "dispatch-1")
			if held.state != laneCopyNone || !errors.Is(err, row.unread) {
				t.Errorf("the read of the copy at %d answered state %d, %v; want none, with %v", row.sequence, held.state, err, row.unread)
			}
		})
	}
}

func TestALookupOfAnExpiredCopyNeverSearchesTheStream(t *testing.T) {
	rig := newRoleRig(t)
	const role = "expiry-copy-nowhere"
	reads, deps := lanesReadThrough(t, rig)
	publish := func(subject string) uint64 {
		t.Helper()
		ack, err := rig.client.JS().Publish(subject, []byte("{}"), natsgo.Context(testwait.Context(t)))
		if err != nil {
			t.Fatalf("store a message on %s: %v", subject, err)
		}
		return ack.Sequence
	}
	const elsewhere = "notifications.dispatch.issue.TT.T-1.message.created"
	aged := publish(elsewhere)
	other := publish(elsewhere)
	hole := publish(elsewhere)
	publish(elsewhere)
	if err := rig.client.JS().DeleteMsg(testnatsstream.NotificationsStream, hole, natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("remove the message at %d: %v", hole, err)
	}
	if err := rig.client.JS().PurgeStream(testnatsstream.NotificationsStream, &natsgo.StreamPurgeRequest{Sequence: other}, natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("drop the messages below %d: %v", other, err)
	}

	look := func(what string, sequence uint64, accepted bool) {
		t.Helper()
		notice := envoybustest.KeptCopyExpiry{Role: role, SourceEventID: "1", DedupeKey: "dispatch-1", EventID: "dispatch-1", Sequence: sequence}
		reason, err := noticedCopy(testwait.Context(t), deps.KeptLanes, notice)
		if err != nil || (reason == "") != accepted {
			t.Fatalf("a notice that names %s is judged %q, %v; want it accepted %t", what, reason, err, accepted)
		}
	}
	for _, laneHolds := range []string{"nothing", "a later copy"} {
		if laneHolds != "nothing" {
			publish(envoybustest.KeptRoleSubject(role))
			publish(envoybustest.KeptRoleForSubject(2*time.Hour, role))
		}
		look("a sequence below the stream's first", aged, true)
		look("a message of another subject", other, false)
		look("a sequence no message stands at", hole, false)
	}
	reads.RequireNoSearch(t)
}

// TestExpiryNoticeRefusalJudgesWhatTheOutboxChecksBeforeItsTransaction holds ExpiryNoticeRefusal
// to the checks the expiry pass makes before its transaction, on notices of the kept notices stream.
// It passes over the notice of a copy Dispatch kept for a time of its own (keep_for,
// bus.KeptCopyDispatchKept), which is neither an outbox event's copy nor a delivery's, a notice no
// read decodes, one whose role is no role name, one stored on another role's expiry subject, one
// naming a sequence the notification stream never stored, and one whose role's lane holds another
// copy at the sequence it names. It answers "" for a delivery's notice and an outbox copy's that
// name their copies, though the transaction passes over the first when the store holds no delivery
// of its post and the second when its event was never routed to the role.
func TestExpiryNoticeRefusalJudgesWhatTheOutboxChecksBeforeItsTransaction(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	lastOn := func(t *testing.T, subject string) envoybustest.StoredMessage {
		t.Helper()
		stored, err := lastKeptNotice(ctx, rig.client, subject)
		if err != nil {
			t.Fatalf("read the last kept notice on %s back: %v", subject, err)
		}
		return stored
	}
	missingPost := func() listenerwire.DispatchPost {
		return listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: uuid.NewString()}
	}
	outboxCopy := func(t *testing.T, role string) envoybustest.StoredMessage {
		t.Helper()
		item := contracts.MessageEnvelope(contracts.Message{Source: "dispatch", Text: "An event's copy."}, contracts.RoleTopicPrefix+role, "dispatch-4242")
		item.SourceEventID = "4242"
		return keepCopy(t, rig, role, item)
	}
	publishNotice := func(t *testing.T, notice envoybustest.KeptCopyExpiry) envoybustest.StoredMessage {
		t.Helper()
		if err := rig.client.PublishKeptCopyExpiry(ctx, notice); err != nil {
			t.Fatalf("store the notice of role %s's copy %d: %v", notice.Role, notice.Sequence, err)
		}
		return lastOn(t, bus.KeptNoticeExpiredSubject(notice.Role))
	}
	for _, tc := range []struct {
		name, role string
		refused    bool
		notice     func(t *testing.T, role string) envoybustest.StoredMessage
	}{
		{"a delivery's notice whose post the store does not hold", "refusal-delivery", false, func(t *testing.T, role string) envoybustest.StoredMessage {
			expire(t, rig.client, role, keepDelivery(t, rig, role, missingPost()))
			return lastOn(t, bus.KeptNoticeExpiredSubject(role))
		}},
		{"an outbox copy's notice whose event was never routed to the role", "refusal-outbox", false, func(t *testing.T, role string) envoybustest.StoredMessage {
			expire(t, rig.client, role, outboxCopy(t, role))
			return lastOn(t, bus.KeptNoticeExpiredSubject(role))
		}},
		{"the notice of a copy kept for a time of its own", "refusal-keep-for", true, func(t *testing.T, role string) envoybustest.StoredMessage {
			item := contracts.MessageEnvelope(contracts.Message{Source: "dispatch", Text: "Kept for half an hour."},
				contracts.RoleTopicPrefix+role, envoybustest.PublishDedupePrefix+uuid.NewString())
			notice := expiryNoticeOf(t, role, keepCopy(t, rig, role, item))
			notice.KeepFor = (30 * time.Minute).String()
			return publishNotice(t, notice)
		}},
		{"a notice no read decodes", "refusal-undecodable", true, func(t *testing.T, role string) envoybustest.StoredMessage {
			if _, err := rig.client.JS().Publish(bus.KeptNoticeExpiredSubject(role), []byte("{not a notice")); err != nil {
				t.Fatalf("store a notice no read decodes: %v", err)
			}
			return lastOn(t, bus.KeptNoticeExpiredSubject(role))
		}},
		{"its role is no role name", "Not-A-Role", true, func(t *testing.T, role string) envoybustest.StoredMessage {
			expire(t, rig.client, role, keepDelivery(t, rig, role, missingPost()))
			return lastOn(t, bus.KeptNoticeExpiredSubject(role))
		}},
		{"stored on another role's expiry subject", "refusal-misfiled", true, func(t *testing.T, role string) envoybustest.StoredMessage {
			data, err := json.Marshal(expiryNoticeOf(t, role, keepDelivery(t, rig, role, missingPost())))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := rig.client.JS().Publish(bus.KeptNoticeExpiredSubject("refusal-elsewhere"), data); err != nil {
				t.Fatalf("store the notice on another role's expiry subject: %v", err)
			}
			return lastOn(t, bus.KeptNoticeExpiredSubject("refusal-elsewhere"))
		}},
		{"it names a sequence the notification stream never stored", "refusal-later", true, func(t *testing.T, role string) envoybustest.StoredMessage {
			notice := expiryNoticeOf(t, role, keepDelivery(t, rig, role, missingPost()))
			notice.Sequence = 1 << 40
			return publishNotice(t, notice)
		}},
		{"its lane holds another copy at the sequence it names", "refusal-other-copy", true, func(t *testing.T, role string) envoybustest.StoredMessage {
			notice := expiryNoticeOf(t, role, keepDelivery(t, rig, role, missingPost()))
			notice.Sequence = keepDelivery(t, rig, role, missingPost()).Sequence
			return publishNotice(t, notice)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			refusal, err := ExpiryNoticeRefusal(ctx, rig.client, tc.notice(t, tc.role))
			if err != nil {
				t.Fatalf("judge the notice: %v", err)
			}
			if refused := refusal != ""; refused != tc.refused {
				t.Fatalf("ExpiryNoticeRefusal answers %q, a refusal %t, want a refusal %t", refusal, refused, tc.refused)
			}
		})
	}
}

func TestAnExpiredCopyWhosePayloadDoesNotDecodeReachesTheNextHolder(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newRoleRig(t)
	const role, holder = "expiry-undecodable", "ses_expiry_undecodable"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	seedIssue(t, rig.database, "TT-1", new("role:"+role))
	event := appendEvent(t, rig.database, rig.broker, model.HandoffRecorded.New(model.Event{IssueKey: new("TT-1")},
		model.Actor{Kind: "user", ID: "alice"}, model.HandoffRecordedEventPayload{HandoffID: "h-1", Phase: "implement", Version: 1}))
	logs := &logtest.Buffer{}
	deps := rig.withIssueMessages(t, rig.deps())
	deps.Logger = slog.New(slog.NewTextHandler(logs, nil))
	outbox := holding(t, deps)
	outbox.scan(ctx, unfenced{})
	lane := keptLane(t, rig.client, role)
	if len(lane) != 1 {
		t.Fatalf("role %s's kept lane holds %d copies, want the scan's one", role, len(lane))
	}
	if _, err := rig.database.Pool.Exec(ctx, `update events set payload = '{"handoff_id":7,"thread_logins":["person@example.com"]}' where id = $1`, event.ID); err != nil {
		t.Fatalf("store a payload that does not decode: %v", err)
	}
	recv := rig.receiver(t, holder)
	rig.claim(t, role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
	expire(t, rig.client, role, lane[0])
	outbox.passKeptExpiries(ctx, unfenced{})

	rows := expiryRows(t, rig.database, event.ID, role)
	if len(rows) != 1 || !rows[0].settled || rows[0].outcome == nil || *rows[0].outcome != "forwarded" {
		t.Fatalf("the outbox recorded %+v, want the expiry settled with the copy forwarded", rows)
	}
	forward := handedNow(t, recv, "the expired copy of an event whose payload does not decode")
	var frame struct {
		Payload map[string]json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal([]byte(forward.Payload), &frame); err != nil {
		t.Fatalf("decode the forward: %v", err)
	}
	if string(frame.Payload["handoff_id"]) != "7" || frame.Payload["thread_logins"] != nil {
		t.Errorf("the holder took the payload %s, want the stored handoff_id and no thread_logins", forward.Payload)
	}
	line := logs.Lines("dispatch outbox: decode event payload")
	if !strings.Contains(line, fmt.Sprintf("event_id=%d ", event.ID)) || !strings.Contains(line, "event_type=handoff.recorded") {
		t.Errorf("the log says %q of the payload, want event %d and its type", line, event.ID)
	}
}

// The kept copy of a comment that this build does not decode still follows the comment's mentions: it
// reaches the session that claims the role next under the key of that session's own mention, which its
// host drops where it already holds the mention.
func TestAnExpiredCopyOfACommentThatDoesNotDecodeCarriesItsMentionsKey(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newRoleRig(t)
	const role, holder = "expiry-undecodable-comment", "ses_expiry_mentioned"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	seedIssue(t, rig.database, "T-1", new("role:"+role))
	alice := model.Actor{Kind: "user", ID: "alice"}
	comment := seedComment(t, rig.database, "T-1", alice, "Which order holds?", nil)
	event := appendEvent(t, rig.database, rig.broker, model.Event{IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{Comment: model.Comment{ID: comment, IssueKey: new("T-1"), Body: "Which order holds?", Mentions: mentionOf(holder)}}})
	seedMentionDelivery(t, rig.database, comment, holder, "failed")
	seedIntents(t, rig.database, event, comment)
	outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
	outbox.scan(ctx, unfenced{})
	lane := keptLane(t, rig.client, role)
	if len(lane) != 1 {
		t.Fatalf("role %s's kept lane holds %d copies, want the scan's one", role, len(lane))
	}
	if _, err := rig.database.Pool.Exec(ctx, `update events set payload = payload || '{"body":7}' where id = $1`, event.ID); err != nil {
		t.Fatalf("store a payload that does not decode: %v", err)
	}
	recv := rig.receiver(t, holder)
	rig.claim(t, role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
	expire(t, rig.client, role, lane[0])
	outbox.passKeptExpiries(ctx, unfenced{})

	rows := expiryRows(t, rig.database, event.ID, role)
	if len(rows) != 1 || !rows[0].settled || rows[0].outcome == nil || *rows[0].outcome != "forwarded" {
		t.Fatalf("the outbox recorded %+v, want the expiry settled with the copy forwarded", rows)
	}
	want := contracts.AgentSendDedupeKey(holder, model.CommentMentionIdempotencyKey(comment, "session:"+holder, "steer", 1))
	if forward := handedNow(t, recv, "the expired copy of a comment whose payload does not decode"); forward.DedupeKey != want {
		t.Errorf("the holder took the copy under %q, want its own mention's key %q", forward.DedupeKey, want)
	}
}
