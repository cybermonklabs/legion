//go:build testhooks

package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	keptDecisions              = "decision_keeps"
	keptDecisionsLeavesVersion = 20270102034500
)

func releaseBeforeKeptDecisionsLeft() RowSecurityList {
	classes := cloneRowSecurityClasses(RowSecurityClasses)
	delete(classes, "user_agents")
	table := classes[keptDecisions]
	table.Leaving = ""
	classes[keptDecisions] = table
	return classes
}

// TestKeptDecisionsLeaveAKeyFillThatRuns is the migration in production: the fill of the release before walks while
// people agree and take back, and the migration comes before, in and after the step of the table that leaves.
func TestKeptDecisionsLeaveAKeyFillThatRuns(t *testing.T) {
	t.Parallel()
	const filling = `select exists (select from key_fills where table_name = 'artifacts' and filled > 0 and done_at is null)::text`
	for _, moment := range []struct {
		name, step string
		past       int
		comes      string
		stand      string
		keys       string
	}{
		{"before its step", "artifacts", 0, filling, "not begun", "-"},
		{"in its step", keptDecisions, 0, strings.Replace(filling, "artifacts", keptDecisions, 1), "begun", "PP"},
		{"after its step", keptDecisions, 1, `select 'true'`, "done", "PP"},
	} {
		t.Run(moment.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			last := migrationBefore(t, keptDecisionsLeavesVersion)
			database := openMigratedTestStore(t, last)
			execScript(t, ctx, database, "load the acts of both builds", agreementActs+agreementFaults)
			changeRow(t, database, `insert into projects (key, name, default_assignee) values ('QQ', 'QQ', 'alice')`)
			followAgreementSteps(t, database, "before the key fill", []agreementStep{
				{`older_agrees(1, 'd1', 'p1', 'A', null)`, "d1", "p1 A | p1 | A"},
				{`newer_agrees(1, 'd1', 'p2', 'A', null)`, "d1", "p2 A | p2 | A"},
				{`older_agrees(1, 'd2', 'p1', 'A', 'session-a')`, "d2", "p1 A | p1 | A"},
			})
			if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				return inReplicaRole(ctx, tx, `update artifacts set subject_project = null`, `update agreements set project_key = null`, `update decision_keeps set project_key = null`)
			}); err != nil {
				t.Fatal(err)
			}
			requireKeysOfAgreements(t, database, "before the key fill", "-", "-", "-")

			earlier := releaseBeforeKeptDecisionsLeft()
			fills := earlier.keyFills()
			at := slices.IndexFunc(fills, func(fill keyFill) bool { return fill.table == moment.step }) + moment.past
			migrated := false
			fills[at].around = func(_ context.Context, batch func() (bool, error)) (bool, error) {
				if migrated || readText(t, database, moment.comes) != "true" {
					return batch()
				}
				migrated = true
				if stand := readText(t, database, `select coalesce((select case when done_at is not null then 'done' when started_at is not null then 'begun' end
					from key_fills where table_name = 'decision_keeps'), 'not begun')`); stand != moment.stand {
					t.Errorf("the step of the kept decisions is %s as the migration comes, want %s", stand, moment.stand)
				}
				leaveBehindABatch(t, database, last)
				followAgreementSteps(t, database, "in the key fill, after the migration", []agreementStep{
					{`older_agrees(1, 'd3', 'p1', 'A', null)`, "d3", "p1 A | p1 | A"},
					{`older_agrees(1, 'd3', 'p2', 'A', null)`, "d3", "p2 A | p2 | A"},
					{`takes_back(1, 'd3', 'p2', null)`, "d3", "p1 A | p1 | A"},
					{`newer_agrees(1, 'd2', 'p2', 'B', null)`, "d2", "p2 B | p2 | B"},
					{`takes_back(1, 'd2', 'p2', null)`, "d2", "p1 A | p1 | A"},
				})
				return batch()
			}
			if err := database.fillKeys(ctx, discardLog, earlier, fills); err != nil {
				t.Fatalf("the key fill of the release before, which the migration meets %s: %v", moment.name, err)
			}
			if !migrated {
				t.Fatalf("the key fill never stood %s", moment.name)
			}
			migrateAbove(t, database, keptDecisionsLeavesVersion, latestVersion)
			requireKeyFillEnded(t, database, "after the key fill of the release before")
			requireKeysOfAgreements(t, database, "after the key fill of the release before", "PP", "PP", moment.keys)

			changeRow(t, database, `update artifacts set project_key = 'QQ' where issue_key = 'PP-1'`)
			requireKeysOfAgreements(t, database, "after the document moved", "QQ", "QQ", moment.keys)
			followAgreementSteps(t, database, "after the key fill, in another project", []agreementStep{
				{`older_agrees(1, 'd4', 'p1', 'A', null)`, "d4", "p1 A | p1 | A"},
				{`older_agrees(1, 'd4', 'p2', 'A', null)`, "d4", "p2 A | p2 | A"},
				{`takes_back(1, 'd4', 'p2', null)`, "d4", "p1 A | p1 | A"},
				{`newer_agrees(1, 'd1', 'p3', 'A', null)`, "d1", "p3 A | p3 | A"},
				{`takes_back(1, 'd1', 'p3', null)`, "d1", "p2 A | p2 | A"},
			})
		})
	}
}

func TestTheKeyFillWaitsForNoRowOfATableThatLeftIt(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	waiting := func() string {
		t.Helper()
		return readText(t, database, `select coalesce(waits_for, 'nothing') from key_fill_control`)
	}
	note := func(migration bool, tables ...string) string {
		t.Helper()
		changeRow(t, database, `update key_fill_control set waits_for = null`)
		for _, table := range tables {
			if err := database.waitForRow(t.Context(), &unfinishedRowError{table: table, row: "(4,5) of " + table, reason: "a reason"}, table); err != nil {
				t.Fatal(err)
			}
		}
		if migration {
			changeRow(t, database, `update key_fill_control set waits_for = concat_ws(E'\n', $1::text, waits_for)`, waitsForMigration)
		}
		return waiting()
	}
	for _, test := range []struct {
		name          string
		tables, stays []string
	}{
		{"beside a row of another table", []string{keptDecisions, "comments", threadFollows}, []string{"comments"}},
		{"alone", []string{keptDecisions}, nil},
		{"not at all", []string{"comments"}, []string{"comments"}},
	} {
		for _, migration := range []bool{false, true} {
			want := note(migration, test.stays...)
			note(migration, test.tables...)
			if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, nil); err != nil {
				t.Fatal(err)
			}
			if waits := waiting(); waits != want {
				t.Errorf("with a row of a table that left %s, and a migration %t, the key fill waits for %q, want %q", test.name, migration, waits, want)
			}
		}
	}
}

func requireKeyFillEnded(t *testing.T, database *Store, when string) {
	t.Helper()
	if left, err := keyFillsLeft(t.Context(), database.Pool); err != nil || len(left) != 0 {
		t.Errorf("%s the key fill leaves %q (%v), want nothing", when, left, err)
	}
	if stopped := readText(t, database, `select coalesce(stopped_because, 'no stop') from key_fill_control`); stopped != "no stop" {
		t.Errorf("%s the key fill says %s", when, stopped)
	}
}

func requireKeysOfAgreements(t *testing.T, database *Store, when, document, agreements, kept string) {
	t.Helper()
	want := "document " + document + ", agreements " + agreements + ", kept decision " + kept
	if keys := readText(t, database, `select format('document %s, agreements %s, kept decision %s',
		(select coalesce(subject_project, '-') from artifacts where issue_key = 'PP-1'),
		(select string_agg(distinct coalesce(project_key, '-'), ' ') from agreements),
		(select string_agg(distinct coalesce(project_key, '-'), ' ') from decision_keeps where block_id = 'd1'))`); keys != want {
		t.Errorf("%s the projects are: %s, want %s", when, keys, want)
	}
}

func leaveBehindABatch(t *testing.T, database *Store, last int) {
	t.Helper()
	ctx := testwait.Context(t)
	batch, _ := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	tag, err := batch.Exec(ctx, `select from key_fills where table_name = 'decision_keeps' for update`)
	if err != nil {
		t.Fatal(err)
	}
	if tag.RowsAffected() == 0 {
		if err := batch.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		migrateAbove(t, database, last, keptDecisionsLeavesVersion)
		return
	}
	migration := make(chan error, 1)
	go func() { migration <- database.MigrateThrough(context.WithoutCancel(ctx), keptDecisionsLeavesVersion) }()
	testwait.Eventually(t, "the migration to wait for the batch", func() bool {
		return readText(t, database, `select exists (select from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'
			and query like '%insert into public.key_fills as fill%' and pid <> pg_backend_pid())::text`) == "true"
	})
	if err := batch.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the migration", migration); err != nil {
		t.Fatal(err)
	}
}
