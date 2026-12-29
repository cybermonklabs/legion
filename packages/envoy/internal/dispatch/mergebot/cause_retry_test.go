package mergebot_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

func TestTruncatedChangesPublishUnknownWithoutRetry(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	pool := storetest.Open(t).Pool
	s := mergebotstore.New(pool)
	gh := newFakeReads(t)
	queueRead(t, pool, botRepo, botPassAt.Add(-time.Hour), group("g", 1, 1))
	gh.runs["g"] = []mergebot.GroupRun{{ID: 21, Attempt: 1, Completed: true, Conclusion: "failure", CompletedAt: botPassAt.Add(-30 * time.Minute)}}
	gh.files[21] = [][]byte{failedTargets(t, true, aTest)}
	gh.changes[1] = mergebot.MemberChange{Number: 1, Truncated: true}
	var logs logtest.Buffer
	bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: s, GitHub: gh, Now: func() time.Time { return botPassAt }, Log: slog.New(slog.NewTextHandler(&logs, nil))}
	evaluate(t, pool, bot)
	bot.Step(t.Context())
	causes, err := s.RunCausesBetween(t.Context(), botRepo, botPassAt.Add(-time.Hour), botPassAt)
	if err != nil || len(causes) != 1 || causes[0].Verdict != "unknown" || len(causes[0].Named) != 0 {
		t.Fatalf("truncation did not immediately publish unknown: %+v, %v", causes, err)
	}
	gh.changes[1] = change(1, "a/a.go")
	expireOutcomeClaim(t, pool)
	bot.Step(t.Context())
	causes, err = s.RunCausesBetween(t.Context(), botRepo, botPassAt.Add(-time.Hour), botPassAt)
	if err != nil || len(causes) != 1 || causes[0].Verdict != "unknown" {
		t.Fatalf("final truncation record changed: %+v, %v", causes, err)
	}
	if text := logs.String(); !strings.Contains(text, "truncated") || !strings.Contains(text, "run=21") || !strings.Contains(text, "attempt=1") {
		t.Fatalf("unknown log does not identify truncation and the attempt: %s", text)
	}
}

type artifactReadFailure struct{ mergebot.GitHubReads }

func (r artifactReadFailure) FailedTargets(context.Context, string, mergebot.GroupRun) (mergebot.RunFailures, error) {
	return mergebot.RunFailures{}, errors.New("injected unreadable artifact")
}

func TestCauseReadsRetryUntilOutcomeReachEnds(t *testing.T) {
	t.Parallel()
	for _, artifact := range []bool{false, true} {
		name := "member changes"
		if artifact {
			name = "artifact"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			requireDatabaseInCI(t)
			pool := storetest.Open(t).Pool
			s := mergebotstore.New(pool)
			gh := newFakeReads(t)
			queueRead(t, pool, botRepo, botPassAt.Add(-time.Hour), group("g", 1, 1))
			completed := botPassAt.Add(-30 * time.Minute)
			gh.runs["g"] = []mergebot.GroupRun{{ID: 21, Attempt: 1, Completed: true, Conclusion: "failure", CompletedAt: completed}}
			gh.files[21] = [][]byte{failedTargets(t, true, aTest)}
			gh.changes[1] = change(1, "a/a.go")
			var reads mergebot.GitHubReads = causeReads{GitHubReads: gh, unread: true}
			if artifact {
				reads = artifactReadFailure{GitHubReads: gh}
			}
			var logs logtest.Buffer
			now := &clock{now: botPassAt}
			bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: s, GitHub: reads, Now: now.Now, Log: slog.New(slog.NewTextHandler(&logs, nil))}
			evaluate(t, pool, bot)
			for index, at := range []time.Time{botPassAt, completed.Add(mergebot.OutcomeReach - time.Nanosecond)} {
				if index > 0 {
					expireOutcomeClaim(t, pool)
				}
				now.set(at)
				bot.OnPass(t.Context(), botRepo)
				bot.Step(t.Context())
				causes, err := s.RunCausesBetween(t.Context(), botRepo, botPassAt.Add(-time.Hour), botPassAt)
				if err != nil || len(causes) != 0 {
					t.Fatalf("read failure published unknown before reach ended: %+v, %v", causes, err)
				}
			}
			now.set(completed.Add(mergebot.OutcomeReach))
			bot.OnPass(t.Context(), botRepo)
			expireOutcomeClaim(t, pool)
			bot.Step(t.Context())
			causes, err := s.RunCausesBetween(t.Context(), botRepo, botPassAt.Add(-time.Hour), botPassAt)
			if err != nil || len(causes) != 1 || causes[0].Verdict != "unknown" || len(causes[0].Named) != 0 || !causes[0].At.Equal(completed) {
				t.Fatalf("read failure at reach end did not publish one unknown: %+v, %v", causes, err)
			}
			expireOutcomeClaim(t, pool)
			bot.Step(t.Context())
			causes, err = s.RunCausesBetween(t.Context(), botRepo, botPassAt.Add(-time.Hour), botPassAt)
			if err != nil || len(causes) != 1 {
				t.Fatalf("final unknown was not insert-once: %+v, %v", causes, err)
			}
			if text := logs.String(); !strings.Contains(text, "recovery reach") || !strings.Contains(text, "run=21") || !strings.Contains(text, "attempt=1") {
				t.Fatalf("unknown log does not identify exhausted reads and the attempt: %s", text)
			}
		})
	}
}

func TestUnreadableArtifactCanRecoverBeforeReachEnds(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	pool := storetest.Open(t).Pool
	s := mergebotstore.New(pool)
	gh := newFakeReads(t)
	queueRead(t, pool, botRepo, botPassAt.Add(-time.Hour), group("g", 1, 1))
	gh.runs["g"] = []mergebot.GroupRun{{ID: 21, Attempt: 1, Completed: true, Conclusion: "failure", CompletedAt: botPassAt.Add(-30 * time.Minute)}}
	gh.files[21] = [][]byte{failedTargets(t, true, aTest)}
	gh.changes[1] = change(1, "a/a.go")
	bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: s, GitHub: artifactReadFailure{GitHubReads: gh}, Now: func() time.Time { return botPassAt }}
	evaluate(t, pool, bot)
	bot.Step(t.Context())
	causes, err := s.RunCausesBetween(t.Context(), botRepo, botPassAt.Add(-time.Hour), botPassAt)
	if err != nil || len(causes) != 0 {
		t.Fatalf("failed artifact read published a cause: %+v, %v", causes, err)
	}
	bot.GitHub = gh
	expireOutcomeClaim(t, pool)
	bot.Step(t.Context())
	causes, err = s.RunCausesBetween(t.Context(), botRepo, botPassAt.Add(-time.Hour), botPassAt)
	if err != nil || len(causes) != 1 || causes[0].Verdict != "leaves" {
		t.Fatalf("artifact read did not recover: %+v, %v", causes, err)
	}
}
