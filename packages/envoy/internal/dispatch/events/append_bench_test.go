package events

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// BenchmarkAnAppend times the transaction of one append. It then reports, from the server's own
// counters over 200 more, what the trigger that gives an inserted event its delivery rows takes of
// it, which the time of the commit does not blur.
func BenchmarkAnAppend(b *testing.B) {
	ctx := b.Context()
	database := storetest.Open(b)
	seedEventOwners(b, database)
	broker := NewBroker()
	event := model.Event{
		IssueKey: new("PP-1"), Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.CommentEventPayload{Comment: model.Comment{ID: "00000000-0000-4000-8000-000000000001", Body: "Timed."}},
	}
	for b.Loop() {
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			_, err := broker.Append(ctx, tx, event)
			return err
		}); err != nil {
			b.Fatal(err)
		}
	}
	const counted = 200
	var milliseconds float64
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local track_functions = 'pl'`); err != nil {
			return err
		}
		for range counted {
			if _, err := broker.Append(ctx, tx, event); err != nil {
				return err
			}
		}
		return tx.QueryRow(ctx, `select total_time from pg_stat_xact_user_functions
			where schemaname = 'public' and funcname = 'event_delivery_from_legacy'`).Scan(&milliseconds)
	}); err != nil {
		b.Fatal(err)
	}
	b.ReportMetric(milliseconds*1e6/counted, "trigger-ns/append")
}
