package graphcensus

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/listenerwire"
)

// keptForwardDrive is the outbox's settle of a forward notice, the drive keptForwardDrives runs.
const keptForwardDrive = "outbox/role_forward_notices.go#settleKeptForward"

// The role whose kept copy a listener's walk forwarded, and the session that walk forwarded it to.
const (
	keptForwardRole    = "kept-forwarder"
	keptForwardSession = "ses_kept_forwarded"
)

// keptForwardDrives is the drive of the outbox's settle of a forward notice (settleKeptForward),
// over a database of its own, with the outbox run whole (runTheOutbox) as the other outbox drives
// run it. A person's message on KEPT-1 to role keptForwardRole has one attempt queued under the
// envelope of the copy the listener's publish route kept for the role's first holder, and the
// stream holds that copy and a walk's notice that it reached keptForwardSession (forwardedLanes).
// The outbox's expiry pass reads the notice and settles the attempt sent to that session, with
// its message.delivery receipt and the session's node under it, which the settle is the first
// write to record. The drive ends once the outbox has published that receipt too, whose record
// states nothing in the store: the outbox records the delivery of a comment alone (its
// deliveredGraph), so what the drive appended is the settle's.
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
				contracts.RoleTopicPrefix+keptForwardRole, bus.PublishDedupePrefix+"kept-forward-drive")
			kept.SourceEventID = bus.DispatchPostEventID(listenerwire.DispatchPost{Kind: listenerwire.DispatchPostMessage, ID: message})
			if _, err := database.Pool.Exec(ctx, `
				insert into message_deliveries (message_id, attempt, delivery, session_id, envelope_id, state, requested_by)
				values ($1, 1, 'aside', '', $2, 'queued', '{"kind":"user","id":"dana"}')
			`, message, kept.EventID); err != nil {
				t.Fatalf("write the message's attempt the kept copy carries: %v", err)
			}
			keptAt := time.Now()
			copied := storedAt(t, bus.KeptRoleSubject(keptForwardRole), 1, keptAt, kept)
			lanes = forwardedLanes{copied, storedAt(t, bus.KeptForwardedSubject(keptForwardRole), 2, time.Now(), bus.KeptCopyForwarded{
				NoticedCopy: bus.NoticedCopy{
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
		// The node of the session the attempt reached, which the settle is the first write to
		// record, with its two base attributes.
		Counts: map[StoredKind][]string{
			{graphstore.KindSession, graphstore.AttributeVisibility}: {graphstore.KindSession},
			{graphstore.KindSession, graphstore.AttributeState}:      {graphstore.KindSession},
		},
	}}
}

// storedAt is value as the stream holds it on subject at sequence seq, stored at at.
func storedAt(t *testing.T, subject string, seq uint64, at time.Time, value any) bus.StoredMessage {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode the message stored on %s at %d: %v", subject, seq, err)
	}
	return bus.StoredMessage{Sequence: seq, Subject: subject, Time: at, Data: data}
}

// forwardedLanes is the stream the outbox reads the roles' kept lanes and the listeners' notices
// from (outbox.KeptLaneReader) as it stands once a listener's walk forwarded a kept copy: the
// messages it holds, in stream order, and no drain cursor. A filter ending in ">" matches every
// subject under the rest of it, and any other filter its own subject alone: those are the two
// shapes of the outbox's reads, the notices of every role and one role's kept lane.
type forwardedLanes []bus.StoredMessage

func (lanes forwardedLanes) NextStoredMessage(_ context.Context, subject string, seq uint64) (bus.StoredMessage, error) {
	under, wildcard := strings.CutSuffix(subject, ">")
	for _, stored := range lanes {
		if stored.Sequence >= seq && (stored.Subject == subject || wildcard && strings.HasPrefix(stored.Subject, under)) {
			return stored, nil
		}
	}
	return bus.StoredMessage{}, natsgo.ErrMsgNotFound
}

func (forwardedLanes) ReadKeptRoleCursor(context.Context, string) (bus.StoredKeptRoleCursor, error) {
	return bus.StoredKeptRoleCursor{}, nil
}

func (forwardedLanes) StreamID(context.Context) (string, error) {
	return "graphcensus-forwarded-lanes", nil
}
