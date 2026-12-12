package mergebot_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type deferredDepartureCause struct {
	mergebot.GitHubReads
	ready bool
}

func (r *deferredDepartureCause) FailedTargets(ctx context.Context, repo string, run mergebot.GroupRun) (mergebot.RunFailures, error) {
	if !r.ready {
		return mergebot.RunFailures{}, errors.New("controlled artifact read failure")
	}
	return r.GitHubReads.FailedTargets(ctx, repo, run)
}

func TestDepartureAssociationSurvivesCauseRetryAndLaterMerge(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	s := mergebotstore.New(pool)
	gh := newFakeReads(t)
	ended := botPassAt.Add(-32 * time.Minute)
	queueRead(t, pool, botRepo, botPassAt.Add(-time.Hour), group("g", 1, 1))
	queueRead(t, pool, botRepo, botPassAt.Add(-30*time.Minute))
	gh.pulls[1] = mergebot.PullRequestState{Head: botHead(1)}
	gh.removals["1/g"] = mergebot.RemovalEvent{Reason: "failed_checks", At: botPassAt.Add(-31 * time.Minute)}
	original := mergebot.GroupRun{ID: 21, Attempt: 1, Completed: true, Conclusion: "failure", CompletedAt: ended}
	gh.runs["g"] = []mergebot.GroupRun{original}
	gh.files[21] = [][]byte{failedTargets(t, true, aTest)}
	gh.changes[1] = change(1, "a/a.go")
	reads := &deferredDepartureCause{GitHubReads: gh}
	bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: s, GitHub: reads, Now: func() time.Time { return botPassAt }}
	evaluate(t, pool, bot)
	bot.Step(t.Context())
	if got := recordedOutcomes(t, s); len(got) != 0 {
		t.Fatalf("controlled failed cause read produced an outcome: %v", got)
	}
	// Both kinds of later evidence must be irrelevant to the frozen association.
	gh.pulls[1] = mergebot.PullRequestState{Head: botHead(1), Merged: true, MergedAt: botPassAt.Add(-10 * time.Minute)}
	gh.runs["g"] = append(gh.runs["g"], mergebot.GroupRun{ID: 22, Attempt: 1, Completed: true, Conclusion: "failure", CompletedAt: ended})
	reads.ready = true
	expireOutcomeClaim(t, pool)
	bot.Step(t.Context())
	outcomes, err := s.OutcomesBetween(t.Context(), botRepo, botPassAt.Add(-time.Hour), botPassAt)
	if err != nil || len(outcomes) != 1 || outcomes[0].Kind != mergebot.OutcomeLeftOwnFailure || outcomes[0].Run != 21 || outcomes[0].Test != "//a:a_test" || !outcomes[0].At.Equal(ended) {
		t.Fatalf("cause retry replaced the frozen association: %+v, %v", outcomes, err)
	}
}
