package store

import (
	"fmt"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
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

func indexWalkPopulation(remembered, machines int, add func(sessionID, machineID string, topics []string)) {
	machine := func(i int) string { return fmt.Sprintf("bench-machine-%02d", i%machines) }
	for i := range indexWalkFollowers {
		id := indexWalkFollower(i)
		add(id, machine(i), append([]string{contracts.LegacyAgentSubject(id)}, indexWalkFollows...))
	}
	for i := range remembered {
		id := fmt.Sprintf("ses_bench_remembered_%06d", i)
		add(id, machine(i), []string{
			contracts.LegacyAgentSubject(id),
			fmt.Sprintf("notifications.github.repo-%03d.>", i%1000),
			fmt.Sprintf("notifications.team.squad-%03d", i%1000),
			indexWalkNearMisses[i%len(indexWalkNearMisses)],
		})
	}
}

type indexWalkForm struct {
	name  string
	build func(remembered, machines int) (walk func(topic string, visit func(key string)) int)
}

type indexWalkReading struct {
	nodes int
	keys  []string
}

func readIndexWalks(form indexWalkForm, remembered, machines int) map[string]indexWalkReading {
	walk := form.build(remembered, machines)
	readings := make(map[string]indexWalkReading, len(indexWalkTopics))
	for _, topic := range indexWalkTopics {
		keys := []string{}
		nodes := walk(topic, func(key string) { keys = append(keys, key) })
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

func TestIndexWalkWorkIsIndependentOfPopulationAndMachines(t *testing.T) {
	t.Parallel()
	forms := []indexWalkForm{
		{
			name: "interest registry",
			build: func(remembered, machines int) func(string, func(string)) int {
				x := newSubjectIndex()
				indexWalkPopulation(remembered, machines, func(sessionID, machineID string, topics []string) {
					x.set(sessionID, Interest{SessionID: sessionID, MachineID: machineID, Topics: topics})
				})
				return x.matchAllMachines
			},
		},
		{
			name: "known-session store",
			build: func(remembered, machines int) func(string, func(string)) int {
				m := NewTopicMatcher()
				indexWalkPopulation(remembered, machines, func(sessionID, _ string, topics []string) {
					m.Set(sessionID, topics)
				})
				return func(topic string, visit func(string)) int { return m.index.match("", topic, visit) }
			},
		},
	}
	followers := make([]string, 0, indexWalkFollowers)
	for i := range indexWalkFollowers {
		followers = append(followers, indexWalkFollower(i))
	}
	configurations := []struct{ remembered, machines int }{
		{remembered: 1000, machines: 1},
		{remembered: 1000, machines: 50},
		{remembered: 4000, machines: 1},
		{remembered: 4000, machines: 50},
	}
	reference := configurations[0]

	for _, form := range forms {
		var references map[string]indexWalkReading
		for _, c := range configurations {
			readings := readIndexWalks(form, c.remembered, c.machines)
			if references == nil {
				references = readings
			}
			for _, topic := range indexWalkTopics {
				got, want := readings[topic], references[topic]
				t.Logf("%s, %s, remembered=%d machines=%d: the walk entered %d nodes (reference %d) and emitted %d keys",
					form.name, topic, c.remembered, c.machines, got.nodes, want.nodes, len(got.keys))
				if got.nodes != want.nodes {
					t.Errorf("%s, %s, remembered=%d machines=%d: the walk entered %d nodes, want the reference's %d (remembered=%d machines=%d)",
						form.name, topic, c.remembered, c.machines, got.nodes, want.nodes, reference.remembered, reference.machines)
				}
				if extra, missing := keysApart(got.keys, followers); len(extra) > 0 || len(missing) > 0 {
					t.Errorf("%s, %s, remembered=%d machines=%d: the walk emitted %d keys, want the %d followers alone, each once: %d extra or repeated (first %v), %d missing (first %v)",
						form.name, topic, c.remembered, c.machines, len(got.keys), len(followers),
						len(extra), extra[:min(len(extra), 10)], len(missing), missing[:min(len(missing), 10)])
				}
			}
		}
	}
}
