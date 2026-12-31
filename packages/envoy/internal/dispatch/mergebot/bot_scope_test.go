package mergebot_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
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
		stackedForkLeftOut(t, mergebot.ModeStage)
		forkStagingEndsUnpushed(t, mergebot.ModeStage)
	})
	t.Run("fork_left_out_build", func(t *testing.T) {
		t.Parallel()
		forkLeftOut(t, mergebot.ModeLand)
		stackedForkLeftOut(t, mergebot.ModeLand)
		forkStagingEndsUnpushed(t, mergebot.ModeLand)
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
	useIssueTeller(t, r)
	r.b.Modes[stagingRepo] = mode
	if mode == mergebot.ModeLand {
		useBuildTesterForLanding(t, r)
	}
	r.b.GroupSizes = mergebot.GroupSizes{stagingRepo: 4}
	r.b.Results = func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
		return mergebot.IssueResults{Read: true}, nil
	}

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
	if second.ID == first.ID || !slices.Equal(botMembers(second), []int{1}) || len(second.LeftOut) != 1 ||
		second.LeftOut[0].Number != 2 || second.LeftOut[0].Head != fork.Head || second.LeftOut[0].Reason != mergebot.LeftOutFromFork {
		t.Fatalf("the second group (%s, first %s) holds %v and leaves out\n%s\nwant #1, with #2 left out as from_fork",
			second.ID, first.ID, botMembers(second), leftOutText(second.LeftOut))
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
	if mode == mergebot.ModeLand {
		requireBuildJobsLeaveOutTheFork(t, r)
	}
	r.builder.mu.Lock()
	defer r.builder.mu.Unlock()
	for _, push := range r.builder.sent {
		if slices.ContainsFunc(push.Members, func(m conflicts.StageMember) bool { return m.Number == 2 }) {
			t.Fatalf("a staging push holds #2 from a fork: %+v", push)
		}
	}
}

func requireBuildJobsLeaveOutTheFork(t *testing.T, r *stagingRig) {
	t.Helper()
	var tested []int
	for _, s := range r.all(t) {
		for _, push := range s.Pushes {
			events, err := r.s.BuildEvents(t.Context(), stagingRepo, s.ID, push.N)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range events {
				if e.Kind != mergebot.BuildJobCreated {
					continue
				}
				if ref, _ := mergebot.BuildPlanCheckoutForTest(t, r.b.BuildTester, e.Name); s.Tester != mergebot.TesterBuild || ref != s.SHA {
					t.Fatalf("build Job %s of staging %+v checks out %q; want the staging's commit under the build tester", e.Name, s, ref)
				}
				for _, m := range s.Members {
					tested = append(tested, m.Number)
				}
			}
		}
	}
	if !slices.Contains(tested, 1) || slices.Contains(tested, 2) {
		t.Fatalf("the build Jobs test the members %v; want #1 from the repository and never #2 from a fork; logs=%s", tested, r.logs.String())
	}
}

func stackedForkLeftOut(t *testing.T, mode string) {
	t.Helper()
	fork := readyPull(2, 2)
	fork.CrossRepository = true
	fork.Stack, fork.StackKnown = &mergewindow.StackPlace{Number: 2, Trunk: botBranch}, true
	g := mergebot.Build(scopeInput(mode, readyPull(1, 1), fork))
	if !slices.Equal(botMembers(g), []int{1}) || len(g.LeftOut) != 1 || g.LeftOut[0].Number != 2 || g.LeftOut[0].Reason != mergebot.LeftOutFromFork {
		t.Fatalf("%s: with stacks not proven, the group holds %v and leaves out\n%s\nwant #1, with the stacked #2 left out as from_fork",
			mode, botMembers(g), leftOutText(g.LeftOut))
	}
}

func useIssueTeller(t *testing.T, r *stagingRig) {
	t.Helper()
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
	r.b.Teller = delivery.NewMergeBotTeller(core.Deps{Store: database, Docs: documents, Events: broker})
}

func forkStagingEndsUnpushed(t *testing.T, mode string) {
	t.Helper()
	r := newStagingRig(t)
	useIssueTeller(t, r)
	r.b.Modes[stagingRepo] = mode
	build := mode == mergebot.ModeLand
	if build {
		useBuildTesterForLanding(t, r)
	}
	if r.group.Mode != mode {
		r.group.Mode = mode
		r.recordGroup(t)
	}
	issue := mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "TEST-2"}
	members := slices.Clone(r.group.Members)
	for i := range members {
		if members[i].Number == 2 {
			members[i].Rank = issue
		}
	}
	staging := mergebot.Staging{Repo: stagingRepo, ID: uuid.Must(uuid.NewV7()), Group: r.group.ID, BaseSHA: r.group.BaseSHA,
		Members: members, StartedMode: mode}
	if build {
		staging.Tester = mergebot.TesterBuild
	}
	if ok, err := r.s.StartStaging(t.Context(), staging, nil); err != nil || !ok {
		t.Fatalf("start the staging = %t %v", ok, err)
	}
	for i := range r.readiness.Snapshot.PullRequests {
		if r.readiness.Snapshot.PullRequests[i].Number == 2 {
			r.readiness.Snapshot.PullRequests[i].CrossRepository = true
		}
	}
	r.group.Members = slices.DeleteFunc(slices.Clone(r.group.Members), func(m mergebot.Member) bool { return m.Number == 2 })
	r.group.LeftOut = []mergebot.LeftOut{{Number: 2, Head: "head-2", Rank: issue, Reason: mergebot.LeftOutFromFork}}
	r.recordGroup(t)
	r.step(t)
	r.builder.mu.Lock()
	calls, pushes := r.builder.calls, len(r.builder.sent)
	r.builder.mu.Unlock()
	if calls != 0 || pushes != 0 {
		t.Fatalf("%s: the staging that holds #2 from a fork built %d times and pushed %d times; want neither", mode, calls, pushes)
	}
	if build {
		if events, err := r.s.BuildEvents(t.Context(), stagingRepo, staging.ID, 1); err != nil || len(events) != 0 {
			t.Fatalf("%s: the build staging that holds #2 from a fork journaled %+v, %v; want no build Job", mode, events, err)
		}
	}
	ended, found, err := r.s.Staging(t.Context(), stagingRepo, staging.ID)
	if err != nil || !found || ended.Verdict != mergebot.StagingNotReady {
		t.Fatalf("%s: the staging = %+v, %t, %v; want it ended not_ready; logs=%s", mode, ended, found, err, r.logs.String())
	}
	var reason, test string
	if err := r.p.QueryRow(t.Context(), `select reason, test from merge_bot_staging_left where repo=$1 and staging=$2 and number=2`,
		stagingRepo, staging.ID).Scan(&reason, &test); err != nil || reason != mergebot.LeftNotReady || test != string(mergebot.LeftOutFromFork) {
		t.Fatalf("%s: #2's departure from the staging = %q %q %v; want not_ready naming from_fork", mode, reason, test, err)
	}
	r.step(t)
	var departures, untold int
	if err := r.p.QueryRow(t.Context(), `select count(*), count(*) filter (where told_at is null) from merge_bot_staging_left where repo=$1 and number=2`,
		stagingRepo).Scan(&departures, &untold); err != nil || departures != 2 || untold != 0 {
		t.Fatalf("%s: #2 has %d departures, %d untold, %v; want the group's and the staging's, both told", mode, departures, untold, err)
	}
	if bodies := forkComments(t, r); len(bodies) != 1 {
		t.Fatalf("%s: TEST-2's comments = %q; want one comment for the fork's head; logs=%s", mode, bodies, r.logs.String())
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
	requireDeparturesName(t, r, map[int][]int{2: {}})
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
