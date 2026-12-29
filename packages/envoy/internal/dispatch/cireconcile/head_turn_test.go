package cireconcile

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	busyHeads  = 8
	otherHeads = 3
)

func busyHeadOf(number int, issue string) delivery.PullRequestHead {
	read := time.Now()
	head := delivery.PullRequestHead{
		Repo: gitHubRepository, Number: number, HeadSHA: fmt.Sprintf("%040x", number), HeadRef: "legion/work", BaseRef: "main", State: "open",
		AttributionSource: "none", AttributionComplete: true, Title: "the work",
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", gitHubRepository, number), CheckedAt: &read,
	}
	if issue != "" {
		head.IssueKey, head.AttributionSource, head.AttributionReason = &issue, "branch", "the head branch legion/work"
	}
	return head
}

func TestTheRecordsOfAHeadWaitForItWithNoConnection(t *testing.T) {
	t.Parallel()
	for _, same := range []bool{true, false} {
		name, from, count := "the pull requests of the waiting head writes", 1, busyHeads
		if !same {
			name, from, count = "others that another process has", 101, otherHeads
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, database := t.Context(), storetest.Open(t)
			issues := storetest.SeedIssues(t, database.Pool, "BUSY", gitHubRepository, busyHeads)
			numbers := make([]int64, count)
			for index := range numbers {
				numbers[index] = int64(from + index)
				if err := delivery.UpsertPullRequestHead(ctx, database.Pool, nil, busyHeadOf(from+index, "")); err != nil {
					t.Fatal(err)
				}
			}
			var written atomic.Int64
			storetest.RequireWaitBesideFullPlaces(t, database, func(ctx context.Context, tx pgx.Tx) error {
				owners := make([]store.Owner, len(issues))
				for index, issue := range issues {
					owners[index] = store.IssueOwner(issue)
				}
				if err := store.LockOwners(ctx, tx, owners...); err != nil || same {
					return err
				}
				return refs.LockPullRequestHeads(ctx, tx, gitHubRepository, numbers)
			}, func(pool *store.Pool) []func(ctx context.Context) error {
				writes := make([]func(ctx context.Context) error, busyHeads)
				for index := range writes {
					writes[index] = func(ctx context.Context) error {
						return delivery.UpsertPullRequestHead(ctx, pool, events.NewBroker(), busyHeadOf(index+1, issues[index]))
					}
				}
				return writes
			}, func(pool *store.Pool) []func(ctx context.Context) error {
				r := &Reconciler{Pool: pool}
				writes := make([]func(ctx context.Context) error, count)
				for index := range writes {
					head := busyHeadOf(from+index, "")
					writes[index] = func(ctx context.Context) error {
						wrote, err := r.writeUnderHeadLock(ctx, head.Repo, head.Number, head.HeadSHA, func(tx pgx.Tx) (bool, error) {
							return r.stillCurrent(ctx, tx, unreadHead{repo: head.Repo, number: head.Number, sha: head.HeadSHA})
						}, func(context.Context) { written.Add(1) })
						if err == nil && !wrote {
							err = errors.New("the records of a head that did not move are not written")
						}
						return err
					}
				}
				return writes
			})
			if got := written.Load(); got != int64(count) {
				t.Errorf("the records are written %d times, want once for each of %d heads", got, count)
			}
		})
	}
}

func TestAHeadsRecordsMayTakeLongerThanAStepKeepsItsLocks(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.listHead()
	const hold = time.Second
	slow := h.slowSuites(func(ctx context.Context, write int) error {
		if write == 1 {
			testwait.Within(ctx.Done(), hold+hold/5)
		}
		return ctx.Err()
	})
	limits := h.reconciler.Pool.TurnLimits()
	limits.Hold = hold
	h.reconciler.Pool.SetTurnLimitsForTest(limits)

	h.pass()

	h.requireBothSuites()
	if read := h.ciReadSHA(gitHubRepository, 7); read != headSHA {
		t.Errorf("the head whose records took longer is stamped read at %q, want %s", read, headSHA)
	}
	writes := slow.writes
	h.pass()
	if slow.writes != writes {
		t.Errorf("the next pass wrote the head's records again: %d writes, want %d", slow.writes, writes)
	}
}
