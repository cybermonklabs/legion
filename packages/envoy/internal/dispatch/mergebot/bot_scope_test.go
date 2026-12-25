package mergebot_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMergeBotScope is c-bot-scope (INFRA-7964's Verification). The bot takes only pull requests
// from branches of the repository, under either tester, and merges nothing in stage mode. The
// tester follows the mode: the GitHub tester runs in stage mode, the build-service tester in land
// mode, from the cutover. Every other readiness fact holds in each case.
//
// The fork fact is GitHub's isCrossRepository. Where no read or event has given it, it counts as
// in the repository, and such a pull request cannot be ready: an approval counts only where
// WindowReconcile.writePull confirmed it (delivery/window_facts.go, unconfirmedReview), and that
// transaction writes cross_repository from the same read (delivery/window_reconcile.go). A check
// that only a group's run can prove has no result due at the head, so the issue's results list no
// failing check (c-post-rule's group_only_not_due_at_head proves that reader); the build-service
// tester takes the pull request on those results.
func TestMergeBotScope(t *testing.T) {
	t.Parallel()
	t.Run("same_repo_taken", func(t *testing.T) {
		t.Parallel()
		for _, mode := range []string{mergebot.ModeStage, mergebot.ModeLand} {
			in := scopeInput(mode, readyPull(1, 1))
			if g := mergebot.Build(in); !slices.Equal(botMembers(g), []int{1}) || len(g.LeftOut) != 0 {
				t.Fatalf("%s: the group holds %v and leaves out\n%s\nwant #1 alone", mode, botMembers(g), leftOutText(g.LeftOut))
			}
		}
	})
	t.Run("fork_left_out_github", func(t *testing.T) {
		t.Parallel()
		forkLeftOut(t, mergebot.ModeStage)
	})
	t.Run("fork_left_out_build", func(t *testing.T) {
		t.Parallel()
		forkLeftOut(t, mergebot.ModeLand)
	})
	t.Run("stage_mode_merges_nothing", func(t *testing.T) {
		t.Parallel()
		r := newStagingRig(t)
		g := wireLandingGitHub(r)
		for range 3 {
			r.step(t)
		}
		if s := r.first(t); s.Verdict != mergebot.StagingPassed {
			t.Fatalf("stage-mode staging = %+v; want its passed verdict recorded; logs=%s", s, r.logs.String())
		}
		if merges, posts := g.merges(), g.posts(); len(merges) != 0 || len(posts) != 0 {
			t.Fatalf("stage mode merged %v and posted %v after a passed staging; want neither", merges, posts)
		}
		control, landing := newLandingRig(t)
		control.step(t)
		if len(landing.merges()) == 0 || len(landing.posts()) == 0 {
			t.Fatalf("control: land mode merged %v and posted %v; the recorder sees no landing", landing.merges(), landing.posts())
		}
	})
	t.Run("group_only_check_taken_build", func(t *testing.T) {
		t.Parallel()
		pr := readyPull(1, 1)
		in := scopeInput(mergebot.ModeLand, pr)
		if g := mergebot.Build(in); !slices.Equal(botMembers(g), []int{1}) {
			t.Fatalf("the group holds %v and leaves out\n%s\nwant #1", botMembers(g), leftOutText(g.LeftOut))
		}
		in.Results[1] = mergebot.IssueResults{Read: true, Failing: []string{"c-group-only"}}
		if g := mergebot.Build(in); len(g.Members) != 0 || len(g.LeftOut) != 1 || g.LeftOut[0].Reason != mergebot.LeftOutIssueResultsNotPassed {
			t.Fatalf("control: the group holds %v and leaves out\n%s\nwant #1 left out as issue_results_not_passed", botMembers(g), leftOutText(g.LeftOut))
		}
	})
}

func scopeInput(mode string, prs ...mergewindow.PullRequest) mergebot.Input {
	in := botInput(prs, 4)
	in.Mode = mode
	in.Snapshot.Rules = cutOverRules()
	return in
}

func forkLeftOut(t *testing.T, mode string) {
	t.Helper()
	r := newStagingRig(t)
	for _, sql := range []string{
		`insert into projects(key,name,default_assignee) values('TEST','Test','alice')`,
		`insert into issues(key,project_key,number,title,status,created_by,rank) values('TEST-2','TEST',2,'A fork change','todo','{"kind":"user","id":"alice"}','U')`,
	} {
		if _, err := r.p.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
	database := &store.Store{Pool: r.p}
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: database, Events: broker})
	t.Cleanup(func() { _ = documents.Shutdown(context.Background()) })
	r.b.Teller = api.NewMergeBotTeller(api.Deps{Store: database, Docs: documents, Events: broker})
	r.b.Modes[stagingRepo] = mode
	r.b.GroupSizes = mergebot.GroupSizes{stagingRepo: 4}

	own := readyPull(1, 1)
	own.Rank.HasIssue = false
	fork := readyPull(2, 2)
	setBoardRank(&fork, "TEST", "r002-002")
	fork.CrossRepository = true
	in := scopeInput(mode, own, fork)
	in.Repo, in.Snapshot.Repo = stagingRepo, stagingRepo
	r.readiness.Snapshot, r.readiness.Evaluation = in.Snapshot, in.Evaluation

	first := recordBotGroup(t, r, mode)
	if !slices.Equal(botMembers(first), []int{1}) || len(first.LeftOut) != 1 || first.LeftOut[0].Number != 2 ||
		first.LeftOut[0].Head != fork.Head || first.LeftOut[0].Reason != mergebot.LeftOutFromFork || first.LeftOut[0].Rank.IssueKey != "TEST-2" {
		t.Fatalf("the %s group holds %v and leaves out\n%s\nwant #1, with #2 left out as from_fork", mode, botMembers(first), leftOutText(first.LeftOut))
	}
	stagingStep(t, r)
	requireForkDeparture(t, r, first.ID, fork.Head)
	bodies := forkComments(t, r)
	if len(bodies) != 1 {
		t.Fatalf("TEST-2's comments = %q; want one; logs=%s", bodies, r.logs.String())
	}
	for _, text := range []string{
		fmt.Sprintf("#2 at %.12s was left out of merge bot group %s on %s.", fork.Head, first.ID, stagingRepo),
		"Reason: its head branch is in a fork, and the merge bot takes only pull requests from branches of " + stagingRepo + ".",
	} {
		if !strings.Contains(bodies[0], text) {
			t.Errorf("TEST-2's comment does not hold %q:\n%s", text, bodies[0])
		}
	}

	r.readiness.Snapshot.BaseSHA = "base-2"
	second := recordBotGroup(t, r, mode)
	if second.ID == first.ID {
		t.Fatalf("the bot recorded no second group")
	}
	stagingStep(t, r)
	requireForkDeparture(t, r, first.ID, fork.Head)
	if bodies := forkComments(t, r); len(bodies) != 1 {
		t.Fatalf("TEST-2's comments = %q after a second group; want the first alone", bodies)
	}
	stagings := r.all(t)
	if len(stagings) == 0 {
		t.Fatalf("no staging started; logs=%s", r.logs.String())
	}
	for _, s := range stagings {
		if slices.ContainsFunc(s.Members, func(m mergebot.Member) bool { return m.Number == 2 }) {
			t.Fatalf("staging %s holds #2 from a fork: %+v", s.ID, s.Members)
		}
	}
	r.builder.mu.Lock()
	defer r.builder.mu.Unlock()
	for _, push := range r.builder.sent {
		if slices.ContainsFunc(push.Members, func(m conflicts.StageMember) bool { return m.Number == 2 }) {
			t.Fatalf("a staging push holds #2 from a fork: %+v", push)
		}
	}
}

func recordBotGroup(t *testing.T, r *stagingRig, mode string) mergebot.Group {
	t.Helper()
	var now time.Time
	if err := r.p.QueryRow(t.Context(), `select now()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	r.readiness.Evaluation.InputFingerprint = "staging-fixture-input"
	r.readiness.Evaluation.Judgement = storetest.Judgement(t, r.p, now)
	r.readiness.Evaluation.PassAt = now
	r.recordWindowDecision(t, stagingRepo, r.readiness.Evaluation.InputFingerprint, now, r.readiness.Evaluation.Judgement)
	mergebot.StagingEvaluationForTest(r.b, stagingRepo, r.readiness.Snapshot, r.readiness.Evaluation)
	if !mergebot.RecordGroupForTest(t.Context(), r.b, stagingRepo) {
		t.Fatalf("the bot recorded no group: logs=%s", r.logs.String())
	}
	group, found, err := r.s.LastGroup(t.Context(), stagingRepo)
	if err != nil || !found || group.Mode != mode {
		t.Fatalf("the last group = %+v, %t, %v; want one the bot recorded in %s mode", group, found, err, mode)
	}
	r.group = group
	return group
}

func stagingStep(t *testing.T, r *stagingRig) {
	t.Helper()
	mergebot.StagingEvaluationForTest(r.b, stagingRepo, r.readiness.Snapshot, r.readiness.Evaluation)
	mergebot.StagingStepForTest(t.Context(), r.b, stagingRepo)
}

func requireForkDeparture(t *testing.T, r *stagingRig, group uuid.UUID, head string) {
	t.Helper()
	rows, err := r.p.Query(t.Context(), `select staging::text, head, reason, issue_key, told_at is not null
		from merge_bot_staging_left where repo=$1 and number=2`, stagingRepo)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var staging, at, reason, issue string
		var told bool
		if err := rows.Scan(&staging, &at, &reason, &issue, &told); err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprintf("%s %s %s %s told=%t", staging, at, reason, issue, told))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("%s %s %s TEST-2 told=true", group, head, mergebot.LeftFromFork)
	if !slices.Equal(got, []string{want}) {
		t.Fatalf("#2's departures = %q; want [%s]", got, want)
	}
}

func forkComments(t *testing.T, r *stagingRig) []string {
	t.Helper()
	rows, err := r.p.Query(t.Context(), `select body from comments where issue_key='TEST-2' order by created_at,id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var bodies []string
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			t.Fatal(err)
		}
		bodies = append(bodies, body)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return bodies
}
