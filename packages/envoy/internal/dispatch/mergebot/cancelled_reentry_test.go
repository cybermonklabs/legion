package mergebot_test

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestUnboundCancelledDepartureRemainsWhenTheSameHeadLaterMerges(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	s := mergebotstore.New(pool)
	gh := newFakeReads(t)
	bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: s, GitHub: gh, Now: func() time.Time { return botPassAt }}
	queueRead(t, pool, botRepo, botPassAt.Add(-time.Hour), group("cancelled", 1, 1))
	queueRead(t, pool, botRepo, botPassAt.Add(-50*time.Minute))
	gh.pulls[1] = mergebot.PullRequestState{Head: botHead(1)}
	gh.runs["cancelled"] = []mergebot.GroupRun{{ID: 1, Attempt: 1, Completed: true, Conclusion: "cancelled"}}
	evaluate(t, pool, bot)
	bot.Step(t.Context())
	first := recordedOutcomes(t, s)
	if len(first) != 1 {
		t.Fatalf("proved removal without failure authority was not recorded: %v", first)
	}
	queueRead(t, pool, botRepo, botPassAt.Add(-40*time.Minute), group("landed", 1, 1))
	queueRead(t, pool, botRepo, botPassAt.Add(-20*time.Minute))
	gh.pulls[1] = mergebot.PullRequestState{Head: botHead(1), Merged: true, MergedAt: botPassAt.Add(-25 * time.Minute)}
	gh.runs["landed"] = []mergebot.GroupRun{{ID: 2, Attempt: 1, Completed: true, Conclusion: "success"}}
	expireOutcomeClaim(t, pool)
	bot.Step(t.Context())
	got, err := s.OutcomesBetween(t.Context(), botRepo, botPassAt.Add(-24*time.Hour), botPassAt.Add(time.Hour))
	if err != nil || len(got) != 1 || got[0].Kind != mergebot.OutcomeLeftOther || got[0].Run != 0 || !got[0].At.Equal(botPassAt.Add(-50*time.Minute)) {
		t.Fatalf("later merge replaced the first proved removal: %+v, %v", got, err)
	}
}
