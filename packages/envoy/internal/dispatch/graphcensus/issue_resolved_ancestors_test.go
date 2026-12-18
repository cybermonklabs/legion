package graphcensus

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// requireResolvedAncestors distinguishes an unknown chain (null) from a known empty root chain.
func requireResolvedAncestors(t *testing.T, database *store.Store, key string, want []string) {
	t.Helper()
	var got []string
	if err := database.Pool.QueryRow(t.Context(), `select ancestors from issue_resolved where issue_key = $1`, key).Scan(&got); err != nil {
		t.Fatalf("read %s's ancestors: %v", key, err)
	}
	if (got == nil) != (want == nil) || !slices.Equal(got, want) {
		t.Fatalf("%s's ancestors = %#v, want %#v", key, got, want)
	}
}

// TestIssueResolvedStoresAncestorsBeyondItsResolvedValues covers c-hierarchy's k under g1:
// k has its own priority, and g1 is of another project, so the old climb stops at g1. An
// intermediate reparent changes the chain of its whole subtree. Chains stop at 32 links.
// Negative control: the old resolved_chain stop stores [g1] for k, not [g1, c1, p], and
// requireResolvedAncestors fails. The census compares the other resolved values too.
func TestIssueResolvedStoresAncestorsBeyondItsResolvedValues(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPriorityProject(t, database, "ANC")
	seedPriorityProject(t, database, "ANCX")
	p := insertPriorityIssue(t, database, "ANC", 1, nil)
	c1 := insertPriorityIssue(t, database, "ANC", 2, &p)
	g1 := insertPriorityIssue(t, database, "ANCX", 1, &c1)
	k := insertPriorityIssue(t, database, "ANC", 3, &g1)
	q := insertPriorityIssue(t, database, "ANC", 4, nil)
	execResolved(t, database, "give k its own priority", `update issues set priority = 2 where key = $1`, k)
	requireResolvedAncestors(t, database, k, []string{g1, c1, p})
	requireResolvedAncestors(t, database, p, []string{})
	requireIssueResolvedEqual(t, database, "after k's own priority beyond the old stop")
	reparentIssue(t, database, c1, &q)
	for _, row := range []struct {
		key       string
		ancestors []string
	}{{c1, []string{q}}, {g1, []string{c1, q}}, {k, []string{g1, c1, q}}} {
		requireResolvedAncestors(t, database, row.key, row.ancestors)
	}
	requireIssueResolvedEqual(t, database, "after an intermediate reparent")

	chain := make([]string, refs.IssueDepthCap+2)
	for index := range chain {
		var parent *string
		if index > 0 {
			parent = &chain[index-1]
		}
		chain[index] = insertPriorityIssue(t, database, "ANC", 100+index, parent)
	}
	want := slices.Clone(chain[1 : len(chain)-1])
	slices.Reverse(want)
	requireResolvedAncestors(t, database, chain[len(chain)-1], want)
	requireIssueResolvedEqual(t, database, "after a chain beyond 32 links")
}

const firstIssueResolvedAncestorsMigration = 20261208100000

// TestIssueResolvedAncestorsFillBackfillsStoredRowsWhileWritesContinue seeds rows before the
// ancestry column exists, then uses CursorFill's migration-xid barrier while live writes run.
// The original issue_resolved_fill record must remain byte-for-byte unchanged.
// Negative controls: omitting the new migrations fails the ancestors read; skipping the xid
// barrier lets the fill return while the older transaction is open; using IssueResolvedFill's
// progress row changes its record or leaves ancestors unknown and fails the census.
func TestIssueResolvedAncestorsFillBackfillsStoredRowsWhileWritesContinue(t *testing.T) {
	// Not parallel: startFillUntilWaiting records the default logger.
	database := openBefore(t, firstIssueResolvedAncestorsMigration, "ancestry fill")
	seedPriorityProject(t, database, "AFIL")
	execResolved(t, database, "seed rows before the ancestry column", `
		insert into issues (key, project_key, number, title, parent_key, priority, repo, created_by, rank)
		select 'AFIL-' || lpad(n::text, 4, '0'), 'AFIL', n, 'Stored before ancestry ' || n,
		       case when n > 100 then 'AFIL-' || lpad(((n - 1) / 3)::text, 4, '0') end,
		       case when n % 7 = 0 then (n % 4)::smallint end,
		       case when n % 11 = 0 then 'acme/ancestry-' || n end,
		       '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0')
		from generate_series(1, 1200) n`)
	// A deployment has already completed the original fill. An ancestry backfill must not
	// reset that completed record, even though it traverses the same issue keys.
	if _, err := database.FillIssueResolved(t.Context()); err != nil {
		t.Fatalf("finish the original issue_resolved fill before the ancestry migration: %v", err)
	}
	var original string
	if err := database.Pool.QueryRow(t.Context(), `select row_to_json(f)::text from issue_resolved_fill f`).Scan(&original); err != nil {
		t.Fatal(err)
	}
	fillWhileWritesContinue(t, database, fillRace{
		name: "IssueResolvedAncestorsFill",
		fill: func(database *store.Store, ctx context.Context) (int64, error) {
			var unknown int
			if err := database.Pool.QueryRow(ctx, `select count(*) from issue_resolved where ancestors is null`).Scan(&unknown); err != nil {
				return 0, err
			}
			if unknown != 1200 {
				return 0, fmt.Errorf("migrations left %d unknown chains, want 1200: migrations must rewrite no existing row", unknown)
			}
			return database.FillIssueResolvedAncestors(ctx)
		},
		done:        (*store.Store).IssueResolvedAncestorsFillDone,
		waitingLine: "dispatch: the issue_resolved ancestors fill is waiting for transactions older than the migration",
	}, func(ctx context.Context, tx pgx.Tx, index int) error {
		moved, parent := fmt.Sprintf("AFIL-%04d", 101+index), fmt.Sprintf("AFIL-%04d", 1+index%10)
		if _, err := tx.Exec(ctx, `update issues set parent_key = $1, priority = $2, repo = $3 where key = $4`, parent, index%4, fmt.Sprintf("acme/live-%d", index), moved); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into issues (key, project_key, number, title, parent_key, created_by, rank)
			values ($1, 'AFIL', $2, 'Live child', $3, '{"kind":"user","id":"alice"}', $4)`, fmt.Sprintf("AFIL-%04d", 2000+index), 2000+index, moved, fmt.Sprintf("%08d", 2000+index))
		return err
	})
	report := requireIssueResolvedEqual(t, database, "after the ancestry fill with concurrent writes")
	if report.TableCount != 1225 {
		t.Fatalf("filled rows = %d, want 1225", report.TableCount)
	}
	var after string
	if err := database.Pool.QueryRow(t.Context(), `select row_to_json(f)::text from issue_resolved_fill f`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != original {
		t.Fatalf("IssueResolvedFill's record changed from %s to %s", original, after)
	}
}
