package mergebotstore_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The locks the merge bot's staging and claim writers wait for, written out as SQL rather than read
// from the store, so each test needs none of the code it judges and runs as well against writers
// that wait for those locks inside their transactions.

const holdsRepo = "acme/widgets"

// stagingKeyXact is the repository's staging key, hashtextextended(repo, 0), as a transaction
// takes it.
const stagingKeyXact = `select pg_advisory_xact_lock(hashtextextended('acme/widgets', 0))`

// stagingRow locks staging id's row, as a staging writer does.
func stagingRow(id uuid.UUID) string {
	return fmt.Sprintf(`select 1 from merge_bot_stagings where repo = 'acme/widgets' and id = '%s' for update`, id)
}

// thisBuildsWriter is a transaction of this build's staging writers: it holds the staging key and
// then runs statements, and ends by release (rollback, or commit where it changes what the call
// reads).
func thisBuildsWriter(release string, statements ...string) storetest.InvocationHold {
	return writer(release, append([]string{stagingKeyXact}, statements...)...)
}

// writer is a transaction that runs statements and ends by release.
func writer(release string, statements ...string) storetest.InvocationHold {
	hold := storetest.InvocationRows(statements...)
	hold.Release = release
	return hold
}

// The holdings of a site: a writer of this build, which holds the staging key or the claim key
// before its rows, a writer of an earlier build, which holds its rows alone, the head locks a
// head write and a head stamp hold, and an earlier build's insert of a split half's departure,
// which it makes without the staging key.
const (
	thisBuild        = "a writer of this build"
	earlierBuild     = "a writer of an earlier build"
	headLinkRead     = "a head write's head link read lock"
	headStamp        = "a head stamp's head row"
	earlierDeparture = "an uncommitted insert of the departure by an earlier build"
)

// departureInsert is an earlier build's insert of member's departure from staging, not yet
// committed: the key a half's drop inserts.
func departureInsert(staging uuid.UUID, member mergebot.Member) storetest.InvocationHold {
	return writer("rollback", fmt.Sprintf(`insert into merge_bot_staging_left (repo, staging, number, head, issue_key, reason, run, test)
		values ('acme/widgets', '%s', %d, '%s', '', 'not_ready', 0, '')`, staging, member.Number, member.Head))
}

// requireDeparted fails t unless member departed from staging as a half's drop.
func requireDeparted(t *testing.T, p *store.Pool, staging uuid.UUID, member mergebot.Member) {
	t.Helper()
	requireCount(t, p, "the half's drop", `select count(*) from merge_bot_staging_left where staging = $1 and number = $2 and head = $3 and reason = 'not_ready'`, staging, member.Number, member.Head)
}

// holdSite is one moved wait of the merge bot's store: the tables its protected writes write, the
// holdings against it, and its setup, which answers the lock each holding holds, the call, which
// runs on the store it is handed, and what the call's write left, read once it answered.
type holdSite struct {
	name     string
	tables   []string
	holdings []string
	setup    func(t *testing.T, s *mergebotstore.Store, p *store.Pool) holdRun
}

type holdRun struct {
	holds map[string]storetest.InvocationHold
	call  func(ctx context.Context, s *mergebotstore.Store) error
	wrote func(t *testing.T)
}

// splitStaging records a group and a split of its first two members, and answers the split and its
// first half.
func splitStaging(t *testing.T, s *mergebotstore.Store, p *store.Pool) (mergebot.Staging, []int) {
	t.Helper()
	g := group(t, p, holdsRepo, day)
	record(t, s, g)
	parent := mergebot.Staging{Repo: g.Repo, ID: newID(t), Group: g.ID, BaseSHA: g.BaseSHA, Members: g.Members[:2]}
	if ok, err := s.StartStaging(t.Context(), parent, nil); err != nil || !ok {
		t.Fatalf("start the split: %t, %v", ok, err)
	}
	half := []int{parent.Members[0].Number}
	if ok, err := s.EndStaging(t.Context(), g.Repo, parent.ID, 0, 0, mergebot.StagingSplits, nil, [][]int{half, {parent.Members[1].Number}}, mergebot.ModeLand); err != nil || !ok {
		t.Fatalf("end the split: %t, %v", ok, err)
	}
	return parent, half
}

// consumed is the halves split has consumed.
func consumed(t *testing.T, p *store.Pool, split uuid.UUID) []int {
	t.Helper()
	var halves []int
	if err := p.QueryRow(context.Background(), `select consumed_halves from merge_bot_stagings where id = $1`, split).Scan(&halves); err != nil {
		t.Fatal(err)
	}
	return halves
}

// requireCount fails t unless query counts one row.
func requireCount(t *testing.T, p *store.Pool, what, query string, args ...any) {
	t.Helper()
	var n int
	if err := p.QueryRow(context.Background(), query, args...).Scan(&n); err != nil || n != 1 {
		t.Fatalf("%s: %d rows, %v; want 1", what, n, err)
	}
}

// answered is err, or a fault naming what where ok is false.
func answered(ok bool, err error, what string) error {
	if err == nil && !ok {
		return fmt.Errorf("%s answered false", what)
	}
	return err
}

var holdSites = []holdSite{
	{
		name:     "start staging",
		tables:   []string{"merge_bot_stagings"},
		holdings: []string{thisBuild, earlierBuild},
		setup: func(t *testing.T, s *mergebotstore.Store, p *store.Pool) holdRun {
			old := mergebot.Staging{Repo: holdsRepo, ID: newID(t), Group: newID(t), BaseSHA: "base", Members: []mergebot.Member{{Number: 1, Head: "head-1"}}}
			if ok, err := s.StartStaging(t.Context(), old, nil); err != nil || !ok {
				t.Fatalf("start the staging in flight: %t, %v", ok, err)
			}
			end := fmt.Sprintf(`update merge_bot_stagings set verdict = 'leaves', ended_at = now(), ended_mode = 'land' where repo = 'acme/widgets' and id = '%s'`, old.ID)
			next := mergebot.Staging{Repo: holdsRepo, ID: newID(t), Group: newID(t), BaseSHA: "base", Members: []mergebot.Member{{Number: 2, Head: "head-2"}}}
			return holdRun{
				holds: map[string]storetest.InvocationHold{
					thisBuild:    thisBuildsWriter("commit", end),
					earlierBuild: writer("commit", end),
				},
				call: func(ctx context.Context, s *mergebotstore.Store) error {
					ok, err := s.StartStaging(ctx, next, nil)
					return answered(ok, err, "the start once the staging in flight ended")
				},
				wrote: func(t *testing.T) {
					requireCount(t, p, "the started staging in flight", `select count(*) from merge_bot_stagings where id = $1 and ended_at is null`, next.ID)
				},
			}
		},
	},
	{
		name:     "staging transition",
		tables:   []string{"merge_bot_staging_pushes"},
		holdings: []string{thisBuild, earlierBuild},
		setup: func(t *testing.T, s *mergebotstore.Store, p *store.Pool) holdRun {
			g := mergebot.Staging{Repo: holdsRepo, ID: newID(t), Group: newID(t), BaseSHA: "base", Members: []mergebot.Member{{Number: 1, Head: "head-1"}}}
			if ok, err := s.StartStaging(t.Context(), g, nil); !ok || err != nil {
				t.Fatalf("StartStaging = %v, %v", ok, err)
			}
			if ok, err := s.RecordStagingBuild(t.Context(), g.Repo, g.ID, "sha", "tree", []string{"c1", "sha"}); !ok || err != nil {
				t.Fatalf("RecordStagingBuild = %v, %v", ok, err)
			}
			if ok, err := s.IntendPush(t.Context(), g.Repo, g.ID, 0, 0, mergebot.StagingPush{N: 1, Ref: "automation/merge-bot/" + g.ID.String() + "/1", Reason: mergebot.PushFirst}); !ok || err != nil {
				t.Fatalf("IntendPush = %v, %v", ok, err)
			}
			if ok, err := s.MarkPushSent(t.Context(), g.Repo, g.ID, 1); !ok || err != nil {
				t.Fatalf("MarkPushSent = %v, %v", ok, err)
			}
			return holdRun{
				holds: map[string]storetest.InvocationHold{
					thisBuild:    thisBuildsWriter("rollback", stagingRow(g.ID)),
					earlierBuild: writer("rollback", stagingRow(g.ID)),
				},
				call: func(ctx context.Context, s *mergebotstore.Store) error {
					ok, err := s.RecordStagingRun(ctx, g.Repo, g.ID, 1, 101)
					return answered(ok, err, "the run's record")
				},
				wrote: func(t *testing.T) {
					requireCount(t, p, "the push's run", `select count(*) from merge_bot_staging_pushes where staging = $1 and n = 1 and run = 101`, g.ID)
				},
			}
		},
	},
	{
		name:     "retire a split half",
		tables:   []string{"merge_bot_stagings", "merge_bot_staging_left"},
		holdings: []string{headLinkRead, headStamp, thisBuild, earlierDeparture},
		setup: func(t *testing.T, s *mergebotstore.Store, p *store.Pool) holdRun {
			parent, half := splitStaging(t, s, p)
			var now time.Time
			if err := p.QueryRow(t.Context(), `select now()`).Scan(&now); err != nil {
				t.Fatal(err)
			}
			if err := delivery.UpsertPullRequestHead(t.Context(), p, nil, delivery.PullRequestHead{Repo: holdsRepo, Number: half[0], HeadSHA: "moved-head", HeadRef: "work", BaseRef: "main", State: "open", CheckedAt: &now}); err != nil {
				t.Fatal(err)
			}
			fact, err := s.RecordedStagingPull(t.Context(), holdsRepo, half[0])
			if err != nil {
				t.Fatal(err)
			}
			headRow := fmt.Sprintf(`select 1 from pull_request_heads where repo = 'acme/widgets' and number = %d for no key update`, half[0])
			return holdRun{
				holds: map[string]storetest.InvocationHold{
					headLinkRead:     storetest.InvocationKey(`hashtextextended('pull-request-link-read:' || lower($1) || '#' || $2::bigint::text, 0)`, holdsRepo, int64(half[0])),
					headStamp:        writer("rollback", headRow),
					thisBuild:        thisBuildsWriter("rollback", stagingRow(parent.ID)),
					earlierDeparture: departureInsert(parent.ID, parent.Members[0]),
				},
				call: func(ctx context.Context, s *mergebotstore.Store) error {
					changed, err := s.RetireStagingHalf(ctx, holdsRepo, parent.ID, half, []mergebot.StagingPullFact{fact})
					return answered(changed, err, "the retirement")
				},
				wrote: func(t *testing.T) {
					if got := consumed(t, p, parent.ID); !slices.Equal(got, []int{1}) {
						t.Fatalf("the split consumed %v, want its first half", got)
					}
					requireDeparted(t, p, parent.ID, parent.Members[0])
				},
			}
		},
	},
	{
		name:     "consume a split half",
		tables:   []string{"merge_bot_stagings", "merge_bot_staging_left"},
		holdings: []string{thisBuild, earlierBuild, earlierDeparture},
		setup: func(t *testing.T, s *mergebotstore.Store, p *store.Pool) holdRun {
			parent, half := splitStaging(t, s, p)
			dropped := parent.Members[0]
			return holdRun{
				holds: map[string]storetest.InvocationHold{
					thisBuild:        thisBuildsWriter("rollback", stagingRow(parent.ID)),
					earlierBuild:     writer("rollback", stagingRow(parent.ID)),
					earlierDeparture: departureInsert(parent.ID, dropped),
				},
				call: func(ctx context.Context, s *mergebotstore.Store) error {
					changed, err := s.ConsumeStagingHalf(ctx, holdsRepo, parent.ID, half, []mergebot.StagingDrop{{Member: dropped, Cause: "its head moved"}})
					return answered(changed, err, "the consumption")
				},
				wrote: func(t *testing.T) {
					if got := consumed(t, p, parent.ID); !slices.Equal(got, []int{1}) {
						t.Fatalf("the split consumed %v, want its first half", got)
					}
					requireDeparted(t, p, parent.ID, dropped)
				},
			}
		},
	},
	{
		name:     "record staging refs deleted",
		tables:   []string{"merge_bot_stagings"},
		holdings: []string{thisBuild, earlierBuild},
		setup: func(t *testing.T, s *mergebotstore.Store, p *store.Pool) holdRun {
			parent, _ := splitStaging(t, s, p)
			return holdRun{
				holds: map[string]storetest.InvocationHold{
					thisBuild:    thisBuildsWriter("rollback", stagingRow(parent.ID)),
					earlierBuild: writer("rollback", stagingRow(parent.ID)),
				},
				call: func(ctx context.Context, s *mergebotstore.Store) error {
					return s.RecordStagingRefsDeleted(ctx, holdsRepo, parent.ID)
				},
				wrote: func(t *testing.T) {
					requireCount(t, p, "the staging's refs deleted", `select count(*) from merge_bot_stagings where id = $1 and refs_deleted_at is not null`, parent.ID)
				},
			}
		},
	},
	{
		name:     "intend a merge",
		tables:   []string{"merge_bot_merges"},
		holdings: []string{thisBuild, earlierBuild},
		setup: func(t *testing.T, s *mergebotstore.Store, p *store.Pool) holdRun {
			g := landingInFlight(t, s)
			return holdRun{
				holds: map[string]storetest.InvocationHold{
					thisBuild:    thisBuildsWriter("rollback", stagingRow(g.ID)),
					earlierBuild: writer("rollback", stagingRow(g.ID)),
				},
				call: func(ctx context.Context, s *mergebotstore.Store) error {
					_, err := s.IntendMerge(ctx, holdsRepo, g.ID, g.Members, "main-sha")
					return err
				},
				wrote: func(t *testing.T) {
					requireCount(t, p, "the unit's journal row", `select count(*) from merge_bot_merges where staging = $1 and action = 'merge'`, g.ID)
				},
			}
		},
	},
	mergeRowSite("post a merge's success", func(ctx context.Context, s *mergebotstore.Store, id int64) error {
		return s.PostedSuccess(ctx, id)
	}, `action = 'success_posted'`),
	mergeRowSite("record a stack merge", func(ctx context.Context, s *mergebotstore.Store, id int64) error {
		return s.RecordStackMerge(ctx, id, "request-1")
	}, `stack_request = 'request-1'`),
	mergeRowSite("refuse a merge", func(ctx context.Context, s *mergebotstore.Store, id int64) error {
		return s.RefuseMerge(ctx, id, mergebot.RefusedByGitHub, "GitHub refused the merge")
	}, `refused_reason = 'GitHub refused the merge'`),
	mergeRowSite("confirm a merge", func(ctx context.Context, s *mergebotstore.Store, id int64) error {
		return s.ConfirmMerge(ctx, id, []mergebot.MergeLayer{{Commit: "squash-1"}}, false)
	}, `confirmed_at is not null`),
	mergeRowSite("post a merge's failure", func(ctx context.Context, s *mergebotstore.Store, id int64) error {
		return s.PostedFailure(ctx, id, []mergebot.MergeLayer{{}})
	}, `action = 'failure_posted'`),
	{
		name:     "fail a landing",
		tables:   []string{"merge_bot_stagings"},
		holdings: []string{thisBuild, earlierBuild},
		setup: func(t *testing.T, s *mergebotstore.Store, p *store.Pool) holdRun {
			g := landingInFlight(t, s)
			return holdRun{
				holds: map[string]storetest.InvocationHold{
					thisBuild:    thisBuildsWriter("rollback", stagingRow(g.ID)),
					earlierBuild: writer("rollback", stagingRow(g.ID)),
				},
				call: func(ctx context.Context, s *mergebotstore.Store) error {
					return s.FailLanding(ctx, holdsRepo, g.ID, "the landing stopped")
				},
				wrote: func(t *testing.T) {
					requireCount(t, p, "the failed landing", `select count(*) from merge_bot_stagings where id = $1 and landing_failure = 'the landing stopped' and discarded_at is not null`, g.ID)
				},
			}
		},
	},
	{
		name:     "record a landing departure",
		tables:   []string{"merge_bot_staging_left"},
		holdings: []string{thisBuild, earlierBuild},
		setup: func(t *testing.T, s *mergebotstore.Store, p *store.Pool) holdRun {
			g := landingInFlight(t, s)
			insert := fmt.Sprintf(`insert into merge_bot_staging_left (repo, staging, number, head, issue_key, reason, run, test)
				values ('acme/widgets', '%s', 1, 'head-1', '', 'conflict', 0, '')`, g.ID)
			return holdRun{
				holds: map[string]storetest.InvocationHold{
					thisBuild:    thisBuildsWriter("rollback", insert),
					earlierBuild: writer("rollback", insert),
				},
				call: func(ctx context.Context, s *mergebotstore.Store) error {
					return s.RecordLandingDeparture(ctx, mergebot.StagingLeft{Repo: holdsRepo, Staging: g.ID, Number: 1, Head: "head-1", Reason: "conflict"})
				},
				wrote: func(t *testing.T) {
					requireCount(t, p, "the departure", `select count(*) from merge_bot_staging_left where staging = $1 and number = 1`, g.ID)
				},
			}
		},
	},
	{
		name:     "finish a landing",
		tables:   []string{"merge_bot_stagings"},
		holdings: []string{thisBuild, earlierBuild},
		setup: func(t *testing.T, s *mergebotstore.Store, p *store.Pool) holdRun {
			g := landingInFlight(t, s)
			id := intendedMerge(t, s, g)
			if err := s.ConfirmMerge(t.Context(), id, []mergebot.MergeLayer{{Commit: "squash-1"}}, false); err != nil {
				t.Fatalf("confirm the unit: %v", err)
			}
			return holdRun{
				holds: map[string]storetest.InvocationHold{
					thisBuild:    thisBuildsWriter("rollback", stagingRow(g.ID)),
					earlierBuild: writer("rollback", stagingRow(g.ID)),
				},
				call: func(ctx context.Context, s *mergebotstore.Store) error {
					finished, err := s.FinishLanding(ctx, holdsRepo, g.ID)
					return answered(finished, err, "the finish")
				},
				wrote: func(t *testing.T) {
					requireCount(t, p, "the finished landing", `select count(*) from merge_bot_stagings where id = $1 and ended_at is not null`, g.ID)
				},
			}
		},
	},
	{
		name:     "discard a staging",
		tables:   []string{"merge_bot_stagings"},
		holdings: []string{thisBuild, earlierBuild},
		setup: func(t *testing.T, s *mergebotstore.Store, p *store.Pool) holdRun {
			g := mergebot.Staging{Repo: holdsRepo, ID: newID(t), Group: newID(t), BaseSHA: "base", Members: []mergebot.Member{{Number: 1, Head: "head-1"}}}
			if ok, err := s.StartStaging(t.Context(), g, nil); err != nil || !ok {
				t.Fatalf("start the staging: %t, %v", ok, err)
			}
			return holdRun{
				holds: map[string]storetest.InvocationHold{
					thisBuild:    thisBuildsWriter("rollback", stagingRow(g.ID)),
					earlierBuild: writer("rollback", stagingRow(g.ID)),
				},
				call: func(ctx context.Context, s *mergebotstore.Store) error {
					discarded, err := s.DiscardStaging(ctx, holdsRepo, g.ID, "a member left")
					return answered(discarded, err, "the discard")
				},
				wrote: func(t *testing.T) {
					requireCount(t, p, "the discarded staging", `select count(*) from merge_bot_stagings where id = $1 and discarded_at is not null and verdict = 'not_ready'`, g.ID)
				},
			}
		},
	},
	{
		name:     "settle the halves of another mode's splits",
		tables:   []string{"merge_bot_stagings"},
		holdings: []string{thisBuild, earlierBuild},
		setup: func(t *testing.T, s *mergebotstore.Store, p *store.Pool) holdRun {
			parent, _ := splitStaging(t, s, p)
			return holdRun{
				holds: map[string]storetest.InvocationHold{
					thisBuild:    thisBuildsWriter("rollback", stagingRow(parent.ID)),
					earlierBuild: writer("rollback", stagingRow(parent.ID)),
				},
				call: func(ctx context.Context, s *mergebotstore.Store) error {
					return s.SettleStageEraHalves(ctx, holdsRepo)
				},
				wrote: func(t *testing.T) {
					if got := consumed(t, p, parent.ID); !slices.Equal(got, []int{1, 2}) {
						t.Fatalf("the split consumed %v, want both halves", got)
					}
				},
			}
		},
	},
	{
		name:     "claim the staging step",
		tables:   []string{"merge_bot_staging_claims"},
		holdings: []string{thisBuild, earlierBuild},
		setup: func(t *testing.T, s *mergebotstore.Store, p *store.Pool) holdRun {
			return claimRun(t, s, p, "merge_bot_staging_claims", func(ctx context.Context, s *mergebotstore.Store) (bool, error) {
				return s.ClaimStagingStep(ctx, holdsRepo, time.Minute)
			})
		},
	},
}

// claimRun is the claim of table's row (ClaimStagingStep), claimed an hour ago, against another
// pod's renewal of it in flight: one of this build, which holds the claim key first, or one of an
// earlier build.
func claimRun(t *testing.T, s *mergebotstore.Store, p *store.Pool, table string, claim func(context.Context, *mergebotstore.Store) (bool, error)) holdRun {
	t.Helper()
	if claimed, err := claim(t.Context(), s); err != nil || !claimed {
		t.Fatalf("the first claim of %s: %t, %v", table, claimed, err)
	}
	stale := `update ` + table + ` set claimed_at = now() - interval '1 hour' where repo = 'acme/widgets'`
	if _, err := p.Exec(t.Context(), stale); err != nil {
		t.Fatal(err)
	}
	return holdRun{
		holds: map[string]storetest.InvocationHold{
			thisBuild:    writer("rollback", `select pg_advisory_xact_lock(hashtext('`+table+`:' || 'acme/widgets'))`, stale),
			earlierBuild: writer("rollback", stale),
		},
		call: func(ctx context.Context, s *mergebotstore.Store) error {
			claimed, err := claim(ctx, s)
			return answered(claimed, err, "the claim of "+table+" behind a rolled-back renewal")
		},
		wrote: func(t *testing.T) {
			requireCount(t, p, "the renewed claim", `select count(*) from `+table+` where repo = 'acme/widgets' and claimed_at > now() - interval '1 minute'`)
		},
	}
}

// landingInFlight starts a staging in land of one member and ends it passed in land, which keeps
// it in flight as a landing.
func landingInFlight(t *testing.T, s *mergebotstore.Store) mergebot.Staging {
	t.Helper()
	g := mergebot.Staging{Repo: holdsRepo, ID: newID(t), Group: newID(t), BaseSHA: "base",
		Members: []mergebot.Member{{Number: 1, Head: "head-1"}}, StartedMode: mergebot.ModeLand}
	if ok, err := s.StartStaging(t.Context(), g, nil); err != nil || !ok {
		t.Fatalf("start the landing's staging: %t, %v", ok, err)
	}
	if ok, err := s.EndStaging(t.Context(), holdsRepo, g.ID, 0, 0, mergebot.StagingPassed, nil, nil, mergebot.ModeLand); err != nil || !ok {
		t.Fatalf("pass the landing's staging: %t, %v", ok, err)
	}
	return g
}

// intendedMerge journals the merge of g's members and answers its row.
func intendedMerge(t *testing.T, s *mergebotstore.Store, g mergebot.Staging) int64 {
	t.Helper()
	id, err := s.IntendMerge(t.Context(), holdsRepo, g.ID, g.Members, "main-sha")
	if err != nil {
		t.Fatalf("journal the unit's merge: %v", err)
	}
	return id
}

// mergeRowSite is a write of a landing's journal row: an earlier build's writer holds the row,
// and after the call the row holds wrote, a condition on its columns.
func mergeRowSite(name string, call func(ctx context.Context, s *mergebotstore.Store, id int64) error, wrote string) holdSite {
	return holdSite{
		name:     name,
		tables:   []string{"merge_bot_merges"},
		holdings: []string{earlierBuild},
		setup: func(t *testing.T, s *mergebotstore.Store, p *store.Pool) holdRun {
			id := intendedMerge(t, s, landingInFlight(t, s))
			return holdRun{
				holds: map[string]storetest.InvocationHold{
					earlierBuild: writer("rollback", fmt.Sprintf(`select 1 from merge_bot_merges where id = %d for update`, id)),
				},
				call: func(ctx context.Context, s *mergebotstore.Store) error { return call(ctx, s, id) },
				wrote: func(t *testing.T) {
					requireCount(t, p, "the journal row "+name+" wrote", `select count(*) from merge_bot_merges where id = $1 and `+wrote, id)
				},
			}
		},
	}
}

// storeCallApplication names the pool of one call.
const storeCallApplication = "merge-bot-store-call"

// Each staging and claim write of the merge bot's store, beside each lock another writer can hold
// against it for 6 s - a writer of this build, which holds the repository's staging key or claim
// key before its rows, a writer of an earlier build, which holds the rows alone, or a head write's
// lock - waits for that lock before its transaction begins (Verification v27, merge bot sites): from
// before the wait until its write commits, every transaction of the call ends within 5 s, its
// bounded tries included; no transaction that waited is one that wrote; each that wrote began
// after the holder let go; and the write commits.
func TestEveryStagingAndClaimWriteWaitsForItsLockBeforeItsTransaction(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the
	// package's tests beside it could stretch.
	for _, site := range holdSites {
		for _, holding := range site.holdings {
			t.Run(site.name+", "+holding, func(t *testing.T) {
				s, p := openStore(t)
				database := &store.Store{Pool: p}
				storetest.RecordInvocationWrites(t, database, site.tables...)
				run := site.setup(t, s, p)
				named := mergebotstore.New(storetest.InvocationStore(t, database, storeCallApplication).Pool)
				err, invocation := storetest.WitnessInvocation(t, database, storeCallApplication, run.holds[holding],
					func(ctx context.Context) error { return run.call(ctx, named) })
				if err != nil {
					t.Fatalf("the call: %v", err)
				}
				invocation.RequireMovedWait(t)
				run.wrote(t)
			})
		}
	}
}

// Each of those writes whose context ends while it waits behind each lock answers the
// cancellation, leaves no transaction of its own open and no lock held, and the same write once
// the holder let go commits.
func TestEveryStagingAndClaimWriteCancelledInItsWaitLeavesNothing(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the
	// package's tests beside it could stretch.
	for _, site := range holdSites {
		for _, holding := range site.holdings {
			t.Run(site.name+", "+holding, func(t *testing.T) {
				s, p := openStore(t)
				database := &store.Store{Pool: p}
				run := site.setup(t, s, p)
				named := mergebotstore.New(storetest.InvocationStore(t, database, storeCallApplication).Pool)
				storetest.CancelledInvocation(t, database, storeCallApplication, run.holds[holding],
					func(ctx context.Context) error { return run.call(ctx, named) })
				if err := run.call(t.Context(), s); err != nil {
					t.Fatalf("the call once the holder let go: %v", err)
				}
				run.wrote(t)
			})
		}
	}
}
