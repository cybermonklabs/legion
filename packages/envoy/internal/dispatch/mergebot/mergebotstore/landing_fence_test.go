package mergebotstore_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func passedStaging(t *testing.T) (*mergebotstore.Store, *store.Pool, mergebot.Staging) {
	t.Helper()
	s, p, g := pushStaging(t)
	if ok, err := s.EndStaging(t.Context(), g.Repo, g.ID, 1, 101, mergebot.StagingPassed, nil, nil, mergebot.ModeLand); !ok || err != nil {
		t.Fatalf("EndStaging = %v, %v", ok, err)
	}
	return s, p, g
}

func leaseHolder(t *testing.T, p *store.Pool) context.Context {
	t.Helper()
	fence, err := duty.AdvanceGeneration(t.Context(), p, "merge-window")
	if err != nil {
		t.Fatal(err)
	}
	ctx, end := duty.WithFence(t.Context(), fence)
	t.Cleanup(end)
	return ctx
}

func landingRows(t *testing.T, p *store.Pool) string {
	t.Helper()
	var rows string
	if err := p.QueryRow(t.Context(), `select jsonb_build_object(
		'merges',(select jsonb_agg(to_jsonb(m) order by m.id) from merge_bot_merges m),
		'stagings',(select jsonb_agg(to_jsonb(s)) from merge_bot_stagings s),
		'left',(select jsonb_agg(to_jsonb(l)) from merge_bot_staging_left l))::text`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestALandingWriteOfAFormerLeaseHolderIsRefused(t *testing.T) {
	t.Parallel()
	attempt := time.Date(2026, 12, 29, 4, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		write                                             string
		planned, attempted, merged, landed, posted, build bool
		call                                              func(context.Context, *mergebotstore.Store, mergebot.Staging, int64, []mergebot.MergeLayer) error
	}{
		{write: "IntendMerge", call: func(ctx context.Context, s *mergebotstore.Store, g mergebot.Staging, _ int64, _ []mergebot.MergeLayer) error {
			_, err := s.IntendMerge(ctx, g.Repo, g.ID, g.Members[1:], "main-2")
			return err
		}},
		{write: "PostedSuccess", call: func(ctx context.Context, s *mergebotstore.Store, _ mergebot.Staging, id int64, _ []mergebot.MergeLayer) error {
			return s.PostedSuccess(ctx, id)
		}},
		{write: "MarkStackCall", call: func(ctx context.Context, s *mergebotstore.Store, _ mergebot.Staging, id int64, _ []mergebot.MergeLayer) error {
			return s.MarkStackCall(ctx, id, true)
		}},
		{write: "SetDirectMergePending", posted: true, call: func(ctx context.Context, s *mergebotstore.Store, _ mergebot.Staging, id int64, _ []mergebot.MergeLayer) error {
			return s.SetDirectMergePending(ctx, id)
		}},
		{write: "BindLandingTargetChecks", build: true, call: func(ctx context.Context, s *mergebotstore.Store, g mergebot.Staging, _ int64, _ []mergebot.MergeLayer) error {
			bound, _, err := s.BindLandingTargetChecks(ctx, g, 1, map[int][]mergebot.GroupTargetCheck{1: {{ID: "check-1", Target: "//pkg:core_test", Test: "//pkg:core_test"}}}, true)
			if err == nil && !bound {
				err = errors.New("no staging took the checks")
			}
			return err
		}},
		{write: "PlanFailure", call: func(ctx context.Context, s *mergebotstore.Store, _ mergebot.Staging, id int64, layers []mergebot.MergeLayer) error {
			_, err := s.PlanFailure(ctx, id, layers, "stopped")
			return err
		}},
		{write: "SetFailurePostAttempt", planned: true, call: func(ctx context.Context, s *mergebotstore.Store, _ mergebot.Staging, id int64, _ []mergebot.MergeLayer) error {
			return s.SetFailurePostAttempt(ctx, id, 0, &attempt)
		}},
		{write: "SetFailurePostAttempt, of none", planned: true, attempted: true, call: func(ctx context.Context, s *mergebotstore.Store, _ mergebot.Staging, id int64, _ []mergebot.MergeLayer) error {
			return s.SetFailurePostAttempt(ctx, id, 0, nil)
		}},
		{write: "AcknowledgeFailurePost", planned: true, attempted: true, call: func(ctx context.Context, s *mergebotstore.Store, _ mergebot.Staging, id int64, _ []mergebot.MergeLayer) error {
			return s.AcknowledgeFailurePost(ctx, id, 0, 7)
		}},
		{write: "SkipMergedFailurePost", planned: true, merged: true, call: func(ctx context.Context, s *mergebotstore.Store, _ mergebot.Staging, id int64, _ []mergebot.MergeLayer) error {
			return s.SkipMergedFailurePost(ctx, id, 0)
		}},
		{write: "PostedFailure", call: func(ctx context.Context, s *mergebotstore.Store, _ mergebot.Staging, id int64, layers []mergebot.MergeLayer) error {
			return s.PostedFailure(ctx, id, layers)
		}},
		{write: "FinishLanding", landed: true, call: func(ctx context.Context, s *mergebotstore.Store, g mergebot.Staging, _ int64, _ []mergebot.MergeLayer) error {
			_, err := s.FinishLanding(ctx, g.Repo, g.ID)
			return err
		}},
		{write: "DiscardStaging", call: func(ctx context.Context, s *mergebotstore.Store, g mergebot.Staging, _ int64, _ []mergebot.MergeLayer) error {
			_, err := s.DiscardStaging(ctx, g.Repo, g.ID, "drain")
			return err
		}},
		{write: "FailLanding", call: func(ctx context.Context, s *mergebotstore.Store, g mergebot.Staging, _ int64, _ []mergebot.MergeLayer) error {
			return s.FailLanding(ctx, g.Repo, g.ID, "main moved")
		}},
		{write: "RecordLandingDeparture", call: func(ctx context.Context, s *mergebotstore.Store, g mergebot.Staging, _ int64, _ []mergebot.MergeLayer) error {
			return s.RecordLandingDeparture(ctx, []mergebot.StagingLeft{{Repo: g.Repo, Staging: g.ID, Number: 1, Head: "head-1", Reason: mergebot.LeftNotReady}}...)
		}},
		{write: "JournalDrained", call: func(ctx context.Context, s *mergebotstore.Store, g mergebot.Staging, _ int64, _ []mergebot.MergeLayer) error {
			return s.JournalDrained(ctx, g.Repo, "drain-1")
		}},
	} {
		t.Run(tc.write, func(t *testing.T) {
			t.Parallel()
			s, p, g := passedStaging(t)
			id, err := s.IntendMerge(t.Context(), g.Repo, g.ID, g.Members[:1], "main-1")
			if err != nil {
				t.Fatal(err)
			}
			layers := []mergebot.MergeLayer{{Number: 1, Head: "head-1"}}
			if tc.planned {
				if _, err := s.PlanFailure(t.Context(), id, layers, "stopped"); err != nil {
					t.Fatal(err)
				}
			}
			if tc.attempted {
				at := attempt.Add(-time.Minute)
				if err := s.SetFailurePostAttempt(t.Context(), id, 0, &at); err != nil {
					t.Fatal(err)
				}
			}
			if tc.merged {
				layers[0].ObservedMerged = true
				if err := s.RecordLayerMerges(t.Context(), id, layers); err != nil {
					t.Fatal(err)
				}
			}
			if tc.posted {
				if err := s.PostedSuccess(t.Context(), id); err != nil {
					t.Fatal(err)
				}
			}
			if tc.build {
				if _, err := p.Exec(t.Context(), `with s as (update merge_bot_stagings set tester='build' where repo=$1 and id=$2 returning repo,id)
					update merge_bot_staging_pushes p set ref=replace(p.ref,'automation/merge-bot/','automation/merge-bot-build/') from s where p.repo=s.repo and p.staging=s.id`, g.Repo, g.ID); err != nil {
					t.Fatal(err)
				}
			}
			if tc.landed {
				for _, m := range g.Members {
					id, err := s.IntendMerge(t.Context(), g.Repo, g.ID, []mergebot.Member{m}, "main-1")
					if err != nil {
						t.Fatal(err)
					}
					if err := s.ConfirmMerge(t.Context(), id, []mergebot.MergeLayer{{Number: m.Number, Head: m.Head, Commit: "squash"}}, false); err != nil {
						t.Fatal(err)
					}
				}
			}
			former, holder := leaseHolder(t, p), leaseHolder(t, p)
			before := landingRows(t, p)
			if err := tc.call(former, s, g, id, layers); !errors.Is(err, duty.ErrFenced) {
				t.Errorf("the former holder's write answered %v, want %v", err, duty.ErrFenced)
			}
			if after := landingRows(t, p); after != before {
				t.Errorf("the former holder's write changed the landing's rows:\n%s\nto\n%s", before, after)
			}
			if err := tc.call(holder, s, g, id, layers); err != nil {
				t.Errorf("the lease's holder: %v", err)
			}
			if landingRows(t, p) == before {
				t.Error("control: the same write of the lease's holder changed nothing")
			}
		})
	}
}

// Only the pass that called GitHub has GitHub's answer, so its record of that answer stands after
// the lease moved: without it the row would stay in doubt, or lose the merge it names.
func TestAFormerLeaseHolderStillRecordsGitHubsAnswer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		answer string
		record func(context.Context, *mergebotstore.Store, int64) error
		holds  func(mergebot.MergeAction) bool
	}{
		{"the call was never sent", func(ctx context.Context, s *mergebotstore.Store, id int64) error {
			return s.MarkStackCall(ctx, id, false)
		},
			func(a mergebot.MergeAction) bool { return !a.StackCall }},
		{"the stack merge's request", func(ctx context.Context, s *mergebotstore.Store, id int64) error {
			return s.RecordStackMerge(ctx, id, "request-1")
		},
			func(a mergebot.MergeAction) bool { return a.Request == "request-1" }},
		{"a refusal", func(ctx context.Context, s *mergebotstore.Store, id int64) error {
			return s.RefuseMerge(ctx, id, mergebot.RefusedByGitHub, "a rule")
		},
			func(a mergebot.MergeAction) bool { return a.Refused == "a rule" }},
		{"the merge of a layer", func(ctx context.Context, s *mergebotstore.Store, id int64) error {
			return s.RecordLayerMerges(ctx, id, []mergebot.MergeLayer{{Number: 1, Head: "head-1", ObservedMerged: true}})
		},
			func(a mergebot.MergeAction) bool { return a.Layers[0].ObservedMerged }},
		{"the merge", func(ctx context.Context, s *mergebotstore.Store, id int64) error {
			return s.ConfirmMerge(ctx, id, []mergebot.MergeLayer{{Number: 1, Head: "head-1", Commit: "squash-1"}}, false)
		}, func(a mergebot.MergeAction) bool { return !a.ConfirmedAt.IsZero() && a.Layers[0].Commit == "squash-1" }},
	} {
		t.Run(tc.answer, func(t *testing.T) {
			t.Parallel()
			s, p, g := passedStaging(t)
			id, err := s.IntendMerge(t.Context(), g.Repo, g.ID, g.Members[:1], "main-1")
			if err != nil {
				t.Fatal(err)
			}
			if err := s.MarkStackCall(t.Context(), id, true); err != nil {
				t.Fatal(err)
			}
			former := leaseHolder(t, p)
			leaseHolder(t, p)
			if err := tc.record(former, s, id); err != nil {
				t.Fatalf("the former holder's record: %v", err)
			}
			rows, err := s.Merges(t.Context(), g.Repo, g.ID)
			if err != nil || len(rows) != 1 || !tc.holds(rows[0]) {
				t.Fatalf("the journal holds %+v, %v; want the former holder's record in it", rows, err)
			}
		})
	}
}

func TestAFormerLeaseHolderStillRecordsItsDirectSquash(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		answer string
		record func(context.Context, *mergebotstore.Store, int64) error
		holds  func(mergebot.MergeLayer) bool
	}{
		{"the call was never sent", func(ctx context.Context, s *mergebotstore.Store, id int64) error {
			return s.MarkStackCall(ctx, id, false)
		}, func(l mergebot.MergeLayer) bool { return !l.DirectPending && l.DirectReply == "" }},
		{"GitHub's refusal", func(ctx context.Context, s *mergebotstore.Store, id int64) error {
			return s.RefuseMerge(ctx, id, mergebot.RefusedByGitHub, "a rule")
		}, func(l mergebot.MergeLayer) bool { return !l.DirectPending && l.DirectReply == "" }},
		{"the squash GitHub returned", func(ctx context.Context, s *mergebotstore.Store, id int64) error {
			return s.RecordDirectMerge(ctx, id, "squash-1")
		}, func(l mergebot.MergeLayer) bool { return !l.DirectPending && l.DirectReply == "squash-1" }},
	} {
		t.Run(tc.answer, func(t *testing.T) {
			t.Parallel()
			s, p, g := passedStaging(t)
			id, err := s.IntendMerge(t.Context(), g.Repo, g.ID, g.Members[:1], "main-1")
			if err != nil {
				t.Fatal(err)
			}
			if err := s.PostedSuccess(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			if err := s.SetDirectMergePending(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			former := leaseHolder(t, p)
			leaseHolder(t, p)
			if err := tc.record(former, s, id); err != nil {
				t.Fatalf("the former holder's record: %v", err)
			}
			rows, err := s.Merges(t.Context(), g.Repo, g.ID)
			if err != nil || len(rows) != 1 || !tc.holds(rows[0].Layers[0]) {
				t.Fatalf("the journal holds %+v, %v; want the former holder's record in it", rows, err)
			}
		})
	}
}

// GitHub refuses a call for a pull request that somebody else merged. The row first holds that
// refusal, and then the finding that the merge is none of the landing's.
func TestAMergeMadeOutsideTheLandingReplacesGitHubsRefusal(t *testing.T) {
	t.Parallel()
	s, _, g := passedStaging(t)
	id, err := s.IntendMerge(t.Context(), g.Repo, g.ID, g.Members[:1], "main-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, refusal := range []struct{ kind, reason string }{
		{mergebot.RefusedByGitHub, "Pull Request is not mergeable"},
		{mergebot.RefusedMergedOutside, "unconfirmed merge: another parent"},
	} {
		if err := s.RefuseMerge(t.Context(), id, refusal.kind, refusal.reason); err != nil {
			t.Fatalf("RefuseMerge as %s: %v", refusal.kind, err)
		}
		rows, err := s.Merges(t.Context(), g.Repo, g.ID)
		if err != nil || len(rows) != 1 || rows[0].RefusedKind != refusal.kind || rows[0].Refused != refusal.reason {
			t.Fatalf("the journal holds %+v, %v; want the refusal %+v", rows, err, refusal)
		}
	}
	if err := s.RefuseMerge(t.Context(), id, mergebot.RefusedByGitHub, "Pull Request is not mergeable"); err == nil {
		t.Fatal("a later refusal of GitHub took the place of the merge made outside the landing")
	}
}

// A member that left its landing was told then. It is in no staging any more, and the end of the
// staging owes a notice to the members that stayed.
func TestTheEndOfALandingOwesNothingToAMemberThatLeft(t *testing.T) {
	t.Parallel()
	s, p, g := passedStaging(t)
	ctx, gone, stayed := t.Context(), g.Members[1], g.Members[0]
	if err := s.RecordLandingDeparture(ctx, []mergebot.StagingLeft{{Repo: g.Repo, Staging: g.ID, Number: gone.Number, Head: gone.Head, Reason: mergebot.LeftNotReady, Test: "draft"}}...); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Exec(ctx, `insert into merge_bot_tells(repo,number,head,staging,comment_id) values($1,$2,$3,$4,'comment')`, g.Repo, gone.Number, gone.Head, g.ID); err != nil {
		t.Fatal(err)
	}
	if heads, err := s.InFlightMembers(ctx, g.Repo); err != nil || len(heads) != 1 || heads[0].Number != stayed.Number {
		t.Fatalf("in flight %+v (%v), want #%d alone", heads, err, stayed.Number)
	}
	if err := s.PauseLanding(ctx, g.Repo, g.ID, "GitHub does not answer"); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.DiscardStaging(ctx, g.Repo, g.ID, "stopped"); !ok || err != nil {
		t.Fatalf("DiscardStaging = %v, %v", ok, err)
	}
	owed, err := s.UntoldLeft(ctx, g.Repo, 10)
	if err != nil || len(owed) != 1 || owed[0].Number != stayed.Number || owed[0].Reason != mergebot.LeftStalled {
		t.Fatalf("owed %+v (%v), want one notice of the stall, to #%d", owed, err, stayed.Number)
	}
}

func TestRecordTestedTreesQueuesOneNoticeForTheSameSquash(t *testing.T) {
	for _, tc := range []struct {
		name      string
		tellFirst bool
	}{
		{"first notice is pending", false},
		{"first notice was delivered", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			s, p, staging := passedStaging(t)
			unit := staging.Members[:1]
			layer := []mergebot.MergeLayer{{
				Number: unit[0].Number, Head: unit[0].Head, Commit: "squash", Parent: staging.BaseSHA, Tree: "actual-tree", ObservedMerged: true,
			}}
			failed, err := s.IntendMerge(ctx, staging.Repo, staging.ID, unit, staging.BaseSHA)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.PostedFailure(ctx, failed, layer); err != nil {
				t.Fatal(err)
			}
			confirmed, err := s.IntendMerge(ctx, staging.Repo, staging.ID, unit, staging.BaseSHA)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.ConfirmMerge(ctx, confirmed, layer, true); err != nil {
				t.Fatal(err)
			}
			rows, err := s.Merges(ctx, staging.Repo, staging.ID)
			if err != nil || len(rows) != 2 || rows[0].ID != failed || rows[1].ID != confirmed {
				t.Fatalf("journal = %+v (%v), want the failure and confirmation for the same squash", rows, err)
			}
			for _, row := range rows {
				if len(row.Layers) != 1 || row.Layers[0].Commit != "squash" || row.Layers[0].TestedTree != "" {
					t.Fatalf("journal row = %+v, want one uncompared squash", row)
				}
				row.Layers[0].TestedTree = "tested-tree"
			}
			if err := s.RecordTestedTrees(ctx, confirmed, rows[1].Layers); err != nil {
				t.Fatal(err)
			}
			owed, err := s.UntoldMerges(ctx, staging.Repo, 10)
			if err != nil || len(owed) != 1 || owed[0].Merge != confirmed || owed[0].Commit != "squash" {
				t.Fatalf("after the first comparison, notices = %+v (%v), want one for the squash", owed, err)
			}
			want := 1
			if tc.tellFirst {
				tx, err := p.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx)
				if told, err := mergebotstore.TellMergeTx(ctx, tx, owed[0]); err != nil || !told {
					t.Fatalf("tell first notice = %v, %v", told, err)
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				want = 0
			}
			if err := s.RecordTestedTrees(ctx, failed, rows[0].Layers); err != nil {
				t.Fatal(err)
			}
			owed, err = s.UntoldMerges(ctx, staging.Repo, 10)
			if err != nil || len(owed) != want || (want == 1 && owed[0].Merge != confirmed) {
				t.Fatalf("after the stale comparison, notices = %+v (%v), want %d and no duplicate", owed, err, want)
			}
		})
	}
}
