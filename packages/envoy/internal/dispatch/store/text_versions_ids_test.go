package store

import (
	"errors"
	"testing"
	"time"
)

func appendTextVersionsEvents(t *testing.T, database *Store, count int, createdAt string) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		with written as (
			insert into events (project_key, seq, type, actor, payload, notify, created_at)
			select 'CORE', (select coalesce(max(seq), 0) from events where project_key = 'CORE') + n,
			       'project.created', '{"kind":"user","id":"alice"}', '{}', false, a.at
			  from generate_series(1, $1::int) as n,
			       lateral (select `+createdAt+` as at) a order by n
			returning id, created_at
		)
		insert into event_delivery_state (id, published_at) select id, created_at from written`, count); err != nil {
		t.Fatal(err)
	}
}

func TestTextVersionsReachCountsWaitingRowsAcrossAnIDJump(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, latestVersion)
	seedCoreWithADefaultAssignee(t, database)
	const baseline = `timestamptz '2020-01-01 00:00:00+00'`
	appendTextVersionsEvents(t, database, 1, baseline)
	var cursor int64
	if err := database.Pool.QueryRow(ctx, `select max(id) from public.events`).Scan(&cursor); err != nil {
		t.Fatal(err)
	}
	stored := time.Date(2020, 1, 2, 0, 0, 0, 0, time.UTC)
	cut := stored.Add(time.Hour)
	if _, err := database.Pool.Exec(ctx, `insert into search_text_versions_fill (id, event_id, reach, rules) values (1, $1, $2, $3);
	`, cursor, stored, TextVersionsRules); err != nil {
		t.Fatal(err)
	}
	if _, err := database.TextVersionsAt(ctx, cut, RoleStatementTimeout); err != nil {
		t.Fatalf("caught-up fill: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `select setval('public.events_id_seq', 8000000000000, true)`); err != nil {
		t.Fatal(err)
	}
	appendTextVersionsEvents(t, database, 1, `timestamptz '2020-01-03 00:00:00+00'`)
	if _, err := database.TextVersionsAt(ctx, cut, RoleStatementTimeout); err != nil {
		t.Fatalf("one waiting row after an id jump made the as-of reach unavailable: %v", err)
	}
	appendTextVersionsEvents(t, database, textVersionsFillWindow-1, `timestamptz '2020-01-03 00:00:00+00'`)
	if _, err := database.TextVersionsAt(ctx, cut, RoleStatementTimeout); err != nil {
		t.Fatalf("exactly 5,000 waiting rows made the as-of reach unavailable: %v", err)
	}
	appendTextVersionsEvents(t, database, 1, `timestamptz '2020-01-03 00:00:00+00'`)
	var refusal *TextVersionsNotReachedError
	if _, err := database.TextVersionsAt(ctx, cut, RoleStatementTimeout); !errors.As(err, &refusal) || !refusal.Reach.Equal(stored) {
		t.Fatalf("5,001 waiting rows: %v, want the stored reach %s", err, stored)
	}
}

func TestTextVersionsQueriesBoundSparseRowsAndKeepAPastCursorUnavailable(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, latestVersion)
	seedCoreWithADefaultAssignee(t, database)
	appendTextVersionsEvents(t, database, 1, `timestamptz '2020-01-01 00:00:00+00'`)
	if _, err := database.Pool.Exec(ctx, `select setval('public.events_id_seq', 8000000000000, true)`); err != nil {
		t.Fatal(err)
	}
	appendTextVersionsEvents(t, database, 2, `timestamptz '2020-01-03 00:00:00+00' - n * interval '1 hour'`)
	for _, query := range []string{textVersionsStartQuery, textVersionsUnwrittenQuery} {
		for _, row := range []struct {
			cursor int64
			near   bool
		}{{1, true}, {8_000_000_000_002, true}, {8_000_000_000_003, false}} {
			var near bool
			if query == textVersionsStartQuery {
				var now time.Time
				var isolation string
				if err := database.Pool.QueryRow(ctx, query, row.cursor, textVersionsFillWindow).Scan(&now, &isolation, &near); err != nil {
					t.Fatal(err)
				}
			} else {
				got := readTextVersionsUnwritten(t, ctx, database, query, row.cursor)
				near = got.near
				if row.cursor == 1 && (got.oldest == nil || !got.oldest.Equal(time.Date(2020, 1, 2, 22, 0, 0, 0, time.UTC))) {
					t.Errorf("oldest timestamp above the sparse cursor = %v, want the second row's earlier time", got.oldest)
				}
			}
			if near != row.near {
				t.Errorf("cursor %d: near %t, want %t", row.cursor, near, row.near)
			}
		}
	}
}
