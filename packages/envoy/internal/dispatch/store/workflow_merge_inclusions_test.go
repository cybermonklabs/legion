package store

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	inclusionScopeMigration = "20261226044647_workflow_merge_inclusions_attempt"
	legacyInclusionInsert   = `insert into workflow_merge_inclusions (repo, reported_sha, head_sha, merge_sha, included)
		values ('acme/widgets', 'reported', 'head', 'merge', true) on conflict do nothing`
)

func TestWorkflowMergeInclusionMigrationScopesSavedAnswers(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := openTestStore(t).Pool
	const firstAttempt = "00000000-0000-4000-8000-000000000001"
	const secondAttempt = "00000000-0000-4000-8000-000000000002"
	const firstReport = "00000000-0000-4000-8000-000000000003"
	const secondReport = "00000000-0000-4000-8000-000000000004"
	const insert = `insert into workflow_merge_inclusions
		(repo, reported_sha, head_sha, merge_sha, accepted_attempt, repository_id, pull_number, accepted_report, pull_request_id, included)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`
	for _, row := range [][]any{
		{"acme/widgets", "reported", "head", "merge", firstAttempt, 31, 70, firstReport, 70_031, true},
		{"acme/other", "reported", "head", "merge", firstAttempt, 31, 70, firstReport, 70_031, true},
		{"acme/widgets", "other-report", "head", "merge", firstAttempt, 31, 70, firstReport, 70_031, true},
		{"acme/widgets", "reported", "other-head", "merge", firstAttempt, 31, 70, firstReport, 70_031, true},
		{"acme/widgets", "reported", "head", "other-merge", firstAttempt, 31, 70, firstReport, 70_031, true},
		{"acme/widgets", "reported", "head", "merge", secondAttempt, 31, 70, firstReport, 70_031, false},
		{"acme/widgets", "reported", "head", "merge", firstAttempt, 32, 70, firstReport, 70_031, false},
		{"acme/widgets", "reported", "head", "merge", firstAttempt, 31, 71, firstReport, 70_031, false},
		{"acme/widgets", "reported", "head", "merge", firstAttempt, 31, 70, secondReport, 70_031, false},
		{"acme/widgets", "reported", "head", "merge", firstAttempt, 31, 70, firstReport, 70_032, false},
	} {
		if _, err := pool.Exec(ctx, insert, row...); err != nil {
			t.Fatalf("store evidence for %v: %v", row, err)
		}
	}
	var refusal *pgconn.PgError
	if _, err := pool.Exec(ctx, insert, "acme/widgets", "reported", "head", "merge", firstAttempt, 31, 70, firstReport, 70_031, false); !errors.As(err, &refusal) || refusal.Code != "23505" {
		t.Fatalf("write a second answer for the same attempt and delivery = %v, want a unique violation", err)
	}
	if _, err := pool.Exec(ctx, insert, "acme/widgets", "other-report", "other-head", "other-merge", firstAttempt, 31, 70, firstReport, 70_031, nil); !errors.As(err, &refusal) || refusal.Code != "23502" {
		t.Fatalf("write an unanswered comparison = %v, want a not-null violation", err)
	}
}

func TestWorkflowMergeInclusionMigrationAgreesInBothOrders(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	tableAfter := func(earlierBuildWritesFirst bool) []string {
		t.Helper()
		database := openMigratedTestStore(t, 20261226042116)
		write := func(statement string) {
			t.Helper()
			if _, err := database.Pool.Exec(ctx, statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
		write(`insert into workflow_merge_inclusions (repo, reported_sha, head_sha, merge_sha, included)
			values ('acme/other', 'reported', 'head', 'merge', false)`)
		if earlierBuildWritesFirst {
			write(legacyInclusionInsert)
		}
		applyMigrationFile(t, database, inclusionScopeMigration+".up.sql")
		if !earlierBuildWritesFirst {
			write(legacyInclusionInsert)
		}
		rows, err := database.Pool.Query(ctx, `
			select format('column %s %s %s not null %s default %s', a.attnum, a.attname, format_type(a.atttypid, a.atttypmod),
				a.attnotnull, pg_get_expr(d.adbin, d.adrelid)) as line
			from pg_attribute a left join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum
			where a.attrelid = 'workflow_merge_inclusions'::regclass and a.attnum > 0
			union all
			select format('constraint %s %s', conname, pg_get_constraintdef(oid)) from pg_constraint
			where conrelid = 'workflow_merge_inclusions'::regclass
			union all
			select 'row ' || to_jsonb(w)::text from workflow_merge_inclusions w
			order by line`)
		if err != nil {
			t.Fatal(err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return lines
	}
	writeFirst, migrationFirst := tableAfter(true), tableAfter(false)
	if !slices.Equal(writeFirst, migrationFirst) {
		t.Errorf("the earlier build's write before the migration leaves\n%s\nand after it\n%s",
			strings.Join(writeFirst, "\n"), strings.Join(migrationFirst, "\n"))
	}
	if text := strings.Join(writeFirst, "\n"); strings.Count(text, "row {") != 2 {
		t.Errorf("the table holds\n%s\nwant the row that was there and the earlier build's", text)
	}
}

func TestWorkflowMergeInclusionDownRestoresOnlyUnscopedAnswers(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, 20261226042116)
	if _, err := database.Pool.Exec(ctx, legacyInclusionInsert); err != nil {
		t.Fatal(err)
	}
	if err := database.migrate(ctx, migrationsThrough(t, 20261226044647)); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into workflow_merge_inclusions
		(repo, reported_sha, head_sha, merge_sha, accepted_attempt, repository_id, pull_number, included) values
		('acme/widgets', 'reported', 'head', 'merge', '00000000-0000-4000-8000-000000000001', 31, 70, false),
		('acme/other', 'reported', 'head', 'merge', '00000000-0000-4000-8000-000000000002', 32, 70, true)`); err != nil {
		t.Fatal(err)
	}
	if err := runDownScript(t, database, inclusionScopeMigration, psqlStops); err != nil {
		t.Fatal(err)
	}
	var repos []string
	var answers []bool
	if err := database.Pool.QueryRow(ctx, `select array_agg(repo order by repo), array_agg(included order by repo)
		from workflow_merge_inclusions`).Scan(&repos, &answers); err != nil {
		t.Fatal(err)
	}
	if len(repos) != 1 || repos[0] != "acme/widgets" || len(answers) != 1 || !answers[0] {
		t.Fatalf("after rollback got repositories %v with answers %v, want just the earlier unscoped answer for acme/widgets", repos, answers)
	}
}
