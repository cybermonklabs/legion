package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/roleresolution"
	"github.com/sjawhar/envoy/topology"
)

func withMessageIDKey(t *testing.T) envoybustest.ConnectOption {
	t.Helper()
	path := filepath.Join(t.TempDir(), "public-message-id-key")
	if err := os.WriteFile(path, []byte(strings.Repeat("19", 32)), 0o600); err != nil {
		t.Fatalf("write the message id key: %v", err)
	}
	return envoybustest.WithEnvironment(func(name string) (string, bool) {
		if name == envoybustest.MessageIDKeyFileEnvVar {
			return path, true
		}
		return "", false
	})
}

func keyedClient(t *testing.T, url string) *envoybustest.Client {
	t.Helper()
	client, err := envoybustest.Connect([]string{url}, withMessageIDKey(t), envoybustest.WithLogger(envoybustest.Logger(t)))
	if err != nil {
		t.Fatalf("connect a client that holds the message id key: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
	return client
}

func holdKeptID(t *testing.T, client *envoybustest.Client, subject string, item contracts.Envelope, keyed bool) uint64 {
	t.Helper()
	msgID := envoybustest.KeptMsgID(envoybustest.MsgIDKey(item).String(), strings.TrimPrefix(item.Topic, contracts.RoleTopicPrefix))
	if keyed {
		msgID = envoybustest.StorageMsgID(msgID)
	}
	data, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	planted := &natsgo.Msg{Subject: subject, Data: data, Header: natsgo.Header{natsgo.MsgIdHdr: {msgID}}}
	ack, err := client.JS().PublishMsg(planted, natsgo.Context(testwait.Context(t)))
	if err != nil || ack.Duplicate {
		t.Fatalf("plant a message on %s: %+v, %v; want it stored", subject, ack, err)
	}
	return ack.Sequence
}

func keptLane(t *testing.T, client *envoybustest.Client, role string) []envoybustest.StoredMessage {
	t.Helper()
	return storedOn(t, client, envoybustest.KeptRoleSubject(role))
}

func storedOn(t *testing.T, client *envoybustest.Client, subject string) []envoybustest.StoredMessage {
	t.Helper()
	ctx := testwait.Context(t)
	var lane []envoybustest.StoredMessage
	for seq := uint64(1); ; {
		stored, err := client.NextStoredMessage(ctx, subject, seq)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			return lane
		}
		if err != nil {
			t.Fatalf("read %s after %d: %v", subject, seq, err)
		}
		lane = append(lane, stored)
		seq = stored.Sequence + 1
	}
}

func envelopeOf(t *testing.T, stored envoybustest.StoredMessage) contracts.Envelope {
	t.Helper()
	var item contracts.Envelope
	if err := json.Unmarshal(stored.Data, &item); err != nil {
		t.Fatalf("decode the kept copy at %d: %v", stored.Sequence, err)
	}
	return item
}

func expiryNoticeOf(t *testing.T, role string, stored envoybustest.StoredMessage) envoybustest.KeptCopyExpiry {
	t.Helper()
	item := envelopeOf(t, stored)
	notice := envoybustest.KeptCopyExpiry{
		EventID: item.EventID, SourceEventID: item.SourceEventID, Role: role, Attempt: 1,
		DedupeKey: item.DedupeKey, Sequence: stored.Sequence,
		KeptAt: stored.Time.UnixMilli(), DroppedAt: stored.Time.Add(time.Hour).UnixMilli(),
	}
	if attempt, _, known := envoybustest.ValidatedKeptAttempt(stored, item, role); known {
		notice.Attempt = attempt
	}
	if stored.Keep.For > 0 {
		notice.DedupeKey, notice.KeepFor = stored.Keep.Key, stored.Keep.For.String()
	}
	return notice
}

func expire(t *testing.T, client *envoybustest.Client, role string, stored envoybustest.StoredMessage) envoybustest.KeptCopyExpiry {
	t.Helper()
	notice := expiryNoticeOf(t, role, stored)
	ctx := testwait.Context(t)
	if err := client.PublishKeptCopyExpiry(ctx, notice); err != nil {
		t.Fatalf("store the expiry notice of role %s's copy %d: %v", role, stored.Sequence, err)
	}
	return notice
}

type expiryRow struct {
	attempt  int
	sequence uint64
	outcome  *string
	settled  bool
	failures int
	due      *time.Time
}

func expiryRows(t *testing.T, database *store.Store, eventID int64, role string) []expiryRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select keep_attempt, copy_sequence, outcome, settled_at is not null, attempt_count, next_attempt_at
		from outbox_role_copy_expiries where event_id = $1 and role = $2 order by keep_attempt
	`, eventID, role)
	if err != nil {
		t.Fatalf("read the expiries of event %d on role %s: %v", eventID, role, err)
	}
	defer rows.Close()
	var found []expiryRow
	for rows.Next() {
		var row expiryRow
		if err := rows.Scan(&row.attempt, &row.sequence, &row.outcome, &row.settled, &row.failures, &row.due); err != nil {
			t.Fatalf("scan an expiry of event %d: %v", eventID, err)
		}
		found = append(found, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the expiries of event %d: %v", eventID, err)
	}
	return found
}

func undeliveredRecords(t *testing.T, database *store.Store, key string) []undeliveredComment {
	t.Helper()
	return slices.DeleteFunc(undeliveredComments(t, database), func(comment undeliveredComment) bool { return comment.issue != key })
}

func TestAnExpiredOutboxCopyIsKeptAgainAndReachesAHolderThatClaimsTheRoleInTime(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		keyed bool
	}{
		{"neither Dispatch nor the listener holds the message id key", false},
		{"Dispatch holds the message id key and the listener does not", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig := newRoleRig(t)
			dispatch := *rig
			if row.keyed {
				dispatch.client = keyedClient(t, rig.url)
			}
			const role, holder = "expiry-kept-again", "ses_expiry_claims_in_time"
			rig.silent(t, contracts.RoleTopicPrefix+role)
			event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
			key := fmt.Sprintf("dispatch-%d", event.ID)
			requireStoredUnder := func(stored envoybustest.StoredMessage, clearID string) {
				t.Helper()
				if (stored.MsgID == clearID) == row.keyed || row.keyed && strings.Contains(stored.MsgID, key) {
					t.Fatalf("the copy at %d is stored under %q, want the clear id %q: %t", stored.Sequence, stored.MsgID, clearID, !row.keyed)
				}
			}
			outbox := holding(t, dispatch.withIssueMessages(t, dispatch.deps()))
			outbox.scan(ctx, unfenced{})
			lane := keptLane(t, rig.client, role)
			if len(lane) != 1 {
				t.Fatalf("role %s's kept lane holds %d copies (first id %q), want the scan's one", role, len(lane), msgIDOf(lane))
			}
			requireStoredUnder(lane[0], envoybustest.KeptMsgID(key, role))

			expire(t, rig.client, role, lane[0])
			outbox.passKeptExpiries(ctx, unfenced{})

			lane = keptLane(t, rig.client, role)
			if len(lane) != 2 {
				t.Fatalf("role %s's kept lane holds %d copies after the first copy's hour ended, want the copy kept again", role, len(lane))
			}
			requireStoredUnder(lane[1], envoybustest.KeptAttemptMsgID(key, role, 2))
			again := envelopeOf(t, lane[1])
			if again.DedupeKey != key || again.EventID != key {
				t.Fatalf("the copy kept again is event %q under key %q, want event %s under its own key", again.EventID, again.DedupeKey, key)
			}
			if attempt := expiryNoticeOf(t, role, lane[1]).Attempt; attempt != 2 {
				t.Fatalf("a listener without the key reads attempt %d from the copy kept again, want 2", attempt)
			}
			if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 1 || rows[0].attempt != 1 ||
				rows[0].sequence != lane[0].Sequence || !rows[0].settled || rows[0].outcome == nil || *rows[0].outcome != "kept" {
				t.Fatalf("the outbox recorded %+v, want attempt 1's expiry settled with the copy kept again", rows)
			}

			recv := rig.receiver(t, holder)
			rig.claim(t, role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
			expire(t, rig.client, role, lane[1])
			outbox.passKeptExpiries(ctx, unfenced{})

			forward := handedNow(t, recv, "the second copy's expiry with the role claimed")
			if forward.EventID != key || forward.DedupeKey != contracts.RoleForwardDedupeKey(again, holder) {
				t.Fatalf("the holder took event %q under key %q, want event %s under %q", forward.EventID, forward.DedupeKey, key, contracts.RoleForwardDedupeKey(again, holder))
			}
			if lane := keptLane(t, rig.client, role); len(lane) != 2 {
				t.Fatalf("role %s's kept lane holds %d copies, want no third keep once a session holds the role", role, len(lane))
			}
			rows := expiryRows(t, rig.database, event.ID, role)
			if len(rows) != 2 || rows[1].attempt != 2 || !rows[1].settled || rows[1].outcome == nil || *rows[1].outcome != "forwarded" {
				t.Fatalf("the outbox recorded %+v, want attempt 2's expiry settled with the copy forwarded", rows)
			}
			if comments := undeliveredRecords(t, rig.database, "T-1"); len(comments) != 0 {
				t.Fatalf("T-1 holds the undelivered comments %+v, want none: the holder took the copy", comments)
			}
		})
	}
}

func msgIDOf(lane []envoybustest.StoredMessage) string {
	if len(lane) == 0 {
		return ""
	}
	return lane[0].MsgID
}

func TestTheSameExpiryNoticeTwiceReopensTheRowOnce(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "expiry-noticed-twice"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	outbox := holding(t, rig.deps())
	outbox.scan(ctx, unfenced{})
	lane := keptLane(t, rig.client, role)
	if len(lane) != 1 {
		t.Fatalf("role %s's kept lane holds %d copies, want the scan's one", role, len(lane))
	}
	notice := expire(t, rig.client, role, lane[0])
	data, err := json.Marshal(notice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.client.JS().Publish(bus.KeptNoticeExpiredSubject(role), data, natsgo.MsgId("another-listener's-store")); err != nil {
		t.Fatalf("store the same notice under a second message id: %v", err)
	}
	if notices := keptNoticeCount(t, rig.client, bus.KeptNoticeExpiredSubject(role)); notices != 2 {
		t.Fatalf("the stream holds %d notices of the copy, want the two the test stored", notices)
	}

	outbox.passKeptExpiries(ctx, unfenced{})
	outbox.passKeptExpiries(ctx, unfenced{})

	if lane := keptLane(t, rig.client, role); len(lane) != 2 {
		t.Fatalf("role %s's kept lane holds %d copies, want the first and one keep again", role, len(lane))
	}
	if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 1 || rows[0].attempt != 1 {
		t.Fatalf("the outbox recorded %+v, want attempt 1's expiry once", rows)
	}
}

func TestANoticeStoredAgainByTheWalkThatTookTheClaimOverReopensTheRowOnce(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "expiry-stored-again"
	outbox := holding(t, rig.deps())
	event := expiredOnce(t, rig, outbox, role)
	lane := keptLane(t, rig.client, role)
	expire(t, rig.client, role, lane[0])
	if notices := keptNoticeCount(t, rig.client, bus.KeptNoticeExpiredSubject(role)); notices != 1 {
		t.Fatalf("the stream holds %d notices of the copy, want the one both stores make", notices)
	}

	outbox.passKeptExpiries(ctx, unfenced{})
	expire(t, rig.client, role, lane[0])
	outbox.passKeptExpiries(ctx, unfenced{})

	rows := expiryRows(t, rig.database, event.ID, role)
	if len(rows) != 1 || rows[0].attempt != 1 || rows[0].sequence != lane[0].Sequence || rows[0].outcome == nil || *rows[0].outcome != expiryKept {
		t.Fatalf("the outbox recorded %+v, want the copy's expiry once, at attempt 1, kept again", rows)
	}
	after := keptLane(t, rig.client, role)
	if len(after) != 2 || after[1].MsgID != envoybustest.KeptAttemptMsgID(envelopeOf(t, lane[0]).DedupeKey, role, 2) {
		t.Fatalf("role %s's kept lane holds %d copies (last id %q), want the scan's and one keep again under attempt 2", role, len(after), lastMsgID(after))
	}
	if notices := keptNoticeCount(t, rig.client, bus.KeptNoticeExpiredSubject(role)); notices != 1 {
		t.Fatalf("the stream holds %d notices of the copy after the late store, want one", notices)
	}
}

func TestAnExpiryOfAnotherCopyUnderARecordedAttemptCountsAsTheNextAttempt(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "expiry-other-copy"
	outbox := holding(t, rig.deps())
	event := expiredOnce(t, rig, outbox, role)
	outbox.passKeptExpiries(ctx, unfenced{})
	lane := keptLane(t, rig.client, role)
	if len(lane) != 2 {
		t.Fatalf("role %s's kept lane holds %d copies after the first copy's hour ended, want the copy kept again", role, len(lane))
	}

	taken := envelopeOf(t, lane[1])
	taken.DedupeKey = "agent.takeover.0123456789abcdef0123456789abcdef"
	if err := rig.client.PublishStoredAs(ctx, envoybustest.KeptRoleSubject(role), taken, "takeover-copy"); err != nil {
		t.Fatalf("store the takeover's copy: %v", err)
	}
	lane = keptLane(t, rig.client, role)
	if notice := expire(t, rig.client, role, lane[2]); notice.Attempt != 1 {
		t.Fatalf("the takeover's copy names attempt %d, want 1", notice.Attempt)
	}
	outbox.passKeptExpiries(ctx, unfenced{})

	rows := expiryRows(t, rig.database, event.ID, role)
	if len(rows) != 2 || rows[1].attempt != 2 || rows[1].sequence != lane[2].Sequence {
		t.Fatalf("the outbox recorded %+v, want the takeover copy's expiry as attempt 2", rows)
	}
	if lane := keptLane(t, rig.client, role); len(lane) != 4 || lane[3].MsgID != envoybustest.KeptAttemptMsgID(taken.DedupeKey, role, 3) {
		t.Fatalf("role %s's kept lane holds %d copies (last id %q), want the event kept a third time under attempt 3", role, len(lane), lastMsgID(lane))
	}
}

func lastMsgID(lane []envoybustest.StoredMessage) string {
	if len(lane) == 0 {
		return ""
	}
	return lane[len(lane)-1].MsgID
}

// keptNoticesAcked reads the acknowledgement floor of Dispatch's durable on the kept-notices
// stream as it stands. The outbox acknowledges a notice it recorded with an asynchronous ack,
// which the server applies on the consumer's own goroutine, so a read made right after a pass can
// come before the pass's last ack is applied: a check that the floor reached a notice reads it
// with keptNoticesAckedTo, and a floor read as the baseline for "nothing more was acknowledged"
// with keptNoticesSettled.
func keptNoticesAcked(t *testing.T, client *bus.Client) uint64 {
	t.Helper()
	return keptNoticesState(t, client).AckFloorStreamSeq
}

func keptNoticesState(t *testing.T, client *bus.Client) bus.CIConsumerState {
	t.Helper()
	state, err := client.CIConsumerInfoOn(context.Background(), topology.KeptNoticesStream, topology.KeptNoticesDurable)
	if err != nil || !state.Exists {
		t.Fatalf("read Dispatch's durable on %s: %+v, %v", topology.KeptNoticesStream, state, err)
	}
	return state
}

// keptNoticesAckedTo waits until the durable's acknowledgement floor reaches want and answers
// the floor. A floor past want answers at once, so the caller's check of the exact floor still
// fails on an acknowledgement too many.
func keptNoticesAckedTo(t *testing.T, client *bus.Client, want uint64) uint64 {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("Dispatch's durable acknowledging the kept notices through %d", want), func() (uint64, bool) {
		acked := keptNoticesAcked(t, client)
		return acked, acked >= want
	})
}

// keptNoticesSettled waits until the durable holds no delivered notice unacknowledged and
// answers its floor: every pass before it acknowledged what it took, and the server has applied
// those acks. Only a caller whose passes so far each recorded every notice they took may use it;
// a notice given back stays pending, and the wait would not end.
func keptNoticesSettled(t *testing.T, client *bus.Client) uint64 {
	t.Helper()
	return testwait.Until(t, "Dispatch's durable applying the acknowledgements of the passes so far", func() (uint64, bool) {
		state := keptNoticesState(t, client)
		return state.AckFloorStreamSeq, state.NumAckPending == 0
	})
}

func newestCopyOf(t *testing.T, rig *roleRig, role string, eventID int64) envoybustest.StoredMessage {
	t.Helper()
	var newest *envoybustest.StoredMessage
	for _, stored := range keptLane(t, rig.client, role) {
		if envelopeOf(t, stored).SourceEventID == fmt.Sprint(eventID) {
			newest = &stored
		}
	}
	if newest == nil {
		t.Fatalf("role %s's kept lane holds no copy of event %d", role, eventID)
	}
	return *newest
}

func expireUpTo(t *testing.T, rig *roleRig, outbox *Outbox, hold fence, role string, eventID int64, last int) envoybustest.KeptCopyExpiry {
	t.Helper()
	var notice envoybustest.KeptCopyExpiry
	for keep := 1; keep <= last; keep++ {
		if notice = expire(t, rig.client, role, newestCopyOf(t, rig, role, eventID)); notice.Attempt != keep {
			t.Fatalf("event %d's newest copy names attempt %d, want %d", eventID, notice.Attempt, keep)
		}
		outbox.passKeptExpiries(context.Background(), hold)
	}
	return notice
}

type failingKeeps struct {
	*envoybustest.Client
	role string
	err  error
}

func (p failingKeeps) WindowUntil(deadline func() time.Time) envoybustest.Sender {
	return failingKeepsWindow{Sender: p.Client.WindowUntil(deadline), keeps: p}
}

type failingKeepsWindow struct {
	envoybustest.Sender
	keeps failingKeeps
}

func (w failingKeepsWindow) PublishStoredAsync(subject string, item contracts.Envelope, msgID string, identity *envoybustest.KeptCopyIdentity) <-chan error {
	if subject == envoybustest.KeptRoleSubject(w.keeps.role) {
		return answered(fmt.Errorf("test window: %w", w.keeps.err))
	}
	return w.Sender.PublishStoredAsync(subject, item, msgID, identity)
}

func expiredOnce(t *testing.T, rig *roleRig, outbox *Outbox, role string) model.Event {
	t.Helper()
	rig.silent(t, contracts.RoleTopicPrefix+role)
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	outbox.scan(context.Background(), unfenced{})
	lane := keptLane(t, rig.client, role)
	if len(lane) != 1 {
		t.Fatalf("role %s's kept lane holds %d copies, want the scan's one", role, len(lane))
	}
	expire(t, rig.client, role, lane[0])
	return event
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestARefusedKeepEndsItsEventRecordedUndelivered(t *testing.T) {
	logs := &storetest.LockedLog{}
	logtest.SetDefault(t, slog.NewTextHandler(logs, nil))
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "expiry-keep-refused"
	event := expiredOnce(t, rig, holding(t, rig.deps()), role)

	refusing := failingKeeps{Client: rig.client, role: role, err: envoybustest.ErrRefused}
	holding(t, rig.withIssueMessages(t, rig.publisherOn(refusing))).passKeptExpiries(ctx, unfenced{})

	rows := expiryRows(t, rig.database, event.ID, role)
	if len(rows) != 1 || !rows[0].settled || rows[0].outcome == nil || *rows[0].outcome != expiryUndelivered {
		t.Fatalf("event %d's expiries are %+v, want its one settled undelivered", event.ID, rows)
	}
	comments := undeliveredRecords(t, rig.database, "T-1")
	if len(comments) != 1 {
		t.Fatalf("T-1 holds the undelivered comments %+v, want one", comments)
	}
	if want := " UTC. " + inTheServersLog + ". "; !strings.Contains(comments[0].body, want) || strings.Contains(comments[0].body, "test window: refused") {
		t.Fatalf("the comment does not say %q, or gives the text of the refusal:\n%s", want, comments[0].body)
	}
	lines := logs.Lines("a comment on its issue or document tells of it")
	if strings.Count(lines, "\n") != 1 || !strings.Contains(lines, fmt.Sprintf("event_id=%d", event.ID)) ||
		!strings.Contains(lines, "test window: refused") {
		t.Fatalf("the server's log says %q of the end, want one line with the text of the refusal", lines)
	}
}

func TestTheOutboxsCountDecidesAnExpirysAttempt(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "expiry-attempt-count"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
	outbox.scan(ctx, unfenced{})
	lane := keptLane(t, rig.client, role)
	notice := expiryNoticeOf(t, role, lane[0])
	notice.Attempt = 5
	if err := rig.client.PublishKeptCopyExpiry(ctx, notice); err != nil {
		t.Fatalf("store the notice: %v", err)
	}

	outbox.passKeptExpiries(ctx, unfenced{})

	rows := expiryRows(t, rig.database, event.ID, role)
	if len(rows) != 1 || rows[0].attempt != 1 || rows[0].outcome == nil || *rows[0].outcome != expiryKept {
		t.Fatalf("event %d's expiries are %+v, want attempt 1 kept again", event.ID, rows)
	}
	if comments := undeliveredRecords(t, rig.database, "T-1"); len(comments) != 0 {
		t.Fatalf("T-1 holds the undelivered comments %+v, want none after the first expiry", comments)
	}
}

func TestANoticeForACopyTheOutboxNeverKeptIsPassedOver(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role, other = "expiry-notice-routed", "expiry-notice-elsewhere"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	rig.silent(t, contracts.RoleTopicPrefix+other)
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	outbox := holding(t, rig.deps())
	outbox.scan(ctx, unfenced{})
	lane := keptLane(t, rig.client, role)
	if _, err := rig.database.Pool.Exec(ctx, `
		update events set type = 'comment.created', payload = payload || '{"id": "not-a-uuid"}' where id = $1
	`, event.ID); err != nil {
		t.Fatalf("make event %d a comment's whose id is no uuid: %v", event.ID, err)
	}

	planted, err := rig.client.JS().Publish(envoybustest.KeptRoleSubject(other), lane[0].Data)
	if err != nil {
		t.Fatalf("store the event's copy on role %s's kept lane: %v", other, err)
	}
	unrouted := expiryNoticeOf(t, role, lane[0])
	unrouted.Role, unrouted.Sequence = other, planted.Sequence
	if err := rig.client.PublishKeptCopyExpiry(ctx, unrouted); err != nil {
		t.Fatalf("store the notice for a role the event was never routed to: %v", err)
	}
	misfiled, err := json.Marshal(expiryNoticeOf(t, role, lane[0]))
	if err != nil {
		t.Fatal(err)
	}
	ack, err := rig.client.JS().Publish(bus.KeptNoticeExpiredSubject(other), misfiled)
	if err != nil {
		t.Fatalf("store the notice on another role's expiry subject: %v", err)
	}

	outbox.passKeptExpiries(ctx, unfenced{})

	for _, r := range []string{role, other} {
		if rows := expiryRows(t, rig.database, event.ID, r); len(rows) != 0 {
			t.Fatalf("the outbox recorded %+v for role %s, want nothing", rows, r)
		}
	}
	if cursor := keptNoticesAckedTo(t, rig.client, ack.Sequence); cursor != ack.Sequence {
		t.Fatalf("Dispatch's durable acknowledged the notices through %d, want it at the misfiled notice's sequence %d, past both notices", cursor, ack.Sequence)
	}
	if lane := keptLane(t, rig.client, role); len(lane) != 1 {
		t.Fatalf("role %s's kept lane holds %d copies, want the scan's one", role, len(lane))
	}
	if lane := keptLane(t, rig.client, other); len(lane) != 1 {
		t.Fatalf("role %s's kept lane holds %d copies, want the one the test planted", other, len(lane))
	}
}

func TestANoticeWhoseRoleIsNoRoleNameIsPassedOver(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role, invalid = "expiry-notice-valid", "Not-A-Role"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	outbox := holding(t, rig.deps())
	outbox.scan(ctx, unfenced{})
	lane := keptLane(t, rig.client, role)
	if _, err := rig.database.Pool.Exec(ctx, `
		update event_delivery_state set published_destinations = array_append(published_destinations, $2) where id = $1
	`, event.ID, contracts.RoleTopicPrefix+invalid); err != nil {
		t.Fatalf("name the invalid role's topic among event %d's destinations: %v", event.ID, err)
	}
	planted, err := rig.client.JS().Publish(envoybustest.KeptRoleSubject(invalid), lane[0].Data)
	if err != nil {
		t.Fatalf("store the event's copy on role %s's kept lane: %v", invalid, err)
	}
	notice := expiryNoticeOf(t, role, lane[0])
	notice.Role, notice.Sequence = invalid, planted.Sequence
	if err := rig.client.PublishKeptCopyExpiry(ctx, notice); err != nil {
		t.Fatalf("store the notice for role %s: %v", invalid, err)
	}
	stored, err := lastKeptNotice(ctx, rig.client, bus.KeptNoticeExpiredSubject(invalid))
	if err != nil {
		t.Fatalf("read the notice back: %v", err)
	}

	outbox.passKeptExpiries(ctx, unfenced{})

	if rows := expiryRows(t, rig.database, event.ID, invalid); len(rows) != 0 {
		t.Fatalf("the outbox recorded %+v for role %s, want nothing", rows, invalid)
	}
	if cursor := keptNoticesAckedTo(t, rig.client, stored.Sequence); cursor != stored.Sequence {
		t.Fatalf("Dispatch's durable acknowledged the notices through %d, want it at the notice's sequence %d", cursor, stored.Sequence)
	}
}

func TestAnUnavailableKeepIsCountedAndReleased(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "expiry-keep-unavailable"
	event := expiredOnce(t, rig, holding(t, rig.deps()), role)
	deps, registry := rig.countingDeps(t)
	deps.Publisher = failingKeeps{Client: rig.client, role: role, err: envoybustest.ErrUnavailable}

	before := databaseNow(t, rig.database)
	holding(t, deps).passKeptExpiries(ctx, unfenced{})
	after := databaseNow(t, rig.database)

	if body := failureReasons(t, registry); !strings.Contains(body, `envoy_dispatch_outbox_publish_failures_total{reason="failed"} 1`) {
		t.Fatalf("/metrics body = %q, want the unavailable keep counted as failed once", body)
	}
	rows := expiryRows(t, rig.database, event.ID, role)
	if len(rows) != 1 || rows[0].failures != 0 || rows[0].settled || rows[0].due == nil ||
		rows[0].due.Before(before.Add(retry.BaseDelay-time.Second)) || rows[0].due.After(after.Add(retry.BaseDelay+time.Second)) {
		t.Fatalf("event %d's expiries are %+v, want one with no failed send, unsettled, due retry.BaseDelay (%v) after the pass",
			event.ID, rows, retry.BaseDelay)
	}
}

func TestAnUnacknowledgedKeepIsCountedUnanswered(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "expiry-keep-unacknowledged"
	event := expiredOnce(t, rig, holding(t, rig.deps()), role)
	deps, registry := rig.countingDeps(t)
	deps.Publisher = failingKeeps{Client: rig.client, role: role, err: envoybustest.ErrNotAcknowledged}

	holding(t, deps).passKeptExpiries(ctx, unfenced{})

	body := failureReasons(t, registry)
	if !strings.Contains(body, `envoy_dispatch_outbox_publish_failures_total{reason="unanswered"} 1`) || strings.Contains(body, `reason="failed"`) {
		t.Fatalf("/metrics body = %q, want the unacknowledged keep counted as unanswered once and nothing as failed", body)
	}
	if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 1 || rows[0].failures != 1 || rows[0].settled {
		t.Fatalf("event %d's expiries are %+v, want one with one failed send, unsettled", event.ID, rows)
	}
}
