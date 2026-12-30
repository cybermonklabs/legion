//go:build testhooks

package checks_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestANoPullRequestAnswerIsHeldPastTheNextDailySweep(t *testing.T) {
	t.Parallel()
	first := time.Now().UTC().Truncate(time.Second)
	clock := clocktest.New(first)
	rig := newColdRig(t)
	issue := rig.issue(t, coldRepo, "A commit with no pull request", parityBeforeMergeCheck)
	commit := rig.github.stray(coldRepo)
	result := rig.recordKeyless(t, issue, "k1", commit)
	producer := func() coldSettle {
		return coldSettle{rig: rig, server: rig.server(t, func(options *testserver.TestServerOptions) {
			options.Clock = clock
		})}
	}
	s := producer()
	if facts := coldMissing(t, s.server, issue, false); !holdsFact(facts, delivery.FactCommitPulls, commit, "") {
		t.Fatalf("before settlement, missing facts are %v, want the pull requests of %s", facts, commit)
	}
	policy := delivery.SettlePolicy{Writer: "fill", FailedBy: "daily-fill"}
	outcome, sent, err := s.settle(t, issue, policy, nil)
	if want := (delivery.SettleOutcome{Resolved: 1, Complete: true}); outcome != want || err != nil {
		t.Fatalf("first settlement of %s returned %+v, %v, want %+v", issue, outcome, err, want)
	}
	path := "/repos/" + coldRepo + "/commits/" + commit + "/pulls"
	if pulls := coldRequestsOf(sent, path); len(pulls) != 1 || pulls[0].Method != "GET" || pulls[0].Path != path {
		t.Fatalf("first settlement sent %s, want exactly one GET of %s", coldRequestsText(sent), path)
	}
	requireStoredCommitCoverage(t, rig, coldRepo, commit)
	var recordedAt time.Time
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select read_at from commit_pull_coverage where repo = $1 and sha = $2
	`, coldRepo, commit).Scan(&recordedAt); err != nil || !recordedAt.Equal(first) {
		t.Fatalf("first coverage of %s was recorded at %s, %v, want the producer clock's %s", commit, recordedAt, err, first)
	}

	for _, elapsed := range []time.Duration{25 * time.Hour, 36*time.Hour - time.Second, 73 * time.Hour} {
		clock.Set(first.Add(elapsed))
		outcome, sent, err := producer().settle(t, issue, policy, nil)
		if want := (delivery.SettleOutcome{Complete: true}); outcome != want || err != nil || len(sent) != 0 {
			t.Fatalf("settlement on a fresh server after %s returned %+v, %v and sent %s, want %+v and zero sends",
				elapsed, outcome, err, coldRequestsText(sent), want)
		}
		requireStoredCommitCoverage(t, rig, coldRepo, commit)
	}
	coldReadEach(t, rig, issue, func(read coldRead) {
		coldNoSends(t, read)
		coldStands(t, read, "k1", result, commit, model.CommitOtherCommit, "")
		if check, ok := coldCheckOf(t, read, "k1"); ok && check.ComparedNothing != model.ReasonNoPullRequestOrBranch {
			t.Errorf("%s compared with nothing for %q, want %s", read.what, check.ComparedNothing, model.ReasonNoPullRequestOrBranch)
		}
	})

	at := clock.Now()
	closed := apitest.WithTestPullIDs(delivery.PullRequestHead{
		Repo: coldRepo, Number: 91, HeadSHA: commit, HeadRef: "abandoned", BaseRef: coldBranch,
		State: "closed", AttributionSource: "none", AttributionComplete: true,
		Title: "Abandoned work", URL: "https://github.com/" + coldRepo + "/pull/91", EventAt: &at,
	})
	if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, nil, closed); err != nil {
		t.Fatalf("store the closed head at %s: %v", commit, err)
	}
	outcome, sent, err = producer().settle(t, issue, policy, nil)
	if want := (delivery.SettleOutcome{Complete: true}); outcome != want || err != nil || len(sent) != 0 {
		t.Fatalf("settlement after the closed head returned %+v, %v and sent %s, want %+v and zero sends",
			outcome, err, coldRequestsText(sent), want)
	}
	requireStoredCommitCoverage(t, rig, coldRepo, commit)

	const number = 99
	rig.store(t, coldPull{repo: coldRepo, number: number, issue: issue, head: commit, at: at})
	if err := delivery.RecordCommitPullAnswered(t.Context(), rig.database.Pool, coldRepo, commit, at.Add(48*time.Hour), at, false); err != nil {
		t.Fatalf("store a hold an older producer can leave beside the new head: %v", err)
	}
	coldReadEach(t, rig, issue, func(read coldRead) {
		coldNoSends(t, read)
		coldStands(t, read, "k1", result, commit, model.CommitAtBasis, "")
		if check, ok := coldCheckOf(t, read, "k1"); ok {
			bases := check.ComparedWith
			if len(bases) != 1 || bases[0].PullRequest == nil || *bases[0].PullRequest != number || bases[0].Commit != commit || bases[0].Merged {
				t.Errorf("%s compared with %+v, want only the stored open pull request %d at %s", read.what, bases, number, commit)
			}
		}
	})
}

func requireStoredCommitCoverage(t *testing.T, rig *coldRig, repo, commit string) {
	t.Helper()
	coverage, err := delivery.StoredCommitPullCoverage(t.Context(), rig.database.Pool, repo, []string{commit})
	if want := (delivery.CommitCoverage{Read: true}); coverage[commit] != want || err != nil {
		t.Fatalf("stored coverage of %s at %s is %+v, %v, want %+v", repo, commit, coverage[commit], err, want)
	}
}

func TestACommitPullProducerCoversCommitsWithNoQualifyingPullRequest(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"a gone commit", "a commit behind a fork's pull request", "a fork commit with no pull request", "a pull request from an unrelated repository"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newColdRig(t)
			issue := rig.issue(t, coldRepo, name, parityBeforeMergeCheck)
			commit := rig.github.stray(coldRepo)
			result := rig.recordKeyless(t, issue, "k1", commit)
			upstream := testserver.NewReadThroughStandIn(t, coldRepo)
			fake := upstream.Fake
			switch name {
			case "a gone commit":
				fake.GoneAt(commit)
			case "a commit behind a fork's pull request":
				fake.Fork(coldRepo)
				pull := rig.github.opened(coldRepo, issue, 97)
				rig.store(t, pull)
				fake.Answers(behindPullAt(97, issue, pull.head, ""))
			case "a fork commit with no pull request":
				fake.Fork(coldRepo)
			case "a pull request from an unrelated repository":
				pull := coldPull{repo: coldRepo, number: 96, issue: issue, head: commit, at: time.Now()}.answer()
				pull["base"] = map[string]any{"ref": coldBranch, "repo": map[string]any{"full_name": coldOtherRepo}}
				body, err := json.Marshal([]any{pull})
				if err != nil {
					t.Fatal(err)
				}
				fake.Answers(func(string, string) string { return string(body) })
			}
			server := rig.server(t, func(options *testserver.TestServerOptions) { options.GithubAPIBase = upstream.Upstream })
			outcome, err := coldFactsOf(server).Settle(t.Context(), issue, delivery.SettlePolicy{Writer: "fill"}, nil)
			if want := (delivery.SettleOutcome{Resolved: 1, Complete: true}); outcome != want || err != nil || fake.Asks(coldRepo) != 1 {
				t.Fatalf("settlement of %s returned %+v, %v and asked for pull requests %d times, want %+v and one ask",
					commit, outcome, err, fake.Asks(coldRepo), want)
			}
			requireStoredCommitCoverage(t, rig, coldRepo, commit)
			coldReadEach(t, rig, issue, func(read coldRead) {
				coldNoSends(t, read)
				coldStands(t, read, "k1", result, commit, model.CommitOtherCommit, "")
			})
		})
	}
}

func TestAStoredHeadFromARenamedRepositoryWinsOverPriorCoverage(t *testing.T) {
	t.Parallel()
	const renamed = "acme/gizmos"
	rig := newColdRig(t)
	issue := rig.issue(t, coldRepo, "A commit before the repository rename", parityBeforeMergeCheck)
	commit := rig.github.stray(coldRepo)
	result := rig.recordKeyless(t, issue, "k1", commit)
	upstream := testserver.NewReadThroughStandIn(t, coldRepo)
	fresh := func() *coldServer {
		return rig.server(t, func(options *testserver.TestServerOptions) { options.GithubAPIBase = upstream.Upstream })
	}
	producer := fresh()
	outcome, err := coldFactsOf(producer).Settle(t.Context(), issue, delivery.SettlePolicy{Writer: "fill"}, nil)
	if want := (delivery.SettleOutcome{Resolved: 1, Complete: true}); outcome != want || err != nil || upstream.Fake.Asks(coldRepo) != 1 {
		t.Fatalf("settlement before the rename returned %+v, %v and listed pull requests %d times, want %+v and one ask",
			outcome, err, upstream.Fake.Asks(coldRepo), want)
	}
	requireStoredCommitCoverage(t, rig, coldRepo, commit)

	upstream.Fake.Renamed(coldRepo, renamed)
	upstream.Fake.Answers(behindPullAt(98, issue, commit, renamed))
	before := upstream.Fake.Sent()
	producer = fresh()
	outcome, err = coldFactsOf(producer).Settle(t.Context(), issue, delivery.SettlePolicy{Writer: "fill"}, nil)
	if want := (delivery.SettleOutcome{Complete: true}); outcome != want || err != nil || upstream.Fake.Sent() != before {
		t.Fatalf("settlement after the rename returned %+v, %v and sent %d requests, want %+v and zero sends",
			outcome, err, upstream.Fake.Sent()-before, want)
	}

	deps := producer.rig.Deps
	writer := delivery.FactReads{Pool: rig.database.Pool, GitHub: deps.ResultsGitHubForAPI(), Attributor: deps.Attributor, Events: deps.Events}
	if err := writer.Resolve(t.Context(), delivery.MissingFact{Kind: delivery.FactCommitPulls, Repo: coldRepo, Commit: commit}); err != nil {
		t.Fatalf("record the new head named under %s: %v", renamed, err)
	}
	if got := upstream.Fake.Asks(coldRepo); got != 2 {
		t.Fatalf("the two explicit reads of the commit's pull requests used the old repository name %d times, want 2", got)
	}
	if stored, _, err := delivery.HeadStoredAt(t.Context(), rig.database.Pool, coldRepo, commit, issue, delivery.HeadAnswers{}); !stored || err != nil {
		t.Fatalf("the writer stored a head readable through %s: %t, %v, want true", coldRepo, stored, err)
	}
	coldReadEach(t, rig, issue, func(read coldRead) {
		coldNoSends(t, read)
		coldStands(t, read, "k1", result, commit, model.CommitAtBasis, "")
		if check, ok := coldCheckOf(t, read, "k1"); ok {
			bases := check.ComparedWith
			if len(bases) != 1 || bases[0].PullRequest == nil || *bases[0].PullRequest != 98 {
				t.Errorf("%s compared with %+v, want only pull request 98 from the renamed repository", read.what, bases)
			}
		}
	})
}
