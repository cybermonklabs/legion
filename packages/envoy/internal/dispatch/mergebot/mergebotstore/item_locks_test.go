package mergebotstore_test

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func splitStaging(t *testing.T, halves [][]int, members ...mergebot.Member) (*mergebotstore.Store, *store.Pool, mergebot.Staging) {
	t.Helper()
	s, p := openStore(t)
	g := mergebot.Staging{Repo: "acme/widgets", ID: newID(t), Group: newID(t), BaseSHA: "base", Members: members, StartedMode: mergebot.ModeLand}
	if ok, err := s.StartStaging(t.Context(), g, nil); !ok || err != nil {
		t.Fatalf("StartStaging = %v, %v", ok, err)
	}
	if ok, err := s.EndStaging(t.Context(), g.Repo, g.ID, 0, 0, mergebot.StagingSplits, nil, halves, mergebot.ModeLand); !ok || err != nil {
		t.Fatalf("EndStaging = %v, %v", ok, err)
	}
	return s, p, g
}

func landed(ok bool, err error) error {
	if err == nil && !ok {
		return errors.New("the write changed nothing")
	}
	return err
}

// TestAWriteOfTheMergeBotLocksItsPullRequestsFirst: each write of the merge bot that holds a staging or a merge, and
// then stores a row about pull request 1, waits for that pull request's item before it holds either. The item's own
// writer goes from the item to those rows. A write that stores rows about two pull requests locks both in one order.
func TestAWriteOfTheMergeBotLocksItsPullRequestsFirst(t *testing.T) {
	t.Parallel()
	const (
		staging = `select 1 from merge_bot_stagings where repo = 'acme/widgets' for update`
		merge   = `select 1 from merge_bot_merges where repo = 'acme/widgets' for update`
		second  = `select 1 from pull_request_items where repo = 'acme/widgets' and number = 2 for update`
	)
	one, two, three := mergebot.Member{Number: 1, Head: "head-1"}, mergebot.Member{Number: 2, Head: "head-2"}, mergebot.Member{Number: 3, Head: "head-3"}
	layers := []mergebot.MergeLayer{{Number: 1, Head: "head-1", Commit: "squash-1"}}
	type write func(ctx context.Context) error
	intended := func(t *testing.T) (*mergebotstore.Store, *store.Pool, mergebot.Staging, int64) {
		s, p, g := passedStaging(t)
		id, err := s.IntendMerge(t.Context(), g.Repo, g.ID, g.Members[:1], "main-1")
		if err != nil {
			t.Fatal(err)
		}
		return s, p, g, id
	}
	for name, tc := range map[string]struct {
		wants      string
		storedOnly bool
		prepare    func(t *testing.T) (*store.Pool, write)
	}{
		"a staging's build": {wants: staging, prepare: func(t *testing.T) (*store.Pool, write) {
			s, p, g := stagingFixture(t)
			return p, func(ctx context.Context) error {
				return landed(s.RecordStagingBuild(ctx, g.Repo, g.ID, "sha", "tree", []string{"c1", "sha"}))
			}
		}},
		"a staging's push": {wants: staging, prepare: func(t *testing.T) (*store.Pool, write) {
			s, p, g := builtStaging(t)
			return p, func(ctx context.Context) error {
				return landed(s.IntendPush(ctx, g.Repo, g.ID, 0, 0, mergebot.StagingPush{N: 1, Ref: "automation/merge-bot/" + g.ID.String() + "/1", Reason: mergebot.PushFirst}))
			}
		}},
		"a staging's end": {wants: staging, prepare: func(t *testing.T) (*store.Pool, write) {
			s, p, g := pushStaging(t)
			return p, func(ctx context.Context) error {
				left := []mergebot.StagingLeft{{Number: 1, Head: "head-1", Reason: mergebot.LeftUnknown}}
				return landed(s.EndStaging(ctx, g.Repo, g.ID, 1, 101, mergebot.StagingLeaves, left, nil, mergebot.ModeLand))
			}
		}},
		"a dropped half": {wants: staging, prepare: func(t *testing.T) (*store.Pool, write) {
			s, p, g := splitStaging(t, [][]int{{1}, {2}}, one, two)
			return p, func(ctx context.Context) error {
				return landed(s.ConsumeStagingHalf(ctx, g.Repo, g.ID, []int{1}, []mergebot.StagingDrop{{Member: one, Cause: mergebot.LeftNotReady, Named: []int{}}}))
			}
		}},
		"a retired half": {wants: staging, prepare: func(t *testing.T) (*store.Pool, write) {
			s, p, g := splitStaging(t, [][]int{{1}, {2}}, one, two)
			fact := mergebot.StagingPullFact{Number: 1, Known: true, State: mergebot.PullRequestState{Head: "head-1", Closed: true}}
			return p, func(ctx context.Context) error {
				return landed(s.RetireStagingHalf(ctx, g.Repo, g.ID, []int{1}, []mergebot.StagingPullFact{fact}))
			}
		}},
		"the staging of a half that drops one": {wants: staging, prepare: func(t *testing.T) (*store.Pool, write) {
			s, p, g := splitStaging(t, [][]int{{1, 2}, {3}}, one, two, three)
			next := mergebot.Staging{Repo: g.Repo, ID: newID(t), Group: g.Group, HalfOf: g.ID, BaseSHA: "base-2", Members: []mergebot.Member{two}, StartedMode: mergebot.ModeLand}
			return p, func(ctx context.Context) error {
				return landed(s.StartStaging(ctx, next, []mergebot.StagingDrop{{Member: one, Cause: mergebot.LeftNotReady, Named: []int{}}}))
			}
		}},
		"a merge intent": {wants: staging, prepare: func(t *testing.T) (*store.Pool, write) {
			s, p, g := passedStaging(t)
			return p, func(ctx context.Context) error {
				_, err := s.IntendMerge(ctx, g.Repo, g.ID, g.Members[:1], "main-1")
				return err
			}
		}},
		"a merge that ends the landing": {wants: staging, prepare: func(t *testing.T) (*store.Pool, write) {
			s, p, g, id := intended(t)
			return p, func(ctx context.Context) error {
				return s.ConfirmMergeAndStop(ctx, g.Repo, g.ID, id, layers, "main moved")
			}
		}},
		"a merge's layers": {wants: merge, prepare: func(t *testing.T) (*store.Pool, write) {
			s, p, _, id := intended(t)
			return p, func(ctx context.Context) error {
				return s.RecordLayerMerges(ctx, id, []mergebot.MergeLayer{{Number: 1, Head: "head-1", ObservedMerged: true}})
			}
		}},
		"two outcomes": {wants: second, storedOnly: true, prepare: func(t *testing.T) (*store.Pool, write) {
			s, p := openStore(t)
			return p, func(ctx context.Context) error {
				return s.RecordOutcomes(ctx, []mergebot.Outcome{
					{Repo: "acme/widgets", Number: 2, Head: "head-2", Kind: mergebot.OutcomeLanded, At: day},
					{Repo: "acme/widgets", Number: 1, Head: "head-1", Kind: mergebot.OutcomeLanded, At: day},
				})
			}
		}},
		"two departures from forks": {wants: second, storedOnly: true, prepare: func(t *testing.T) (*store.Pool, write) {
			s, p := openStore(t)
			g := group(t, p, "acme/widgets", day)
			g.Mode = mergebot.ModeStage
			g.LeftOut = []mergebot.LeftOut{{Number: 2, Head: "head-2", Reason: mergebot.LeftOutFromFork}, {Number: 1, Head: "head-1", Reason: mergebot.LeftOutFromFork}}
			return p, func(ctx context.Context) error { return landed(s.RecordGroup(ctx, g)) }
		}},
	} {
		for _, item := range []string{"stored", "not stored"} {
			if tc.storedOnly && item != "stored" {
				continue
			}
			t.Run(name+", item "+item, func(t *testing.T) {
				t.Parallel()
				p, write := tc.prepare(t)
				if item == "stored" {
					if _, err := p.Exec(t.Context(), `insert into pull_request_items (repo, number) select 'acme/widgets', generate_series(1, 3) on conflict do nothing`); err != nil {
						t.Fatalf("store the items: %v", err)
					}
				}
				storetest.RequireItemLockedFirst(t, p, "acme/widgets", 1, tc.wants, write)
			})
		}
	}
}
