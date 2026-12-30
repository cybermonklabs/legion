package delivery

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// foundByCommitAlone are the tables whose rows find their pull requests by a commit alone. A deploy also has its run, and a
// merge group the number in its branch.
var foundByCommitAlone = []string{
	"branch_commits", "ci_check_map_heads", "ci_check_maps", "ci_check_runs", "ci_check_suites", "ci_commit_statuses",
	"ci_workflow_jobs", "ci_workflow_runs", "commit_holds", "commit_pull_reads",
}

// needsHead is each table whose foreign key keeps its row from being stored before the head of its pull request.
var needsHead = []string{"pull_request_former_heads", "merge_bot_pull_request_claims"}

// storingRows stores a row in each table about a pull request and a commit, in one transaction. It leaves out the rows
// that would themselves tell an item of either, and those of needsHead.
func storingRows(number int, commit string) crossingWriter {
	return crossingWriter{"the rows", func(ctx context.Context, pool *store.Pool) error {
		return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			for statement := range strings.SplitAfterSeq(rowsAbout(number, commit), ";\n") {
				if slices.ContainsFunc(append([]string{"delivery_pull_requests"}, needsHead...), func(table string) bool { return strings.Contains(statement, "into "+table+" ") }) {
					continue
				}
				if _, err := tx.Exec(ctx, statement); err != nil {
					return fmt.Errorf("%s: %w", statement, err)
				}
			}
			return nil
		})
	}}
}

// withoutRows empties each table that takes the source rule and holds no pull request itself, and is their names.
func (m *everyMove) withoutRows() []string {
	m.t.Helper()
	sources := []string{"pull_request_heads", "pull_request_items", "pull_request_item_heads", "delivery_pull_requests"}
	rows := slices.DeleteFunc(sourceRuledTables(), func(name string) bool { return slices.Contains(sources, name) })
	executing(`truncate ` + strings.Join(rows, ", ") + ` cascade`)(m)
	return rows
}

func TestRowsOfACommitAndThePushThatBringsItAgree(t *testing.T) {
	t.Parallel()
	for _, order := range []struct {
		name          string
		first, second crossingWriter
	}{
		{"the rows first", storingRows(keyedPullRequest, pushedCommit), pushingCommit},
		{"the push first", pushingCommit, storingRows(keyedPullRequest, pushedCommit)},
	} {
		for _, locked := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, with the lock %t", order.name, locked), func(t *testing.T) {
				t.Parallel()
				m, database, _ := newKeyedPullRequest(t, false, "GDGT-647")
				m.withoutRows()
				if !locked {
					executing(`drop trigger pull_request_item_heads_value_lock on pull_request_item_heads`)(m)
				}
				runCrossing(t, m.pool, order.first, committing, order.second)
				if err := database.SettleItemClaimMarks(m.ctx, ""); err != nil {
					t.Fatal(err)
				}
				var want []string
				if !locked {
					want = foundByCommitAlone
				}
				if stale := slices.Sorted(maps.Keys(staleKeys(t, m.ctx, m.pool))); !slices.Equal(stale, want) {
					t.Errorf("tables with stale keys after both: %v, want %v", stale, want)
				}
			})
		}
	}
}
