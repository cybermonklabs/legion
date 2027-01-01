package outbox

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestDeliveredToIsAPointFactTheFenceDoesNotDrop(t *testing.T) {
	t.Parallel()
	const role = "point-fact-role"
	database := storetest.Open(t)
	ctx := context.Background()
	broker := events.NewBroker()
	route := "role:" + role
	seedIssue(t, database, "T-1", &route)
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, route, created_by, rank)
		values ('T-2', 'TT', 2, 'Second issue', $1, '{"kind":"user","id":"alice"}', 'V')
	`, route); err != nil {
		t.Fatalf("create issue T-2: %v", err)
	}
	alice := model.Actor{Kind: "user", ID: "alice"}
	const earlierComment, laterComment = "6a1f0c2e-1111-4c1a-9a51-0d2f3b4c5d01", "6a1f0c2e-2222-4c1a-9a51-0d2f3b4c5d02"
	earlier := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{Comment: model.Comment{ID: earlierComment, Body: "The earlier delivery."}},
	})
	later := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-2"), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{Comment: model.Comment{ID: laterComment, Body: "The later delivery."}},
	})
	if earlier.ID >= later.ID {
		t.Fatalf("the earlier event is %d and the later %d; the test needs them in that order", earlier.ID, later.ID)
	}

	claim := liveClaim(roleHolder)
	publisher := &recordingPublisher{failSummary: payloadSummary(earlier, "")}
	outbox := holding(t, Deps{Store: database, Publisher: publisher, Broker: broker,
		RoleClaims: claim, Sessions: claim})

	outbox.scan(ctx, unfenced{})
	requirePublished(t, database, later, true)
	requirePublished(t, database, earlier, false)
	if deliveries := roleDeliveries(t, database, role); len(deliveries) != 1 || deliveries[0] != (roleDelivery{laterComment, later.ID}) {
		t.Fatalf("after the first scan the role's deliveries read %+v, want the later event's alone: the earlier event's sends failed", deliveries)
	}

	publisher.mu.Lock()
	publisher.failSummary = ""
	publisher.mu.Unlock()
	if _, err := database.Pool.Exec(ctx, `update event_delivery_state set next_attempt_at = now() where id = $1`, earlier.ID); err != nil {
		t.Fatalf("end event %d's back-off: %v", earlier.ID, err)
	}
	outbox.scan(ctx, unfenced{})
	requirePublished(t, database, earlier, true)
	both := []roleDelivery{{laterComment, later.ID}, {earlierComment, earlier.ID}}
	if deliveries := roleDeliveries(t, database, role); len(deliveries) != 2 || deliveries[0] != both[0] || deliveries[1] != both[1] {
		t.Fatalf("after the earlier event's send the role's deliveries read %+v, want %+v: a delivery is a point fact, and the write of event %d, recorded after event %d's, is a delivery of its own rather than a stale write the later one replaced",
			deliveries, both, earlier.ID, later.ID)
	}

	if _, err := database.Pool.Exec(ctx, `
		update event_delivery_state set published_at = null, published_destinations = '{}', next_attempt_at = now()
		where id = $1
	`, earlier.ID); err != nil {
		t.Fatalf("put event %d back as it was before its send: %v", earlier.ID, err)
	}
	sent := len(publisher.all())
	outbox.scan(ctx, unfenced{})
	if len(publisher.all()) == sent {
		t.Fatalf("the third scan sent nothing, so the batch was not sent again")
	}
	requirePublished(t, database, earlier, true)
	if deliveries := roleDeliveries(t, database, role); len(deliveries) != 2 || deliveries[0] != both[0] || deliveries[1] != both[1] {
		t.Fatalf("after the same batch was sent again the role's deliveries read %+v, want %+v still: the repeat key refuses a second row of one event's delivery",
			deliveries, both)
	}
}

type roleDelivery struct {
	comment string
	event   int64
}

func roleDeliveries(t *testing.T, database *store.Store, role string) []roleDelivery {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select from_kind, from_id, source_event, asserted from graph_tuples
		where kind = $1 and to_kind = $2 and to_id = $3
		order by seq
	`, graphstore.TupleDeliveredTo, graphstore.KindRole, role)
	if err != nil {
		t.Fatalf("read the deliveries into role %s: %v", role, err)
	}
	defer rows.Close()
	var deliveries []roleDelivery
	for rows.Next() {
		var kind string
		var delivery roleDelivery
		var asserted bool
		if err := rows.Scan(&kind, &delivery.comment, &delivery.event, &asserted); err != nil {
			t.Fatalf("read a delivery into role %s: %v", role, err)
		}
		if kind != "comment" || !asserted {
			t.Fatalf("a delivered_to tuple into role %s is from %s %s, asserted %t; want a comment's delivery, asserted",
				role, kind, delivery.comment, asserted)
		}
		deliveries = append(deliveries, delivery)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the deliveries into role %s: %v", role, err)
	}
	return deliveries
}

func requirePublished(t *testing.T, database *store.Store, event model.Event, want bool) {
	t.Helper()
	var published bool
	if err := database.Pool.QueryRow(context.Background(),
		`select published_at is not null from event_delivery where id = $1`, event.ID).Scan(&published); err != nil {
		t.Fatalf("read event %d: %v", event.ID, err)
	}
	if published != want {
		t.Fatalf("event %d is published %t, want %t", event.ID, published, want)
	}
}
