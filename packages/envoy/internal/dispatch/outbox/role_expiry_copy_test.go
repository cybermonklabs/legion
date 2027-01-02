package outbox

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/testnatsstream"
)

func TestAnExpiredCopyOfAnEventWithAnUnreadablePayloadIsTold(t *testing.T) {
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
			if written.marked {
				rig.broker.RecordRecipients()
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

			if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 1 || rows[0].outcome == nil || *rows[0].outcome != expiryUndelivered {
				t.Fatalf("event %d's expiries are %+v, want its one row settled undelivered", event.ID, rows)
			}
			if comments := undeliveredRecords(t, rig.database, "T-1"); len(comments) != 1 {
				t.Fatalf("T-1 holds the undelivered comments %+v, want one", comments)
			}
		})
	}
}

func TestACursorOfAnotherStreamIsSetBackToThisStreamsStart(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "expiry-stream-again"
	outbox := holding(t, rig.deps())
	event := expiredOnce(t, rig, outbox, role)
	notice, err := rig.client.LastStoredMessage(ctx, envoybustest.KeptExpiredSubject(role))
	if err != nil {
		t.Fatalf("read the notice back: %v", err)
	}
	streamID, err := rig.client.StreamID(ctx)
	if err != nil || streamID == "" {
		t.Fatalf("the stream's identity is %q (%v), want one", streamID, err)
	}
	if _, err := rig.database.Pool.Exec(ctx, `
		insert into outbox_kept_expiry_cursor (id, sequence, stream_id) values (true, $1, 'a-stream-before-this-one')
	`, int64(notice.Sequence)+1000); err != nil {
		t.Fatalf("plant the cursor of another stream: %v", err)
	}

	outbox.passKeptExpiries(ctx, unfenced{})

	if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 1 || rows[0].outcome == nil || *rows[0].outcome != expiryUndelivered {
		t.Fatalf("event %d's expiries are %+v, want the notice below the old cursor recorded", event.ID, rows)
	}
	var cursor int64
	var cursorStream string
	if err := rig.database.Pool.QueryRow(ctx, `select sequence, stream_id from outbox_kept_expiry_cursor`).Scan(&cursor, &cursorStream); err != nil {
		t.Fatalf("read the cursor: %v", err)
	}
	if cursor != int64(notice.Sequence) || cursorStream != streamID {
		t.Fatalf("the cursor is %d in stream %q, want %d in stream %q", cursor, cursorStream, notice.Sequence, streamID)
	}
}

type noIdentity struct{ KeptLaneReader }

func (noIdentity) StreamID(context.Context) (string, error) { return "", envoybustest.ErrNoStreamID }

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
	var written bool
	if err := rig.database.Pool.QueryRow(ctx, `select exists (select 1 from outbox_kept_expiry_cursor)`).Scan(&written); err != nil || written {
		t.Fatalf("the expiry cursor was written (%v, %v), want no row", written, err)
	}

	seeing := holding(t, rig.deps())
	seeing.passKeptExpiries(ctx, unfenced{})
	if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 1 || rows[0].outcome == nil || *rows[0].outcome != expiryUndelivered {
		t.Fatalf("event %d's expiries are %+v once the reader answers the identity, want its notice recorded", event.ID, rows)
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

func TestExpiryNoticeRefusalJudgesWhatTheOutboxChecksBeforeItsTransaction(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	lastOn := func(t *testing.T, subject string) envoybustest.StoredMessage {
		t.Helper()
		stored, err := rig.client.LastStoredMessage(ctx, subject)
		if err != nil {
			t.Fatalf("read the last message on %s back: %v", subject, err)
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
		return lastOn(t, envoybustest.KeptExpiredSubject(notice.Role))
	}
	for _, tc := range []struct {
		name, role string
		refused    bool
		notice     func(t *testing.T, role string) envoybustest.StoredMessage
	}{
		{"a delivery's notice whose post the store does not hold", "refusal-delivery", false, func(t *testing.T, role string) envoybustest.StoredMessage {
			expire(t, rig.client, role, keepDelivery(t, rig, role, missingPost()))
			return lastOn(t, envoybustest.KeptExpiredSubject(role))
		}},
		{"an outbox copy's notice whose event was never routed to the role", "refusal-outbox", false, func(t *testing.T, role string) envoybustest.StoredMessage {
			expire(t, rig.client, role, outboxCopy(t, role))
			return lastOn(t, envoybustest.KeptExpiredSubject(role))
		}},
		{"the notice of a copy kept for a time of its own", "refusal-keep-for", true, func(t *testing.T, role string) envoybustest.StoredMessage {
			item := contracts.MessageEnvelope(contracts.Message{Source: "dispatch", Text: "Kept for half an hour."},
				contracts.RoleTopicPrefix+role, envoybustest.PublishDedupePrefix+uuid.NewString())
			notice := expiryNoticeOf(t, role, keepCopy(t, rig, role, item))
			notice.KeepFor = (30 * time.Minute).String()
			return publishNotice(t, notice)
		}},
		{"a notice no read decodes", "refusal-undecodable", true, func(t *testing.T, role string) envoybustest.StoredMessage {
			if _, err := rig.client.JS().Publish(envoybustest.KeptExpiredSubject(role), []byte("{not a notice")); err != nil {
				t.Fatalf("store a notice no read decodes: %v", err)
			}
			return lastOn(t, envoybustest.KeptExpiredSubject(role))
		}},
		{"its role is no role name", "Not-A-Role", true, func(t *testing.T, role string) envoybustest.StoredMessage {
			expire(t, rig.client, role, keepDelivery(t, rig, role, missingPost()))
			return lastOn(t, envoybustest.KeptExpiredSubject(role))
		}},
		{"stored on another role's expiry subject", "refusal-misfiled", true, func(t *testing.T, role string) envoybustest.StoredMessage {
			data, err := json.Marshal(expiryNoticeOf(t, role, keepDelivery(t, rig, role, missingPost())))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := rig.client.JS().Publish(envoybustest.KeptExpiredSubject("refusal-elsewhere"), data); err != nil {
				t.Fatalf("store the notice on another role's expiry subject: %v", err)
			}
			return lastOn(t, envoybustest.KeptExpiredSubject("refusal-elsewhere"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			refusal := ExpiryNoticeRefusal(tc.notice(t, tc.role))
			if refused := refusal != ""; refused != tc.refused {
				t.Fatalf("ExpiryNoticeRefusal answers %q, a refusal %t, want a refusal %t", refusal, refused, tc.refused)
			}
		})
	}
}
