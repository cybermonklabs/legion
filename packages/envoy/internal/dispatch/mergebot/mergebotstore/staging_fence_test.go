package mergebotstore_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

const fencedRepo = "acme/widgets"

func stagingLeaseHolder(t *testing.T, p *store.Pool) context.Context {
	t.Helper()
	fence, err := duty.AdvanceGeneration(t.Context(), p, mergebot.StagingLeasePrefix+fencedRepo)
	if err != nil {
		t.Fatal(err)
	}
	ctx, end := duty.WithFence(t.Context(), fence)
	t.Cleanup(end)
	return ctx
}

func stagingStepRows(t *testing.T, p *store.Pool) string {
	t.Helper()
	var rows string
	if err := p.QueryRow(t.Context(), `select jsonb_build_object(
		'stagings',(select jsonb_agg(to_jsonb(s) order by s.id) from merge_bot_stagings s),
		'pushes',(select jsonb_agg(to_jsonb(x) order by x.staging,x.n) from merge_bot_staging_pushes x),
		'journal',(select jsonb_agg(to_jsonb(j) order by j.id) from merge_bot_build_journal j),
		'causes',(select jsonb_agg(to_jsonb(c) order by c.run,c.attempt) from merge_bot_run_causes c),
		'marks',(select jsonb_agg(to_jsonb(m) order by m.repo,m.kind) from merge_bot_marks m))::text`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

func holdStagingLease(t *testing.T, p *store.Pool) {
	t.Helper()
	conn, err := p.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = conn.Conn().Close(ctx)
		conn.Release()
	})
	if held, err := advisorystore.LockDutyLease(mergebot.StagingLeasePrefix+fencedRepo).Try(t.Context(), conn); err != nil || !held {
		t.Fatalf("hold the staging lease: held %t, %v", held, err)
	}
}

func stagingClaimAt(t *testing.T, p *store.Pool, at string) {
	t.Helper()
	if _, err := p.Exec(t.Context(), `insert into merge_bot_marks(repo,kind,claimed_at) values($1,'staging',$2::timestamptz)
		on conflict(repo,kind) do update set claimed_at=excluded.claimed_at`, fencedRepo, at); err != nil {
		t.Fatal(err)
	}
}

func anyStaging(t *testing.T, mode string, members ...int) mergebot.Staging {
	t.Helper()
	g := mergebot.Staging{Repo: fencedRepo, ID: newID(t), Group: newID(t), BaseSHA: "base", StartedMode: mode}
	for _, n := range members {
		g.Members = append(g.Members, mergebot.Member{Number: n, Head: fmt.Sprintf("head-%d", n)})
	}
	return g
}

func refused(ok bool, err error, what string) error {
	if err == nil && !ok {
		return errors.New(what)
	}
	return err
}

func splitStaging(t *testing.T) (*mergebotstore.Store, *store.Pool, mergebot.Staging) {
	t.Helper()
	s, p := openStore(t)
	g := anyStaging(t, mergebot.ModeStage, 7, 8, 9)
	if ok, err := s.StartStaging(t.Context(), g, nil); !ok || err != nil {
		t.Fatalf("StartStaging = %v, %v", ok, err)
	}
	if ok, err := s.EndStaging(t.Context(), g.Repo, g.ID, 0, 0, mergebot.StagingSplits, nil, [][]int{{7, 8}, {9}}, mergebot.ModeStage); !ok || err != nil {
		t.Fatalf("EndStaging = %v, %v", ok, err)
	}
	return s, p, g
}

// TestAStagingStepWriteOfAFormerLeaseHolderIsRefused: a staging step writes under the generation of
// its repository's staging lease (duty.ExclusiveFenced). Once a later holder advanced it, each
// write of the step that took the earlier one answers duty.ErrFenced and changes nothing, and the
// same write of the later holder goes through.
func TestAStagingStepWriteOfAFormerLeaseHolderIsRefused(t *testing.T) {
	t.Parallel()
	failed := mergebot.BuildEvent{Kind: mergebot.BuildResult, Push: 1, Result: "failed"}
	for _, tc := range []struct {
		write   string
		fixture func(*testing.T) (*mergebotstore.Store, *store.Pool, mergebot.Staging)
		call    func(context.Context, *mergebotstore.Store, mergebot.Staging) error
	}{
		{write: "StartStaging", fixture: func(t *testing.T) (*mergebotstore.Store, *store.Pool, mergebot.Staging) {
			s, p := openStore(t)
			return s, p, anyStaging(t, mergebot.ModeStage, 1, 2)
		}, call: func(ctx context.Context, s *mergebotstore.Store, g mergebot.Staging) error {
			ok, err := s.StartStaging(ctx, g, nil)
			return refused(ok, err, "the staging did not start")
		}},
		{write: "RecordStagingBuild", fixture: stagingFixture, call: func(ctx context.Context, s *mergebotstore.Store, g mergebot.Staging) error {
			ok, err := s.RecordStagingBuild(ctx, g.Repo, g.ID, "sha", "tree", []string{"c1", "sha"})
			return refused(ok, err, "the build was not recorded")
		}},
		{write: "IntendPush", fixture: builtStaging, call: func(ctx context.Context, s *mergebotstore.Store, g mergebot.Staging) error {
			ok, err := s.IntendPush(ctx, g.Repo, g.ID, 0, 0, mergebot.StagingPush{N: 1, Ref: "automation/merge-bot/" + g.ID.String() + "/1", Reason: mergebot.PushFirst})
			return refused(ok, err, "the push was not intended")
		}},
		{write: "EndStaging", fixture: pushStaging, call: func(ctx context.Context, s *mergebotstore.Store, g mergebot.Staging) error {
			ok, err := s.EndStaging(ctx, g.Repo, g.ID, 1, 101, mergebot.StagingPassed, nil, nil, mergebot.ModeLand)
			return refused(ok, err, "the staging did not end")
		}},
		{write: "AppendBuildEvent", fixture: pushStaging, call: func(ctx context.Context, s *mergebotstore.Store, g mergebot.Staging) error {
			e := failed
			e.Repo, e.Staging = g.Repo, g.ID
			return s.AppendBuildEvent(ctx, e)
		}},
		{write: "AppendBuildEvent of a Job's start", fixture: pushStaging, call: func(ctx context.Context, s *mergebotstore.Store, g mergebot.Staging) error {
			return s.AppendBuildEvent(ctx, mergebot.BuildEvent{Kind: mergebot.BuildJobAdmitted, Repo: g.Repo, Staging: g.ID, Push: 1, Job: "a-job"})
		}},
		{write: "AppendBuildEvent of a Job's intent", fixture: pushStaging, call: func(ctx context.Context, s *mergebotstore.Store, g mergebot.Staging) error {
			return s.AppendBuildEvent(ctx, mergebot.BuildEvent{Kind: mergebot.BuildJobIntent, Repo: g.Repo, Staging: g.ID, Push: 1, Job: "a-job",
				Role: mergebot.BuildRolePlan, Token: "a-token"})
		}},
		{write: "ObserveUnendedTest", fixture: pushStaging, call: func(ctx context.Context, s *mergebotstore.Store, g mergebot.Staging) error {
			ok, err := s.ObserveUnendedTest(ctx, g.Repo, g.ID, 1, 101, "a-work", mergebot.PushRunsAgain, nil)
			return refused(ok, err, "the lost work was not stored")
		}},
		{write: "RecordBuildRead", fixture: pushStaging, call: func(ctx context.Context, s *mergebotstore.Store, g mergebot.Staging) error {
			return s.RecordBuildRead(ctx, g.Repo, g.ID, 1)
		}},
		{write: "RecordBuildResult", fixture: pushStaging, call: func(ctx context.Context, s *mergebotstore.Store, g mergebot.Staging) error {
			e := failed
			e.Repo, e.Staging = g.Repo, g.ID
			ok, err := s.RecordBuildResult(ctx, e)
			return refused(ok, err, "the result was not recorded")
		}},
		{write: "RecordBuildCause", fixture: func(t *testing.T) (*mergebotstore.Store, *store.Pool, mergebot.Staging) {
			s, p, g := pushStaging(t)
			e := failed
			e.Repo, e.Staging = g.Repo, g.ID
			if err := s.AppendBuildEvent(t.Context(), e); err != nil {
				t.Fatal(err)
			}
			return s, p, g
		}, call: func(ctx context.Context, s *mergebotstore.Store, g mergebot.Staging) error {
			_, err := s.RecordBuildCause(ctx, mergebot.BuildEvent{Repo: g.Repo, Staging: g.ID, Push: 1, Cause: &mergebot.Cause{Unknown: "the step's cause"}})
			return err
		}},
		{write: "RecordRunCause", fixture: pushStaging, call: func(ctx context.Context, s *mergebotstore.Store, g mergebot.Staging) error {
			ok, err := s.RecordRunCause(ctx, mergebot.RunCause{Repo: g.Repo, Run: 101, Attempt: 1, GroupSHA: "sha", At: day, Verdict: "unknown"})
			return refused(ok, err, "the run's cause was not recorded")
		}},
		{write: "RecordStagingRefsDeleted", fixture: func(t *testing.T) (*mergebotstore.Store, *store.Pool, mergebot.Staging) {
			s, p, g := pushStaging(t)
			if ok, err := s.EndStaging(t.Context(), g.Repo, g.ID, 1, 101, mergebot.StagingPassed, nil, nil, mergebot.ModeLand); !ok || err != nil {
				t.Fatalf("EndStaging = %v, %v", ok, err)
			}
			if _, err := p.Exec(t.Context(), `update merge_bot_stagings set ended_at=now() where id=$1`, g.ID); err != nil {
				t.Fatal(err)
			}
			return s, p, g
		}, call: func(ctx context.Context, s *mergebotstore.Store, g mergebot.Staging) error {
			return s.RecordStagingRefsDeleted(ctx, g.Repo, g.ID)
		}},
		{write: "SettleStageEraHalves", fixture: splitStaging, call: func(ctx context.Context, s *mergebotstore.Store, g mergebot.Staging) error {
			return s.SettleStageEraHalves(ctx, g.Repo)
		}},
		{write: "ConsumeStagingHalf", fixture: splitStaging, call: func(ctx context.Context, s *mergebotstore.Store, g mergebot.Staging) error {
			ok, err := s.ConsumeStagingHalf(ctx, g.Repo, g.ID, []int{9}, nil)
			return refused(ok, err, "the half was not consumed")
		}},
		{write: "RetireStagingHalf", fixture: splitStaging, call: func(ctx context.Context, s *mergebotstore.Store, g mergebot.Staging) error {
			ok, err := s.RetireStagingHalf(ctx, g.Repo, g.ID, []int{9}, []mergebot.StagingPullFact{{Number: 9, Known: true, State: mergebot.PullRequestState{Closed: true}}})
			return refused(ok, err, "the half was not retired")
		}},
		{write: "NextHalf", fixture: func(t *testing.T) (*mergebotstore.Store, *store.Pool, mergebot.Staging) {
			s, p := openStore(t)
			record(t, s, group(t, p, fencedRepo, day))
			return s, p, mergebot.Staging{Repo: fencedRepo}
		}, call: func(ctx context.Context, s *mergebotstore.Store, g mergebot.Staging) error {
			_, _, _, err := s.NextHalf(ctx, g.Repo, nil)
			return err
		}},
		{write: "KeepStagingClaim", fixture: func(t *testing.T) (*mergebotstore.Store, *store.Pool, mergebot.Staging) {
			s, p := openStore(t)
			holdStagingLease(t, p)
			stagingClaimAt(t, p, "2026-12-31T10:00:00Z")
			return s, p, mergebot.Staging{Repo: fencedRepo}
		}, call: func(ctx context.Context, s *mergebotstore.Store, g mergebot.Staging) error {
			_, kept, err := s.KeepStagingClaim(ctx, g.Repo, time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC), time.Hour, time.Minute)
			return refused(kept, err, "the claim was not kept")
		}},
		{write: "ClaimStagingStep", fixture: func(t *testing.T) (*mergebotstore.Store, *store.Pool, mergebot.Staging) {
			s, p := openStore(t)
			stagingClaimAt(t, p, "2026-12-31T10:00:00Z")
			return s, p, mergebot.Staging{Repo: fencedRepo}
		}, call: func(ctx context.Context, s *mergebotstore.Store, g mergebot.Staging) error {
			_, claimed, err := s.ClaimStagingStep(ctx, g.Repo, time.Hour)
			return refused(claimed, err, "the claim was not taken")
		}},
		{write: "ReturnStagingClaim", fixture: func(t *testing.T) (*mergebotstore.Store, *store.Pool, mergebot.Staging) {
			s, p := openStore(t)
			stagingClaimAt(t, p, "2026-12-31T10:00:00Z")
			return s, p, mergebot.Staging{Repo: fencedRepo}
		}, call: func(ctx context.Context, s *mergebotstore.Store, g mergebot.Staging) error {
			return s.ReturnStagingClaim(ctx, g.Repo, time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC), time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC))
		}},
	} {
		t.Run(tc.write, func(t *testing.T) {
			t.Parallel()
			s, p, g := tc.fixture(t)
			former, holder := stagingLeaseHolder(t, p), stagingLeaseHolder(t, p)
			before := stagingStepRows(t, p)
			if err := tc.call(former, s, g); !errors.Is(err, duty.ErrFenced) {
				t.Errorf("the former holder's write answered %v, want %v", err, duty.ErrFenced)
			}
			if !errors.Is(context.Cause(former), duty.ErrFenced) {
				t.Errorf("the former holder's context ended with %v, want %v", context.Cause(former), duty.ErrFenced)
			}
			if after := stagingStepRows(t, p); after != before {
				t.Errorf("the former holder's write changed the staging step's rows:\n%s\nto\n%s", before, after)
			}
			if err := tc.call(holder, s, g); err != nil {
				t.Errorf("the lease's holder: %v", err)
			}
			if stagingStepRows(t, p) == before {
				t.Error("control: the same write of the lease's holder changed nothing")
			}
		})
	}
}

// TestAKeepOfTheStagingClaimKeepsOnlyTheStepsOwnClaim: while a session holds the staging lease, a
// keep of the claim moves it only where it still holds the step's own time. Where another process
// took the claim, the keep answers mergebot.ErrStagingClaimTaken and leaves that claim as it is.
func TestAKeepOfTheStagingClaimKeepsOnlyTheStepsOwnClaim(t *testing.T) {
	t.Parallel()
	s, p := openStore(t)
	holdStagingLease(t, p)
	own := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	claim := func() time.Time {
		t.Helper()
		var at time.Time
		if err := p.QueryRow(t.Context(), `select claimed_at from merge_bot_marks where repo=$1 and kind='staging'`, fencedRepo).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	stagingClaimAt(t, p, "2026-12-31T10:00:05Z")
	if at, kept, err := s.KeepStagingClaim(t.Context(), fencedRepo, own, time.Hour, time.Minute); kept || !errors.Is(err, mergebot.ErrStagingClaimTaken) {
		t.Errorf("a keep of the claim at %s, after another process took it, answered %s, %t, %v; want %v", own, at, kept, err, mergebot.ErrStagingClaimTaken)
	}
	if at, other := claim(), own.Add(5*time.Second); !at.Equal(other) {
		t.Errorf("the keep moved the other process's claim from %s to %s", other, at)
	}
	stagingClaimAt(t, p, "2026-12-31T10:00:00Z")
	if at, kept, err := s.KeepStagingClaim(t.Context(), fencedRepo, own, time.Hour, time.Minute); !kept || err != nil || !at.After(own) || !claim().Equal(at) {
		t.Errorf("control: a keep of the step's own claim at %s answered %s, %t, %v, and the claim is at %s; want it kept and moved on", own, at, kept, err, claim())
	}
}

// TestALandingWriteInsideAFormerStagingStepIsRefused: a landing writes under the merge window's
// lease inside a staging step, and so under both generations. Once a later step advanced the
// staging lease's generation, a landing write of the earlier step answers duty.ErrFenced, though
// the merge window's generation stands, and the earlier step's context ends.
func TestALandingWriteInsideAFormerStagingStepIsRefused(t *testing.T) {
	t.Parallel()
	s, p, g := passedStaging(t)
	inside := func() context.Context {
		t.Helper()
		window, err := duty.AdvanceGeneration(t.Context(), p, "merge-window")
		if err != nil {
			t.Fatal(err)
		}
		ctx, end := duty.WithFence(stagingLeaseHolder(t, p), window)
		t.Cleanup(end)
		return ctx
	}
	former := inside()
	stagingLeaseHolder(t, p)
	before := landingRows(t, p)
	if _, err := s.IntendMerge(former, g.Repo, g.ID, g.Members[:1], "main-1"); !errors.Is(err, duty.ErrFenced) {
		t.Errorf("a landing write inside the former staging step answered %v, want %v", err, duty.ErrFenced)
	}
	if !errors.Is(context.Cause(former), duty.ErrFenced) {
		t.Errorf("the former staging step's context ended with %v, want %v", context.Cause(former), duty.ErrFenced)
	}
	if after := landingRows(t, p); after != before {
		t.Errorf("the refused landing write changed the landing's rows:\n%s\nto\n%s", before, after)
	}
	if _, err := s.IntendMerge(inside(), g.Repo, g.ID, g.Members[:1], "main-1"); err != nil {
		t.Errorf("control: a landing write inside the current staging step: %v", err)
	}
	if landingRows(t, p) == before {
		t.Error("control: the landing write inside the current staging step changed nothing")
	}
}
