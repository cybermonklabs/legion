package graphcensus

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/listenerwire"
)

const keptForwardDrive = "outbox/role_forward_notices.go#settleKeptForward"

const (
	keptForwardRole    = "kept-forwarder"
	keptForwardSession = "ses_kept_forwarded"
)

func keptForwardDrives(t *testing.T) []StoreDrive {
	t.Helper()
	database := storetest.Open(t)
	ctx := context.Background()
	var lanes forwardedLanes
	return []StoreDrive{{
		Name: keptForwardDrive, Database: database,
		Sites: []string{keptForwardDrive, "graphstore/people.go#QueueReached", "graphstore/people.go#QueueSessionRecorded"},
		Ready: func(t *testing.T) {
			t.Helper()
			var message string
			if err := database.Pool.QueryRow(ctx, `
				with project as (
					insert into projects (key, name, default_assignee) values ('KEPT', 'Kept', 'dana') returning key
				), issue as (
					insert into issues (key, project_key, number, title, created_by, rank)
					select 'KEPT-1', key, 1, 'Kept', '{"kind":"user","id":"dana"}', 'U' from project
					returning key
				)
				insert into messages (issue_key, author, body, target)
				select key, '{"kind":"user","id":"dana"}', 'For the role.', $1 from issue
				returning id::text
			`, "role:"+keptForwardRole).Scan(&message); err != nil {
				t.Fatalf("write the message to role %s: %v", keptForwardRole, err)
			}
			kept := contracts.MessageEnvelope(contracts.Message{Source: "dispatch", Text: "For the role."},
				contracts.RoleTopicPrefix+keptForwardRole, envoybustest.PublishDedupePrefix+"kept-forward-drive")
			kept.SourceEventID = envoybustest.DispatchPostEventID(listenerwire.DispatchPost{Kind: listenerwire.DispatchPostMessage, ID: message})
			if _, err := database.Pool.Exec(ctx, `
				insert into message_deliveries (message_id, attempt, delivery, session_id, envelope_id, state, requested_by)
				values ($1, 1, 'aside', '', $2, 'queued', '{"kind":"user","id":"dana"}')
			`, message, kept.EventID); err != nil {
				t.Fatalf("write the message's attempt the kept copy carries: %v", err)
			}
			keptAt := time.Now()
			copied := storedAt(t, envoybustest.KeptRoleSubject(keptForwardRole), 1, keptAt, kept)
			lanes = forwardedLanes{copied, storedAt(t, envoybustest.KeptForwardedSubject(keptForwardRole), 2, time.Now(), envoybustest.KeptCopyForwarded{
				NoticedCopy: envoybustest.NoticedCopy{
					EventID: kept.EventID, SourceEventID: kept.SourceEventID, Role: keptForwardRole,
					DedupeKey: kept.DedupeKey, Sequence: copied.Sequence, KeptAt: keptAt.UnixMilli(),
				},
				Session: keptForwardSession, ForwardedAt: time.Now().UnixMilli(),
			})}
		},
		Drive: func(t *testing.T) {
			runTheOutbox(t, database, lanes, "settle the attempt the forwarded copy carried, and publish its receipt", `
				select exists (select 1 from message_deliveries where state = 'sent' and session_id = '`+keptForwardSession+`')
				   and not exists (select 1 from events where published_at is null)
			`)
		},
		Counts: map[StoredKind][]string{
			{graphstore.KindSession, graphstore.AttributeVisibility}: {graphstore.KindSession},
			{graphstore.KindSession, graphstore.AttributeState}:      {graphstore.KindSession},
		},
	}}
}

func storedAt(t *testing.T, subject string, seq uint64, at time.Time, value any) envoybustest.StoredMessage {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode the message stored on %s at %d: %v", subject, seq, err)
	}
	return envoybustest.StoredMessage{Sequence: seq, Subject: subject, Time: at, Data: data}
}

type forwardedLanes []envoybustest.StoredMessage

func (lanes forwardedLanes) NextStoredMessage(_ context.Context, subject string, seq uint64) (envoybustest.StoredMessage, error) {
	under, wildcard := strings.CutSuffix(subject, ">")
	for _, stored := range lanes {
		if stored.Sequence >= seq && (stored.Subject == subject || wildcard && strings.HasPrefix(stored.Subject, under)) {
			return stored, nil
		}
	}
	return envoybustest.StoredMessage{}, natsgo.ErrMsgNotFound
}

func (lanes forwardedLanes) NextKeptMessage(ctx context.Context, subject string, after uint64, searched envoybustest.KeptSearch) (envoybustest.StoredMessage, envoybustest.KeptSearch, error) {
	stored, err := lanes.NextStoredMessage(ctx, subject, after+1)
	return stored, searched, err
}

func (lanes forwardedLanes) StoredMessageAt(_ context.Context, _ string, seq uint64) (envoybustest.StoredMessage, error) {
	for _, stored := range lanes {
		if stored.Sequence == seq {
			return stored, nil
		}
	}
	return envoybustest.StoredMessage{}, natsgo.ErrMsgNotFound
}

func (forwardedLanes) ReadKeptRoleCursor(context.Context, string) (envoybustest.StoredKeptRoleCursor, error) {
	return envoybustest.StoredKeptRoleCursor{}, nil
}

func (forwardedLanes) StreamID(context.Context) (string, error) {
	return "graphcensus-forwarded-lanes", nil
}
