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
	required := []string{"pull_request_heads_item_claims", "delivery_pull_requests_item_claims", "events_source_rule", "write_suggestions_nodes"}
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
	for _, progress := range required {
		if !seen[progress] {
			t.Fatalf("the key fill schedule lacks %s", progress)
		}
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
	var measured []keyFill
	for index, candidate := range candidates {
		if index < 3 || candidate.fill.over != candidate.fill.table || slices.Contains(required, candidate.fill.progress) {
			measured = append(measured, candidate.fill)
		}
	}
	var slowest string
	var longest time.Duration
	for index, fill := range measured {
		t.Run(fill.progress, func(t *testing.T) {
			elapsed := measureKeyFillBlock(t, database, fill, timingSeries(index*timingRowCount+1, (index+1)*timingRowCount))
			if elapsed > longest {
				slowest, longest = fill.progress, elapsed
			}
		})
	}
	t.Logf("KEY FILL MEASUREMENT: slowest among measured heuristic candidates, item-claim fills and every over-relation fill=%s one-block span=%s; this is not proof that unmeasured tables are faster; native route: TestOneBlockOfTheSlowestKeyFillFitsBeforeTheDeadlockCheck", slowest, longest)
}

const timingRowCount = 256

// timingSeries is the numbers n of one measurement. Several fills walk one table, and rows of the same numbers would have
// the same keys.
func timingSeries(first, last int) string {
	return fmt.Sprintf("generate_series(%d, %d) n", first, last)
}

func measureKeyFillBlock(t *testing.T, database *Store, fill keyFill, series string) time.Duration {
	t.Helper()
	ctx := t.Context()
	source := fill.over
	stored := keyFillRowsOf(t, database, fill, series)
	if stored.base == nil {
		seedContentCatalog(t, database, []string{source})
	} else if countRowSecurityRows(t, database, source, "true") == 0 {
		plant(t, database, source, stored.base)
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
	var protection, nullable []string
	if RowSecurityClasses[source].TargetOnly {
		for _, column := range rowSecurityStoredColumns(RowSecurityClasses, source) {
			nullable = append(nullable, column.Name)
		}
		protection = nullable
	} else if source == fill.table {
		protection, nullable = rowSecurityStoredProtection(t, database, source)
	}
	if stored.natural != nil {
		own := slices.DeleteFunc(slices.Clone(names), func(name string) bool { return slices.Contains(protection, name) })
		if !slices.Equal(own, stored.natural) {
			t.Fatalf("%s holds %v besides its protection, want %v alone; give its fixture a realistic payload", source, own, stored.natural)
		}
	}
	stripped := make([]string, 0, len(nullable))
	for _, name := range nullable {
		stripped = append(stripped, `'`+name+`', null`)
	}
	patch := stored.identity + ", " + stored.payload
	if len(stripped) != 0 {
		patch += ", " + strings.Join(stripped, ", ")
	}
	table := pgx.Identifier{"public", source}.Sanitize()
	unfilled := "true"
	if stored.filled != "" {
		unfilled = "(" + stored.filled + ") is not true"
	}
	var block int64
	var rows int
	var width float64
	err = pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		if stored.before != nil {
			if _, err := tx.Exec(ctx, stored.before(series)); err != nil {
				return fmt.Errorf("store what the rows name: %w", err)
			}
		}
		if _, err := tx.Exec(ctx, `insert into `+table+` (`+strings.Join(quoted, ", ")+`) overriding system value
			select `+strings.Join(selected, ", ")+` from (select to_jsonb(t) value from `+table+` t limit 1) original,
			`+series+`,
			lateral jsonb_populate_record(null::`+table+`, original.value || jsonb_build_object(`+patch+`)) copy`); err != nil {
			return err
		}

		return tx.QueryRow(ctx, `select block, count(*)::int, avg(width)::float8 from (
			select split_part(trim(both '()' from ctid::text), ',', 1)::bigint block, pg_column_size(t) width
			from `+table+` t where t.xmin = pg_current_xact_id()::xid and `+unfilled+`
		) rows group by block order by count(*) filter(where width >= 400) desc, count(*) desc, block desc limit 1`).Scan(&block, &rows, &width)
	})
	if err != nil {
		t.Fatalf("load realistic-width rows of %s for %s: %v", source, fill.progress, err)
	}
	if stored.natural != nil {
		if rows < 20 {
			t.Fatalf("natural-width %s block holds %d eligible rows averaging %.0f bytes, want at least 20", source, rows, width)
		}
	} else if rows < 2 || width < 400 {
		t.Fatalf("realistic %s block holds %d rows averaging %.0f bytes, want multiple rows at least 400 bytes wide", source, rows, width)
	}
	var filled int
	if stored.filled != "" {
		filled = countRowSecurityRows(t, database, source, stored.filled)
	}
	changeRow(t, database, `insert into key_fills(table_name) values($1) on conflict do nothing`, "timing-"+fill.progress)
	var boundSeconds float64
	if err := database.Pool.QueryRow(ctx, `select extract(epoch from current_setting('deadlock_timeout')::interval) / 2`).Scan(&boundSeconds); err != nil {
		t.Fatal(err)
	}
	bound := time.Duration(boundSeconds * float64(time.Second))
	var elapsed time.Duration
	var processed int64
	began := time.Now()
	_, err = database.walkBatch(ctx, blockWalk{
		over: source,
		load: func(ctx context.Context, tx pgx.Tx) (blockPlace, error) {
			began = time.Now()
			var ignored int64
			err := tx.QueryRow(ctx, `select next_block from key_fills where table_name = $1 for update`, "timing-"+fill.progress).Scan(&ignored)
			return blockPlace{next: block}, err
		},
		run: func(ctx context.Context, tx pgx.Tx, first, past string) (written int64, err error) {
			err = tx.QueryRow(ctx, fill.statement, first, past).Scan(&written)
			processed = written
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
	t.Logf("KEY FILL MEASUREMENT: progress=%s table=%s over=%s block=%d eligible_rows=%d mean_row_bytes=%.0f rows_processed=%d progress-lock-through-commit=%s bound=%s server_deadlock_timeout=%s", fill.progress, fill.table, source, block, rows, width, processed, elapsed, bound, bound*2)
	if elapsed >= bound {
		t.Fatalf("one block of %s took %s against bound %s", fill.table, elapsed, bound)
	}
	if stored.filled != "" {
		gained := countRowSecurityRows(t, database, source, stored.filled) - filled
		if processed < int64(rows) || gained < rows {
			t.Fatalf("%s processed %d rows and gave %d rows of %s what they lacked, want each of the measured block's %d", fill.progress, processed, gained, source, rows)
		}
	}
	return elapsed
}

type timingRows struct {
	identity, payload string
	before            func(series string) string
	filled            string
	base              map[string]any
	natural           []string
}

const (
	timingWords   = `repeat(md5(n::text), 12)`
	timingWriter  = `jsonb_build_object('kind', 'user', 'id', 'carol', 'origin', jsonb_build_object('session_title', ` + timingWords + `))`
	timingClaimed = `t.item_claim_issue_keys = array['KEYCASE-1'] and t.item_claims_unread is not null and t.target_project_keys @> array['SEEDA']`
)

func timingSuggestedNodes(series string) string {
	return `insert into public.graph_nodes (kind, id, supertag, visibility, state, project_key, made_at, made_by, source_event)
	select 'interaction', 'fill-timing-' || n, 'interaction', 'project', 'live', 'SEEDB', now(), '{"kind":"user","id":"carol"}', 0 from ` + series
}

func timingDeliveredHeads(series string) string {
	return `insert into public.delivery_pull_requests (repo, number, title, url, author, issue_key)
	select 'acme/widgets', (select max(number) from public.pull_request_heads) + n, ` + timingWords + `,
		'https://github.com/acme/widgets/pull/' || n, 'carol', 'KEYCASE-1' from ` + series + ` on conflict do nothing`
}

func keyFillRowsOf(t *testing.T, database *Store, fill keyFill, series string) timingRows {
	t.Helper()
	switch fill.progress {
	case "events_source_rule":
		return timingRows{
			identity: `'id', nextval('events_id_seq'), 'seq', (select coalesce(max(seq), 0) from public.events) + n`,
			payload: `'type', 'issue.deployed', 'issue_key', 'KEYCASE-1', 'project_key', null, 'artifact_id', null, 'actor', ` + timingWriter + `,
				'payload', jsonb_build_object('repo', 'acme/fill-timing', 'number', n, 'body', ` + timingWords + `)`,
			filled: `t.source_rule_required is not null and t.words_unread is not null and t.subject_project is not null`,
		}
	case "write_suggestions_nodes":
		return timingRows{
			identity: `'id', gen_random_uuid(), 'suggested_kind', 'interaction', 'suggested_id', 'fill-timing-' || n, 'suggested_issue_key', null, 'suggested_project_key', null`,
			payload:  `'outcome_detail', ` + timingWords,
			before:   timingSuggestedNodes,
		}
	}
	var claimed string
	if strings.HasSuffix(fill.progress, "_item_claims") {
		claimed = timingClaimed
	}
	switch fill.over {
	case "events":
		return timingRows{
			identity: `'id', nextval('events_id_seq'), 'seq', (select coalesce(max(seq), 0) from public.events) + n`,
			payload:  `'actor', jsonb_build_object('kind', 'session', 'id', 'fill-timing-' || n), 'created_at', '2020-01-01'::timestamptz, 'payload', jsonb_build_object('title', 'Key fill measurement', 'body', ` + timingWords + `)`,
		}
	case "request_keys":
		return timingRows{identity: `'idempotency_key', 'fill-timing-' || n`, payload: `'path', '/api/v2/messages/' || ` + timingWords}
	case "messages", "comments", "asks", "broadcasts":
		column := "body"
		if fill.table == "asks" {
			column = "question"
		}
		return timingRows{identity: `'id', gen_random_uuid()`, payload: `'` + column + `', ` + timingWords}
	case "search_items":
		return timingRows{identity: `'id', gen_random_uuid()::text`, payload: `'text', ` + timingWords}
	case "request_key_steps":
		return timingRows{identity: `'id', 10000+n`, payload: `'entry', jsonb_build_object('key', 'KEYCASE-1', 'step', ` + timingWords + `)`}
	case "pull_request_heads":
		return timingRows{
			identity: `'number', (select max(number) from public.pull_request_heads) + n, 'head_sha', md5(n::text) || left(md5((-n)::text), 8)`,
			payload:  `'head_ref', 'work', 'title', ` + timingWords + `, 'attribution_source', 'external_link', 'item_claim_issue_keys', null, 'item_claims_unread', null`,
			before:   timingDeliveredHeads,
			filled:   claimed,
			base:     map[string]any{"repo": "acme/widgets", "number": 1, "head_sha": "stored", "state": "open", "issue_key": "KEYCASE-1"},
		}
	case "delivery_pull_requests":
		return timingRows{
			identity: `'number', (select max(number) from public.delivery_pull_requests) + n`,
			payload: `'title', ` + timingWords + `, 'attribution_title_keys', '[]'::jsonb, 'attribution_cited_issues', '[]'::jsonb,
				'attribution_branch_keys', '[]'::jsonb, 'attribution_commit_keys', '[]'::jsonb, 'attribution_body_trailer_keys', '[]'::jsonb,
				'attribution_commit_trailer_keys', '[]'::jsonb, 'attribution_title_only_keys', '[]'::jsonb, 'attribution_head_repo', 'acme/widgets',
				'item_claim_issue_keys', null, 'item_claims_unread', null`,
			filled: claimed,
			base:   map[string]any{"repo": "acme/widgets", "number": 100001, "issue_key": "KEYCASE-1"},
		}
	case "merge_bot_staging_cancels":
		return timingRows{
			identity: `'staging', md5('fill-timing-staging-' || n)::uuid`,
			payload:  `'run', 900000 + n, 'work', 'tree'`,
			natural:  []string{"repo", "staging", "n", "run", "work", "observed_at"},
			base:     map[string]any{"repo": "acme/widgets"},
		}
	case "merge_bot_staging_pushes":
		return timingRows{
			identity: `'staging', md5('fill-timing-staging-' || n)::uuid`,
			payload:  `'run', 900000 + n, 'reason', ` + timingWords,
			base:     map[string]any{"repo": "acme/widgets"},
		}
	case "merge_bot_run_causes":
		return timingRows{
			identity: `'run', 900000 + n`,
			payload:  `'verdict', 'leaves', 'named', jsonb_build_array(1), 'tests', jsonb_build_array(` + timingWords + `)`,
			base:     map[string]any{"repo": "acme/widgets", "verdict": "lands"},
		}
	case "going_events", "going_request_sources":
		prefix := "fill-timing-" + fill.progress
		contentExec(t, database, `insert into messages (id, issue_key, author, body)
			select md5($1 || '-message-' || n)::uuid, 'KEYCASE-1', '{"kind":"user","id":"carol"}', `+timingWords+`
			from `+series, prefix)
		contentExec(t, database, `insert into going_requests (id, author, project, words, ends_at)
			select md5($1 || '-request-' || n)::uuid, '{"kind":"user","id":"carol"}', 'SEEDA', `+timingWords+`, now() + interval '1 hour'
			from `+series, prefix)
		message := `md5(` + QuoteLiteral(prefix) + ` || '-message-' || n)::uuid`
		rows := timingRows{identity: `'request_id', md5(` + QuoteLiteral(prefix) + ` || '-request-' || n)::uuid`}
		if fill.over == "going_events" {
			rows.payload = `'sequence', 10000 + n, 'name', 'item', 'data', jsonb_build_object('kind', 'message', 'id', ` + message + `, 'text', ` + timingWords + `)`
		} else {
			rows.payload = `'kind', 'message', 'item_id', ` + message + `::text`
			rows.natural = []string{"request_id", "kind", "item_id"}
		}
		return rows
	default:
		t.Fatalf("rendered fill %s over %s ranks among the measured candidates; add its real-row-width fixture before claiming one block fits", fill.progress, fill.over)
		return timingRows{}
	}
}
