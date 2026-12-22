package store

import (
	"fmt"
	"runtime"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// indexWalkFollowers is how many sessions of indexWalkPopulation follow indexWalkTopics.
const indexWalkFollowers = 50

// indexWalkTopics are the topics TestIndexWalkWorkIsIndependentOfPopulationAndMachines walks each
// index for, and indexWalkFollows the topics each follower follows them by: the counted topics of
// BenchmarkRecipientCountsOnBroadTopics and its followers' topics (cmd/listener's broadTopics and
// broadFollows). The team topic is followed as it is spelled, the GitHub topic through a wildcard.
var (
	indexWalkTopics  = []string{"notifications.team.broad", "notifications.github.broad.pr.1"}
	indexWalkFollows = []string{"notifications.team.broad", "notifications.github.broad.>"}
)

// indexWalkNearMisses are the nine patterns the remembered sessions of indexWalkPopulation follow
// by turns, in the order of the nearMisses of cmd/listener's broadTopicRecords. Each is a topic of
// indexWalkTopics with one token more, so it matches neither topic, and with none, some or all of
// that topic's last tokens replaced by "*", so a walk of the topic enters every branch they add,
// down to the topic's last token.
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

// indexWalkFollower is the session id of follower i of indexWalkPopulation.
func indexWalkFollower(i int) string {
	return fmt.Sprintf("ses_bench_follower_%02d", i)
}

// indexWalkPopulation calls add with each session of the population that cmd/listener's
// broadTopicRecords builds for BenchmarkRecipientCountsOnBroadTopics, stated again here because
// this package cannot import that one. First come indexWalkFollowers sessions, each following its
// own agent subject and indexWalkFollows. Then come remembered sessions that follow neither
// counted topic, each following its own agent subject, one of a thousand team topics, a wildcard
// over one of a thousand GitHub repositories, and indexWalkNearMisses[i%9]. Session i of each
// group lies on machine i%machines, so the sessions and their topics are the same on 1 machine as
// on 50, and only the machines they name differ. It calls add rather than returning the sessions,
// so a caller holds them only in the index it fills.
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

// indexWalkForm is one production form of the subject index that a recipient count walks. build
// fills a new index of that form with indexWalkPopulation and returns its walk, which calls visit
// with each key it emits, a repeat kept, and returns how many nodes it entered
// (subjectNode.match).
type indexWalkForm struct {
	name  string
	build func(remembered, machines int) (walk func(topic string, visit func(key string)) int)
}

// indexWalkReading is what one walk of a topic did: how many nodes it entered, and the keys it
// emitted, sorted, a repeat kept.
type indexWalkReading struct {
	nodes int
	keys  []string
}

// readIndexWalks builds form's index over the population of remembered sessions on machines,
// walks it once for each of indexWalkTopics, and returns each walk's reading by topic. Nothing it
// returns reaches the index, so the index can be collected once it returns.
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

// keysApart is the keys of got that want lacks, a repeat among them, and the keys of want that
// got lacks. Both must be sorted.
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

// A recipient count's walk of either production form of the subject index enters the same nodes
// and emits the topic's followers alone, each once, whatever the number of remembered sessions
// that follow neither counted topic and whatever the number of machines they lie on. The
// population is BenchmarkRecipientCountsOnBroadTopics's (indexWalkPopulation), with 20,000 and
// with 200,000 remembered sessions, each on 1 machine and on 50. The forms are the interest
// registry's (newSubjectIndex, walked for every machine by matchAllMachines) and the known-session
// store's (NewTopicMatcher, walked as TopicMatcher.Match walks it, but with every emission kept).
// Each walk's node count, which subjectNode.match returns, must equal that form's and topic's
// count with 20,000 remembered sessions on 1 machine, and the keys it emits must be the 50
// followers exactly. A walk of each machine's tree in turn enters the nodes of every tree, so its
// count on 50 machines is larger than on 1, and this test fails on it.
//
// The test times nothing and asserts no wall time: it reads the work of the walk itself, beside
// the recipient-count benchmark that times the count, not instead of it.
//
//nolint:paralleltest // it calls runtime.GC, which the whole test process shares, between configurations, so it holds one subject index of 200,050 keys at a time and no parallel test's memory adds to that peak.
func TestIndexWalkWorkIsIndependentOfPopulationAndMachines(t *testing.T) {
	forms := []indexWalkForm{
		{
			// Registry indexes each cached row under its session id, and a count reads the walk of
			// every machine's keys (Registry.MatchAllMachines).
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
			// session.KnownSessions indexes each record under its session id, with no machine, and
			// a count reads the walk TopicMatcher.Match makes. That walk goes through oncePerKey,
			// which would hide a key emitted twice, so this one calls visit with every emission.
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
	// The first configuration is the reference each one's node counts must equal.
	configurations := []struct{ remembered, machines int }{
		{remembered: 20_000, machines: 1},
		{remembered: 20_000, machines: 50},
		{remembered: 200_000, machines: 1},
		{remembered: 200_000, machines: 50},
	}
	reference := configurations[0]

	for _, form := range forms {
		var references map[string]indexWalkReading
		for _, c := range configurations {
			// Collect the index of the previous configuration before building the next, so no
			// more than one index is alive at a time.
			runtime.GC()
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
