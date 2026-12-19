package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// coverageRefreshFunctions are the five functions 20261218001200 runs as their owner: the loop
// that keeps an issue's search_coverage_issues row (20261124011834), and the four trigger
// functions on issues, artifacts and artifact_versions that call it.
var coverageRefreshFunctions = []string{
	"public.search_coverage_issue_refresh(text)",
	"public.search_coverage_issues_refresh()",
	"public.search_coverage_artifacts_refresh()",
	"public.search_coverage_artifact_versions_refresh()",
	"public.search_coverage_truncated()",
}

// coverageTimeoutCode is the SQLSTATE of a statement its own statement_timeout cancelled.
const coverageTimeoutCode = "57014"

// TestACoverageRefreshRepairsARowTheWritersPolicyHides: a writer's title edit finishes, and
// re-keys the issue's coverage row, where that row sits on another project's key and this table's
// policy admits the writer's projects alone.
//
// The row is the one an issue's move leaves behind: issues_rekey_children re-keys
// search_coverage_issues `for update skip locked` (20261217063010), so a row another transaction
// holds keeps the old project until a later refresh writes it. The refresh runs inside the
// writer's own transaction, called from the trigger on issues, so from slice 1c it runs as
// dispatch_app and from flip slice 2 it meets that table's policy. The test puts flip slice 2's
// policy on the table by hand (`alter policy viewer`), since in this slice every policy admits
// every row, and leaves the row on SOLO's key with the triggers off, as a replica write does.
//
// The title edit changes the row's `inputs`, which carries the issue's title, so the refresh's
// update writes the row rather than passing over it, and the row's key trigger re-derives
// project_key on that write (20261217063004).
//
// It first reads the catalog as 20261218001200 leaves it: each of the five functions runs as its
// owner, with search_path pinned, and PUBLIC may run none of them. Then the control: the same five
// as security invoker, which is what they were before that migration. The refresh then reads the
// table as the writer, finds no row where one stands, its insert meets the hidden row and does
// nothing, and its loop reads again until the edit's own statement timeout cancels it (57014).
func TestACoverageRefreshRepairsARowTheWritersPolicyHides(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)
	keyExec(t, ctx, database.Pool, "seed the projects and the issue",
		`insert into projects (key, name, default_assignee) values ('PUB', 'Public', 'alice'), ('SOLO', 'Solo', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
			values ('PUB-1', 'PUB', 1, 'One', '{"kind":"user","id":"alice"}', 'U0001')`)
	if got := readKeys(t, ctx, database.Pool, "search_coverage_issues", "key = 'PUB-1'", []string{"project_key"}); !slices.Equal(got, []string{"PUB"}) {
		t.Fatalf("the issue's coverage row is keyed %v, want [PUB]: the row the issue's insert wrote is this test's subject", got)
	}
	keyExec(t, ctx, database.Pool, "key the table's viewer policy by its stored project, as flip slice 2 does",
		`alter policy viewer on public.search_coverage_issues
			using (project_key = any ((select public.dispatch_viewer_projects())::text[]))
			with check (project_key = any ((select public.dispatch_viewer_projects())::text[]))`)

	for _, function := range coverageRefreshFunctions {
		var owner, open bool
		var settings string
		if err := database.Pool.QueryRow(ctx, `
			select p.prosecdef, coalesce(pg_catalog.array_to_string(p.proconfig, ' '), ''),
				has_function_privilege('public'::name, p.oid, 'EXECUTE')
			from pg_catalog.pg_proc p where p.oid = $1::regprocedure`, function).Scan(&owner, &settings, &open); err != nil {
			t.Fatalf("read %s in the catalog: %v", function, err)
		}
		switch {
		case !owner:
			t.Errorf("%s does not run as its owner, so a request's refresh reads this table as the request", function)
		case !strings.Contains(settings, "search_path=pg_catalog, public, pg_temp"):
			t.Errorf("%s runs as its owner with the settings %q, want search_path pinned to pg_catalog, public, pg_temp, the temporary schema last", function, settings)
		case open:
			t.Errorf("%s runs as its owner and PUBLIC may run it, so the read login runs it past every policy", function)
		}
	}

	// leaveOnSolo puts the row on the other project's key, as the move's skip-locked re-key leaves
	// one. The key trigger re-derives the key on every write of the row, so the write runs with
	// the triggers off, as a replica write does.
	leaveOnSolo := func() {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the write that leaves the row on another project's key: %v", err)
		}
		keyExec(t, ctx, tx, "leave the coverage row on SOLO's key",
			`set local session_replication_role = replica`,
			`update public.search_coverage_issues set project_key = 'SOLO' where key = 'PUB-1'`)
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the write that leaves the row on another project's key: %v", err)
		}
	}

	// edit is the writer: the request role, a viewer that sees PUB alone, and a title edit bounded
	// by its own statement timeout.
	edit := func(title, timeout string) error {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the title edit: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		keyExec(t, ctx, tx, "take the request role as a member of PUB",
			`select set_config('dispatch.viewer_sees', 'PUB', true)`,
			`set local statement_timeout = '`+timeout+`'`,
			`set local role `+RequestRole)
		if _, err := tx.Exec(ctx, `update public.issues set title = $2 where key = $1`, "PUB-1", title); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}

	leaveOnSolo()
	if err := edit("Two", "30s"); err != nil {
		t.Fatalf("with the coverage bookkeeping as 20261218001200 leaves it, the title edit answered %v, want it to finish", err)
	}
	if got := readKeys(t, ctx, database.Pool, "search_coverage_issues", "key = 'PUB-1'", []string{"project_key"}); !slices.Equal(got, []string{"PUB"}) {
		t.Fatalf("after the edit the coverage row is keyed %v, want [PUB]: the refresh's update writes the row and its key trigger re-derives the key", got)
	}

	leaveOnSolo()
	for _, function := range coverageRefreshFunctions {
		keyExec(t, ctx, database.Pool, "make "+function+" security invoker", `alter function `+function+` security invoker`)
	}
	var refused *pgconn.PgError
	switch err := edit("Three", "2s"); {
	case err == nil:
		t.Errorf("with the coverage bookkeeping as security invoker, the title edit finished: the row of SOLO's key is hidden from the writer, so the refresh's loop can find no row to take")
	case !errors.As(err, &refused) || refused.Code != coverageTimeoutCode:
		t.Errorf("with the coverage bookkeeping as security invoker, the title edit answered %v, want the statement timeout (%s)", err, coverageTimeoutCode)
	}
}
