package store

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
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
	required := []string{"pull_request_heads_item_claims", "delivery_pull_requests_item_claims", "events_source_rule"}
	var candidates []candidate
	var callbacks []keyFill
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
		if fill.run != nil {
			callbacks = append(callbacks, fill)
			continue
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
	for _, fill := range callbacks {
		t.Logf("callback fill measured without a plan estimate: progress=%s table=%s over=%s", fill.progress, fill.table, fill.over)
	}
	var slowest string
	var longest time.Duration
	for index, fill := range append(measured, callbacks...) {
		t.Run(fill.progress, func(t *testing.T) {
			elapsed := measureKeyFillBlock(t, database, fill, timingSeries(index*timingRowCount+1, (index+1)*timingRowCount))
			if elapsed > longest {
				slowest, longest = fill.progress, elapsed
			}
		})
	}
	t.Logf("KEY FILL MEASUREMENT: slowest among measured heuristic candidates, item-claim fills, every over-relation fill and every callback fill=%s one-block span=%s; this is not proof that unmeasured tables are faster; native route: TestOneBlockOfTheSlowestKeyFillFitsBeforeTheDeadlockCheck", slowest, longest)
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
		value := "null"
		if stored.complete != nil {
			var restricts bool
			if value, restricts = stored.complete[name]; !restricts {
				continue
			}
		}
		stripped = append(stripped, `'`+name+`', `+value)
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
	home := `'{}'::jsonb`
	if stored.complete != nil {
		// A row without keys of its own is for the fill of its table, and the fills of filled rows leave it.
		home = fmt.Sprintf(`case when coalesce(original.value ->> '%[1]s', original.value ->> 'owner') is null then jsonb_build_object('%[1]s', 'SEEDA') else '{}' end`,
			RowSecurityClasses[source].KeyColumn())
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
			lateral jsonb_populate_record(null::`+table+`, original.value || `+home+` || jsonb_build_object(`+patch+`)) copy`); err != nil {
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
			if fill.run != nil {
				written, err = fill.run(ctx, tx, first, past)
			} else {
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
	// complete is the stored restrictions of rows that hold complete keys, in place of rows that hold none.
	complete map[string]string
}

var timingNoRestriction = map[string]string{
	"target_project_keys": `'[]'::jsonb`, "target_project_key": `''`, "target_owner_required": `false`, "target_parties": `'[]'::jsonb`,
	"copied_project_keys": `'[]'::jsonb`, "copied_owner_required": `false`, "copied_parties": `'[]'::jsonb`,
}

var timingDroppedTarget = func() map[string]string {
	dropped := maps.Clone(timingNoRestriction)
	dropped["target_project_keys"], dropped["target_project_key"] = `'["FILLDROPPED"]'::jsonb`, `'FILLDROPPED'`
	return dropped
}()

const (
	timingWords   = `repeat(md5(n::text), 12)`
	timingSummary = `md5('fill-timing-summary-' || n)::uuid`
	timingSource  = `(select note.event_id from public.outbox_role_undelivered_notes note where note.role = 'fill-timing-' || n)`
	timingOutbox  = `jsonb_build_object('kind', 'system', 'id', 'dispatch-outbox')`
	timingWriter  = `jsonb_build_object('kind', 'user', 'id', 'carol', 'origin', jsonb_build_object('session_title', ` + timingWords + `))`
	timingCopied  = `t.copied_project_keys is not null and array_position(t.copied_project_keys, null) is null`
	timingClaimed = `t.item_claim_issue_keys = array['KEYCASE-1'] and t.item_claims_unread is not null and t.target_project_keys @> array['SEEDA']`
)

func timingUnidentifiedNotes(series string) string {
	return `insert into public.outbox_role_undelivered_notes
	select copy.* from public.outbox_role_undelivered_notes note join ` + series + ` on note.role = 'fill-timing-' || n,
	lateral jsonb_populate_record(note, jsonb_build_object('role', 'fill-timing-unidentified-' || n,
		'message_id', md5('fill-timing-unidentified-' || n)::uuid, 'posted_at', now())) copy`
}

func timingBroadcastMessages(series string) string {
	return `insert into public.messages
	select copy.* from public.messages summary join ` + series + ` on summary.id = ` + timingSummary + `,
	lateral jsonb_populate_record(summary, jsonb_build_object('id', gen_random_uuid(),
		'broadcast_id', md5('fill-timing-broadcast-' || n)::uuid)) copy`
}

func timingRequestPosts(series string) string {
	return `insert into public.going_request_posts
	select copy.* from ` + series + `,
	(select post from public.going_request_posts post
		where post.target_project_keys is not null and array_position(post.target_project_keys, null) is null limit 1) held,
	lateral jsonb_populate_record(held.post, jsonb_build_object('request_id', md5('fill-timing-request-' || n)::uuid,
		'comment_id', null, 'message_id', ` + timingSummary + `, 'target_project_keys', jsonb_build_array('SEEDB'))) copy`
}

func timingPostedRequests(series string) string {
	return `insert into public.going_requests
	select copy.* from ` + series + `,
	(select request from public.going_requests request
		where request.target_project_keys is not null and array_position(request.target_project_keys, null) is null limit 1) held,
	lateral jsonb_populate_record(held.request, jsonb_build_object('id', md5('fill-timing-posted-' || n)::uuid)) copy`
}

// timingFollowedRequests are requests, each with a post about an undelivered message, whose own fill has run.
func timingFollowedRequests(series string) string {
	return `insert into public.going_requests
	select copy.* from ` + series + `,
	(select request from public.going_requests request
		where request.target_project_keys is not null and array_position(request.target_project_keys, null) is null limit 1) held,
	lateral jsonb_populate_record(held.request, jsonb_build_object('id', md5('fill-timing-request-' || n)::uuid,
		'copied_project_keys', jsonb_build_array('SEEDB'), 'copied_owner_required', false, 'copied_parties', '[]'::jsonb)) copy;
	` + timingRequestPosts(series)
}

func timingSummaryStates(series string) string {
	return `delete from public.message_block_state
	where message_id in (select ` + timingSummary + ` from ` + series + `)`
}

// timingDecisions stores what the step of the signers reads for each decision: its document, the version that holds it, and
// its link, which another actor signed.
func timingDecisions(series string) string {
	const address = `'KEYCASE-1/fill-decided-' || n`
	return `with documents as (
		insert into public.artifacts (id, issue_key, project_key, subject_project, ref_key, slug, name, kind, created_by)
		select md5('fill-decided-' || n)::uuid, 'KEYCASE-1', 'SEEDA', 'SEEDA', ` + address + `, 'fill-decided-' || n, 'fill-decided-' || n || '.md', 'doc',
			'{"kind":"user","id":"carol"}' from ` + series + `
	), versions as (
		insert into public.artifact_versions (artifact_id, number, markdown, authors)
		select md5('fill-decided-' || n)::uuid, 1, ` + timingWords + `, '[{"kind":"session","id":"fill-decider","project":"SEEDA"}]' from ` + series + `
	), texts as (
		insert into public.document_block_texts (artifact_id, block_id, version, text)
		select md5('fill-decided-' || n)::uuid, 'd1', 1, ` + timingWords + ` from ` + series + `
	)
	insert into public.graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
	select 'block', ` + address + ` || '#d1', 'decided_by', 'session', 'fill-decider', now(), '{"kind":"system","id":"fill"}', n from ` + series
}

func timingDeliveredHeads(series string) string {
	return `insert into public.delivery_pull_requests (repo, number, title, url, author, issue_key)
	select 'acme/widgets', (select max(number) from public.pull_request_heads) + n, ` + timingWords + `,
		'https://github.com/acme/widgets/pull/' || n, 'carol', 'KEYCASE-1' from ` + series + ` on conflict do nothing`
}

const timingNotice = `(select notice.id from public.events notice where notice.type = 'role.undelivered' and notice.payload ->> 'role' = 'fill-timing-notice')`

func timingAccessEvents(series string) string {
	return `insert into public.events (issue_key, type, actor, payload, notify, seq, subject_project, owner, parties, target_project_keys,
		target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties)
	select notice.issue_key, notice.type, notice.actor, jsonb_build_object('event_id', notice.payload -> 'event_id', 'role', 'fill-timing-access-' || n), false,
		(select max(seq) from public.events) + n, notice.subject_project, notice.owner, notice.parties, notice.target_project_keys,
		notice.target_owner_required, notice.target_parties, notice.copied_project_keys, notice.copied_owner_required, notice.copied_parties
	from public.events notice, ` + series + ` where notice.id = ` + timingNotice
}

var joinedTimingRows = map[string]timingRows{
	"outbox_role_undelivered_notes": {
		identity: `'role', 'fill-timing-joined-' || n, 'event_id', ` + timingSource,
		payload:  `'item_ref', ` + timingWords,
	},
	"project_access_changes": {
		identity: `'event_id', (select named.id from public.events named where named.type = 'role.undelivered' and named.payload ->> 'role' = 'fill-timing-access-' || n)`,
		payload:  `'principal', ` + timingWords,
		before:   timingAccessEvents,
	},
}

var undeliveredTimingRows = map[string]timingRows{
	"events_source_rule": {
		identity: `'id', nextval('events_id_seq'), 'seq', (select coalesce(max(seq), 0) from public.events) + n`,
		payload: `'type', 'issue.deployed', 'issue_key', 'KEYCASE-1', 'project_key', null, 'artifact_id', null, 'actor', ` + timingWriter + `,
			'payload', jsonb_build_object('repo', 'acme/fill-timing', 'number', n, 'body', ` + timingWords + `)`,
		filled: `t.source_rule_required is not null and t.words_unread is not null and t.subject_project is not null`,
	},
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
		identity: `'request_id', md5('fill-timing-request-' || n)::uuid, 'sequence', (select max(sequence) from public.going_events) + n`,
		payload:  `'name', 'item', 'data', jsonb_build_object('kind', 'message', 'id', ` + timingSummary + `, 'title', ` + timingWords + `)`,
		before:   timingFollowedRequests,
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
		identity: `'request_id', md5('fill-timing-request-' || n)::uuid, 'kind', 'message'`,
		payload:  `'item_id', ` + timingSummary,
		before:   timingFollowedRequests,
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
	"search_text_versions_undelivered_copies": {
		identity: `'kind', 'message', 'id', ` + timingSummary + `, 'event_seq', n`,
		payload:  `'body', ` + timingWords,
	},
	"user_threads_undelivered_copies": {
		identity: `'kind', 'message', 'thread_id', ` + timingSummary,
		payload:  `'login', ` + timingWords,
	},
	"word_questions_undelivered_copies": {
		identity: `'id', nextval(pg_get_serial_sequence('public.word_questions', 'id')), 'text_key', 'fill-timing-' || n, 'source', 'event', 'event_id', ` + timingNotice,
		payload:  `'answers', ` + timingWords,
	},
}

func keyFillRowsOf(t *testing.T, database *Store, fill keyFill, series string) timingRows {
	t.Helper()
	table, retained := strings.CutSuffix(fill.progress, joinedRetentionSuffix)
	joined := retained
	if !joined {
		table, joined = strings.CutSuffix(fill.progress, joinedSourceRepairSuffix)
	}
	if joined {
		rows, found := joinedTimingRows[table]
		if !found {
			rows, found = undeliveredTimingRows[table+"_undelivered_copies"]
		}
		if !found {
			t.Fatalf("joined-source fill %s has no fixture; store rows that it must write before claiming one block fits", fill.progress)
		}
		rows.complete, rows.filled = timingNoRestriction, `coalesce(to_jsonb(t) -> 'target_project_keys', '[]') || coalesce(to_jsonb(t) -> 'target_project_key', '[]') ? 'SEEDB'`
		if retained {
			rows.complete, rows.filled = timingDroppedTarget, `'FILLDROPPED' = any(t.copied_project_keys)`
		}
		seedTimingSummaries(t, database, series)
		return rows
	}
	rows, found := undeliveredTimingRows[fill.progress]
	if fill.run != nil && !found {
		t.Fatalf("callback fill %s over %s has no fixture; store rows that it must write before claiming one block fits", fill.progress, fill.over)
	}
	if found {
		if rows.filled == "" {
			rows.filled = timingCopied
		}
		seedTimingSummaries(t, database, series)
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
	case "graph_nodes":
		return timingRows{
			identity: `'kind', 'block', 'id', 'KEYCASE-1/fill-decided-' || n || '#d1'`,
			payload:  `'supertag', 'decision', 'made_by', jsonb_build_object('kind', 'user', 'id', ` + timingWords + `)`,
			before:   timingDecisions,
			filled:   `exists (select from public.graph_tuples link where link.from_kind = 'block' and link.from_id = t.id and link.kind = 'decided_by' and link.who ->> 'id' = link.to_id)`,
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

func seedTimingSummaries(t *testing.T, database *Store, series string) {
	t.Helper()
	ctx := t.Context()
	var source *int64
	if err := database.Pool.QueryRow(ctx, `select (select (payload ->> 'event_id')::bigint from events where id = `+timingNotice+`)`).Scan(&source); err != nil {
		t.Fatal(err)
	}
	if source == nil {
		if err := database.Pool.QueryRow(ctx, `insert into events (issue_key, type, actor, payload, notify, seq, copied_project_keys)
			values ('KEYCASE-1', 'comment.created', '{"kind":"user","id":"carol"}', '{}', false, (select coalesce(max(seq), 0) + 1 from events), '{SEEDB}') returning id`).Scan(&source); err != nil {
			t.Fatal(err)
		}
		contentExec(t, database, `insert into events (issue_key, type, actor, payload, notify, seq)
			values ('KEYCASE-1', 'role.undelivered', '{"kind":"system","id":"dispatch-outbox"}',
				jsonb_build_object('event_id', $1::bigint, 'role', 'fill-timing-notice'), false, (select coalesce(max(seq), 0) + 1 from events))`, *source)
		contentExec(t, database, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			values ('person', 'fill-timing-reader', 'person', 'project', 'live', now(), '{"kind":"user","id":"carol"}', 0)`)
	}
	contentExec(t, database, `insert into outbox_role_undelivered_notes (event_id, role, issue_key, event_type, keeps, reason, window_opened_at)
		select $1::bigint, 'fill-timing-' || n, 'KEYCASE-1', 'comment.created', 1, 'expired', now() from `+series, *source)
	contentExec(t, database, `insert into messages (id, issue_key, author, body, undelivered_role, undelivered_event_ids)
		select `+timingSummary+`, 'KEYCASE-1', `+timingOutbox+`, `+timingWords+`, 'fill-timing-' || n, array[$1::bigint] from `+series, *source)
}
