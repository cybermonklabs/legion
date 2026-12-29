package delivery

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	busyHeads  = 8
	otherHeads = 3
)

func headOf(number int, issue string) PullRequestHead {
	read := time.Now()
	head := PullRequestHead{
		Repo: deliveryRepo, Number: number, HeadSHA: fmt.Sprintf("%040x", number), HeadRef: "legion/work", BaseRef: "main", State: "open",
		AttributionSource: "none", AttributionComplete: true, Title: "the work",
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", deliveryRepo, number), CheckedAt: &read,
	}
	if issue != "" {
		head.IssueKey, head.AttributionSource, head.AttributionReason = &issue, "branch", "the head branch legion/work"
	}
	return head
}

func pullsFrom(first, count int) []int {
	numbers := make([]int, count)
	for index := range numbers {
		numbers[index] = first + index
	}
	return numbers
}

func eachPull(numbers []int, write func(ctx context.Context, number int) error) []func(ctx context.Context) error {
	writes := make([]func(ctx context.Context) error, len(numbers))
	for index, number := range numbers {
		writes[index] = func(ctx context.Context) error { return write(ctx, number) }
	}
	return writes
}

func TestTheOtherWritersOfAHeadWaitForItWithNoConnection(t *testing.T) {
	t.Parallel()
	urls := func(numbers []int) []string {
		urls := make([]string, len(numbers))
		for index, number := range numbers {
			urls[index] = fmt.Sprintf("https://github.com/%s/pull/%d", deliveryRepo, number)
		}
		return urls
	}
	for _, place := range []struct {
		name       string
		seedsHeads bool
		seed       func(t *testing.T, pool *store.Pool, numbers []int)
		write      func(t *testing.T, pool *store.Pool, numbers []int) []func(ctx context.Context) error
		stored     string
		want       func(sameHeads bool, numbers int) int
	}{
		{
			name: "the mark of a new link", seedsHeads: true,
			write: func(_ *testing.T, pool *store.Pool, numbers []int) []func(ctx context.Context) error {
				return eachPull(numbers, func(ctx context.Context, number int) error {
					return NewAttributor().LeaveLinkedHeadsUnread(ctx, pool, urls([]int{number}))
				})
			},
			stored: `select count(*) from pull_request_heads where number = any($1) and checked_at is null`,
			want:   func(_ bool, numbers int) int { return numbers },
		},
		{
			name: "a completed pull request",
			write: func(_ *testing.T, pool *store.Pool, numbers []int) []func(ctx context.Context) error {
				merged := time.Now()
				return eachPull(numbers, func(ctx context.Context, number int) error {
					stored, err := NewAttributor().storeCompletedPullRequest(ctx, pool, DeliveryPullRequest{
						Repo: deliveryRepo, Number: number, Title: "feat: a widget", URL: urls([]int{number})[0],
						Author: "octocat", CreatedAt: &merged, MergedAt: &merged, Attribution: &AttributionInputs{},
					}, nil)
					if err == nil && !stored {
						err = errors.New("the completed pull request is not stored")
					}
					return err
				})
			},
			stored: `select count(*) from delivery_pull_requests where number = any($1)`,
			want:   func(_ bool, numbers int) int { return numbers },
		},
		{
			name: "the parking of the link reads",
			seed: func(t *testing.T, pool *store.Pool, numbers []int) {
				storeLinks(t, t.Context(), pool, storetest.SeedIssues(t, pool, "LINK", deliveryRepo, 1)[0], urls(numbers))
			},
			write: func(t *testing.T, pool *store.Pool, _ []int) []func(ctx context.Context) error {
				r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
				r.pool = pool
				return []func(ctx context.Context) error{func(ctx context.Context) error { return r.parkLinkReads(ctx, parkingTestRepo(t)) }}
			},
			stored: `select count(*) from pull_request_link_reads where number = any($1) and due_at = 'infinity'`,
			want: func(sameHeads bool, numbers int) int {
				if sameHeads {
					return 0
				}
				return numbers
			},
		},
	} {
		for _, same := range []bool{true, false} {
			name, numbers := place.name+" of the same pull requests", pullsFrom(1, busyHeads)
			if !same {
				name, numbers = place.name+" of others that another process has", pullsFrom(101, otherHeads)
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				ctx, database := t.Context(), storetest.Open(t)
				issues := storetest.SeedIssues(t, database.Pool, "BUSY", deliveryRepo, busyHeads)
				if place.seed != nil {
					place.seed(t, database.Pool, numbers)
				}
				if place.seedsHeads && !same {
					for _, number := range numbers {
						if err := UpsertPullRequestHead(ctx, database.Pool, nil, headOf(number, "")); err != nil {
							t.Fatal(err)
						}
					}
				}
				storetest.RequireWaitBesideFullPlaces(t, database, func(ctx context.Context, tx pgx.Tx) error {
					if !same {
						held := make([]int64, len(numbers))
						for index, number := range numbers {
							held[index] = int64(number)
						}
						if err := refs.LockPullRequestHeads(ctx, tx, deliveryRepo, held); err != nil {
							return err
						}
					}
					owners := make([]store.Owner, len(issues))
					for index, issue := range issues {
						owners[index] = store.IssueOwner(issue)
					}
					return store.LockOwners(ctx, tx, owners...)
				}, func(pool *store.Pool) []func(ctx context.Context) error {
					return eachPull(pullsFrom(1, busyHeads), func(ctx context.Context, number int) error {
						return UpsertPullRequestHead(ctx, pool, events.NewBroker(), headOf(number, issues[number-1]))
					})
				}, func(pool *store.Pool) []func(ctx context.Context) error { return place.write(t, pool, numbers) })
				var stored int
				if err := database.Pool.QueryRow(ctx, place.stored, numbers).Scan(&stored); err != nil {
					t.Fatal(err)
				}
				if want := place.want(same, len(numbers)); stored != want {
					t.Errorf("%s: %d rows are as it leaves them, want %d", place.name, stored, want)
				}
			})
		}
	}
}
