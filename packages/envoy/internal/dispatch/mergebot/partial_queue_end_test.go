package mergebot_test

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestReviewPartialQueueDoesNotEndAHead(t *testing.T) {
	for _, partial := range []bool{false, true} {
		name := "control completely empty queue establishes removal"
		if partial {
			name = "unread queue entry may still be the named head"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := storetest.Open(t).Pool
			s := mergebotstore.New(pool)
			gh := newFakeReads(t)
			queueRead(t, pool, botRepo, botPassAt.Add(-time.Hour), group("g", 1, 1))
			if partial {
				queueRead(t, pool, botRepo, botPassAt.Add(-30*time.Minute), mergebot.QueueGroup{GroupSHA: "g", Entries: []mergebot.QueueEntry{{Position: 1}}})
			} else {
				queueRead(t, pool, botRepo, botPassAt.Add(-30*time.Minute))
			}
			gh.pulls[1] = mergebot.PullRequestState{Head: botHead(1)}
			gh.runs["g"] = []mergebot.GroupRun{{ID: 21, Attempt: 1, Completed: true, Conclusion: "success", CompletedAt: botPassAt.Add(-31 * time.Minute)}}
			bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: s, GitHub: gh, Now: func() time.Time { return botPassAt }}
			evaluate(t, pool, bot)
			bot.Step(t.Context())
			outcomes, err := s.OutcomesBetween(t.Context(), botRepo, botPassAt.Add(-time.Hour), botPassAt)
			if err != nil {
				t.Fatal(err)
			}
			if partial {
				if len(outcomes) != 0 {
					t.Fatalf("unread membership counted as a proven queue exit: %+v", outcomes)
				}
			} else if len(outcomes) != 1 || outcomes[0].Kind != mergebot.OutcomeLeftOther {
				t.Fatalf("complete-empty control: %+v", outcomes)
			}
		})
	}
}

func TestPartialQueueWaitsForACompleteReadBeforeEndingTheHead(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	s := mergebotstore.New(pool)
	gh := newFakeReads(t)
	queueRead(t, pool, botRepo, botPassAt.Add(-time.Hour), group("g", 1, 1))
	queueRead(t, pool, botRepo, botPassAt.Add(-40*time.Minute), mergebot.QueueGroup{GroupSHA: "g", Entries: []mergebot.QueueEntry{{Position: 1}}})
	gh.pulls[1] = mergebot.PullRequestState{Head: botHead(1)}
	gh.runs["g"] = []mergebot.GroupRun{{ID: 21, Attempt: 1, Completed: true, Conclusion: "success", CompletedAt: botPassAt.Add(-45 * time.Minute)}}
	bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: s, GitHub: gh, Now: func() time.Time { return botPassAt }}
	evaluate(t, pool, bot)
	bot.Step(t.Context())
	if got := recordedOutcomes(t, s); len(got) != 0 {
		t.Fatalf("first incomplete read ended the head: %v", got)
	}
	queueRead(t, pool, botRepo, botPassAt.Add(-30*time.Minute), mergebot.QueueGroup{GroupSHA: "g", Entries: []mergebot.QueueEntry{{Number: 1, Position: 1}}})
	expireOutcomeClaim(t, pool)
	bot.Step(t.Context())
	if got := recordedOutcomes(t, s); len(got) != 0 {
		t.Fatalf("second incomplete read ended the head: %v", got)
	}
	gone := botPassAt.Add(-10 * time.Minute)
	queueRead(t, pool, botRepo, gone, group("other", 1, 2))
	expireOutcomeClaim(t, pool)
	bot.Step(t.Context())
	outcomes, err := s.OutcomesBetween(t.Context(), botRepo, botPassAt.Add(-time.Hour), botPassAt)
	if err != nil || len(outcomes) != 1 || outcomes[0].Kind != mergebot.OutcomeLeftOther || !outcomes[0].At.Equal(gone) || outcomes[0].Run != 21 {
		t.Fatalf("complete read did not establish the later exit: %+v, %v", outcomes, err)
	}
}

func TestIncompleteQueueCanBeResolvedByTheHeadMerging(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	s := mergebotstore.New(pool)
	gh := newFakeReads(t)
	queueRead(t, pool, botRepo, botPassAt.Add(-time.Hour), group("g", 1, 1))
	queueRead(t, pool, botRepo, botPassAt.Add(-30*time.Minute), mergebot.QueueGroup{GroupSHA: "unknown", Entries: []mergebot.QueueEntry{{Position: 1}}})
	gh.pulls[1] = mergebot.PullRequestState{Head: botHead(1)}
	bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: s, GitHub: gh, Now: func() time.Time { return botPassAt }}
	evaluate(t, pool, bot)
	bot.Step(t.Context())
	if got := recordedOutcomes(t, s); len(got) != 0 {
		t.Fatalf("unmerged head ended: %v", got)
	}
	mergedAt := botPassAt.Add(-5 * time.Minute)
	gh.pulls[1] = mergebot.PullRequestState{Head: botHead(1), Merged: true, MergedAt: mergedAt}
	expireOutcomeClaim(t, pool)
	bot.Step(t.Context())
	outcomes, err := s.OutcomesBetween(t.Context(), botRepo, botPassAt.Add(-time.Hour), botPassAt)
	if err != nil || len(outcomes) != 1 || outcomes[0].Kind != mergebot.OutcomeLanded || !outcomes[0].At.Equal(mergedAt) || outcomes[0].Run != 0 || outcomes[0].GroupSHA != "" {
		t.Fatalf("independent merge was not recorded without invented run/group: %+v, %v", outcomes, err)
	}
}

func TestUnobservedQueueEndExpiresWithoutAnInventedOutcome(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	s := mergebotstore.New(pool)
	gh := newFakeReads(t)
	uncertainAt := botPassAt.Add(-30 * time.Minute)
	queueRead(t, pool, botRepo, botPassAt.Add(-time.Hour), group("g", 1, 1))
	queueRead(t, pool, botRepo, uncertainAt, mergebot.QueueGroup{GroupSHA: "g", Entries: []mergebot.QueueEntry{{Position: 1}}})
	gh.pulls[1] = mergebot.PullRequestState{Head: botHead(1)}
	now := &clock{now: botPassAt}
	var logs bytes.Buffer
	bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: s, GitHub: gh, Now: now.Now, Log: slog.New(slog.NewTextHandler(&logs, nil))}
	evaluate(t, pool, bot)
	bot.Step(t.Context())
	if got := recordedOutcomes(t, s); len(got) != 0 {
		t.Fatalf("incomplete read invented an early outcome: %v", got)
	}
	now.set(uncertainAt.Add(mergebot.OutcomeReach))
	bot.OnPass(t.Context(), botRepo)
	expireOutcomeClaim(t, pool)
	bot.Step(t.Context())
	if got := recordedOutcomes(t, s); len(got) != 0 {
		t.Fatalf("recovery expiry invented an outcome: %v", got)
	}
	before := 0
	for _, read := range gh.reads() {
		if read == "pull 1" {
			before++
		}
	}
	expireOutcomeClaim(t, pool)
	bot.Step(t.Context())
	after := 0
	for _, read := range gh.reads() {
		if read == "pull 1" {
			after++
		}
	}
	if after != before {
		t.Fatalf("unobserved end was retained past its reach: before=%d after=%d", before, after)
	}
	text := logs.String()
	for _, fact := range []string{"level=WARN", "repo=" + botRepo, "number=1", "head=" + botHead(1), "waited=24h0m0s"} {
		if !strings.Contains(text, fact) {
			t.Fatalf("expiry log does not name %q: %s", fact, text)
		}
	}
	if strings.Count(text, "unobserved queue end expired") != 1 {
		t.Fatalf("expiry did not emit exactly one warning: %s", text)
	}
}
