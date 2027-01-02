package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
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

func expiryCursor(t *testing.T, database *store.Store) int64 {
	t.Helper()
	var cursor int64
	if err := database.Pool.QueryRow(context.Background(),
		`select coalesce((select sequence from outbox_kept_expiry_cursor), 0)`).Scan(&cursor); err != nil {
		t.Fatalf("read the expiry cursor: %v", err)
	}
	return cursor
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

func expireCopy(t *testing.T, rig *roleRig, outbox *Outbox, hold fence, role string, eventID int64) envoybustest.KeptCopyExpiry {
	t.Helper()
	notice := expire(t, rig.client, role, newestCopyOf(t, rig, role, eventID))
	outbox.passKeptExpiries(t.Context(), hold)
	return notice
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
	ack, err := rig.client.JS().Publish(envoybustest.KeptExpiredSubject(other), misfiled)
	if err != nil {
		t.Fatalf("store the notice on another role's expiry subject: %v", err)
	}

	outbox.passKeptExpiries(ctx, unfenced{})

	for _, r := range []string{role, other} {
		if rows := expiryRows(t, rig.database, event.ID, r); len(rows) != 0 {
			t.Fatalf("the outbox recorded %+v for role %s, want nothing", rows, r)
		}
	}
	if cursor := expiryCursor(t, rig.database); cursor != int64(ack.Sequence) {
		t.Fatalf("the expiry cursor is %d, want it at the misfiled notice's sequence %d, past both notices", cursor, ack.Sequence)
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
	stored, err := rig.client.NextStoredMessage(ctx, envoybustest.KeptExpiredSubject(invalid), 1)
	if err != nil {
		t.Fatalf("read the notice back: %v", err)
	}

	outbox.passKeptExpiries(ctx, unfenced{})

	if rows := expiryRows(t, rig.database, event.ID, invalid); len(rows) != 0 {
		t.Fatalf("the outbox recorded %+v for role %s, want nothing", rows, invalid)
	}
	if cursor := expiryCursor(t, rig.database); cursor != int64(stored.Sequence) {
		t.Fatalf("the expiry cursor is %d, want it at the notice's sequence %d", cursor, stored.Sequence)
	}
}
