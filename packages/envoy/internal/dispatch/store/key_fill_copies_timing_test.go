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

	"github.com/sjawhar/envoy/internal/dispatch/store/keylesstest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestOneBlockOfTheSlowestKeyFillFitsBeforeTheDeadlockCheck(t *testing.T) {
	database := openKeyFillBlocks(t)
	ctx := t.Context()
	type candidate struct {
		fill keyFill
		cost float64
	}
	required := []string{"outbox_role_undelivered_notes", "pull_request_heads_item_claims", "delivery_pull_requests_item_claims"}
	var candidates []candidate
	var callbacks []keyFill
	fills := renderedKeyFills(t)
	for _, fill := range fills {
		if fill.run != nil {
			callbacks = append(callbacks, fill)
			continue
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
		renderedKeyFill(t, fills, progress)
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
	for _, fill := range callbacks {
		t.Logf("callback fill measured without a plan estimate: progress=%s table=%s over=%s", fill.progress, fill.table, fill.over)
	}
	var slowest string
	var longest time.Duration
	for _, fill := range append(measured, callbacks...) {
		t.Run(fill.progress, func(t *testing.T) {
			elapsed := measureKeyFillBlock(t, database, fill)
			if elapsed > longest {
				slowest, longest = fill.progress, elapsed
			}
		})
	}
	t.Logf("KEY FILL MEASUREMENT: slowest among measured heuristic candidates, item-claim fills, every over-relation fill and every callback fill=%s one-block span=%s; this is not proof that unmeasured tables are faster; native route: TestOneBlockOfTheSlowestKeyFillFitsBeforeTheDeadlockCheck", slowest, longest)
}

func openKeyFillBlocks(t *testing.T) *Store {
	t.Helper()
	database := openTestStore(t)
	keylesstest.DropConstraints(t, database.Pool)
	seedContentProjects(t, database)
	seedContentCatalog(t, database, []string{"events", "request_keys", "request_key_steps", "search_items"})
	return database
}

// renderedKeyFills are the scheduled fills with the names and the statement that fillTable gives them.
func renderedKeyFills(t *testing.T) []keyFill {
	t.Helper()
	fills := rowSecurityKeyFills()
	seen := map[string]bool{}
	for index := range fills {
		fill := &fills[index]
		if fill.progress == "" {
			fill.progress = fill.table
		}
		if seen[fill.progress] {
			t.Fatalf("key fill progress %s is repeated", fill.progress)
		}
		seen[fill.progress] = true
		if fill.over == "" {
			fill.over = fill.table
		}
		if fill.run == nil && fill.statement == "" {
			var err error
			if fill.statement, err = RowSecurityClasses.fillStatement(fill.table); err != nil {
				t.Fatal(err)
			}
		}
	}
	return fills
}

func renderedKeyFill(t *testing.T, fills []keyFill, progress string) keyFill {
	t.Helper()
	index := slices.IndexFunc(fills, func(fill keyFill) bool { return fill.progress == progress })
	if index < 0 {
		t.Fatalf("the key fill schedule lacks %s", progress)
	}
	return fills[index]
}

func TestAKeyFillBlockThatIsSlowOnceIsMeasuredAgain(t *testing.T) {
	t.Parallel()
	database := openKeyFillBlocks(t)
	fillClock(t, database)
	fill := renderedKeyFill(t, renderedKeyFills(t), "merge_bot_tree_checks")
	block := storeKeyFillBlock(t, database, fill)
	slowFirstRun(t, database, fill.over, "true")
	if spans, err := block.fill(t, database, fill); err != nil || len(spans) < 2 {
		t.Fatalf("a block whose first try alone is slow took tries of %s, %v; want a later try to fill the same rows", spans, err)
	}
	requireSlowFirstRun(t, database)
}

func TestAKeyFillBlockThatIsAlwaysSlowIsNamedWithEachTry(t *testing.T) {
	t.Parallel()
	database := openKeyFillBlocks(t)
	fillClock(t, database)
	fill := renderedKeyFill(t, renderedKeyFills(t), "merge_bot_tree_checks")
	block := storeKeyFillBlock(t, database, fill)
	bound := keyFillDeadlockTimeout(t, database) / 2
	changeRow(t, database, fmt.Sprintf(`create function slow_block() returns trigger language plpgsql as $$
		begin
			perform pg_sleep(%f);
			return new;
		end $$;
		create trigger slow_block before update on %s for each row execute function slow_block()`, bound.Seconds()*1.2, fill.over))
	spans, err := block.fill(t, database, fill)
	if !ranOutOfTime(t.Context(), err) || len(spans) != keyFillRowTries {
		t.Fatalf("a block that is always slower than %s took tries of %s, %v; want the server to end each of %d tries", bound, spans, err, keyFillRowTries)
	}
	for _, words := range []string{fill.table, bound.String(), fmt.Sprint(spans)} {
		if !strings.Contains(err.Error(), words) {
			t.Errorf("the failure %q does not name %s", err, words)
		}
	}
	changeRow(t, database, `drop trigger slow_block on `+fill.over)
	if _, err := block.fill(t, database, fill); err != nil {
		t.Errorf("after the slow tries: %v; want the same rows still without keys, and filled now", err)
	}
}

// TestAFillWithManyStatementsForEachRowKeepsTheirPlans reads the setting inside the write of a row, where the row's own
// triggers read it.
func TestAFillWithManyStatementsForEachRowKeepsTheirPlans(t *testing.T) {
	t.Parallel()
	database := openKeyFillBlocks(t)
	fillClock(t, database)
	changeRow(t, database, `create table fill_plans (over text, mode text);
		create function record_fill_plan() returns trigger language plpgsql as $$
		begin
			insert into fill_plans values (tg_table_name, current_setting('plan_cache_mode'));
			return new;
		end $$`)
	fills := renderedKeyFills(t)
	for _, each := range []struct{ progress, mode string }{
		{"going_request_posts_undelivered_copies", "auto"},
		{"pull_request_heads_item_claims", "auto"},
		{"merge_bot_tree_checks", "force_custom_plan"},
	} {
		fill := renderedKeyFill(t, fills, each.progress)
		storeKeyFillBlock(t, database, fill)
		changeRow(t, database, `create trigger record_fill_plan before update on `+fill.over+` for each row execute function record_fill_plan()`)
		if err := database.fillKeys(testwait.Context(t), discardLog, RowSecurityClasses, []keyFill{fill}); err != nil {
			t.Fatalf("fill %s: %v", each.progress, err)
		}
		var modes []string
		if err := database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(distinct mode), '{}') from fill_plans where over = $1`, fill.over).Scan(&modes); err != nil || !slices.Equal(modes, []string{each.mode}) {
			t.Errorf("%s wrote its rows with the plan modes %v (%v), want %s", each.progress, modes, err, each.mode)
		}
		changeRow(t, database, `drop trigger record_fill_plan on `+fill.over)
	}
}

func measureKeyFillBlock(t *testing.T, database *Store, fill keyFill) time.Duration {
	t.Helper()
	stored := storeKeyFillBlock(t, database, fill)
	spans, err := stored.fill(t, database, fill)
	if err != nil {
		t.Fatal(err)
	}
	return spans[len(spans)-1]
}

// keyFillBlock is a block of unfilled rows of a realistic width. filled is what holds of a row that has its keys.
type keyFillBlock struct {
	number int64
	rows   int
	width  float64
	filled string
}

func storeKeyFillBlock(t *testing.T, database *Store, fill keyFill) keyFillBlock {
	t.Helper()
	ctx := t.Context()
	source := fill.over
	stored := keyFillRowsOf(t, database, fill)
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
	stripped := make([]string, len(nullable))
	for index, name := range nullable {
		stripped[index] = `'` + name + `', null`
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
		if stored.before != "" {
			if _, err := tx.Exec(ctx, stored.before); err != nil {
				return fmt.Errorf("store what the rows name: %w", err)
			}
		}
		if _, err := tx.Exec(ctx, `insert into `+table+` (`+strings.Join(quoted, ", ")+`) overriding system value
			select `+strings.Join(selected, ", ")+` from (select to_jsonb(t) value from `+table+` t limit 1) original,
			generate_series(1, 256) n,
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
	return keyFillBlock{number: block, rows: rows, width: width, filled: stored.filled}
}

// fill fills the block, and tries again after the walk's pause while the server ends the try for its time. Such a try is
// rolled back, so the next one finds the same rows without keys. It returns how long each try ran.
//
// It tries as often as the walk tries one row. A build machine can be slow for some seconds, which the walk outlives, and
// a block that never fits its bound still fails.
func (b keyFillBlock) fill(t *testing.T, database *Store, fill keyFill) ([]time.Duration, error) {
	t.Helper()
	ctx := t.Context()
	bound := keyFillDeadlockTimeout(t, database) / 2
	held := func() int {
		if b.filled == "" {
			return 0
		}
		return countRowSecurityRows(t, database, fill.over, b.filled)
	}
	before := held()
	changeRow(t, database, `insert into key_fills(table_name) values($1) on conflict do nothing`, "timing-"+fill.progress)
	var spans []time.Duration
	for {
		span, processed, err := b.try(ctx, database, fill)
		spans = append(spans, span)
		t.Logf("KEY FILL MEASUREMENT: progress=%s table=%s over=%s block=%d eligible_rows=%d mean_row_bytes=%.0f rows_processed=%d progress-lock-through-commit=%s bound=%s try=%d error=%v", fill.progress, fill.table, fill.over, b.number, b.rows, b.width, processed, span, bound, len(spans), err)
		switch {
		case ranOutOfTime(ctx, err) && len(spans) < keyFillRowTries:
			if err := database.clk().Sleep(ctx, keyFillPause); err != nil {
				return spans, err
			}
			continue
		case err != nil:
			return spans, fmt.Errorf("one realistic block of %s, filled as %s, does not fit its bound %s after tries of %s: %w", fill.table, fill.progress, bound, spans, err)
		case span >= bound:
			return spans, fmt.Errorf("one block of %s, filled as %s, was committed after %s, past its bound %s", fill.table, fill.progress, span, bound)
		}
		if gained := held() - before; b.filled != "" && (processed < int64(b.rows) || gained < b.rows) {
			return spans, fmt.Errorf("%s processed %d rows and gave %d rows of %s what they lacked, want each of the measured block's %d", fill.progress, processed, gained, fill.over, b.rows)
		}
		return spans, nil
	}
}

func (b keyFillBlock) try(ctx context.Context, database *Store, fill keyFill) (span time.Duration, processed int64, err error) {
	began := time.Now()
	_, err = database.walkBatch(ctx, blockWalk{
		over: fill.over,
		load: func(ctx context.Context, tx pgx.Tx) (blockPlace, error) {
			began = time.Now()
			var ignored int64
			err := tx.QueryRow(ctx, `select next_block from key_fills where table_name = $1 for update`, "timing-"+fill.progress).Scan(&ignored)
			return blockPlace{next: b.number}, err
		},
		run: func(ctx context.Context, tx pgx.Tx, first, past string) (written int64, err error) {
			if fill.run != nil {
				written, err = fill.run(ctx, boundedTx{tx}, first, past)
			} else if err = prepareBounded(ctx, tx, fill.statement); err == nil {
				err = tx.QueryRow(ctx, fill.statement, first, past).Scan(&written)
			}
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
		settings: fill.settings(),
	}, &blockStep{blocks: 1})
	return time.Since(began), processed, err
}

type timingRows struct {
	identity, payload string
	before            string
	filled            string
	base              map[string]any
	natural           []string
}

const (
	timingWords    = `repeat(md5(n::text), 12)`
	timingSummary  = `md5('fill-timing-summary-' || n)::uuid`
	timingSource   = `(select note.event_id from public.outbox_role_undelivered_notes note where note.role = 'fill-timing-' || n)`
	timingOutbox   = `jsonb_build_object('kind', 'system', 'id', 'dispatch-outbox')`
	timingWriter   = `jsonb_build_object('kind', 'user', 'id', 'carol', 'origin', jsonb_build_object('session_title', ` + timingWords + `))`
	timingCopied   = `t.copied_project_keys is not null and array_position(t.copied_project_keys, null) is null`
	timingClaimed  = `t.item_claim_issue_keys = array['KEYCASE-1'] and t.item_claims_unread is not null and t.target_project_keys @> array['SEEDA']`
	timingTargeted = `t.target_project_keys @> array['SEEDA']`
	timingHeads    = `(select n as number, md5(n::text) || left(md5((-n)::text), 8) as sha from generate_series(2, 9) n) heads`
	timingHead     = `'repo', 'acme/widgets', 'head_sha', (select sha from ` + timingHeads + ` where number = 2 + n % 8)`
)

const timingPullRequests = `insert into public.pull_request_heads (repo, number, head_sha, state, issue_key)
	select 'acme/widgets', number, sha, 'open', 'KEYCASE-1' from ` + timingHeads + ` on conflict do nothing`

const timingUnidentifiedNotes = `insert into public.outbox_role_undelivered_notes
	select copy.* from public.outbox_role_undelivered_notes note join generate_series(1, 256) n on note.role = 'fill-timing-' || n,
	lateral jsonb_populate_record(note, jsonb_build_object('role', 'fill-timing-unidentified-' || n,
		'message_id', md5('fill-timing-unidentified-' || n)::uuid, 'posted_at', now())) copy`

const timingBroadcastMessages = `insert into public.messages
	select copy.* from public.messages summary join generate_series(1, 256) n on summary.id = ` + timingSummary + `,
	lateral jsonb_populate_record(summary, jsonb_build_object('id', gen_random_uuid(),
		'broadcast_id', md5('fill-timing-broadcast-' || n)::uuid)) copy`

const timingRequestPosts = `insert into public.going_request_posts
	select copy.* from generate_series(1, 256) n,
	(select post from public.going_request_posts post
		where post.target_project_keys is not null and array_position(post.target_project_keys, null) is null limit 1) held,
	lateral jsonb_populate_record(held.post, jsonb_build_object('request_id', md5('fill-timing-request-' || n)::uuid,
		'comment_id', null, 'message_id', ` + timingSummary + `)) copy`

const timingPostedRequests = `insert into public.going_requests
	select copy.* from generate_series(1, 256) n,
	(select request from public.going_requests request
		where request.target_project_keys is not null and array_position(request.target_project_keys, null) is null limit 1) held,
	lateral jsonb_populate_record(held.request, jsonb_build_object('id', md5('fill-timing-posted-' || n)::uuid)) copy`

const timingSummaryStates = `delete from public.message_block_state
	where message_id in (select ` + timingSummary + ` from generate_series(1, 256) n)`

const timingDeliveredHeads = `insert into public.delivery_pull_requests (repo, number, title, url, author, issue_key)
	select 'acme/widgets', (select max(number) from public.pull_request_heads) + n, ` + timingWords + `,
		'https://github.com/acme/widgets/pull/' || n, 'carol', 'KEYCASE-1' from generate_series(1, 256) n on conflict do nothing`

var undeliveredTimingRows = map[string]timingRows{
	"messages_undelivered_identities": {
		identity: `'id', md5('fill-timing-unidentified-' || n)::uuid`,
		payload:  `'author', ` + timingOutbox + `, 'body', ` + timingWords + `, 'undelivered_role', null, 'undelivered_event_ids', null`,
		before:   timingUnidentifiedNotes,
		filled:   `t.undelivered_role is not null and t.undelivered_event_ids is not null`,
	},
	"outbox_role_undelivered_notes_copies": {
		identity: `'role', 'fill-timing-note-' || n`,
		payload:  `'item_ref', ` + timingWords,
	},
	"messages_undelivered_copies": {
		identity: `'id', gen_random_uuid()`,
		payload:  `'author', ` + timingOutbox + `, 'body', ` + timingWords + `, 'undelivered_role', 'fill-timing-' || n, 'undelivered_event_ids', jsonb_build_array(` + timingSource + `)`,
	},
	"events_undelivered_copies": {
		identity: `'id', nextval('events_id_seq'), 'seq', (select coalesce(max(seq), 0) from public.events) + n`,
		payload:  `'type', 'role.undelivered', 'actor', ` + timingOutbox + `, 'payload', jsonb_build_object('event_id', ` + timingSource + `, 'role', 'fill-timing-' || n, 'body', ` + timingWords + `)`,
	},
	"broadcasts_undelivered_copies": {
		identity: `'id', md5('fill-timing-broadcast-' || n)::uuid`,
		payload:  `'body', ` + timingWords,
		before:   timingBroadcastMessages,
	},
	"delivery_intents_undelivered_copies": {
		identity: `'id', gen_random_uuid(), 'post_kind', 'message', 'post_id', ` + timingSummary,
		payload:  `'last_error', ` + timingWords,
	},
	"message_deliveries_undelivered_copies": {
		identity: `'message_id', ` + timingSummary,
		payload:  `'error', ` + timingWords,
	},
	"message_blocks_undelivered_copies": {
		identity: `'message_id', ` + timingSummary + `, 'block_id', 'timing', 'node_id', 'message/' || ` + timingSummary + ` || '#timing'`,
		payload:  `'excerpt', ` + timingWords,
	},
	"message_block_state_undelivered_copies": {
		identity: `'message_id', ` + timingSummary,
		payload:  `'body_sha256', ` + timingWords,
		before:   timingSummaryStates,
	},
	"message_send_request_keys_undelivered_copies": {
		identity: `'message_id', ` + timingSummary,
		payload:  `'send_request_key', ` + timingWords,
	},
	"user_agent_thread_dismissed_undelivered_copies": {
		identity: `'message_id', ` + timingSummary,
		payload:  `'login', ` + timingWords,
	},
	"post_body_history_undelivered_copies": {
		identity: `'id', nextval('public.post_body_history_id_seq'), 'comment_id', null, 'message_id', ` + timingSummary,
		payload:  `'body', ` + timingWords,
	},
	"item_person_mentions_undelivered_copies": {
		identity: `'comment_id', null, 'ask_id', null, 'message_id', ` + timingSummary,
		payload:  `'writer', ` + timingWriter,
	},
	"kept_delivery_expiries_undelivered_copies": {
		identity: `'post_kind', 'message', 'post_id', ` + timingSummary,
		payload:  `'envelope_id', ` + timingWords,
	},
	"outbox_role_copy_expiries_undelivered_copies": {
		identity: `'event_id', (select notice.id from public.events notice where notice.type = 'role.undelivered' and notice.payload ->> 'role' = 'fill-timing-notice'), 'role', 'fill-timing-' || n`,
		payload:  `'dedupe_key', ` + timingWords,
	},
	"request_keys_undelivered_copies": {
		identity: `'idempotency_key', 'fill-timing-copy-' || n`,
		payload:  `'path', '/api/v2/messages/' || ` + timingWords + `, 'source_relation', 'messages', 'source_id', ` + timingSummary,
	},
	"search_items_undelivered_copies": {
		identity: `'kind', 'message', 'id', ` + timingSummary,
		payload:  `'text', ` + timingWords,
	},
	"embeddings_undelivered_copies": {
		identity: `'kind', 'message_block', 'id', 'message/' || ` + timingSummary + ` || '#timing'`,
		payload:  `'text_snapshot', ` + timingWords,
	},
	"embedding_window_states_undelivered_copies": {
		identity: `'kind', 'message_block', 'owner_key', 'message/' || ` + timingSummary + ` || '#timing'`,
		payload:  `'block_state', ` + timingWords,
	},
	"going_events_undelivered_copies": {
		identity: `'sequence', (select max(sequence) from public.going_events) + n`,
		payload:  `'name', 'item', 'data', jsonb_build_object('kind', 'message', 'id', ` + timingSummary + `, 'title', ` + timingWords + `)`,
	},
	"going_requests_undelivered_copies": {
		identity: `'id', md5('fill-timing-request-' || n)::uuid`,
		payload:  `'words', ` + timingWords,
		before:   timingRequestPosts,
	},
	"going_request_posts_undelivered_copies": {
		identity: `'request_id', md5('fill-timing-posted-' || n)::uuid`,
		payload:  `'comment_id', null, 'message_id', ` + timingSummary,
		before:   timingPostedRequests,
		natural:  []string{"request_id", "comment_id", "message_id"},
	},
	"going_request_sources_undelivered_copies": {
		identity: `'kind', 'message'`,
		payload:  `'item_id', ` + timingSummary,
		natural:  []string{"request_id", "kind", "item_id"},
	},
	"write_suggestions_undelivered_copies": {
		identity: `'id', gen_random_uuid(), 'suggested_kind', 'message', 'suggested_id', ` + timingSummary + `, 'suggested_issue_key', null`,
		payload:  `'outcome_detail', ` + timingWords,
	},
	"refs_undelivered_copies": {
		identity: `'from_kind', 'message', 'from_id', ` + timingSummary,
		payload:  `'excerpt_text', ` + timingWords,
	},
	"ask_block_refs_undelivered_copies": {
		identity: `'to_kind', 'message', 'to_id', ` + timingSummary,
		payload:  `'from_node', ` + timingWords,
	},
	"block_refs_undelivered_copies": {
		identity: `'to_kind', 'message', 'to_id', ` + timingSummary,
		payload:  `'from_node', ` + timingWords,
	},
	"comment_block_refs_undelivered_copies": {
		identity: `'to_kind', 'message', 'to_id', ` + timingSummary,
		payload:  `'from_node', ` + timingWords,
	},
	"message_block_refs_undelivered_copies": {
		identity: `'message_id', ` + timingSummary,
		payload:  `'from_node', ` + timingWords,
	},
	"graph_nodes_undelivered_copies": {
		identity: `'kind', 'message', 'id', ` + timingSummary,
		payload:  `'supertag', 'message', 'made_by', ` + timingWriter + `, 'attributes', jsonb_build_object('name', ` + timingWords + `)`,
	},
	"graph_tuples_undelivered_copies": {
		identity: `'seq', nextval('public.graph_tuples_seq_seq'), 'from_kind', 'person', 'from_id', 'fill-timing-reader', 'kind', 'mentions', 'to_kind', 'message', 'to_id', ` + timingSummary,
		payload:  `'who', ` + timingWriter,
	},
	"workflow_tuples_undelivered_copies": {
		identity: `'seq', nextval('public.workflow_tuples_seq_seq'), 'kind', 'mentions', 'to_kind', 'message', 'to_id', ` + timingSummary,
		payload:  `'who', ` + timingWriter,
	},
}

func keyFillRowsOf(t *testing.T, database *Store, fill keyFill) timingRows {
	t.Helper()
	if fill.run != nil {
		rows, found := undeliveredTimingRows[fill.progress]
		if !found {
			t.Fatalf("callback fill %s over %s has no fixture; store rows that it must write before claiming one block fits", fill.progress, fill.over)
		}
		if rows.filled == "" {
			rows.filled = timingCopied
		}
		seedTimingSummaries(t, database)
		return rows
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
	case "outbox_role_undelivered_notes":
		return timingRows{identity: `'role', 'fill-timing-own-note-' || n`, payload: `'item_ref', ` + timingWords}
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
	case "going_events", "going_request_sources":
		prefix := "fill-timing-" + fill.progress
		contentExec(t, database, `insert into messages (id, issue_key, author, body)
			select md5($1 || '-message-' || n)::uuid, 'KEYCASE-1', '{"kind":"user","id":"carol"}', `+timingWords+`
			from generate_series(1, 256) n`, prefix)
		contentExec(t, database, `insert into going_requests (id, author, project, words, ends_at)
			select md5($1 || '-request-' || n)::uuid, '{"kind":"user","id":"carol"}', 'SEEDA', `+timingWords+`, now() + interval '1 hour'
			from generate_series(1, 256) n`, prefix)
		message := `md5(` + QuoteLiteral(prefix) + ` || '-message-' || n)::uuid`
		rows := timingRows{identity: `'request_id', md5(` + QuoteLiteral(prefix) + ` || '-request-' || n)::uuid`}
		if fill.over == "going_events" {
			rows.payload = `'sequence', 10000 + n, 'name', 'item', 'data', jsonb_build_object('kind', 'message', 'id', ` + message + `, 'text', ` + timingWords + `)`
		} else {
			rows.payload = `'kind', 'message', 'item_id', ` + message + `::text`
			rows.natural = []string{"request_id", "kind", "item_id"}
		}
		return rows
	case "graph_tuples":
		contentExec(t, database, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			values ('person', 'fill-timing-mentioner', 'person', 'project', 'live', now(), '{"kind":"user","id":"carol"}', 0)`)
		return timingRows{
			identity: `'seq', nextval('public.graph_tuples_seq_seq'), 'source_event', 0`,
			payload: `'from_kind', 'person', 'from_id', 'fill-timing-mentioner', 'kind', 'mentions', 'to_kind', 'issue', 'to_id', 'KEYCASE-1',
				'who', ` + timingWriter,
			filled: timingTargeted,
		}
	case "ci_workflow_jobs":
		changeRow(t, database, timingPullRequests)
		return timingRows{
			identity: `'job_id', 1000000 + n, 'run_id', 1000000 + n / 4, 'delivery', gen_random_uuid()`,
			payload:  timingHead + `, 'run_attempt', 1, 'status', 'completed', 'conclusion', 'success', 'started_at', now(), 'completed_at', now(), 'first_delivery_at', now(), 'last_delivery_at', now()`,
			filled:   timingTargeted,
			natural: []string{"job_id", "repo", "head_sha", "run_id", "run_attempt", "status", "conclusion", "started_at", "completed_at",
				"first_stored_at", "first_delivery_at", "last_delivery_at", "last_message_at", "stream_seq", "stream_epoch", "delivery"},
		}
	case "ci_commit_statuses":
		changeRow(t, database, timingPullRequests)
		return timingRows{
			identity: `'context', 'fill-timing-' || n, 'status_id', 1000000 + n, 'delivery', gen_random_uuid()`,
			payload: timingHead + `, 'state', 'success', 'created_at', now(),
				'target_url', 'https://ci.example.test/' || left(` + timingWords + `, 150), 'description', left(` + timingWords + `, 140)`,
			filled: timingTargeted,
		}
	case "ci_check_suites":
		changeRow(t, database, timingPullRequests)
		return timingRows{
			identity: `'check_suite_id', 1000000 + n, 'delivery', gen_random_uuid()`,
			payload:  timingHead + `, 'status', 'completed', 'conclusion', 'success', 'updated_at', now(), 'head_branch', left(` + timingWords + `, 200)`,
			filled:   timingTargeted,
		}
	case "merge_bot_tree_checks":
		changeRow(t, database, timingPullRequests)
		return timingRows{
			identity: `'id', gen_random_uuid(), 'head_sha', md5('fill-timing-group-' || n) || '00000000'`,
			payload: `'repo', 'acme/widgets', 'kind', 'merge_group', 'number', 2, 'head_ref', 'gh-readonly-queue/main/pr-2',
				'members', (select jsonb_agg(jsonb_build_object('number', number, 'head', sha, 'position', number - 1)) from ` + timingHeads + `)`,
			filled: timingTargeted,
		}
	default:
		t.Fatalf("rendered fill %s over %s ranks among the measured candidates; add its real-row-width fixture before claiming one block fits", fill.progress, fill.over)
		return timingRows{}
	}
}

func seedTimingSummaries(t *testing.T, database *Store) {
	t.Helper()
	ctx := t.Context()
	var stored bool
	if err := database.Pool.QueryRow(ctx, `select exists (select from messages where undelivered_role = 'fill-timing-1')`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored {
		return
	}
	var source int64
	if err := database.Pool.QueryRow(ctx, `insert into events (issue_key, type, actor, payload, notify, seq)
		values ('KEYCASE-1', 'comment.created', '{"kind":"user","id":"carol"}', '{}', false, (select coalesce(max(seq), 0) + 1 from events)) returning id`).Scan(&source); err != nil {
		t.Fatal(err)
	}
	contentExec(t, database, `insert into events (issue_key, type, actor, payload, notify, seq)
		values ('KEYCASE-1', 'role.undelivered', '{"kind":"system","id":"dispatch-outbox"}',
			jsonb_build_object('event_id', $1::bigint, 'role', 'fill-timing-notice'), false, (select coalesce(max(seq), 0) + 1 from events))`, source)
	contentExec(t, database, `insert into outbox_role_undelivered_notes (event_id, role, issue_key, event_type, keeps, reason, window_opened_at)
		select $1::bigint, 'fill-timing-' || n, 'KEYCASE-1', 'comment.created', 1, 'expired', now() from generate_series(1, 256) n`, source)
	contentExec(t, database, `insert into messages (id, issue_key, author, body, undelivered_role, undelivered_event_ids)
		select `+timingSummary+`, 'KEYCASE-1', `+timingOutbox+`, `+timingWords+`, 'fill-timing-' || n, array[$1::bigint] from generate_series(1, 256) n`, source)
	contentExec(t, database, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('person', 'fill-timing-reader', 'person', 'project', 'live', now(), '{"kind":"user","id":"carol"}', 0)`)
}
