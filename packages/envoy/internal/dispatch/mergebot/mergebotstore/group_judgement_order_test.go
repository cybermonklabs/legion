package mergebotstore_test

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
)

func TestTemporalGroupReadsOrderByJudgementDespiteReversedClocks(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	const repo = "acme/widgets"
	first := group(t, pool, repo, day.Add(2*time.Hour))
	first.Judgement = 1
	second := group(t, pool, repo, day.Add(time.Hour))
	second.Judgement = 2
	future := group(t, pool, repo, day.Add(4*time.Hour))
	future.Judgement = 3
	for _, g := range []mergebot.Group{first, second, future} {
		record(t, s, g)
	}
	t.Run("latest before cut", func(t *testing.T) {
		got, held, err := s.GroupAtOrBefore(t.Context(), repo, day.Add(3*time.Hour), nil, nil)
		if err != nil || !held || got.ID != second.ID {
			t.Fatalf("temporal read follows pod clocks instead of judgement: %+v, %t, %v", got, held, err)
		}
	})
	t.Run("day order", func(t *testing.T) {
		got, err := s.DayGroups(t.Context(), repo, day)
		if err != nil || len(got) != 3 || got[0].Judgement != 1 || got[1].Judgement != 2 || got[2].Judgement != 3 {
			t.Fatalf("day groups follow reversed clocks: %+v, %v", got, err)
		}
	})
}
