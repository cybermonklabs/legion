package embedqueue

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheCoverageCountsAreKeptByProject holds the search coverage counters (class PC,
// store.RowSecurityProjectCounters) on the counts loop's side. Each row is a subtest on a
// database of its own.
func TestTheCoverageCountsAreKeptByProject(t *testing.T) {
	t.Parallel()
	// A state row holding PRIV, as the coverage migration leaves it (and as the refresh writes it),
	// counts under PRIV after FillCoverage; Coverage on the system store counts it, and Coverage on
	// a request store under an open viewer who sees PUB alone leaves it out of the issues and the
	// totals while it counts PUB's issue.
	t.Run("a_state_row_of_a_private_issue_counts_under_its_project_after_the_fill", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		ctx := context.Background()
		seedIssue(t, database, "PUB", "PUB-1", "An issue of PUB")
		seedIssue(t, database, "PRIV", "PRIV-1", "An issue of PRIV")
		mustExec(t, database.Pool, `update projects set visibility = 'private' where key = 'PRIV'`)
		var project string
		if err := database.Pool.QueryRow(ctx, `select project_key from search_coverage_issues where key = 'PRIV-1'`).Scan(&project); err != nil || project != "PRIV" {
			t.Fatalf("PRIV-1's state row holds project %q (%v), want PRIV", project, err)
		}
		fillCounts(t, database)
		var underPRIV int64
		if err := database.Pool.QueryRow(ctx, `
			select coalesce(sum(items), 0) from search_coverage_project_counts where kind = 'issue' and project_key = 'PRIV'`).Scan(&underPRIV); err != nil || underPRIV != 1 {
			t.Fatalf("after the fill the issue counts under PRIV hold %d items (%v), want PRIV-1's one", underPRIV, err)
		}
		every, err := Coverage(ctx, database, configuredIdentity)
		if err != nil || every.Kinds.Issue.Items != 2 {
			t.Fatalf("Coverage on the system store counts %d issues (%v), want PUB-1 and PRIV-1", every.Kinds.Issue.Items, err)
		}
		viewed := store.WithViewer(ctx, model.Viewer{Person: "carol@example.com", Open: true, Sees: []string{"PUB"}, AnyPrivate: true})
		seen, err := Coverage(viewed, storetest.Request(t, database), configuredIdentity)
		if err != nil {
			t.Fatalf("Coverage on the request store under a viewer who sees PUB alone: %v", err)
		}
		if seen.Kinds.Issue.Items != 1 || seen.Total.Items != every.Total.Items-1 {
			t.Errorf("a viewer who sees PUB alone reads %d issues and %d items in total, want PUB-1 alone and %d: PRIV-1's item left out",
				seen.Kinds.Issue.Items, seen.Total.Items, every.Total.Items-1)
		}
	})
	// The deploy of the counts by project over a database whose counts main's build had filled:
	// main's search_coverage_filled holds its row and search_coverage_counts a deployment-wide base
	// row, as main's fill leaves them, and the coverage migration left the counts by project empty
	// and not filled. Coverage answers ErrCoverageNotFilled, which the route answers 503
	// SEARCH_COVERAGE_NOT_FILLED (api's searchCoverage), on the system store and on the request
	// store under a viewer who sees every project, as the route reads it: main's row does not count
	// as a fill of these. A fill cut off before it recorded its end (failFill) leaves the same
	// answer. The counts loop's first run (fillUnlessFilled) then fills them again rather than
	// finding them filled, each project's issue under its own project, and Coverage answers the two
	// issues. main's three tables hold what they held: no statement of this build, the replaced
	// triggers included, writes them.
	t.Run("the_counters_are_filled_again_per_project_and_the_route_answers_503_until_the_fill_ends", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		ctx := context.Background()
		mustExec(t, database.Pool, `insert into search_coverage_filled (done_at) values (now())`)
		mustExec(t, database.Pool, `insert into search_coverage_counts (kind, model, matched, dead, items) values ('issue', '', false, false, 2)`)
		seedIssue(t, database, "PUB", "PUB-1", "An issue of PUB")
		seedIssue(t, database, "PRIV", "PRIV-1", "An issue of PRIV")
		mustExec(t, database.Pool, `update projects set visibility = 'private' where key = 'PRIV'`)
		viewed := store.WithViewer(ctx, model.Viewer{Person: "alice@example.com", Open: true, Sees: []string{"PUB", "PRIV"}, AnyPrivate: true})
		request := storetest.Request(t, database)
		notFilled := func(stage string) {
			t.Helper()
			if _, err := Coverage(ctx, database, configuredIdentity); !errors.Is(err, ErrCoverageNotFilled) {
				t.Errorf("%s, Coverage on the system store answered %v, want ErrCoverageNotFilled", stage, err)
			}
			if _, err := Coverage(viewed, request, configuredIdentity); !errors.Is(err, ErrCoverageNotFilled) {
				t.Errorf("%s, Coverage on the request store, the route's read, answered %v, want ErrCoverageNotFilled (503 SEARCH_COVERAGE_NOT_FILLED)", stage, err)
			}
		}
		notFilled("with main's fill recorded and no fill of the counts by project")
		failFill(t, database)
		notFilled("after a fill of the counts by project cut off before it recorded its end")

		filledAt, ok := (CountsDeps{Store: database}).fillUnlessFilled(ctx)
		if !ok || filledAt.IsZero() {
			t.Fatalf("the counts loop's first run answered (%v, %v), want a fill that ran and ended, not counts found filled", filledAt, ok)
		}
		rows, err := database.Pool.Query(ctx, `
			select project_key || ':' || sum(items) from search_coverage_project_counts where kind = 'issue' group by project_key order by project_key`)
		if err != nil {
			t.Fatalf("read the issue counts by project: %v", err)
		}
		counted, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the issue counts by project: %v", err)
		}
		if got := strings.Join(counted, ", "); got != "PRIV:1, PUB:1" {
			t.Errorf("after the fill the issue counts by project are %q, want PRIV:1, PUB:1: each issue under its own project", got)
		}
		report, err := Coverage(viewed, request, configuredIdentity)
		if err != nil || report.Kinds.Issue.Items != 2 {
			t.Errorf("after the fill Coverage on the request store counts %d issues (%v), want PUB-1 and PRIV-1", report.Kinds.Issue.Items, err)
		}

		var mainsFilled, mainsItems, mainsDeltas int64
		if err := database.Pool.QueryRow(ctx, `
			select (select count(*) from search_coverage_filled), (select coalesce(sum(items), 0) from search_coverage_counts),
			       (select count(*) from search_coverage_deltas)`).Scan(&mainsFilled, &mainsItems, &mainsDeltas); err != nil {
			t.Fatalf("read main's search coverage tables: %v", err)
		}
		if mainsFilled != 1 || mainsItems != 2 || mainsDeltas != 0 {
			t.Errorf("main's tables hold %d fill rows, %d items and %d delta rows, want the 1, 2 and 0 they held: this build writes none of them",
				mainsFilled, mainsItems, mainsDeltas)
		}
	})
}
