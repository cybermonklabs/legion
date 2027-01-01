package delivery

import (
	"maps"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// TestReproStaleTestMergeAfterASquashKeepsAPullRequestOut reproduces the answer GitHub gave in a
// live rehearsal after a squash moved main: the pull request stays MERGEABLE, its test merge and
// baseRefOid stay on the old main, and only baseRef's target names the new main. The window reads
// that answer again and again for twelve hours and never admits the pull request, inside a landing
// or outside one. A fresh answer on the new main admits it at once (the control).
func TestReproStaleTestMergeAfterASquashKeepsAPullRequestOut(t *testing.T) {
	t.Parallel()
	for _, landing := range []bool{true, false} {
		name := "outside a landing"
		if landing {
			name = "member of a passed staging"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			clk := clocktest.New(windowTestStart)
			r, fake := newReadinessTestReconcileWithClock(t, clk)
			pull := readinessTestPull("MERGEABLE", "base")
			pull["baseRefOid"] = "base"
			pull["statusCheckRollup"] = readinessCheckRollup("head-7", "ci-ok", "COMPLETED", "SUCCESS", 1)
			fake.pulls = []map[string]any{pull}
			fake.readinessBranchRules = []any{readinessBranchRule("ci-ok")}
			primeReadiness(t, r)
			if _, got := readinessSnapshotOfSeven(t, ctx, r); !got.Ready {
				t.Fatalf("setup: #7 is not ready before the squash: %+v", got)
			}
			in := &Intake{pool: r.pool, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"},
				heldDurable: heldDurable{tuning: tuningFor(t)}}
			fake.mu.Lock()
			fake.base = "base-2"
			pull["baseRef"] = map[string]any{"target": map[string]any{"oid": "base-2"}}
			fake.mu.Unlock()
			if _, err := in.route(ctx, nil, windowBodyEnvelope(t, "squash-push", "push.branch.main", "push", windowPushBody("base", "base-2", "sibling.txt"))); err != nil {
				t.Fatal(err)
			}
			if landing {
				if _, err := r.pool.Exec(ctx, `insert into merge_bot_stagings (repo, id, group_id, base_sha, members, commits, verdict)
					values ('acme/widgets', gen_random_uuid(), gen_random_uuid(), 'base-2', '[{"number":7,"head":"head-7"}]', '[]', 'passed')`); err != nil {
					t.Fatal(err)
				}
			}
			p, got := readinessSnapshotOfSeven(t, ctx, r)
			t.Logf("just after the squash: ready=%t fact=%q unread=%q reason=%q before_push=%t", got.Ready, got.Fact, got.Unread, got.Reason, p.ReadinessBeforePush)
			start, reads := clk.Now(), readinessReadsOfSeven(fake)
			verdicts := map[string]int{}
			for i := 0; clk.Now().Sub(start) < 12*time.Hour; i++ {
				if i > 1000 {
					t.Fatal("the stall loop did not reach twelve hours")
				}
				wait := readinessConflictAsked(t, r, clk)
				if err := r.sweepGitHubReadiness(ctx); err != nil {
					t.Logf("census at +%v: %v", clk.Now().Sub(start), err)
				}
				p, got = readinessSnapshotOfSeven(t, ctx, r)
				if got.Ready {
					t.Fatalf("the stale answer admitted #7 at +%v: %+v, readiness %+v", clk.Now().Sub(start), got, p.GitHubReadiness)
				}
				verdicts[got.Reason]++
				if wait <= 0 || wait > windowReadinessSweepInterval {
					wait = windowReadinessSweepInterval
				}
				clk.Advance(wait)
			}
			o := p.GitHubReadiness
			if o == nil {
				t.Fatalf("after twelve hours #7 holds no GitHub readiness: %+v", got)
			}
			t.Logf("after %v of stale answers: %d reads of #7; verdicts %v; stored readiness head=%s base=%s conflict=%s pending=%t merge_commit=%q",
				clk.Now().Sub(start), readinessReadsOfSeven(fake)-reads, verdicts, o.Head, o.Base, o.Conflict, o.MergeabilityPending, o.MergeCommit)
			if o.Base != "base-2" || o.Conflict != "UNKNOWN" || !o.MergeabilityPending || o.MergeCommit != "" {
				t.Fatalf("the stale answer was not stored as a pending conflict result at the new main: %+v", o)
			}
			if readinessReadsOfSeven(fake)-reads < 100 {
				t.Fatalf("the window asked GitHub only %d times in twelve hours", readinessReadsOfSeven(fake)-reads)
			}

			fake.mu.Lock()
			maps.Copy(pull, readinessTestPull("MERGEABLE", "base-2"))
			pull["baseRefOid"] = "base-2"
			pull["baseRef"] = map[string]any{"target": map[string]any{"oid": "base-2"}}
			pull["statusCheckRollup"] = readinessCheckRollup("head-7", "ci-ok", "COMPLETED", "SUCCESS", 2)
			fake.mu.Unlock()
			for range 3 {
				wait := readinessConflictAsked(t, r, clk)
				if err := r.sweepGitHubReadiness(ctx); err != nil {
					t.Logf("control census: %v", err)
				}
				if p, got = readinessSnapshotOfSeven(t, ctx, r); got.Ready {
					break
				}
				clk.Advance(max(wait, time.Second))
			}
			if !got.Ready {
				t.Fatalf("control: a fresh test merge on the new main did not admit #7: %+v, readiness %+v", got, p.GitHubReadiness)
			}
			t.Logf("control: fresh answer admits #7: %+v", got)
		})
	}
}
