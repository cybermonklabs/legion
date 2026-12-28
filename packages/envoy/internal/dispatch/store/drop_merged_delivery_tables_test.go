package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	dropMergedDeliveryTables  = 20261229100000
	dropDeliveryCopyTriggers  = 20261229100001
	dropPullRequestTexts      = 20261229100002
	mergedStaging             = "00000000-0000-4000-8000-0000000000a1"
	mergedStagingStarted      = "00000000-0000-4000-8000-0000000000a2"
	insertMergedStaging       = `insert into merge_bot_stagings (ended_at, repo, id, group_id, base_sha, members, commits, sha) values (now(), 'acme/merged', $1::uuid, '00000000-0000-4000-8000-0000000000b1', 'base', '[{"number":7,"head":"first"},{"number":8,"head":"second"}]', '[]', 'sha-' || ($1::uuid)::text)`
	insertMergedDeploy        = `insert into deploys (id, repo, program, commit_sha, deployed_at, source, recorded_by) values ($1, 'acme/merged', $2, repeat('a', 40), now(), 'route', '{"kind":"system","id":"test"}')`
	insertMergedQueueRead     = `insert into merge_bot_queue_reads (repo, read_at, groups, entries) values ('acme/merged', now() + $1::int * interval '1 minute', '[]', $2::jsonb)`
	mergedTablesStanding      = `select coalesce(array_agg(relname::text order by relname), '{}') from pg_class where relnamespace = 'public'::regnamespace and relkind = 'r' and relname = any($1)`
	mergedQueueEntriesOrdered = `[{"number":7,"state":"queued"},{"number":8,"state":"queued"}]`
)

var mergedDeliveryTables = []string{
	"merge_bot_judgements", "merge_bot_outcome_claims", "merge_bot_staging_claims", "merge_bot_staging_prefixes",
	"merge_bot_tree_claims", "merge_window_queues", "pull_request_deploys",
}

// openMergedDeliveryStore is a database of the release before the drop, with rows in each old table
// that its triggers copied, and with more rows in the new places than in the old ones: older reads
// of a queue, and a repository in two spellings.
func openMergedDeliveryStore(t *testing.T) *Store {
	t.Helper()
	database := openMigratedTestStore(t, migrationBefore(t, dropMergedDeliveryTables))
	exec := func(statement string, args ...any) { t.Helper(); changeRow(t, database, statement, args...) }
	exec(insertMergedDeploy, 9101, "first")
	exec(insertMergedDeploy, 9102, "second")
	for _, repo := range []string{"acme/merged", "Acme/Merged"} {
		exec(`insert into delivery_pull_requests (repo, number, title, url, author, merged_at)
			values ($1, 7, 'title', 'https://github.com/' || $1::text || '/pull/7', 'author', now())`, repo)
	}
	exec(`insert into pull_request_deploys (repo, number, merge_sha, deploy_id, attributed_at) values ('acme/merged', 7, 'merge', 9101, now())`)
	exec(`insert into merge_bot_marks (repo, kind, judgement) values ('acme/merged', 'judgement', 12)`)
	exec(`insert into merge_bot_marks (repo, kind, claimed_at) values ('acme/merged', 'outcome', now()), ('acme/merged', 'tree', now())`)
	exec(`insert into merge_bot_marks (repo, kind, claimed_at, half_cursor_at, half_cursor_id, half_cursor_ordinal)
		values ('acme/merged', 'staging', now(), now(), $1, 2)`, mergedStaging)
	exec(insertMergedQueueRead, 0, `[{"number":5,"state":"queued"}]`)
	exec(insertMergedQueueRead, 1, mergedQueueEntriesOrdered)
	exec(insertMergedStaging, mergedStaging)
	return database
}

func standingMergedTables(t *testing.T, database *Store) []string {
	t.Helper()
	var standing []string
	if err := database.Pool.QueryRow(t.Context(), mergedTablesStanding, mergedDeliveryTables).Scan(&standing); err != nil {
		t.Fatal(err)
	}
	return standing
}

func TestTheMergedDeliveryTablesGoOnceTheirRowsStandInTheNewPlaces(t *testing.T) {
	t.Parallel()
	database := openMergedDeliveryStore(t)
	const kept = `select jsonb_build_object(
		'pulls', (select jsonb_agg(to_jsonb(pr) order by repo) from delivery_pull_requests pr),
		'marks', (select jsonb_agg(to_jsonb(m) order by kind) from merge_bot_marks m),
		'reads', (select jsonb_agg(to_jsonb(r) order by read_at) from merge_bot_queue_reads r),
		'stagings', (select jsonb_agg(to_jsonb(s)) from merge_bot_stagings s))::text`
	read := func() (rows string) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), kept).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	before := read()
	for _, version := range []int{dropMergedDeliveryTables, dropDeliveryCopyTriggers} {
		if err := database.migrate(t.Context(), migrationsThrough(t, version)); err != nil {
			t.Fatal(err)
		}
		if standing := standingMergedTables(t, database); len(standing) != 0 {
			t.Fatalf("after %d the old tables %q stand", version, standing)
		}
		if after := read(); after != before {
			t.Fatalf("migration %d changed the rows of the new places:\n%s\nwant\n%s", version, after, before)
		}
		changeRow(t, database, `update merge_bot_marks set judgement = judgement + 1 where kind = 'judgement'`)
		changeRow(t, database, `update delivery_pull_requests set deploy_id = 9102`)
		changeRow(t, database, insertMergedQueueRead, 2, `[]`)
		changeRow(t, database, `delete from merge_bot_queue_reads where entries = '[]'`)
		changeRow(t, database, insertMergedStaging, mergedStagingStarted)
		var found int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from merge_bot_stagings where repo = 'acme/merged' and sha is not null
			and merge_bot_member_keys(members) @> merge_bot_member_keys('[{"number":7,"head":"first"}]')`).Scan(&found); err != nil || found != 2 {
			t.Fatalf("after %d a prefix finds %d stagings (%v), want 2", version, found, err)
		}
		changeRow(t, database, `delete from merge_bot_stagings where id = $1`, mergedStagingStarted)
		before = read()
	}
	rows, err := database.Pool.Query(t.Context(), `
		select 'function ' || proname from pg_proc where pronamespace = 'public'::regnamespace and prosrc ~ $1
		union all
		select 'trigger ' || tgname from pg_trigger where not tgisinternal and (tgname like 'merge\_%\_mirror' or tgname like 'delivery\_%\_mirror' or tgname = 'merge_bot_staging_prefix_index')`,
		`\m(`+strings.Join(mergedDeliveryTables, "|")+`)\M`)
	if err != nil {
		t.Fatal(err)
	}
	left, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(left) != 0 {
		t.Errorf("%q still copy to or name a dropped table (%v)", left, err)
	}
}

func TestADifferenceKeepsEveryMergedDeliveryTable(t *testing.T) {
	t.Parallel()
	database := openMergedDeliveryStore(t)
	run := func() error { return database.migrate(t.Context(), migrationsThrough(t, dropMergedDeliveryTables)) }
	for _, difference := range []struct{ name, table, change, repair string }{
		{"another deploy", "pull_request_deploys", `update pull_request_deploys set deploy_id = 9102`, `update pull_request_deploys set deploy_id = 9101`},
		{"another merge commit", "pull_request_deploys", `update pull_request_deploys set merge_sha = 'other'`, `update pull_request_deploys set merge_sha = 'merge'`},
		{"an attribution with no delivery row", "pull_request_deploys",
			`insert into pull_request_deploys (repo, number, merge_sha, deploy_id) values ('acme/merged', 8, 'merge', 9101)`,
			`delete from pull_request_deploys where number = 8`},
		{"another judgement", "merge_bot_judgements", `update merge_bot_judgements set judgement = 11`, `update merge_bot_judgements set judgement = 12`},
		{"another outcome claim", "merge_bot_outcome_claims", `update merge_bot_outcome_claims set claimed_at = claimed_at - interval '1 second'`,
			`update merge_bot_outcome_claims set claimed_at = claimed_at + interval '1 second'`},
		{"another tree claim", "merge_bot_tree_claims", `update merge_bot_tree_claims set claimed_at = claimed_at - interval '1 second'`,
			`update merge_bot_tree_claims set claimed_at = claimed_at + interval '1 second'`},
		{"another staging cursor", "merge_bot_staging_claims", `update merge_bot_staging_claims set half_cursor_ordinal = 3`,
			`update merge_bot_staging_claims set half_cursor_ordinal = 2`},
		{"another order of the queue", "merge_window_queues", `update merge_window_queues set entries = jsonb_build_array(entries->1, entries->0)`,
			`update merge_window_queues set entries = jsonb_build_array(entries->1, entries->0)`},
		{"another prefix", "merge_bot_staging_prefixes", `update merge_bot_staging_prefixes set prefix_key = '[[7, "other"]]' where prefix_length = 1`,
			`update merge_bot_staging_prefixes set prefix_key = '[[7, "first"]]' where prefix_length = 1`},
	} {
		oldSideAlone(t, database, difference.table, difference.change)
		var refused *pgconn.PgError
		if err := run(); !errors.As(err, &refused) || refused.Code != pgerrcode.ObjectNotInPrerequisiteState || !strings.HasPrefix(refused.Message, difference.table+" holds 1 rows") {
			t.Fatalf("%s: the migration returned %v, want its refusal for %s", difference.name, err, difference.table)
		}
		if standing := standingMergedTables(t, database); !slices.Equal(standing, mergedDeliveryTables) {
			t.Fatalf("%s: after the refusal %q stand, want all seven", difference.name, standing)
		}
		oldSideAlone(t, database, difference.table, difference.repair)
	}
	changeRow(t, database, `update merge_bot_marks set judgement = 13 where kind = 'judgement'`)
	var copied int
	if err := database.Pool.QueryRow(t.Context(), `select judgement from merge_bot_judgements`).Scan(&copied); err != nil || copied != 13 {
		t.Errorf("after the refusals the old judgement is %d (%v), want the copied 13", copied, err)
	}
	if err := run(); err != nil {
		t.Errorf("the migration after every repair: %v", err)
	}
}

// oldSideAlone runs a change of an old table that no trigger copies.
func oldSideAlone(t *testing.T, database *Store, table, statement string) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `alter table `+table+` disable trigger user`); err != nil {
			return err
		}
		tag, err := tx.Exec(t.Context(), statement)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			t.Fatalf("%s changed %d rows, want 1", statement, tag.RowsAffected())
		}
		_, err = tx.Exec(t.Context(), `alter table `+table+` enable trigger user`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestARowOfPullRequestTextsKeepsItsTable(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, migrationBefore(t, dropPullRequestTexts))
	run := func() error { return database.migrate(t.Context(), migrationsThrough(t, dropPullRequestTexts)) }
	changeRow(t, database, `insert into pull_request_heads (repo, number, head_sha, state) values ('acme/texts', 7, 'head', 'open')`)
	changeRow(t, database, `insert into pull_request_texts (repo, number, head_sha, head_ref, head_repo, base_ref, title, body)
		values ('acme/texts', 7, 'head', 'branch', 'acme/texts', 'main', 'title', 'body')`)
	var refused *pgconn.PgError
	if err := run(); !errors.As(err, &refused) || refused.Code != pgerrcode.ObjectNotInPrerequisiteState || !strings.HasPrefix(refused.Message, "pull_request_texts holds rows") {
		t.Fatalf("the drop beside a stored text returned %v, want its refusal", err)
	}
	var stored int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from pull_request_texts`).Scan(&stored); err != nil || stored != 1 {
		t.Fatalf("after the refusal the table holds %d rows (%v), want 1", stored, err)
	}
	changeRow(t, database, `delete from pull_request_texts`)
	if err := run(); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `update pull_request_heads set head_sha = 'next' where repo = 'acme/texts'`)
	changeRow(t, database, `delete from pull_request_heads where repo = 'acme/texts'`)
}

func TestTheDropOfTheMergedDeliveryTablesStandsBackFromAnOpenWrite(t *testing.T) {
	t.Parallel()
	database := openMergedDeliveryStore(t)
	ctx := testwait.Context(t)
	shipped := shippedMigrations(t)
	drop := shipped[slices.IndexFunc(shipped, func(m pgmigrate.Migration) bool { return m.Version == dropMergedDeliveryTables })]
	open, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = open.Rollback(context.Background()) }()
	if _, err := open.Exec(ctx, `update merge_bot_marks set judgement = 20 where kind = 'judgement'`); err != nil {
		t.Fatal(err)
	}
	_, err = database.Pool.Exec(ctx, "begin;\n"+drop.SQL+"\ncommit;", pgx.QueryExecModeSimpleProtocol)
	var held *pgconn.PgError
	if !errors.As(err, &held) || held.Code != pgerrcode.LockNotAvailable || !strings.HasPrefix(held.Message, "could not obtain lock") {
		t.Fatalf("the migration beside an open write returned %v, want that it obtains no lock and does not wait for one", err)
	}
	if _, err := open.Exec(ctx, insertMergedStaging, mergedStagingStarted); err != nil {
		t.Fatalf("a staging that starts after the migration stood back: %v", err)
	}
	if err := open.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := database.migrate(ctx, migrationsThrough(t, dropMergedDeliveryTables)); err != nil {
		t.Fatalf("the migration once the write has ended: %v", err)
	}
	var judgement, stagings int
	if err := database.Pool.QueryRow(ctx, `select (select judgement from merge_bot_marks where kind = 'judgement'), (select count(*) from merge_bot_stagings)`).Scan(&judgement, &stagings); err != nil || judgement != 20 || stagings != 2 {
		t.Errorf("the open write left judgement %d and %d stagings (%v), want 20 and 2", judgement, stagings, err)
	}
}
