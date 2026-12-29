package mergebotstore_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const headTurnsRepo = "acme/widgets"

const (
	busyHeads  = 8
	otherHeads = 3
)

func headOf(number int, issue string) delivery.PullRequestHead {
	read := time.Now()
	head := delivery.PullRequestHead{
		Repo: headTurnsRepo, Number: number, HeadSHA: fmt.Sprintf("%040x", number), HeadRef: "legion/work", BaseRef: "main", State: "open",
		AttributionSource: "none", AttributionComplete: true, Title: "the work",
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", headTurnsRepo, number), CheckedAt: &read,
	}
	if issue != "" {
		head.IssueKey, head.AttributionSource, head.AttributionReason = &issue, "branch", "the head branch legion/work"
	}
	return head
}

func TestTheRetirementOfAStagingHalfWaitsForItsHeadsWithNoConnection(t *testing.T) {
	t.Parallel()
	for _, same := range []bool{true, false} {
		name, from, count := "the pull requests of the waiting head writes", 1, busyHeads
		if !same {
			name, from, count = "others that another process has", 101, otherHeads
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, database := t.Context(), storetest.Open(t)
			s := mergebotstore.New(database.Pool)
			issues := storetest.SeedIssues(t, database.Pool, "BUSY", headTurnsRepo, busyHeads)
			g := group(t, database.Pool, headTurnsRepo, day)
			g.Members = nil
			var half []int
			var numbers []int64
			for index := range count + 1 {
				number := from + index
				g.Members = append(g.Members, mergebot.Member{Number: number, Head: fmt.Sprintf("staged-%d", number)})
				if index < count {
					half, numbers = append(half, number), append(numbers, int64(number))
				}
			}
			record(t, s, g)
			parent := mergebot.Staging{Repo: g.Repo, ID: newID(t), Group: g.ID, BaseSHA: g.BaseSHA, Members: g.Members}
			if ok, err := s.StartStaging(ctx, parent, nil); err != nil || !ok {
				t.Fatal(ok, err)
			}
			if ok, err := s.EndStaging(ctx, g.Repo, parent.ID, 0, 0, mergebot.StagingSplits, nil, [][]int{half, {from + count}}, mergebot.ModeLand); err != nil || !ok {
				t.Fatal(ok, err)
			}
			read := func() []mergebot.StagingPullFact {
				facts := make([]mergebot.StagingPullFact, len(half))
				for index, number := range half {
					fact, err := s.RecordedStagingPull(ctx, g.Repo, number)
					if err != nil {
						t.Fatal(err)
					}
					facts[index] = fact
				}
				return facts
			}
			for _, number := range half {
				if err := delivery.UpsertPullRequestHead(ctx, database.Pool, nil, headOf(number, "")); err != nil {
					t.Fatal(err)
				}
			}
			facts := read()
			var retired bool
			storetest.RequireWaitBesideFullPlaces(t, database, func(ctx context.Context, tx pgx.Tx) error {
				owners := make([]store.Owner, len(issues))
				for index, issue := range issues {
					owners[index] = store.IssueOwner(issue)
				}
				if err := store.LockOwners(ctx, tx, owners...); err != nil || same {
					return err
				}
				return refs.LockPullRequestHeads(ctx, tx, g.Repo, numbers)
			}, func(pool *store.Pool) []func(ctx context.Context) error {
				writes := make([]func(ctx context.Context) error, busyHeads)
				for index := range writes {
					writes[index] = func(ctx context.Context) error {
						return delivery.UpsertPullRequestHead(ctx, pool, events.NewBroker(), headOf(index+1, issues[index]))
					}
				}
				return writes
			}, func(pool *store.Pool) []func(ctx context.Context) error {
				return []func(ctx context.Context) error{func(ctx context.Context) (err error) {
					retired, err = mergebotstore.New(pool).RetireStagingHalf(ctx, g.Repo, parent.ID, half, facts)
					return err
				}}
			})
			if retired == same {
				t.Fatalf("the half is retired=%t, want %t: a head write that went first moved each of its pull requests=%t", retired, !same, same)
			}
			if !same {
				return
			}
			if again, err := s.RetireStagingHalf(ctx, g.Repo, parent.ID, half, read()); err != nil || !again {
				t.Fatal(errors.Join(err, fmt.Errorf("the half, read again, is retired=%t, want true", again)))
			}
		})
	}
}
