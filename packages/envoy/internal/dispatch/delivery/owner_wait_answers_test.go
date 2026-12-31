package delivery

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type deliveryWait struct {
	busy   store.Owner
	write  func() (wrote int, err error)
	change func(other *store.Pool) error
	stored func() any
}

type deliveryAnswer struct {
	wrote int
	err   error
}

// If this test fails because it is brittle, delete it.
func TestADeliveryWriteThatWaitedIsJudgedByWhatItFindsThen(t *testing.T) {
	t.Parallel()
	const repo, lease = "acme/widgets", "delivery-wait-test"
	count := func(t *testing.T, pool *store.Pool, sql string, args ...any) func() any {
		return func() any {
			var rows int
			if err := pool.QueryRow(t.Context(), sql, args...).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			return rows
		}
	}
	production := func(t *testing.T, ctx context.Context, pool *store.Pool, change func(other *store.Pool, settings DeliverySettings) error) deliveryWait {
		settings := seedDeliverySettings(t, ctx, pool)
		seedProjectRepository(t, ctx, pool, "WDGT", "Widgets", repo)
		at := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
		seedDeployRun(t, ctx, pool, 100, at, at.Add(time.Hour), DeliveryJobConclusionSuccess)
		return deliveryWait{
			busy:   store.ProjectOwner("WDGT"),
			write:  func() (int, error) { return RecordProductionDeploys(ctx, pool, events.NewBroker(), settings) },
			change: func(other *store.Pool) error { return change(other, settings) },
			stored: count(t, pool, `select count(*) from deploys`),
		}
	}
	for _, test := range []struct {
		name    string
		seed    func(t *testing.T, ctx context.Context, pool *store.Pool) deliveryWait
		wrote   int
		refused error
		stored  string
	}{
		{
			name: "a production deploy, once the settings name other jobs", stored: "0",
			seed: func(t *testing.T, ctx context.Context, pool *store.Pool) deliveryWait {
				return production(t, ctx, pool, func(other *store.Pool, settings DeliverySettings) error {
					settings.ProductionJobNames = []string{"gadgets-release / gadgets-release"}
					_, err := PutSettings(ctx, other, settings, model.Actor{Kind: "system", ID: "delivery-test"})
					return err
				})
			},
		},
		{
			name: "a production deploy, once another process has the lease", refused: duty.ErrFenced, stored: "0",
			seed: func(t *testing.T, ctx context.Context, pool *store.Pool) deliveryWait {
				fence, err := duty.AdvanceGeneration(ctx, pool, lease)
				if err != nil {
					t.Fatal(err)
				}
				held, end := duty.WithFence(ctx, fence)
				t.Cleanup(end)
				return production(t, held, pool, func(other *store.Pool, _ DeliverySettings) error {
					_, err := duty.AdvanceGeneration(ctx, other, lease)
					return err
				})
			},
		},
		{
			name: "the move of a parent's pull request, once its row names its own repository", stored: "1",
			seed: func(t *testing.T, ctx context.Context, pool *store.Pool) deliveryWait {
				left := seedHeadIssue(t, ctx, pool, 71)
				storeForkKeyedRow(t, ctx, pool, 94, parentURL(94), "open", left, time.Now().Add(-48*time.Hour))
				if _, err := pool.Exec(ctx, `
					insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, title, url)
					values ($1, 94, $2, 'legion/work', 'main', 'open', $3, 'branch', 'the work', $4)
				`, parentRepo, fmt.Sprintf("%040x", 94), seedHeadIssue(t, ctx, pool, 72), parentURL(94)); err != nil {
					t.Fatal(err)
				}
				own := attributedHeadRow(94, &left, sourceBranch)
				own.Repo, own.URL = forkRepo, "https://github.com/"+forkRepo+"/pull/94"
				own.PullRepositoryID, own.PullRequestID = testRepositoryID(forkRepo), testPullRequestID(forkRepo, 94)
				return deliveryWait{
					busy: store.IssueOwner(left),
					write: func() (wrote int, err error) {
						moved, err := NewReconcile(pool, nil, events.NewBroker(), NewAttributor()).moveParentRow(ctx,
							parentRowCandidate{repo: forkRepo, number: 94, urlRepo: parentRepo})
						if moved {
							wrote = 1
						}
						return wrote, err
					},
					change: func(other *store.Pool) error { return UpsertPullRequestHead(ctx, other, events.NewBroker(), own) },
					stored: count(t, pool, `select count(*) from pull_request_heads where repo = $1 and number = 94`, forkRepo),
				}
			},
		},
		{
			name: "a repository's default branch, once another pull request merged", stored: "[false true]",
			seed: func(t *testing.T, ctx context.Context, pool *store.Pool) deliveryWait {
				if err := recordRepositoryBranch(ctx, pool, events.NewBroker(), repo, "trunk", time.Now().Add(-time.Hour)); err != nil {
					t.Fatal(err)
				}
				merged := func(number int) (issue string, head PullRequestHead) {
					issue = seedHeadIssue(t, ctx, pool, number)
					head = attributedHeadRow(number, &issue, sourceBranch)
					head.State, head.HeadSHA, head.MergeCommitSHA = "merged", fmt.Sprintf("%040x", number), fmt.Sprintf("%040x", 0xa000+number)
					return issue, head
				}
				busy, before := merged(195)
				if err := UpsertPullRequestHead(ctx, pool, events.NewBroker(), before); err != nil {
					t.Fatal(err)
				}
				issue, meanwhile := merged(196)
				return deliveryWait{
					busy: store.IssueOwner(busy),
					write: func() (int, error) {
						return 0, recordRepositoryBranch(ctx, pool, events.NewBroker(), repo, "main", time.Now())
					},
					change: func(other *store.Pool) error { return UpsertPullRequestHead(ctx, other, events.NewBroker(), meanwhile) },
					stored: func() any {
						var protected []bool
						for _, finalized := range finalizedPayloads(t, ctx, pool, issue) {
							protected = append(protected, finalized.Protected)
						}
						return protected
					},
				}
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			wait := test.seed(t, t.Context(), database.Pool)
			got := storetest.AnswerAfterWait(t, database, func(ctx context.Context, tx pgx.Tx) error {
				return store.LockOwner(ctx, tx, wait.busy)
			}, func() deliveryAnswer {
				wrote, err := wait.write()
				return deliveryAnswer{wrote, err}
			}, func(other *store.Store) error { return wait.change(other.Pool) })
			if stored := fmt.Sprint(wait.stored()); got.wrote != test.wrote || !errors.Is(got.err, test.refused) || stored != test.stored {
				t.Errorf("the write that waited answered %d and %v, and %s is stored; want %d, %v and %s",
					got.wrote, got.err, stored, test.wrote, test.refused, test.stored)
			}
		})
	}
}
