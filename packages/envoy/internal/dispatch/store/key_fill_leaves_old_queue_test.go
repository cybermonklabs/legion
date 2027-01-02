//go:build testhooks

package store

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	waitingPost, waitingMessage = "7c000000-0000-4000-8000-0000000000e1", "7c000000-0000-4000-8000-0000000000e2"
	waitingDocument             = "7c000000-0000-4000-8000-0000000000e3"

	oldQueueLeavesVersion = 20270102102300
)

var oldQueueTables = []string{"delivery_intents", "kept_delivery_expiries"}

func TestTheOldQueueTablesLeaveTheKeyFill(t *testing.T) {
	t.Parallel()
	passedOn := func(parent string) (tables []string) {
		for _, step := range RowSecurityClasses.propagationSteps(parent, activePropagationTables(RowSecurityClasses)) {
			tables = append(tables, step.table)
		}
		return tables
	}
	var filled []string
	for _, fill := range rowSecurityKeyFills() {
		filled = append(filled, fill.table)
	}
	for _, walk := range []struct {
		by     string
		tables []string
		stays  string
	}{
		{"the key fill", filled, "comment_deliveries"},
		{"a change of a comment", passedOn("comments"), "comment_mentions"},
		{"a change of a message", passedOn("messages"), "message_blocks"},
	} {
		for _, table := range oldQueueTables {
			if slices.Contains(walk.tables, table) {
				t.Errorf("%s still walks %s", walk.by, table)
			}
		}
		if !slices.Contains(walk.tables, walk.stays) {
			t.Errorf("control: %s does not walk %s, which stays", walk.by, walk.stays)
		}
	}
}

// seedWaitingPosts writes a comment on a document of SEEDA and a message on KEYCASE-1. The comment waits in the queue, and
// the kept copy of each has ended.
func seedWaitingPosts(t *testing.T, db *Store) {
	t.Helper()
	seedContentProjects(t, db)
	changeRow(t, db, `insert into artifacts (id, project_key, slug, name, kind, created_by) values ($1, 'SEEDA', 'runbook', 'Runbook', 'doc', $2)`, waitingDocument, carolWrites)
	changeRow(t, db, `insert into comments (id, artifact_id, author, body) values ($1, $2, $3, 'For one role.')`, waitingPost, waitingDocument, carolWrites)
	changeRow(t, db, `insert into messages (id, issue_key, author, body) values ($1, 'KEYCASE-1', $2, 'For one role.')`, waitingMessage, carolWrites)
	changeRow(t, db, `insert into comment_mentions (comment_id, target, delivery) values ($1, 'role:reviewer', 'btw')`, waitingPost)
	changeRow(t, db, `insert into comment_deliveries (comment_id, target, attempt, delivery, state) values ($1, 'role:reviewer', 1, 'btw', 'pending')`, waitingPost)
	changeRow(t, db, `insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id)
		values ('comment', $1, 'role:reviewer', 1, 'reviewer', 'mention', 'btw', 'waits')`, waitingPost)
	changeRow(t, db, `insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id) values ('of-comment', 'reviewer', 'comment', $1)`, waitingPost)
	changeRow(t, db, `insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id) values ('of-message', 'reviewer', 'message', $1)`, waitingMessage)
}

// TestTheOldQueueTablesLeaveTheKeyFillAndThePosts gives both tables another name, so whatever still walks one of them fails.
func TestTheOldQueueTablesLeaveTheKeyFillAndThePosts(t *testing.T) {
	t.Parallel()
	db := openTestStore(t)
	seedWaitingPosts(t, db)
	projects := func(tables ...string) map[string]string {
		held := map[string]string{}
		for _, table := range tables {
			held[table] = readText(t, db, `select coalesce(string_agg(distinct coalesce(project_key, 'none'), ' '), 'no row') from `+table)
		}
		return held
	}
	for _, table := range oldQueueTables {
		changeRow(t, db, `alter table `+table+` rename to `+table+`_gone`)
	}
	for what, statement := range map[string]string{
		"the document moves":   `update artifacts set project_key = 'SEEDB'`,
		"the comment is saved": `update comments set body = 'Said anew.'`,
		"the message is saved": `update messages set body = 'Said anew.'`,
	} {
		if _, err := db.Pool.Exec(t.Context(), statement); err != nil {
			t.Errorf("%s: %v", what, err)
		}
	}
	if err := pgx.BeginFunc(t.Context(), db.Pool, func(tx pgx.Tx) error {
		return inReplicaRole(t.Context(), tx, `update comments set project_key = null, target_project_keys = null`, `update comment_mentions set project_key = null`,
			`update messages set project_key = null, target_project_keys = null`, `update comment_deliveries set project_key = null, target_project_keys = null`)
	}); err != nil {
		t.Fatal(err)
	}
	fillRowSecurityKeys(t, db)
	for _, table := range oldQueueTables {
		changeRow(t, db, `alter table `+table+`_gone rename to `+table)
	}
	want := map[string]string{"comments where id = '" + waitingPost + "'": "SEEDB", "messages": "SEEDA", "comment_mentions": "SEEDB",
		"comment_deliveries": "SEEDB", "delivery_intents": "SEEDA", "kept_delivery_expiries": "SEEDA"}
	if held := projects(slices.Collect(maps.Keys(want))...); !maps.Equal(held, want) {
		t.Errorf("after the move and the key fill the rows hold the projects %v, want %v", held, want)
	}
}

type stepOfFill struct {
	Next, Stale, Filled int64
	Started, Done       string
}

func requireStepOfFill(t *testing.T, db *Store, when, table string, want stepOfFill) {
	t.Helper()
	rows, err := db.Pool.Query(t.Context(), `
		select next_block, stale, filled,
		       case when started_at is null then 'never' when started_at < '2026-12-31' then 'earlier' when started_at = done_at then 'with its end' else 'apart' end,
		       case when done_at is null then 'open' when done_at < '2026-12-31' then 'earlier' else 'done' end
		from key_fills where table_name = $1`, table)
	if err != nil {
		t.Fatal(err)
	}
	step, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[stepOfFill])
	if err != nil {
		t.Fatalf("%s, read the step of %s: %v", when, table, err)
	}
	if step != want {
		t.Errorf("%s the step of %s reads %+v, want %+v", when, table, step, want)
	}
}

// requireStepsDoneWhereverTheFillStood applies the migration of version beside a transaction that holds tables, and the
// tables that pass their keys on to them.
func requireStepsDoneWhereverTheFillStood(t *testing.T, version int, tables ...string) {
	t.Helper()
	for _, stand := range []struct {
		name, before string
		want         stepOfFill
	}{
		{"no server named it", `select unnest($1::text[])`, stepOfFill{Started: "with its end", Done: "done"}},
		{"it is named", `insert into key_fills (table_name) select unnest($1::text[])`, stepOfFill{Started: "with its end", Done: "done"}},
		{"it has begun", `insert into key_fills (table_name, next_block, stale, filled, started_at) select unnest($1::text[]), 7, 2, 5, '2026-12-20Z'`,
			stepOfFill{Filled: 5, Started: "earlier", Done: "done"}},
		{"it has ended", `insert into key_fills (table_name, filled, started_at, done_at) select unnest($1::text[]), 4, '2026-12-20Z', '2026-12-21Z'`,
			stepOfFill{Filled: 4, Started: "earlier", Done: "earlier"}},
	} {
		t.Run(stand.name, func(t *testing.T) {
			t.Parallel()
			before := migrationBefore(t, version)
			db := openMigratedTestStore(t, before)
			changeRow(t, db, stand.before, tables)
			holder, _ := beginRowSecurityTransaction(t, testwait.Context(t), db, pgx.TxOptions{})
			if _, err := holder.Exec(t.Context(), `lock table comments, messages, `+strings.Join(tables, ", ")+` in access exclusive mode`); err != nil {
				t.Fatal(err)
			}
			migrateAbove(t, db, before, version)
			for _, table := range tables {
				requireStepOfFill(t, db, "after the migration beside a transaction that holds the table,", table, stand.want)
			}
			changeRow(t, db, `insert into key_fills (table_name) select unnest($1::text[]) on conflict (table_name) do nothing`, tables)
			for _, table := range tables {
				requireStepOfFill(t, db, "after an earlier server named its steps,", table, stand.want)
			}
		})
	}
}

// requireEarlierKeyFillEndsWithItsStepDone runs the migration of version, the next one of db, while a batch of the release
// before holds the step of table, and while that fill is about to begin its next batch. Each row of table loses its keys
// first, so that fill has work there.
func requireEarlierKeyFillEndsWithItsStepDone(t *testing.T, db *Store, table string, version int) {
	t.Helper()
	ctx := testwait.Context(t)
	_, keys := rowSecurityStoredProtection(t, db, table)
	if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		return inReplicaRole(ctx, tx, `update `+table+` set `+strings.Join(keys, ` = null, `)+` = null`)
	}); err != nil {
		t.Fatal(err)
	}
	earlier := cloneRowSecurityClasses(RowSecurityClasses)
	entry := earlier[table]
	entry.Leaving = ""
	earlier[table] = entry
	fills := slices.DeleteFunc(earlier.keyFills(), func(fill keyFill) bool { return fill.table != table })
	if len(fills) != 1 {
		t.Fatalf("the key fill of the release before has %d steps for %s, want one", len(fills), table)
	}
	fill := holdKeyFillOf(t, db, earlier, fills)

	batch, _ := beginRowSecurityTransaction(t, ctx, db, pgx.TxOptions{})
	if _, err := batch.Exec(ctx, `update key_fills set next_block = 3, stale = 1, filled = 64, done_at = null where table_name = $1`, table); err != nil {
		t.Fatal(err)
	}
	migration := make(chan error, 1)
	go func() { migration <- db.MigrateThrough(context.WithoutCancel(ctx), version) }()
	testwait.Eventually(t, "the migration to wait for the batch", func() bool {
		return readText(t, db, `select exists (select from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'
			and query like '%insert into public.key_fills as fill%' and pid <> pg_backend_pid())::text`) == "true"
	})
	if err := batch.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the migration", migration); err != nil {
		t.Fatal(err)
	}
	want := stepOfFill{Filled: 64, Started: "apart", Done: "done"}
	requireStepOfFill(t, db, "after the migration behind a batch,", table, want)
	fill.release()
	if err := testwait.Receive(t, "the key fill of the release before", fill.ended); err != nil {
		t.Errorf("the key fill of the release before ends with %v", err)
	}
	requireStepOfFill(t, db, "after the next batch of the release before,", table, want)
}

func TestTheOldQueueTablesLeaveTheKeyFillWhereverItStood(t *testing.T) {
	t.Parallel()
	requireStepsDoneWhereverTheFillStood(t, oldQueueLeavesVersion, oldQueueTables...)
}

func TestTheOldQueueTablesLeaveTheKeyFillOfTheReleaseBefore(t *testing.T) {
	t.Parallel()
	for _, table := range oldQueueTables {
		t.Run(table, func(t *testing.T) {
			t.Parallel()
			db := openMigratedTestStore(t, migrationBefore(t, oldQueueLeavesVersion))
			seedWaitingPosts(t, db)
			requireEarlierKeyFillEndsWithItsStepDone(t, db, table, oldQueueLeavesVersion)
		})
	}
}

// TestTheOldQueueTablesLeaveTheKeyFillFunctions: a function that passed the keys of a post on to a table which the next
// release drops would fail each write of these keys.
func TestTheOldQueueTablesLeaveTheKeyFillFunctions(t *testing.T) {
	t.Parallel()
	db := openTestStore(t)
	rows, err := db.Pool.Query(t.Context(), `select p.proname from pg_proc p join pg_namespace n on n.oid = p.pronamespace
		where n.nspname = 'public' and p.prosrc ~ '\m(delivery_intents|kept_delivery_expiries)\M' order by p.proname collate "C"`)
	if err != nil {
		t.Fatal(err)
	}
	named, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"attempt_to_delivery_intents", "attempt_to_kept_delivery_expiries", "delivery_intents_row_security_stamp", "kept_delivery_expiries_row_security_stamp"}
	if !slices.Equal(named, want) {
		t.Errorf("the functions that name one of %v are %q, want %q", oldQueueTables, named, want)
	}
}

// TestTheOldQueueAloneLeavesThePropagations: several migrations write these functions whole, so the last one must hold what
// each earlier one added.
func TestTheOldQueueAloneLeavesThePropagations(t *testing.T) {
	t.Parallel()
	before := migrationBefore(t, oldQueueLeavesVersion)
	db := openMigratedTestStore(t, before)
	named := func(function string) []string {
		t.Helper()
		rows, err := db.Pool.Query(t.Context(), `select c.relname::text from pg_proc p join pg_class c on p.prosrc ~ ('\m' || c.relname || '\M')
			where p.pronamespace = 'public'::regnamespace and p.proname = $1 and c.relnamespace = p.pronamespace and c.relkind in ('r', 'p')
			order by c.relname collate "C"`, function)
		if err != nil {
			t.Fatal(err)
		}
		tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return tables
	}
	stay := map[string][]string{
		"comments_row_security_propagate": {"comment_acceptances", "comment_send_request_keys", "user_agent_comment_thread_dismissed"},
		"messages_row_security_propagate": {"message_send_request_keys", "user_agent_thread_dismissed"},
	}
	earlier := map[string][]string{}
	for function := range stay {
		earlier[function] = named(function)
	}
	migrateAbove(t, db, before, oldQueueLeavesVersion)
	for function, tables := range stay {
		later := named(function)
		gone := slices.DeleteFunc(slices.Clone(earlier[function]), func(table string) bool { return slices.Contains(later, table) })
		added := slices.DeleteFunc(slices.Clone(later), func(table string) bool { return slices.Contains(earlier[function], table) })
		t.Logf("%s names %q, and no more %q", function, later, gone)
		if !slices.Equal(gone, []string{"kept_delivery_expiries"}) || len(added) != 0 {
			t.Errorf("the migration takes %q from %s and adds %q, want the old queue's table taken alone", gone, function, added)
		}
		for _, table := range tables {
			if !slices.Contains(later, table) {
				t.Errorf("%s names no %s", function, table)
			}
		}
	}
}

// TestAnIssueWithAPostStaysInItsProject: the key of an issue names its project, and its comments hold that key. So only a
// document takes the posts on it to another project.
func TestAnIssueWithAPostStaysInItsProject(t *testing.T) {
	t.Parallel()
	db := openTestStore(t)
	seedContentProjects(t, db)
	changeRow(t, db, `insert into comments (issue_key, author, body) values ('KEYCASE-1', $1, 'Words.')`, carolWrites)
	for statement, refused := range map[string]string{
		`update issues set project_key = 'SEEDB' where key = 'KEYCASE-1'`:                              pgerrcode.CheckViolation,
		`update issues set project_key = 'SEEDB', key = 'SEEDB-1', number = 1 where key = 'KEYCASE-1'`: pgerrcode.ForeignKeyViolation,
	} {
		if _, err := db.Pool.Exec(t.Context(), statement); !ReadSQLState(err).Is(refused) {
			t.Errorf("%s answers %v, want it refused with %s", statement, err, refused)
		}
	}
}

// TestAPostThatWaitsWhileItsDocumentMoves queues one post as the build before does and one as this build does.
func TestAPostThatWaitsWhileItsDocumentMoves(t *testing.T) {
	t.Parallel()
	db, request := openDirectPostStore(t)
	const before, after, target = directPrivate, "DIRNEW", "session:" + agentOfPrivate
	changeRow(t, db, `insert into projects (key, name, default_assignee, visibility, owner) values ($1, 'direct new', 'alice', 'private', 'alice')`, after)
	document := storeFile(t, db, nil, "project_key", before, carolWrites)
	post := func() (comment string) {
		if err := db.Pool.QueryRow(t.Context(), commentOnFile, document, carolWrites).Scan(&comment); err != nil {
			t.Fatal(err)
		}
		changeRow(t, db, `insert into comment_deliveries (comment_id, target, attempt, delivery, state, claimed_at) values ($1, $2, 1, 'aside', 'pending', now())`, comment, target)
		return comment
	}
	older, newer := post(), post()
	olderQueues(t, db.Pool, "comment", older, target, "older")
	newerQueues(t, db.Pool, newer, target, "newer")

	type rows struct{ Comment, Attempt, Queued string }
	require := func(when string, want rows) {
		t.Helper()
		for by, post := range map[string]string{"the build before": older, "this build": newer} {
			var held rows
			if err := db.Pool.QueryRow(t.Context(), `select c.project_key, d.project_key, i.project_key from comments c
				join comment_deliveries d on d.comment_id = c.id join delivery_intents i on i.post_id = c.id where c.id = $1`, post).Scan(&held.Comment, &held.Attempt, &held.Queued); err != nil {
				t.Fatal(err)
			}
			if held != want {
				t.Errorf("%s, a post that %s queued has the projects %+v, want %+v", when, by, held, want)
			}
			for _, project := range []string{before, after} {
				reader := Viewer{Person: "erin", Sees: []string{project}}
				for _, row := range []struct{ table, where, project string }{
					{"comments", "id = $1::uuid", want.Comment}, {"comment_deliveries", "comment_id = $1::uuid", want.Attempt}, {"delivery_intents", "post_id = $1::uuid", want.Queued},
				} {
					if reads := readsRow(t, request, reader, row.table, row.where, post); reads != (row.project == project) {
						t.Errorf("%s, a reader of %s alone reads the row of %s that %s queued: %t, want %t", when, project, row.table, by, reads, !reads)
					}
				}
			}
		}
	}
	require("as written", rows{before, before, before})
	changeRow(t, db, `update artifacts set project_key = $1 where id = $2`, after, document)
	moved := rows{Comment: after, Attempt: before, Queued: before}
	require("after the move", moved)
	oneRowExec(t, db.Pool, "claim as the build before", olderClaimsBoth, older, target)
	oneRowExec(t, db.Pool, "claim as this build", `update comment_deliveries set claimed_at = now() where `+oneRowAttempt, newer, target)
	require("after a claim", moved)
	oneRowExec(t, db.Pool, "end as the build before", olderEndsSending, older, target, "sent", nil)
	oneRowExec(t, db.Pool, "end as this build", newerEndsSending, newer, target, "sent", nil)
	changeRow(t, db, `update comment_deliveries set state = 'sent'`)
	require("after the send", moved)
}
