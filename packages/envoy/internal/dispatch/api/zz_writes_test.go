package api

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestZZWrites(t *testing.T) {
	w := newZZWorld(t)
	w.index(`create index events_comment_receipts on public.events ((payload->>'comment_id'), id desc) where type in ('comment.delivery')`)
	w.index(`create index events_message_receipts on public.events ((payload->>'message_id'), id desc) where type in ('message.delivery')`)
	conn, err := pgx.ConnectConfig(t.Context(), w.database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	insert := func(kind, post string) string {
		return `insert into public.events (id, issue_key, seq, type, actor, payload, notify, published_at, created_at)
			select 900000000 + g, '` + w.key + `', 5000000 + g, '` + kind + `', '{"kind": "session", "id": "zz"}', jsonb_build_object('` + post + `', gen_random_uuid(), 'target', 'session:' || g, 'attempt', 1, 'delivery', 'steer', 'state', 'sent', 'session_id', g::text), false, null, now() from generate_series(1, 5000) g`
	}
	const publish = `update public.events set published_destinations = published_destinations || array['notifications.dispatch.issue.zz'],
		published_at = now(), publish_error = null, next_attempt_at = null where id > 900000000 and published_at is null`
	for _, one := range []struct{ name, kind, post, index string }{
		{"comment receipts", "comment.delivery", "comment_id", "events_comment_receipts"},
		{"message receipts", "message.delivery", "message_id", "events_message_receipts"},
		{"other events", "result.recorded", "x", "events_comment_receipts"},
		{"comments", "comment.created", "id", "events_comment_receipts"},
	} {
		w.zzWrites(conn, one.name, []string{insert(one.kind, one.post), publish}, one.index)
	}
}

func (w *zzWorld) zzWrites(conn *pgx.Conn, name string, statements []string, index string) {
	w.t.Helper()
	ctx := w.t.Context()
	took, wal := map[bool][][]float64{true: {nil, nil}, false: {nil, nil}}, map[bool][][]float64{true: {nil, nil}, false: {nil, nil}}
	var hot float64
	for turn := range 24 {
		with := turn%2 == 0
		tx, err := conn.Begin(ctx)
		if err != nil {
			w.t.Fatal(err)
		}
		if !with {
			if _, err := tx.Exec(ctx, "drop index public."+index); err != nil {
				w.t.Fatal(err)
			}
		}
		for step, statement := range statements {
			var text []byte
			if err := tx.QueryRow(ctx, "explain (analyze, wal, timing off, summary, format json) "+statement).Scan(&text); err != nil {
				w.t.Fatal(err)
			}
			var explained []struct {
				Plan      map[string]any `json:"Plan"`
				Execution float64        `json:"Execution Time"`
			}
			if err := json.Unmarshal(text, &explained); err != nil {
				w.t.Fatal(err)
			}
			if turn > 3 {
				bytes, _ := explained[0].Plan["WAL Bytes"].(float64)
				took[with][step], wal[with][step] = append(took[with][step], explained[0].Execution), append(wal[with][step], bytes)
			}
		}
		if err := tx.QueryRow(ctx, "select pg_stat_get_xact_tuples_hot_updated('public.events'::regclass)::float8").Scan(&hot); err != nil {
			w.t.Fatal(err)
		}
		if err := tx.Rollback(ctx); err != nil {
			w.t.Fatal(err)
		}
	}
	for step, label := range []string{"insert", "publication"} {
		fmt.Printf("ZZWRITE %-18s %-12s with the index %.1f ms (%.1f to %.1f), without %.1f ms (%.1f to %.1f) for 5,000: %.2f us and %.0f WAL bytes more for each, %.0f bytes without | in-place updates %.0f\n", name, label,
			zzMedian(took[true][step]), slices.Min(took[true][step]), slices.Max(took[true][step]),
			zzMedian(took[false][step]), slices.Min(took[false][step]), slices.Max(took[false][step]),
			(zzMedian(took[true][step])-zzMedian(took[false][step]))/5, (slices.Min(wal[true][step])-slices.Min(wal[false][step]))/5000, slices.Min(wal[false][step])/5000, hot)
	}
}
