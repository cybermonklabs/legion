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

type outcomeWriteFailure struct {
	mergebot.BotStore
	fail      bool
	attempted []mergebot.Outcome
}

func (s *outcomeWriteFailure) RecordOutcomes(ctx context.Context, outcomes []mergebot.Outcome) error {
	s.attempted = append(s.attempted, outcomes...)
	if s.fail {
		s.fail = false
		return errors.New("controlled outcome write failure")
	}
	return s.BotStore.RecordOutcomes(ctx, outcomes)
}

func TestDepartureAuthorityIsFrozenBeforePersistenceAndNewRuns(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, reason                  string
		initialRun, cancelled, active bool
	}{
		{name: "bound failed checks", reason: "failed_checks", initialRun: true},
		{name: "manual running run later fails", reason: "manual", initialRun: true, active: true},
		{name: "manual removal despite an earlier failure", reason: "manual", initialRun: true},
		{name: "failed checks workflow ends cancelled", reason: "failed_checks", initialRun: true, cancelled: true},
		{name: "delayed first listing", reason: "failed_checks"},
		{name: "missing removal event"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := storetest.Open(t).Pool
			store := mergebotstore.New(pool)
			gh := newFakeReads(t)
			gone, eventAt, ended := botPassAt.Add(-30*time.Minute), botPassAt.Add(-31*time.Minute), botPassAt.Add(-32*time.Minute)
			queueRead(t, pool, botRepo, botPassAt.Add(-time.Hour), group("g", 1, 1))
			queueRead(t, pool, botRepo, gone)
			gh.pulls[1] = mergebot.PullRequestState{Head: botHead(1)}
			if tc.reason != "" {
				gh.removals["1/g"] = mergebot.RemovalEvent{Reason: tc.reason, At: eventAt}
			}
			run := mergebot.GroupRun{ID: 21, Attempt: 1, Completed: true, Conclusion: "failure", CompletedAt: ended}
			if tc.cancelled {
				run.Conclusion = "cancelled"
			}
			if tc.initialRun {
				gh.runs["g"] = []mergebot.GroupRun{run}
			}
			if tc.active {
				gh.runs["g"] = []mergebot.GroupRun{{ID: 21, Attempt: 1}}
			}
			gh.files[21] = [][]byte{failedTargets(t, true, aTest)}
			gh.changes[1] = change(1, "a/a.go")
			s := &outcomeWriteFailure{BotStore: store, fail: true}
			bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: s, GitHub: gh, Now: func() time.Time { return botPassAt }}
			evaluate(t, pool, bot)
			bot.Step(t.Context())
			if len(s.attempted) != 1 {
				t.Fatalf("first association did not reach persistence: %+v", s.attempted)
			}
			first := s.attempted[0]
			bound := tc.name == "bound failed checks"
			if bound {
				if first.Run != 21 || first.Kind != mergebot.OutcomeLeftOwnFailure || first.Test != "//a:a_test" || !first.At.Equal(ended) {
					t.Fatalf("authoritative failure was not bound: %+v", first)
				}
			} else if first.Run != 0 || first.Kind != mergebot.OutcomeLeftOther || first.Test != "" || !first.At.Equal(gone) {
				t.Fatalf("unproved cause was assigned: %+v", first)
			}
			if got := recordedOutcomes(t, store); len(got) != 0 {
				t.Fatalf("controlled failed write persisted: %v", got)
			}
			// This run or attempt is observed only after the decision. Even a
			// delayed listing whose old timestamp looks eligible cannot rebind it.
			if bound {
				gh.runs["g"] = []mergebot.GroupRun{run, {ID: 21, Attempt: 2, Completed: true, Conclusion: "cancelled", CompletedAt: botPassAt.Add(-10 * time.Minute)}}
			} else {
				gh.runs["g"] = []mergebot.GroupRun{{ID: 21, Attempt: 1, Completed: true, Conclusion: "failure", CompletedAt: ended}}
			}
			expireOutcomeClaim(t, pool)
			bot.Step(t.Context())
			outcomes, err := store.OutcomesBetween(t.Context(), botRepo, botPassAt.Add(-time.Hour), botPassAt)
			if err != nil || len(outcomes) != 1 || outcomes[0] != first {
				t.Fatalf("persistence retry changed a frozen decision: first=%+v stored=%+v error=%v", first, outcomes, err)
			}
			removalReads := 0
			for _, read := range gh.reads() {
				if read == "removal 1 g" {
					removalReads++
				}
			}
			if removalReads != 1 {
				t.Fatalf("departure authority was re-read %d times", removalReads)
			}
		})
	}
}

func TestFailedChecksRemovalRequiresFailureBeforeTheGitHubEvent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		offset     time.Duration
		conclusion string
		missing    bool
	}{
		{name: "control failure before removal", offset: -time.Minute, conclusion: "failure"},
		{name: "failure after removal", offset: time.Minute, conclusion: "failure"},
		{name: "cancelled workflow after failed checks event", offset: time.Minute, conclusion: "cancelled"},
		{name: "missing completion time", conclusion: "failure", missing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := storetest.Open(t).Pool
			s := mergebotstore.New(pool)
			gh := newFakeReads(t)
			eventAt, gone := botPassAt.Add(-31*time.Minute), botPassAt.Add(-30*time.Minute)
			queueRead(t, pool, botRepo, botPassAt.Add(-time.Hour), group("g", 1, 1))
			queueRead(t, pool, botRepo, gone)
			gh.pulls[1] = mergebot.PullRequestState{Head: botHead(1)}
			gh.removals["1/g"] = mergebot.RemovalEvent{Reason: "failed_checks", At: eventAt}
			completed := eventAt.Add(tc.offset)
			if tc.missing {
				completed = time.Time{}
			}
			gh.runs["g"] = []mergebot.GroupRun{{ID: 21, Attempt: 1, Completed: true, Conclusion: tc.conclusion, CompletedAt: completed}}
			gh.files[21] = [][]byte{failedTargets(t, true, aTest)}
			gh.changes[1] = change(1, "a/a.go")
			bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: s, GitHub: gh, Now: func() time.Time { return botPassAt }}
			evaluate(t, pool, bot)
			bot.Step(t.Context())
			outcomes, err := s.OutcomesBetween(t.Context(), botRepo, botPassAt.Add(-time.Hour), botPassAt)
			if err != nil || len(outcomes) != 1 {
				t.Fatalf("observed removal lost: %+v, %v", outcomes, err)
			}
			wantRun := int64(0)
			wantKind := mergebot.OutcomeLeftOther
			if tc.name == "control failure before removal" {
				wantRun = 21
				wantKind = mergebot.OutcomeLeftOwnFailure
			}
			if outcomes[0].Run != wantRun || outcomes[0].Kind != wantKind {
				t.Fatalf("%s: outcome=%+v want run=%d kind=%s", tc.name, outcomes[0], wantRun, wantKind)
			}
		})
	}
}
