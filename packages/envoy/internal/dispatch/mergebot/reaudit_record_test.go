package mergebot_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// These cases retain the re-audit's queue-removal probes and its passed-run control.
func TestReauditManualQueueRemoval(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, groupSHA string
		hasRun         bool
	}{
		{"control removal after passed run", "g", true},
		{"removed before a group exists", "", false},
		{"removed before required CI starts", "g", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := storetest.Open(t).Pool
			s := mergebotstore.New(pool)
			gh := newFakeReads(t)
			queueRead(t, pool, botRepo, botPassAt.Add(-time.Hour), group(tc.groupSHA, 1, 1))
			gone := botPassAt.Add(-30 * time.Minute)
			queueRead(t, pool, botRepo, gone)
			gh.pulls[1] = mergebot.PullRequestState{Head: botHead(1)}
			if tc.hasRun {
				gh.runs[tc.groupSHA] = []mergebot.GroupRun{{ID: 21, Attempt: 1, Completed: true, Conclusion: "success"}}
			}
			bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: s, GitHub: gh, Now: func() time.Time { return botPassAt }}
			evaluate(t, pool, bot)
			bot.Step(t.Context())
			outcomes, err := s.OutcomesBetween(t.Context(), botRepo, botPassAt.Add(-time.Hour), botPassAt.Add(time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			if len(outcomes) != 1 || outcomes[0].Kind != mergebot.OutcomeLeftOther || !outcomes[0].At.Equal(gone) || outcomes[0].GroupSHA != tc.groupSHA {
				t.Fatalf("observed non-cancelled queue removal has no left_other outcome: %+v", outcomes)
			}
			if !tc.hasRun && outcomes[0].Run != 0 {
				t.Fatalf("removal without a run invented run %d", outcomes[0].Run)
			}
		})
	}
}

func TestReauditTransientChangeFailureRecovers(t *testing.T) {
	t.Parallel()
	for _, unread := range []bool{false, true} {
		name := "control readable changes"
		if unread {
			name = "transient change read failure"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := storetest.Open(t).Pool
			s := mergebotstore.New(pool)
			gh := newFakeReads(t)
			queueRead(t, pool, botRepo, botPassAt.Add(-time.Hour), group("g", 1, 1))
			gh.runs["g"] = []mergebot.GroupRun{{ID: 21, Attempt: 1, Completed: true, Conclusion: "failure", CompletedAt: botPassAt.Add(-30 * time.Minute)}}
			gh.files[21] = [][]byte{failedTargets(t, true, aTest)}
			gh.changes[1] = change(1, "a/a.go")
			bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: s, GitHub: causeReads{GitHubReads: gh, unread: unread}, Now: func() time.Time { return botPassAt }}
			evaluate(t, pool, bot)
			bot.Step(t.Context())
			if unread {
				causes, err := s.RunCausesBetween(t.Context(), botRepo, botPassAt.Add(-time.Hour), botPassAt)
				if err != nil || len(causes) != 0 {
					t.Fatalf("transient change read failure published an irreversible cause: %+v, %v", causes, err)
				}
			}
			bot.GitHub = gh
			expireOutcomeClaim(t, pool)
			bot.Step(t.Context())
			causes, err := s.RunCausesBetween(t.Context(), botRepo, botPassAt.Add(-time.Hour), botPassAt)
			if err != nil {
				t.Fatal(err)
			}
			if len(causes) != 1 || causes[0].Verdict != "leaves" || len(causes[0].Named) != 1 || causes[0].Named[0] != 1 {
				t.Fatalf("restored GitHub access never repairs the cause: %+v", causes)
			}
		})
	}
}
