package outbox

import (
	"context"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/outbox/copyrule"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestARecordThatWritesNoOwedKeysLeavesAMentionCopyWaiting(t *testing.T) {
	t.Parallel()
	for _, tc := range recordsAfterARouteMove {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			moved := recordAfterARouteMove(t, tc.record)
			owed, _, _, _ := eventRecord(t, moved.database, moved.earlier)
			by, err := copyrule.Holder(ctx, moved.database.Pool, moved.comment, moved.s1, nil)
			if err != nil {
				t.Fatalf("read the rule: %v", err)
			}
			t.Logf("the earlier event owes %v after the record; s1's copy waits behind %s", owed, describeHolder(by))
			if by == nil || by.EventID != moved.earlier {
				t.Fatalf("s1's copy waits behind %s, want the earlier event %d: it owes s1 a send since the route moved", describeHolder(by), moved.earlier)
			}
			if _, err := moved.database.Pool.Exec(ctx, `update event_delivery_state set published_at = now() where id = $1`, moved.earlier); err != nil {
				t.Fatalf("publish the earlier event: %v", err)
			}
			if by, err := copyrule.Holder(ctx, moved.database.Pool, moved.comment, moved.s1, nil); err != nil || by != nil {
				t.Fatalf("control: with the earlier event published, s1's copy waits behind %s (%v), want nothing", describeHolder(by), err)
			}
		})
	}
}

func TestARecordWithoutTheHoldWritesNoOwedColumnsOfAnEventItPublishes(t *testing.T) {
	t.Parallel()
	for _, tc := range recordsAfterARouteMove {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			moved := recordAfterARouteMove(t, tc.record)
			var neither, both bool
			if err := moved.database.Pool.QueryRow(context.Background(), `
				select owed_keys is null and owed_seq is null, coalesce(owed_keys = '{}' and owed_seq = $2, false)
				from event_delivery where id = $1
			`, moved.updated, moved.lastSeq).Scan(&neither, &both); err != nil {
				t.Fatalf("read issue.updated's owed columns: %v", err)
			}
			t.Logf("issue.updated after the record: neither column written %v, both written as of last_seq %d %v", neither, moved.lastSeq, both)
			if tc.record == "held" && !both {
				t.Fatalf("the record with the hold left issue.updated's owed_keys and owed_seq unwritten, want '{}' and %d", moved.lastSeq)
			}
			if tc.record != "held" && !neither {
				t.Fatalf("a record without the hold wrote issue.updated's owed_keys or owed_seq, want neither: the record writes them only while the hold is its own")
			}
		})
	}
}

var recordsAfterARouteMove = []struct {
	name   string
	record string
}{
	{name: "a record made after its process lost the publisher hold", record: "lost"},
	{name: "a record of the release before this one", record: "previous"},
	{name: "control: the record with the hold", record: "held"},
}

type routeMoveRecord struct {
	database                  *store.Store
	earlier, comment, updated int64
	lastSeq                   int
	s1                        string
}

func recordAfterARouteMove(t *testing.T, record string) routeMoveRecord {
	t.Helper()
	ctx := context.Background()
	database := storetest.Open(t)
	broker := events.NewBroker()
	route := "session:s2"
	seedIssue(t, database, "T-1", &route)
	alice := model.Actor{Kind: "user", ID: "alice"}
	earlier := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: alice,
		Payload: model.MessageEventPayload{Message: model.Message{ID: "6b1b1c5e-0d3a-4c38-9b7e-0a5f8a0c0404", IssueKey: new("T-1"), Body: "earlier"}},
	})
	s1, s2 := contracts.LegacyAgentSubject("s1"), contracts.LegacyAgentSubject("s2")
	deps := Deps{Store: database, Publisher: &recordingPublisher{failTopic: s2}, Broker: broker}
	holder := holding(t, deps)
	holder.scan(ctx, unfenced{})
	if owed, _, _, _ := eventRecord(t, database, earlier.ID); !slices.Equal(owed, []string{s2}) {
		t.Fatalf("the earlier event owes %v, want s2's subject alone", owed)
	}
	commentID := seedComment(t, database, "T-1", alice, "@session:s1 look", nil)
	comment := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: commentID, IssueKey: new("T-1"), Body: "@session:s1 look",
			Mentions: []model.Mention{{Target: "session:s1", Delivery: "steer"}},
		}},
	})
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the route's move: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `update issues set route = 'session:s1' where key = 'T-1'`); err != nil {
		t.Fatalf("move the route: %v", err)
	}
	updated, err := broker.Append(ctx, tx, model.Event{
		IssueKey: new("T-1"), Type: "issue.updated", Actor: alice,
		Payload: model.IssueEventPayload{Changed: []string{"route"}},
	})
	if err != nil {
		t.Fatalf("append issue.updated: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the route's move: %v", err)
	}
	item, err := envelope(updated, "", nil)
	if err != nil {
		t.Fatalf("build issue.updated's envelope: %v", err)
	}
	var lastSeq int
	if err := database.Pool.QueryRow(ctx, `select last_seq from issues where key = 'T-1'`).Scan(&lastSeq); err != nil {
		t.Fatalf("read T-1's last_seq: %v", err)
	}
	outcomes := []outcome{
		{id: earlier.ID, state: owedAgain, owed: []string{s1}, owedKnown: true, owedSeq: lastSeq},
		{id: updated.ID, state: published, reached: []string{item.Topic}, owed: []string{}, owedKnown: true, owedSeq: lastSeq},
	}
	switch record {
	case "lost":
		if holds, _, err := recordBatch(ctx, deps, outcomes, uuid.New(), graphWrite{}); err != nil || holds {
			t.Fatalf("record without the hold: holds %v, %v; want the hold another's", holds, err)
		}
	case "previous":
		if _, err := database.Pool.Exec(ctx, `
			update event_delivery_state set published_destinations = published_destinations || $2::text[], published_at = now(),
				publish_error = null, next_attempt_at = null
			where id = $1 and published_at is null
		`, updated.ID, []string{item.Topic}); err != nil {
			t.Fatalf("record issue.updated as the previous release does: %v", err)
		}
	case "held":
		if holds, _, err := recordBatch(ctx, deps, outcomes, holder.instance, graphWrite{}); err != nil || !holds {
			t.Fatalf("record with the hold: holds %v, %v; want the hold this process's", holds, err)
		}
	}
	var published bool
	if err := database.Pool.QueryRow(ctx, `select published_at is not null from event_delivery where id = $1`, updated.ID).Scan(&published); err != nil || !published {
		t.Fatalf("issue.updated published %v (%v), want published by the record", published, err)
	}
	return routeMoveRecord{database: database, earlier: earlier.ID, comment: comment.ID, updated: updated.ID, lastSeq: lastSeq, s1: s1}
}
