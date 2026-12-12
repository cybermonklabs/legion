package mergebot_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type attemptFailures struct {
	mergebot.GitHubReads
	files map[int][][]byte
}

func (r attemptFailures) FailedTargets(_ context.Context, _ string, run mergebot.GroupRun) (mergebot.RunFailures, error) {
	return mergebot.RunFailures{Jobs: failureEntries(r.files[run.Attempt]...)}, nil
}

func TestDepartureKeepsItsFirstConcludedAttempt(t *testing.T) {
	t.Parallel()
	for _, later := range []string{"none", "cancelled", "active", "failure", "success"} {
		t.Run(later, func(t *testing.T) {
			t.Parallel()
			pool := storetest.Open(t).Pool
			s := mergebotstore.New(pool)
			gh := newFakeReads(t)
			gone, ended := botPassAt.Add(-30*time.Minute), botPassAt.Add(-31*time.Minute)
			queueRead(t, pool, botRepo, botPassAt.Add(-time.Hour), group("g", 1, 1))
			queueRead(t, pool, botRepo, gone)
			gh.pulls[1] = mergebot.PullRequestState{Head: botHead(1)}
			gh.removals["1/g"] = mergebot.RemovalEvent{Reason: "failed_checks", At: gone}
			original := mergebot.GroupRun{ID: 21, Attempt: 1, Completed: true, Conclusion: "failure", CompletedAt: ended}
			gh.runs["g"] = []mergebot.GroupRun{original}
			if later != "none" {
				rerun := mergebot.GroupRun{ID: 21, Attempt: 2, Completed: later != "active", Conclusion: later, CompletedAt: botPassAt.Add(-10 * time.Minute)}
				if later == "active" {
					rerun.Conclusion = ""
					rerun.CompletedAt = time.Time{}
				}
				// GitHub's list is not the selection order: put the rerun first.
				gh.runs["g"] = []mergebot.GroupRun{rerun, original}
			}
			gh.changes[1] = change(1, "a/a.go")
			reads := attemptFailures{GitHubReads: gh, files: map[int][][]byte{1: {failedTargets(t, true, aTest)}, 2: {failedTargets(t, true, map[string][]string{"//b:b_test": {"b/b.go", "b/BUILD.bazel"}})}}}
			bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: s, GitHub: reads, Now: func() time.Time { return botPassAt }}
			evaluate(t, pool, bot)
			bot.Step(t.Context())
			outcomes, err := s.OutcomesBetween(t.Context(), botRepo, botPassAt.Add(-time.Hour), botPassAt)
			if err != nil || len(outcomes) != 1 {
				t.Fatalf("rerun erased or delayed the observed exit: %+v, %v", outcomes, err)
			}
			o := outcomes[0]
			if o.Kind != mergebot.OutcomeLeftOwnFailure || o.Run != 21 || o.Test != "//a:a_test" || !o.At.Equal(ended) {
				t.Fatalf("rerun reclassified or retimed the departure: %+v; want first failed attempt at %v", o, ended)
			}
			causes, err := s.RunCausesBetween(t.Context(), botRepo, botPassAt.Add(-time.Hour), botPassAt)
			if err != nil {
				t.Fatal(err)
			}
			wantCauses := 1
			if later == "failure" {
				wantCauses = 2
			}
			if len(causes) != wantCauses || causes[0].Attempt != 1 || causes[0].Verdict != "leaves" || !slices.Equal(causes[0].Named, []int{1}) {
				t.Fatalf("first attempt's own cause changed: %+v", causes)
			}
			if later == "failure" && (causes[1].Attempt != 2 || causes[1].Verdict != "lands" || !slices.Equal(causes[1].Tests, []string{"//b:b_test"})) {
				t.Fatalf("later attempt did not keep its separate cause: %+v", causes)
			}
		})
	}
}

func TestObservedDepartureWithUnboundRunHasNoInventedCause(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		runs []mergebot.GroupRun
	}{
		{name: "two eligible failed run ids", runs: []mergebot.GroupRun{{ID: 21, Attempt: 1, Completed: true, Conclusion: "failure", CompletedAt: botPassAt.Add(-31 * time.Minute)}, {ID: 22, Attempt: 1, Completed: true, Conclusion: "failure", CompletedAt: botPassAt.Add(-32 * time.Minute)}}},
		{name: "no concluded attempt", runs: []mergebot.GroupRun{{ID: 21, Attempt: 1}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := storetest.Open(t).Pool
			s := mergebotstore.New(pool)
			gh := newFakeReads(t)
			gone := botPassAt.Add(-30 * time.Minute)
			queueRead(t, pool, botRepo, botPassAt.Add(-time.Hour), group("g", 1, 1))
			queueRead(t, pool, botRepo, gone)
			gh.pulls[1] = mergebot.PullRequestState{Head: botHead(1)}
			gh.removals["1/g"] = mergebot.RemovalEvent{Reason: "failed_checks", At: gone}
			gh.runs["g"] = tc.runs
			gh.files[21] = [][]byte{failedTargets(t, true, aTest)}
			gh.changes[1] = change(1, "a/a.go")
			bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: s, GitHub: gh, Now: func() time.Time { return botPassAt }}
			evaluate(t, pool, bot)
			bot.Step(t.Context())
			var runLookups []string
			for _, read := range gh.reads() {
				if strings.HasPrefix(read, "runs ") {
					runLookups = append(runLookups, read)
				}
			}
			if !slices.Equal(runLookups, []string{"runs g"}) {
				t.Fatalf("run lookups = %v; want exactly [runs g]", runLookups)
			}
			outcomes, err := s.OutcomesBetween(t.Context(), botRepo, botPassAt.Add(-time.Hour), botPassAt)
			if err != nil || len(outcomes) != 1 || outcomes[0].Kind != mergebot.OutcomeLeftOther || outcomes[0].Run != 0 || outcomes[0].Test != "" || !outcomes[0].At.Equal(gone) {
				t.Fatalf("proved exit acquired an unbound cause: %+v, %v", outcomes, err)
			}
		})
	}
}

func TestConcludedDepartureDoesNotCompareGitHubAndDatabaseClocks(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	s := mergebotstore.New(pool)
	gh := newFakeReads(t)
	gone := botPassAt.Add(-30 * time.Minute)
	// Both GitHub timestamps are after the database's observed exit. Only
	// their order relative to each other can establish the failed-check cause.
	completedAt := botPassAt.Add(time.Hour)
	queueRead(t, pool, botRepo, botPassAt.Add(-time.Hour), group("g", 1, 1))
	queueRead(t, pool, botRepo, gone)
	gh.pulls[1] = mergebot.PullRequestState{Head: botHead(1)}
	gh.removals["1/g"] = mergebot.RemovalEvent{Reason: "failed_checks", At: completedAt.Add(time.Minute)}
	gh.runs["g"] = []mergebot.GroupRun{{ID: 21, Attempt: 1, Completed: true, Conclusion: "failure", CompletedAt: completedAt}}
	gh.files[21] = [][]byte{failedTargets(t, true, aTest)}
	gh.changes[1] = change(1, "a/a.go")
	bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: s, GitHub: gh, Now: func() time.Time { return botPassAt }}
	evaluate(t, pool, bot)
	bot.Step(t.Context())
	outcomes, err := s.OutcomesBetween(t.Context(), botRepo, botPassAt.Add(-time.Hour), completedAt.Add(time.Hour))
	if err != nil || len(outcomes) != 1 || outcomes[0].Run != 21 || outcomes[0].Kind != mergebot.OutcomeLeftOwnFailure || !outcomes[0].At.Equal(completedAt) {
		t.Fatalf("a cross-clock timestamp comparison rejected the failed-check evidence: %+v, %v", outcomes, err)
	}
}
