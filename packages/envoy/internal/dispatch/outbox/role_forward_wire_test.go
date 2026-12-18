package outbox

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/listenerwire"
)

// keptAttemptRow is attempt 1 of a post's delivery to a role as its row stands: its state, its
// session, its envelope and its error, each sqlNull for SQL null.
type keptAttemptRow struct{ state, session, envelope, failure string }

// readKeptAttempt is attempt 1 of post's delivery to role:<role>.
func readKeptAttempt(t *testing.T, database *store.Store, post listenerwire.DispatchPost, role string) keptAttemptRow {
	t.Helper()
	table, column := deliveryTable(post)
	where := column + ` = $1 and attempt = 1`
	args := []any{post.ID}
	if post.Kind == listenerwire.DispatchPostComment {
		where += ` and target = $2`
		args = append(args, "role:"+role)
	}
	var state string
	var session, envelope, failure *string
	if err := database.Pool.QueryRow(context.Background(), `select state, session_id, envelope_id, error from `+table+` where `+where, args...).
		Scan(&state, &session, &envelope, &failure); err != nil {
		t.Fatalf("read %s %s's attempt: %v", post.Kind, post.ID, err)
	}
	return keptAttemptRow{state: state, session: columnText(session), envelope: columnText(envelope), failure: columnText(failure)}
}

// seedQueuedKeptAttempt records attempt 1 of post's delivery to role:<role> as the API leaves it
// once the listener kept its copy: queued under the copy's envelope, naming no session.
func seedQueuedKeptAttempt(t *testing.T, database *store.Store, post listenerwire.DispatchPost, role, envelope string) {
	t.Helper()
	ctx := context.Background()
	if post.Kind == listenerwire.DispatchPostComment {
		if _, err := database.Pool.Exec(ctx, `insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'aside')`,
			post.ID, "role:"+role); err != nil {
			t.Fatalf("seed comment %s's mention of role:%s: %v", post.ID, role, err)
		}
		if _, err := database.Pool.Exec(ctx, `insert into comment_deliveries (comment_id, target, attempt, delivery, envelope_id, state)
			values ($1, $2, 1, 'aside', $3, 'queued')`, post.ID, "role:"+role, envelope); err != nil {
			t.Fatalf("seed comment %s's attempt: %v", post.ID, err)
		}
		return
	}
	if _, err := database.Pool.Exec(ctx, `insert into message_deliveries (message_id, attempt, delivery, session_id, envelope_id, state, requested_by)
		values ($1, 1, 'aside', '', $2, 'queued', '{"kind":"user","id":"alice"}')`, post.ID, envelope); err != nil {
		t.Fatalf("seed message %s's attempt: %v", post.ID, err)
	}
}

// A kept copy of Dispatch's delivery of a post that the listener's walk forwarded to the role's
// holder, whose forward notice Dispatch reads only after the copy's expiry notice, settles the
// attempt the copy carried as sent to that holder: its session the holder, its original envelope
// back, no error, and exactly one receipt more than the expiry left. The notice is stored as the
// listener writes it - its subject notifications.envoy.kept.forwarded.<role>, its message id
// envoy.kept-forwarded.<role>.<sequence> and its body's keys - spelled out here rather than
// through the bus package's own type, so a reader that drifts from the listener's wire fails it.
//
// The control is the expiry itself, read first: the attempt reads failed with no envelope and one
// receipt, the record a person sees with Retry until the forward is read. A second post's copy
// that expired too, and whose forward no notice names, stays failed after the forward is read.
func TestAForwardNoticeReadAfterTheExpirySettlesTheAttemptSentToTheHolder(t *testing.T) {
	for _, kind := range keptDeliveryKinds {
		t.Run(kind.post, func(t *testing.T) {
			const holder = "ses_kept_forward_holder"
			role := "kept-forward-wire-" + kind.post
			rig := newRoleRig(t)
			seedIssue(t, rig.database, "T-1", nil)
			post := seedRolePost(t, rig.database, kind.post, role)
			kept := keepDelivery(t, rig, role, post)
			envelope := envelopeOf(t, kept).EventID
			seedQueuedKeptAttempt(t, rig.database, post, role, envelope)
			other := seedRolePost(t, rig.database, kind.post, role)
			otherKept := keepDelivery(t, rig, role, other)
			seedQueuedKeptAttempt(t, rig.database, other, role, envelopeOf(t, otherKept).EventID)
			outbox := holding(t, rig.deps())

			expire(t, rig.client, role, kept)
			expire(t, rig.client, role, otherKept)
			passExpiries(t, outbox)
			expired := readKeptAttempt(t, rig.database, post, role)
			otherExpired := readKeptAttempt(t, rig.database, other, role)
			for name, row := range map[string]keptAttemptRow{"the forwarded copy's": expired, "the other copy's": otherExpired} {
				if row.state != model.DeliveryStateFailed || row.session != kind.unpinned || row.envelope != sqlNull || row.failure == sqlNull {
					t.Fatalf("after the expiry %s attempt is %+v, want it failed with an error, no session and no envelope", name, row)
				}
			}
			if receipts := deliveryReceipts(t, rig.database, post); len(receipts) != 1 {
				t.Fatalf("after the expiry %s %s has %d receipts, want the expiry's one", post.Kind, post.ID, len(receipts))
			}

			item := envelopeOf(t, kept)
			body, err := json.Marshal(map[string]any{
				"event_id": item.EventID, "source_event_id": item.SourceEventID, "role": role, "dedupe_key": item.DedupeKey,
				"sequence": kept.Sequence, "kept_at": kept.Time.UnixMilli(), "session": holder, "forwarded_at": time.Now().UnixMilli(),
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := rig.client.JS().Publish("notifications.envoy.kept.forwarded."+role, body,
				natsgo.MsgId("envoy.kept-forwarded."+role+"."+strconv.FormatUint(kept.Sequence, 10))); err != nil {
				t.Fatalf("store the forward notice of role %s's copy at %d: %v", role, kept.Sequence, err)
			}
			passExpiries(t, outbox)

			if got, want := readKeptAttempt(t, rig.database, post, role), (keptAttemptRow{model.DeliveryStateSent, holder, envelope, sqlNull}); got != want {
				t.Fatalf("after the forward notice the attempt is %+v, want %+v: sent to the holder under its original envelope", got, want)
			}
			if receipts := deliveryReceipts(t, rig.database, post); len(receipts) != 2 {
				t.Fatalf("after the forward notice %s %s has %d receipts, want the expiry's and exactly one more", post.Kind, post.ID, len(receipts))
			}
			if got := readKeptAttempt(t, rig.database, other, role); got != otherExpired {
				t.Fatalf("the other copy's attempt is %+v after the forward notice, want it still %+v", got, otherExpired)
			}
		})
	}
}
