package store

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestOneBlockOfTheSlowestKeyFillFitsBeforeTheDeadlockCheck(t *testing.T) {
	database := openTestStore(t)
	ctx := t.Context()
	seedContentProjects(t, database)
	seedContentCatalog(t, database, []string{"events", "request_keys", "request_key_steps", "search_items"})
	type candidate struct {
		fill keyFill
		cost float64
	}
	var candidates []candidate
	seen := map[string]bool{}
	for _, fill := range rowSecurityKeyFills() {
		progress := fill.progress
		if progress == "" {
			progress = fill.table
		}
		if seen[progress] {
			t.Fatalf("key fill progress %s is repeated", progress)
		}
		seen[progress] = true
		fill.progress = progress
		if fill.over == "" {
			fill.over = fill.table
		}
		if fill.statement == "" {
			var err error
			fill.statement, err = RowSecurityClasses.fillStatement(fill.table)
			if err != nil {
				t.Fatal(err)
			}
		}
		var encoded []byte
		if err := database.Pool.QueryRow(ctx, "explain (format json) "+fill.statement, "(0,0)", "(1,0)").Scan(&encoded); err != nil {
			t.Fatalf("plan one rendered block of %s: %v", fill.table, err)
		}
		var plans []struct {
			Plan struct {
				TotalCost float64 `json:"Total Cost"`
			} `json:"Plan"`
		}
		if err := json.Unmarshal(encoded, &plans); err != nil || len(plans) != 1 {
			t.Fatalf("decode %s's fill plan: %s (%v)", fill.table, encoded, err)
		}
		candidates = append(candidates, candidate{fill, plans[0].Plan.TotalCost})
	}
	slices.SortFunc(candidates, func(a, b candidate) int {
		if a.cost > b.cost {
			return -1
		}
		if a.cost < b.cost {
			return 1
		}
		return strings.Compare(a.fill.progress, b.fill.progress)
	})
	if len(candidates) < 3 {
		t.Fatalf("rendered only %d keyed fill candidates", len(candidates))
	}
	for _, candidate := range candidates[:min(10, len(candidates))] {
		t.Logf("rendered one-block fill plan heuristic: progress=%s table=%s over=%s estimated_cost=%.2f", candidate.fill.progress, candidate.fill.table, candidate.fill.over, candidate.cost)
	}
	var slowest string
	var longest time.Duration
	for index, candidate := range candidates {
		if index >= 3 && candidate.fill.over == candidate.fill.table {
			continue
		}
		t.Run(candidate.fill.progress, func(t *testing.T) {
			elapsed := measureKeyFillBlock(t, database, candidate.fill)
			if elapsed > longest {
				slowest, longest = candidate.fill.progress, elapsed
			}
		})
	}
	t.Logf("KEY FILL MEASUREMENT: slowest among measured heuristic candidates and every over-relation fill=%s one-block span=%s; this is not proof that unmeasured tables are faster; native route: TestOneBlockOfTheSlowestKeyFillFitsBeforeTheDeadlockCheck", slowest, longest)
}

func measureKeyFillBlock(t *testing.T, database *Store, fill keyFill) time.Duration {
	t.Helper()
	ctx := t.Context()
	source := fill.over
	seedContentCatalog(t, database, []string{source})
	var identity, payload string
	switch source {
	case "events":
		identity, payload = `'id', nextval('events_id_seq'), 'seq', (select coalesce(max(seq), 0) from public.events) + n`, `'actor', jsonb_build_object('kind', 'session', 'id', 'fill-timing-' || n), 'created_at', '2020-01-01'::timestamptz, 'payload', jsonb_build_object('title', 'Key fill measurement', 'body', repeat(md5(n::text), 12))`
	case "request_keys":
		identity, payload = `'idempotency_key', 'fill-timing-' || n`, `'path', '/api/v2/messages/' || repeat(md5(n::text), 12)`
	case "messages", "comments", "asks", "broadcasts":
		identity = `'id', gen_random_uuid()`
		column := "body"
		if fill.table == "asks" {
			column = "question"
		}
		payload = `'` + column + `', repeat(md5(n::text), 12)`
	case "search_items":
		identity, payload = `'id', gen_random_uuid()::text`, `'text', repeat(md5(n::text), 12)`
	case "request_key_steps":
		identity, payload = `'id', 10000+n`, `'entry', jsonb_build_object('key', 'KEYCASE-1', 'step', repeat(md5(n::text), 12))`
	case "going_events", "going_request_sources":
		prefix := "fill-timing-" + fill.progress
		contentExec(t, database, `insert into messages (id, issue_key, author, body)
			select md5($1 || '-message-' || n)::uuid, 'KEYCASE-1', '{"kind":"user","id":"carol"}', repeat(md5(n::text), 12)
			from generate_series(1, 256) n`, prefix)
		contentExec(t, database, `insert into going_requests (id, author, project, words, ends_at)
			select md5($1 || '-request-' || n)::uuid, '{"kind":"user","id":"carol"}', 'SEEDA', repeat(md5(n::text), 12), now() + interval '1 hour'
			from generate_series(1, 256) n`, prefix)
		request := `md5(` + QuoteLiteral(prefix) + ` || '-request-' || n)::uuid`
		message := `md5(` + QuoteLiteral(prefix) + ` || '-message-' || n)::uuid`
		identity = `'request_id', ` + request
		if source == "going_events" {
			payload = `'sequence', 10000 + n, 'name', 'item', 'data', jsonb_build_object('kind', 'message', 'id', ` + message + `, 'text', repeat(md5(n::text), 12))`
		} else {
			payload = `'kind', 'message', 'item_id', ` + message + `::text`
		}
	default:
		t.Fatalf("rendered fill %s over %s ranks among the measured candidates; add its real-row-width fixture before claiming one block fits", fill.progress, source)
	}
	columns, err := database.Pool.Query(ctx, `select attname::text from pg_attribute
		where attrelid = ('public.' || $1)::regclass and attnum > 0 and not attisdropped and attgenerated = '' order by attnum`, source)
	if err != nil {
		t.Fatal(err)
	}
	names, err := pgx.CollectRows(columns, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	quoted := make([]string, len(names))
	selected := make([]string, len(names))
	for index, name := range names {
		quoted[index] = pgx.Identifier{name}.Sanitize()
		selected[index] = "copy." + quoted[index]
	}
	var nullable []string
	if source == fill.table {
		_, nullable = rowSecurityStoredProtection(t, database, source)
	}
	stripped := make([]string, len(nullable))
	for index, name := range nullable {
		stripped[index] = `'` + name + `', null`
	}
	patch := identity + ", " + payload
	if len(stripped) != 0 {
		patch += ", " + strings.Join(stripped, ", ")
	}
	table := pgx.Identifier{"public", source}.Sanitize()
	var block int64
	var rows int
	var width float64
	err = pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into `+table+` (`+strings.Join(quoted, ", ")+`) overriding system value
			select `+strings.Join(selected, ", ")+` from (select to_jsonb(t) value from `+table+` t limit 1) original,
			generate_series(1, 256) n,
			lateral jsonb_populate_record(null::`+table+`, original.value || jsonb_build_object(`+patch+`)) copy`); err != nil {
			return err
		}
		if fill.table == "comment_list_mark_sources" {
			if _, err := tx.Exec(ctx, `set constraints all immediate`); err != nil {
				return err
			}
			tag, err := tx.Exec(ctx, `delete from public.comment_list_mark_sources s using public.comments c
				where s.comment_id = c.id and c.xmin = pg_current_xact_id()::xid`)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				return fmt.Errorf("newly planted comments have no retained source to remove")
			}
		}
		return tx.QueryRow(ctx, `select split_part(trim(both '()' from t.ctid::text), ',', 1)::bigint,
			count(*)::int, avg(pg_column_size(t))::float8 from `+table+` t
			where t.xmin = pg_current_xact_id()::xid group by 1 order by 2 desc, 1 desc limit 1`).Scan(&block, &rows, &width)
	})
	if err != nil {
		t.Fatalf("load realistic-width rows of %s for %s: %v", source, fill.progress, err)
	}
	if rows < 2 {
		t.Fatalf("realistic %s block holds %d rows averaging %.0f bytes, want multiple newly planted rows in one block", source, rows, width)
	}
	changeRow(t, database, `insert into key_fills(table_name) values($1) on conflict do nothing`, "timing-"+fill.progress)
	var boundSeconds float64
	if err := database.Pool.QueryRow(ctx, `select extract(epoch from current_setting('deadlock_timeout')::interval) / 2`).Scan(&boundSeconds); err != nil {
		t.Fatal(err)
	}
	bound := time.Duration(boundSeconds * float64(time.Second))
	var written int64
	var elapsed time.Duration
	began := time.Now()
	_, err = database.walkBatch(ctx, blockWalk{
		over: source,
		load: func(ctx context.Context, tx pgx.Tx) (blockPlace, error) {
			began = time.Now()
			var ignored int64
			err := tx.QueryRow(ctx, `select next_block from key_fills where table_name = $1 for update`, "timing-"+fill.progress).Scan(&ignored)
			return blockPlace{next: block}, err
		},
		run: func(ctx context.Context, tx pgx.Tx, first, past string) (int64, error) {
			err := tx.QueryRow(ctx, fill.statement, first, past).Scan(&written)
			if err == nil && written == 0 {
				return 0, fmt.Errorf("one block of %s wrote no key; the measurement did not exercise a fill", fill.table)
			}
			return written, err
		},
		save: func(ctx context.Context, tx pgx.Tx, place blockPlace) error {
			_, err := tx.Exec(ctx, `update key_fills set next_block = $2 where table_name = $1`, "timing-"+fill.progress, place.next)
			return err
		},
		committed: func(blockPlace) { elapsed = time.Since(began) },
	}, &blockStep{blocks: 1})
	if err != nil {
		t.Fatalf("one realistic block of %s does not fit: elapsed=%s bound=%s: %v", fill.table, time.Since(began), bound, err)
	}
	t.Logf("KEY FILL MEASUREMENT: progress=%s table=%s over=%s block=%d rows=%d written=%d mean_row_bytes=%.0f progress-lock-through-commit=%s bound=%s server_deadlock_timeout=%s", fill.progress, fill.table, source, block, rows, written, width, elapsed, bound, bound*2)
	if elapsed >= bound {
		t.Fatalf("one block of %s took %s against bound %s", fill.table, elapsed, bound)
	}
	return elapsed
}
