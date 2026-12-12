package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/listenerwire"
)

// spreadFollowers is how many sessions spreadInterests gives the broad topics, and spreadOthers how
// many follow topics of their own.
const (
	spreadFollowers = 50
	spreadOthers    = 2000
	spreadStopped   = 20
)

// spreadSubjects are the subjects the tests below match: the two broad topics the followers of
// spreadInterests follow, one of a hundred team topics others share, one session's inbox in its
// old form and in its new, and a topic nobody follows.
var spreadSubjects = []string{
	"notifications.team.broad",
	"notifications.github.broad.pr.1",
	"notifications.team.squad-07",
	contracts.LegacyAgentSubject("ses_other_0042"),
	contracts.AgentSubject("INFRA", "ses_other_0042"),
	"notifications.slack.nobody",
}

// spreadInterests is the interest rows of the tests below, the live ones on machines machines by
// turns: spreadFollowers sessions that follow a team topic as it is spelled and a GitHub
// repository through a wildcard; spreadOthers sessions that each follow their own inbox, one of a
// hundred team topics, one of a hundred repositories through a wildcard, and, one in ten, the
// first pull request of every repository through a "*"; and spreadStopped stopped rows, which name
// no machine (Interest.Stopped), on the broad team topic or one of the hundred.
func spreadInterests(machines int, withFollowers bool) map[string]Interest {
	machine := func(i int) string { return fmt.Sprintf("machine-%02d", i%machines) }
	rows := map[string]Interest{}
	put := func(id, machineID string, topics ...string) {
		rows[id] = Interest{SessionID: id, MachineID: machineID, Topics: topics, Stopped: machineID == ""}
	}
	if withFollowers {
		for i := range spreadFollowers {
			id := fmt.Sprintf("ses_follower_%02d", i)
			put(id, machine(i), contracts.LegacyAgentSubject(id), "notifications.team.broad", "notifications.github.broad.>")
		}
	}
	for i := range spreadOthers {
		id := fmt.Sprintf("ses_other_%04d", i)
		topics := []string{
			contracts.LegacyAgentSubject(id),
			fmt.Sprintf("notifications.team.squad-%02d", i%100),
			fmt.Sprintf("notifications.github.repo-%02d.>", i%100),
		}
		if i%10 == 0 {
			topics = append(topics, "notifications.github.*.pr.1")
		}
		put(id, machine(i), topics...)
	}
	for i := range spreadStopped {
		topic := fmt.Sprintf("notifications.team.squad-%02d", i)
		if i%2 == 0 {
			topic = "notifications.team.broad"
		}
		put(fmt.Sprintf("ses_stopped_%02d", i), "", topic)
	}
	return rows
}

// indexOf is a subject index of rows.
func indexOf(rows map[string]Interest) *subjectIndex {
	x := newSubjectIndex()
	for key, item := range rows {
		x.set(key, item)
	}
	return x
}

// walkAllMachines is how many nodes one all-machines match of subject enters in x, and the sorted
// keys it visits, each once.
func walkAllMachines(x *subjectIndex, subject string) (int, []string) {
	var keys []string
	nodes := x.matchAllMachines(subject, func(key string) {
		if !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	})
	slices.Sort(keys)
	return nodes, keys
}

// followingKeys is the sorted keys of rows, on whatever machine, whose topics, in one of their
// forms (contracts.TopicForms, as the index stores them), match subject by listenerwire.Match.
func followingKeys(rows map[string]Interest, subject string) []string {
	keys := []string{}
	for key, item := range rows {
		if slices.ContainsFunc(item.Topics, func(topic string) bool {
			return slices.ContainsFunc(contracts.TopicForms(topic), func(form string) bool { return listenerwire.Match(form, subject) })
		}) {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}

// onMachine is those of keys whose rows name machine, in their order.
func onMachine(rows map[string]Interest, keys []string, machine string) []string {
	return slices.DeleteFunc(slices.Clone(keys), func(key string) bool { return rows[key].MachineID != machine })
}

// The match for every machine, which a publish's recipient count reads (matchAllMachines), walks
// one tree whatever the machines its rows lie on: over the same rows, a match enters as many nodes
// with the live rows on one machine as with them on 50, and visits the same keys, each of a row
// that follows the subject. Removing rows keeps that tree in step with the machines' trees: once
// the followers are removed, a match enters as many nodes as over an index that never held them,
// on 1 machine and on 50.
func TestMatchAllMachinesCostsOneWalkWhateverTheMachines(t *testing.T) {
	t.Parallel()
	rows := spreadInterests(1, true)
	one, fifty := indexOf(rows), indexOf(spreadInterests(50, true))
	for _, subject := range spreadSubjects {
		nodesOne, keysOne := walkAllMachines(one, subject)
		nodesFifty, keysFifty := walkAllMachines(fifty, subject)
		if nodesFifty != nodesOne {
			t.Errorf("a match of %s enters %d nodes with the rows on 50 machines and %d with them on 1, want one walk's whatever the machines", subject, nodesFifty, nodesOne)
		}
		want := followingKeys(rows, subject)
		if !slices.Equal(keysOne, want) || !slices.Equal(keysFifty, want) {
			t.Errorf("a match of %s visits %d keys on 1 machine and %d on 50, want the %d rows that follow it: %v and %v, want %v",
				subject, len(keysOne), len(keysFifty), len(want), keysOne, keysFifty, want)
		}
	}

	for i := range spreadFollowers {
		key := fmt.Sprintf("ses_follower_%02d", i)
		one.remove(key)
		fifty.remove(key)
	}
	neverOne, neverFifty := indexOf(spreadInterests(1, false)), indexOf(spreadInterests(50, false))
	for _, subject := range spreadSubjects {
		removedOne, _ := walkAllMachines(one, subject)
		removedFifty, keys := walkAllMachines(fifty, subject)
		freshOne, _ := walkAllMachines(neverOne, subject)
		freshFifty, _ := walkAllMachines(neverFifty, subject)
		if removedOne != freshOne || removedFifty != freshFifty || removedFifty != removedOne {
			t.Errorf("with the followers removed a match of %s enters %d nodes on 1 machine and %d on 50; an index that never held them enters %d and %d: want one count",
				subject, removedOne, removedFifty, freshOne, freshFifty)
		}
		if slices.ContainsFunc(keys, func(key string) bool { return strings.HasPrefix(key, "ses_follower_") }) {
			t.Errorf("with the followers removed a match of %s still visits %v", subject, keys)
		}
	}
}

// Beside the tree of every machine's rows, each machine's own reads answer as before, with the
// rows of 50 machines: Registry.Match of a machine answers that machine's rows that follow the
// subject, each once, and no other machine's; MatchStopped answers the stopped rows, which name no
// machine; AnyStopped finds a stopped row that follows the subject and satisfies its test, and no
// live row. So they answer after a row moves to another machine and after a row goes.
func TestAMachinesMatchStillAnswersOnlyItsOwnInterests(t *testing.T) {
	t.Parallel()
	rows := spreadInterests(50, true)
	r := holding(t, rows)
	machines := []string{"machine-unknown"}
	for i := range 50 {
		machines = append(machines, fmt.Sprintf("machine-%02d", i))
	}
	requireOwnAnswers := func(step string) {
		t.Helper()
		for _, subject := range spreadSubjects {
			following := followingKeys(rows, subject)
			for _, machine := range machines {
				if got, want := interestIDs(r.Match(machine, subject)), onMachine(rows, following, machine); !slices.Equal(got, want) {
					t.Fatalf("%s: Match(%s, %s) = %v, want that machine's rows that follow it, each once: %v", step, machine, subject, got, want)
				}
			}
			if got, want := interestIDs(r.MatchStopped(subject)), onMachine(rows, following, ""); !slices.Equal(got, want) {
				t.Fatalf("%s: MatchStopped(%s) = %v, want the stopped rows that follow it: %v", step, subject, got, want)
			}
			for key, item := range rows {
				follows := slices.Contains(following, key)
				if got, want := r.AnyStopped(subject, func(id string) bool { return id == key }), item.Stopped && follows; got != want {
					t.Fatalf("%s: AnyStopped(%s) of %s (stopped %t, following %t) = %t, want %t", step, subject, key, item.Stopped, follows, got, want)
				}
			}
		}
	}
	requireOwnAnswers("the rows as written")

	moved := rows["ses_follower_03"]
	moved.MachineID = "machine-04"
	rows["ses_follower_03"] = moved
	interestCache{r}.Apply(kvwatch.Entry{Key: moved.SessionID, Value: interestFixture(t, moved.SessionID, moved, r.now), Revision: 2}, kvwatch.Read{})
	delete(rows, "ses_follower_05")
	interestCache{r}.Apply(kvwatch.Entry{Key: "ses_follower_05", Revision: 2, Op: kvwatch.OpDelete}, kvwatch.Read{})
	if _, held := r.Cached("ses_follower_05"); held {
		t.Fatal("the deleted row of ses_follower_05 is still cached, so the case below would not read a removal")
	}
	requireOwnAnswers("a row moved to another machine and a row gone")
	if got, want := interestIDs(r.MatchAllMachines("notifications.team.broad")), followingKeys(rows, "notifications.team.broad"); !slices.Equal(got, want) {
		t.Fatalf("MatchAllMachines after the move and the removal = %v, want each row that follows the topic once: %v", got, want)
	}
}

// interestIDs is the sorted session ids of items, a repeat kept, so a read that answers a session
// twice differs from the ids it should answer.
func interestIDs(items []Interest) []string {
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.SessionID)
	}
	slices.Sort(ids)
	return ids
}
