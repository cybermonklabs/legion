package mergebot_test

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestMergeBotRecordsEveryJudgedBaseInOrder(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	s := mergebotstore.New(pool)
	now := &clock{now: botPassAt}
	bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: s, GitHub: newFakeReads(t), Now: now.Now}
	input := botInput(nil, 4)
	deliverEvaluation(t, pool, bot, botRepo, input.Snapshot, input.Evaluation)
	now.set(botPassAt.Add(time.Second))
	input.Snapshot.BaseSHA = "second-base"
	deliverEvaluation(t, pool, bot, botRepo, input.Snapshot, input.Evaluation)
	bot.Step(t.Context())
	groups, err := s.DayGroups(t.Context(), botRepo, botPassAt)
	if err != nil || len(groups) != 2 || groups[0].BaseSHA != botBaseSHA || groups[1].BaseSHA != "second-base" {
		t.Fatalf("judged passes replaced or reordered: %+v, %v", groups, err)
	}
}
