package store

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

const indexWalkFollowers = 50

var (
	indexWalkTopics  = []string{"notifications.team.broad", "notifications.github.broad.pr.1"}
	indexWalkFollows = []string{"notifications.team.broad", "notifications.github.broad.>"}
)

var indexWalkNearMisses = [...]string{
	"notifications.github.broad.pr.1.*",
	"notifications.github.broad.pr.*.review",
	"notifications.github.broad.*.1.comment",
	"notifications.github.broad.*.*.mention",
	"notifications.github.*.pr.1.*",
	"notifications.github.*.pr.*.review",
	"notifications.github.*.*.1.comment",
	"notifications.github.*.*.*.mention",
	"notifications.team.*.oncall",
}

func indexWalkFollower(i int) string {
	return fmt.Sprintf("ses_bench_follower_%02d", i)
}

func indexWalkPopulation(remembered int, add func(sessionID string, topics []string)) {
	for i := range indexWalkFollowers {
		id := indexWalkFollower(i)
		add(id, append([]string{contracts.LegacyAgentSubject(id)}, indexWalkFollows...))
	}
	for i := range remembered {
		id := fmt.Sprintf("ses_bench_remembered_%06d", i)
		add(id, []string{
			contracts.LegacyAgentSubject(id),
			fmt.Sprintf("notifications.github.repo-%03d.>", i%1000),
			fmt.Sprintf("notifications.team.squad-%03d", i%1000),
			indexWalkNearMisses[i%len(indexWalkNearMisses)],
		})
	}
}

type indexWalkReading struct {
	nodes int
	keys  []string
}

func readIndexWalks(remembered int) map[string]indexWalkReading {
	x := newSubjectIndex()
	indexWalkPopulation(remembered, x.set)
	readings := make(map[string]indexWalkReading, len(indexWalkTopics))
	for _, topic := range indexWalkTopics {
		keys := []string{}
		nodes := x.match(topic, func(key string) { keys = append(keys, key) })
		slices.Sort(keys)
		readings[topic] = indexWalkReading{nodes: nodes, keys: keys}
	}
	return readings
}

func keysApart(got, want []string) (extra, missing []string) {
	i, j := 0, 0
	for i < len(got) || j < len(want) {
		switch {
		case j == len(want) || (i < len(got) && got[i] < want[j]):
			extra = append(extra, got[i])
			i++
		case i == len(got) || want[j] < got[i]:
			missing = append(missing, want[j])
			j++
		default:
			i++
			j++
		}
	}
	return extra, missing
}

func TestIndexWalkWorkIsIndependentOfPopulation(t *testing.T) {
	t.Parallel()
	followers := make([]string, 0, indexWalkFollowers)
	for i := range indexWalkFollowers {
		followers = append(followers, indexWalkFollower(i))
	}
	const few, many = 1000, 4000
	references := readIndexWalks(few)
	for remembered, readings := range map[int]map[string]indexWalkReading{few: references, many: readIndexWalks(many)} {
		for _, topic := range indexWalkTopics {
			got, want := readings[topic], references[topic]
			t.Logf("%s, remembered=%d: the walk entered %d nodes (reference %d) and emitted %d keys", topic, remembered, got.nodes, want.nodes, len(got.keys))
			if got.nodes != want.nodes {
				t.Errorf("%s, remembered=%d: the walk entered %d nodes, want the reference's %d (remembered=%d)", topic, remembered, got.nodes, want.nodes, few)
			}
			if extra, missing := keysApart(got.keys, followers); len(extra) > 0 || len(missing) > 0 {
				t.Errorf("%s, remembered=%d: the walk emitted %d keys, want the %d followers alone, each once: %d extra or repeated (first %v), %d missing (first %v)",
					topic, remembered, len(got.keys), len(followers),
					len(extra), extra[:min(len(extra), 10)], len(missing), missing[:min(len(missing), 10)])
			}
		}
	}
}
