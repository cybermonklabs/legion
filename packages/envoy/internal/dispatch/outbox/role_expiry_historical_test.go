package outbox

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestAnExpiryOfAKeptCopyThatCustodyDeliveredKeepsNothingAgain holds that the expiry notice of a
// copy on a controller role's kept lane, whose replacement historical mail custody delivered, is
// recorded settled as forwarded, and that the pass after it keeps nothing again on the lane. The
// same notice with no delivered custody row is recorded open, with no outcome, for the keep again.
func TestAnExpiryOfAKeptCopyThatCustodyDeliveredKeepsNothingAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		delivered bool
	}{
		{"custody delivered the copy's replacement", true},
		{"custody holds no delivery of the copy", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig := newRoleRig(t)
			const ordinary, controller = "expiry-historical-source", "legion-exphist-controller"
			rig.silent(t, contracts.RoleTopicPrefix+ordinary)
			event := rig.routedEvent(t, "T-1", ordinary, model.Actor{Kind: "user", ID: "alice"})
			outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
			outbox.scan(ctx, unfenced{})
			source := keptLane(t, rig.client, ordinary)
			if len(source) != 1 {
				t.Fatalf("role %s's kept lane holds %d copies, want the scan's one", ordinary, len(source))
			}
			item := envelopeOf(t, source[0])
			item.Topic = contracts.RoleTopicPrefix + controller
			holdKeptID(t, rig.client, envoybustest.KeptRoleSubject(controller), item, false)
			if _, err := rig.database.Pool.Exec(ctx, `
				update events set published_destinations = array_append(published_destinations, $2) where id = $1
			`, event.ID, contracts.RoleTopicPrefix+controller); err != nil {
				t.Fatalf("name role %s's topic among event %d's destinations: %v", controller, event.ID, err)
			}
			lane := keptLane(t, rig.client, controller)
			if len(lane) != 1 {
				t.Fatalf("role %s's kept lane holds %d copies, want the planted one", controller, len(lane))
			}
			planted := lane[0]
			if row.delivered {
				streamID, err := rig.client.StreamID(ctx)
				if err != nil {
					t.Fatalf("read the stream's identity: %v", err)
				}
				if _, err := rig.database.Pool.Exec(ctx, `
					insert into historical_dispatch_mail (stream_id, stream_sequence, stream_epoch, subject, stored_at,
						stored_at_nanos, event_id, issue_key, author, source_session, dedupe_key, message_id, data, header_block,
						authorization_kind, authorization_ref, authorized_by, authorized_at, destination_subject,
						delivery_stream_id, delivery_stream_epoch, permit_id, permit_sequence, delivered_sequence, delivered_at)
					values ($1, $2, 1, $3, now(), 0, $4, 'T-1', 'alice', '', $5, '', $6, ''::bytea,
						'owner-disposition', 'dispatch://T-1/comment/historical-expiry', 'operator@example.test', now(), $3,
						$1, 1, 'historical-mail-expiry', $2, $7, now())
				`, streamID, int64(planted.Sequence), planted.Subject, item.EventID, item.DedupeKey, planted.Data,
					int64(planted.Sequence+1)); err != nil {
					t.Fatalf("write the custody row that delivered the copy's replacement: %v", err)
				}
			}
			expire(t, rig.client, controller, planted)

			outbox.readKeptExpiries(ctx, unfenced{})
			rows := expiryRows(t, rig.database, event.ID, controller)
			if !row.delivered {
				if len(rows) != 1 || rows[0].attempt != 1 || rows[0].sequence != planted.Sequence || rows[0].settled || rows[0].outcome != nil {
					t.Fatalf("event %d's expiries on role %s are %+v, want attempt 1 open with no outcome, left to be kept again", event.ID, controller, rows)
				}
				return
			}
			if len(rows) != 1 || rows[0].attempt != 1 || rows[0].sequence != planted.Sequence || !rows[0].settled ||
				rows[0].outcome == nil || *rows[0].outcome != expiryForwarded {
				t.Fatalf("event %d's expiries on role %s are %+v, want attempt 1 settled %s", event.ID, controller, rows, expiryForwarded)
			}

			outbox.passKeptExpiries(ctx, unfenced{})
			if lane := keptLane(t, rig.client, controller); len(lane) != 1 {
				t.Fatalf("role %s's kept lane holds %d copies, want the planted one and no copy kept again", controller, len(lane))
			}
			if rows := expiryRows(t, rig.database, event.ID, controller); len(rows) != 1 || !rows[0].settled ||
				rows[0].outcome == nil || *rows[0].outcome != expiryForwarded {
				t.Fatalf("event %d's expiries on role %s are %+v after the pass, want the one settled %s", event.ID, controller, rows, expiryForwarded)
			}
			if comments := undeliveredRecords(t, rig.database, "T-1"); len(comments) != 0 {
				t.Fatalf("T-1 holds the undelivered comments %+v, want none: custody delivered the copy", comments)
			}
		})
	}
}
