package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// foundByCommitAlone are the tables whose rows find their pull requests by a commit and name none by its number.
var foundByCommitAlone = []string{
	"branch_commits", "ci_check_map_heads", "ci_check_maps", "ci_check_runs", "ci_check_suites", "ci_commit_statuses",
	"ci_workflow_jobs", "ci_workflow_runs", "commit_holds", "commit_pull_reads", "deploys",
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
					settlingWithoutLocks(m)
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

// A batch takes the locks of its commits before its first row, and a push those of both its commits before its head.
func TestABatchAndAPushOfTheSameTwoCommitsDoNotDeadlock(t *testing.T) {
	t.Parallel()
	const (
		repo   = "octo-org/octo-repo"
		number = 5
		epoch  = 1
	)
	// The push replaces a commit that no write has stored yet.
	const replaced, pushed = formerCommit, pushedCommit
	for _, batchFirst := range []bool{true, false} {
		for _, commits := range [][]string{{replaced, pushed}, {pushed, replaced}} {
			t.Run(fmt.Sprintf("the batch first %t, its rows of %.4s then %.4s", batchFirst, commits[0], commits[1]), func(t *testing.T) {
				t.Parallel()
				pool, ctx := deliveryTestPool(t)
				issue := seedHeadIssue(t, ctx, pool, 41)
				if err := UpsertPullRequestHead(ctx, pool, nil, crossingHead(repo, number, issue, formerH0, formerHeadsAt(0))); err != nil {
					t.Fatalf("seed the head: %v", err)
				}
				push := crossingWriter{"the push", func(ctx context.Context, pool *store.Pool) error {
					head := crossingHead(repo, number, issue, pushed, formerHeadsAt(20))
					head.Before, head.FromEvent = replaced, true
					return UpsertPullRequestHead(ctx, pool, events.NewBroker(), head)
				}}
				batch := crossingWriter{"the batch", func(ctx context.Context, pool *store.Pool) error {
					var raws []cievents.Raw
					for at, commit := range commits {
						item := ciEnvelope(contracts.GithubCheckRun, "check-of-"+commit, crossingRunBody(int64(7001+at), commit, "completed", "success"))
						data, err := json.Marshal(item)
						if err != nil {
							return err
						}
						raws = append(raws, cievents.Raw{Stream: bus.Stream, Subject: item.Topic, Data: data,
							StreamEpoch: epoch, StreamSeq: uint64(at + 1), PublishedAt: parkedPublished(uint64(at + 1))})
					}
					_, err := crossingCIIntake(pool).commit(ctx, epoch, raws, false, 2, parkedPublished(2))
					return err
				}}
				// Each is held after it wrote about one commit and before it writes about the other.
				if batchFirst {
					runCrossing(t, pool, batch, func(sql string, args []any) bool {
						return strings.Contains(sql, "insert into ci_check_runs (") && slices.Contains(args, any(commits[1]))
					}, push)
				} else {
					runCrossing(t, pool, push, statementWith("insert into pull_request_former_heads"), batch)
				}
				for _, commit := range commits {
					var targets []string
					if err := pool.QueryRow(ctx, `select target_project_keys from ci_check_runs where head_sha = $1`, commit).Scan(&targets); err != nil ||
						!slices.Equal(targets, []string{deliveryProject}) {
						t.Errorf("the check of %.4s is for the projects %v, %v; want %s", commit, targets, err, deliveryProject)
					}
				}
				var checks, applied int
				if err := pool.QueryRow(ctx, `select (select count(*) from ci_check_runs),
					(select count(*) from applied_deliveries where delivery_id like 'check-of-%')`).Scan(&checks, &applied); err != nil || checks != 2 || applied != 2 {
					t.Errorf("after both: %d checks and %d applied deliveries, %v; want 2 of each", checks, applied, err)
				}
			})
		}
	}
}
