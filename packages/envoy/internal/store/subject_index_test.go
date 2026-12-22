package store

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/routing"
)

// indexMatches is the sorted keys of machineID that index matches subject with, each once.
func indexMatches(x *subjectIndex, machineID, subject string) []string {
	var keys []string
	x.match(machineID, subject, func(key string) {
		if !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	})
	slices.Sort(keys)
	return keys
}

// routingMatches is the sorted keys of machineID with a pattern routing.Match matches subject with.
func routingMatches(items map[string]Interest, machineID, subject string) []string {
	var keys []string
	for key, item := range items {
		if item.MachineID != machineID {
			continue
		}
		if slices.ContainsFunc(item.Topics, func(pattern string) bool { return routing.Match(pattern, subject) }) {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}

func TestSubjectIndexMatchesAsRoutingMatchDoes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		pattern, subject string
		want             bool
	}{
		{"notifications.github.sjawhar.legion.pr", "notifications.github.sjawhar.legion.pr", true},
		{"notifications.github.sjawhar.legion.pr", "notifications.github.sjawhar.legion.pr.1", false},
		{"notifications.github.sjawhar.legion.pr.1", "notifications.github.sjawhar.legion.pr", false},
		{"notifications.github.*.*.pr", "notifications.github.sjawhar.legion.pr", true},
		{"notifications.github.*.*.pr", "notifications.github.sjawhar.legion.issue", false},
		{"notifications.github.*", "notifications.github", false},
		{"notifications.github.>", "notifications.github.a", true},
		{"notifications.github.>", "notifications.github.a.b.c", true},
		{"notifications.github.>", "notifications.github", false},
		{"notifications.>", "notifications.github", true},
		{">", "notifications", true},
		{">", "", true},
		{"*", "notifications", true},
		{"*", "notifications.github", false},
		{"*.>", "notifications.github", true},
		{"*.>", "notifications", false},
		// ">" ends a pattern wherever it stands: what follows it is never compared.
		{"notifications.>.pr", "notifications.github", true},
		{"notifications.>.pr", "notifications.github.legion.issue", true},
		// Tokens split on every ".", an empty one included, as routing.Match splits them.
		{"notifications..pr", "notifications..pr", true},
		{"notifications.*.pr", "notifications..pr", true},
		{"notifications.>", "notifications.", true},
		{"", "", true},
		{"", "notifications", false},
		{"notifications", "", false},
	} {
		if got := routing.Match(tc.pattern, tc.subject); got != tc.want {
			t.Fatalf("routing.Match(%q, %q) = %v, the table says %v", tc.pattern, tc.subject, got, tc.want)
		}
		x := newSubjectIndex()
		x.set("ses", Interest{MachineID: "m", Topics: []string{tc.pattern}})
		if got := len(indexMatches(x, "m", tc.subject)) == 1; got != tc.want {
			t.Errorf("index of %q matches %q: %v, want %v", tc.pattern, tc.subject, got, tc.want)
		}
		if got := indexMatches(x, "other", tc.subject); len(got) != 0 {
			t.Errorf("index of %q on machine m matched %q for another machine: %v", tc.pattern, tc.subject, got)
		}
	}
}

// randomTokens joins one to five tokens drawn from alphabet.
func randomTokens(rng *rand.Rand, alphabet []string) string {
	tokens := make([]string, 1+rng.IntN(5))
	for i := range tokens {
		tokens[i] = alphabet[rng.IntN(len(alphabet))]
	}
	return strings.Join(tokens, ".")
}

// Over generated interests, patterns and subjects, the index matches exactly the keys a scan with
// routing.Match does, as interests are added, replaced and removed; and once every one is removed it
// holds nothing.
func TestSubjectIndexAgreesWithRoutingMatchOnGeneratedInterests(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(594, 10))
	patternTokens := []string{"a", "b", "c", "", "*", ">"}
	subjectTokens := []string{"a", "b", "c", ""}
	machines := []string{"m1", "m2", ""}
	for round := range 200 {
		x := newSubjectIndex()
		items := map[string]Interest{}
		randomInterest := func() Interest {
			topics := make([]string, 1+rng.IntN(3))
			for i := range topics {
				topics[i] = randomTokens(rng, patternTokens)
			}
			return Interest{MachineID: machines[rng.IntN(len(machines))], Topics: topics}
		}
		compare := func(step string) {
			t.Helper()
			for range 40 {
				subject := randomTokens(rng, subjectTokens)
				for _, machineID := range machines {
					if got, want := indexMatches(x, machineID, subject), routingMatches(items, machineID, subject); !slices.Equal(got, want) {
						t.Fatalf("round %d, %s: machine %q subject %q: index matched %v, routing.Match %v; interests %v", round, step, machineID, subject, got, want, items)
					}
				}
			}
		}
		keys := []string{"s0", "s1", "s2", "s3", "s4", "s5", "s6", "s7"}
		for _, key := range keys {
			items[key] = randomInterest()
			x.set(key, items[key])
		}
		compare("added")
		for _, key := range keys[:4] {
			items[key] = randomInterest()
			x.set(key, items[key])
		}
		compare("replaced")
		for _, key := range keys[4:] {
			delete(items, key)
			x.remove(key)
		}
		compare("removed")
		for _, key := range keys[:4] {
			delete(items, key)
			x.remove(key)
		}
		if len(x.roots) != 0 || len(x.entries) != 0 {
			t.Fatalf("round %d: with every interest removed the index still holds %d trees and %d entries", round, len(x.roots), len(x.entries))
		}
	}
}

// The registry's index follows its interest bucket: a subscription another listener writes is
// matched once the watcher delivers it, a topic removed or an interest deleted stops matching, and a
// machine's index holds only that machine's interests.
func TestSubjectIndexFollowsTheInterestBucket(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	r, err := openOnScanClock(t, t.Context(), conn, WithReplicas(1))
	if err != nil {
		t.Fatalf("open the registry: %v", err)
	}
	other, err := openOnScanClock(t, t.Context(), conn, WithReplicas(1))
	if err != nil {
		t.Fatalf("open the other listener's registry: %v", err)
	}

	const topic = "notifications.dispatch.issue.IDX-1.comment"
	if _, err := other.Upsert(Interest{SessionID: "ses_idx", MachineID: "m1"}, []string{"notifications.dispatch.issue.IDX-1.>", "notifications.agent.ses_idx"}); err != nil {
		t.Fatalf("subscribe through the other registry: %v", err)
	}
	got := waitForMatches(t, r, "the watcher to deliver ses_idx's subscription through the other registry", "m1", topic, 1)
	if got[0].SessionID != "ses_idx" {
		t.Fatalf("matched %v, want ses_idx", got)
	}
	twice := holding(t, map[string]Interest{"ses_twice": {SessionID: "ses_twice", MachineID: "m1", Topics: []string{"notifications.dispatch.issue.IDX-1.>", "notifications.dispatch.issue.*.comment"}}})
	if got := twice.Match("m1", topic); len(got) != 1 || got[0].SessionID != "ses_twice" {
		t.Fatalf("an interest two of whose topics match was matched as %v, want once", got)
	}
	if got := r.Match("m2", topic); len(got) != 0 {
		t.Fatalf("machine m2 matched %v, another machine's interest", got)
	}

	if _, err := other.Remove(t.Context(), "ses_idx", []string{"notifications.dispatch.issue.IDX-1.>"}, releasedByItsProcess, nil); err != nil {
		t.Fatalf("unsubscribe the topic: %v", err)
	}
	waitForMatches(t, r, "the watcher to deliver the other registry's removal of ses_idx's issue topic", "m1", topic, 0)
	if got := r.Match("m1", "notifications.agent.ses_idx"); len(got) != 1 {
		t.Fatalf("the session's remaining topic matched %v, want the session", got)
	}

	if _, err := r.Upsert(Interest{SessionID: "ses_idx", MachineID: "m1"}, []string{"notifications.dispatch.issue.*.comment"}); err != nil {
		t.Fatalf("subscribe a wildcard: %v", err)
	}
	if got := r.Match("m1", topic); len(got) != 1 {
		t.Fatalf("a registry's own write matched %v at once, want the session", got)
	}
	if _, err := other.Remove(t.Context(), "ses_idx", nil, releasedByItsProcess, nil); err != nil {
		t.Fatalf("deregister the session: %v", err)
	}
	waitForMatches(t, r, "the watcher to deliver the other registry's deregistration of ses_idx", "m1", topic, 0)
	waitForMatches(t, r, "the watcher to deliver the other registry's deregistration of ses_idx", "m1", "notifications.agent.ses_idx", 0)
}

// A subject of a kind a subscriber gets only by naming it, a CI delivery's copy (ci) or an Event
// Streams event (stream), is matched only by a topic that names its kind: of each machine's live
// rows and of the stopped rows, by every read the listener decides on (Match, MatchAllMachines,
// MatchStopped, AnyStopped). A topic with a wildcard at or in the kind's place matches the subject
// as routing.Match reads it, and is no match here, while it still matches the lane's other
// subjects, a pull request's among them.
func TestANamedOnlySubjectMatchesOnlyATopicThatNamesItsKind(t *testing.T) {
	t.Parallel()
	copied := contracts.GithubCICopySubject("acme", "widgets", contracts.GithubWorkflowJob, "completed")
	stream := contracts.GithubSubject("acme", "widgets", "stream.7.merge_conflict")
	for _, row := range []struct {
		kind, subject string
		wildcards     []string
		named         []string
	}{
		{"ci", copied, []string{
			"notifications.github.acme.widgets.>", "notifications.github.acme.>", "notifications.github.>", "notifications.>", ">",
			"notifications.github.acme.widgets.*.>", "notifications.github.*.*.*.workflow_job.completed", "notifications.*.acme.widgets.>",
		}, []string{
			"notifications.github.acme.widgets.ci.>", "notifications.github.*.*.ci.>", copied, "notifications.github.acme.*.ci.*.completed",
		}},
		{"stream", stream, []string{
			"notifications.github.acme.widgets.>", "notifications.github.acme.>", "notifications.github.>", "notifications.>", ">",
			"notifications.github.acme.widgets.*.>", "notifications.github.*.*.*.7.merge_conflict", "notifications.*.acme.widgets.>",
		}, []string{
			"notifications.github.acme.widgets.stream.>", "notifications.github.*.*.stream.>", stream, "notifications.github.acme.*.stream.*.merge_conflict",
		}},
	} {
		t.Run(row.kind, func(t *testing.T) {
			t.Parallel()
			requireOnlyNamingTopicsMatch(t, row.kind, row.subject, row.wildcards, row.named)
		})
	}
}

// requireOnlyNamingTopicsMatch holds subject, of a named-only kind, to the rows whose topic is one
// of named, and every row of wildcards to the lane's pull request subject where it matches it.
func requireOnlyNamingTopicsMatch(t *testing.T, kind, subject string, wildcards, named []string) {
	t.Helper()
	pr := contracts.GithubSubject("acme", "widgets", "pr.7")
	interests := map[string]Interest{}
	for index, topic := range slices.Concat(wildcards, named) {
		interests[fmt.Sprintf("live-%02d", index)] = Interest{SessionID: fmt.Sprintf("live-%02d", index), MachineID: "m1", Topics: []string{topic}}
		interests[fmt.Sprintf("stopped-%02d", index)] = Interest{SessionID: fmt.Sprintf("stopped-%02d", index), Stopped: true, Topics: []string{topic}}
	}
	r := holding(t, interests)
	var wantLive, wantStopped, wantPR []string
	for index, topic := range slices.Concat(wildcards, named) {
		if !routing.Match(topic, subject) {
			t.Fatalf("routing.Match does not match %s with %s, so this proves nothing", topic, subject)
		}
		if index >= len(wildcards) {
			wantLive = append(wantLive, fmt.Sprintf("live-%02d", index))
			wantStopped = append(wantStopped, fmt.Sprintf("stopped-%02d", index))
		} else if routing.Match(topic, pr) {
			wantPR = append(wantPR, fmt.Sprintf("live-%02d", index))
		}
	}
	if got := interestIDs(r.Match("m1", subject)); !slices.Equal(got, wantLive) {
		t.Errorf("Match of %s = %v, want the live rows that name %s, %v", subject, got, kind, wantLive)
	}
	if got := interestIDs(r.MatchStopped(subject)); !slices.Equal(got, wantStopped) {
		t.Errorf("MatchStopped of %s = %v, want the stopped rows that name %s, %v", subject, got, kind, wantStopped)
	}
	if got := interestIDs(r.MatchAllMachines(subject)); !slices.Equal(got, slices.Sorted(slices.Values(slices.Concat(wantLive, wantStopped)))) {
		t.Errorf("MatchAllMachines of %s = %v, want every row that names %s", subject, got, kind)
	}
	var stopped []string
	r.AnyStopped(subject, func(sessionID string) bool {
		stopped = append(stopped, sessionID)
		return false
	})
	slices.Sort(stopped)
	if !slices.Equal(stopped, wantStopped) {
		t.Errorf("AnyStopped weighs the stopped rows %v for %s, want those that name %s, %v", stopped, subject, kind, wantStopped)
	}
	live := interestIDs(r.Match("m1", pr))
	for _, id := range wantPR {
		if !slices.Contains(live, id) {
			t.Errorf("Match of %s = %v, which leaves out %s: a wildcard of the lane still follows its other subjects", pr, live, id)
		}
	}
}

// namedOnlyFollowFixture is packages/contracts/fixtures/github-named-only-follow.json, which the
// client's follow filter runs too (packages/envoy-client/src/__tests__/consumer-delivery.test.ts):
// one table, so the listener never hands a session a frame the client then drops, or drops one the
// client would take.
type namedOnlyFollowFixture struct {
	Cases []struct {
		Topic   string `json:"topic"`
		Subject string `json:"subject"`
		Follows bool   `json:"follows"`
	} `json:"cases"`
}

// Each row of the shared table of the kinds a session follows only by naming them, ci and stream:
// a live row and a stopped row of its topic are matched by its subject exactly when the row says
// the topic follows it.
func TestTheIndexFollowsTheSharedNamedOnlyFollowTable(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../../contracts/fixtures/github-named-only-follow.json")
	if err != nil {
		t.Fatalf("read the shared cases: %v", err)
	}
	var fixture namedOnlyFollowFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode the shared cases: %v", err)
	}
	if len(fixture.Cases) == 0 {
		t.Fatal("the shared named-only follow table holds no case, so this proves nothing")
	}
	for _, row := range fixture.Cases {
		r := holding(t, map[string]Interest{
			"live":    {SessionID: "live", MachineID: "m1", Topics: []string{row.Topic}},
			"stopped": {SessionID: "stopped", Stopped: true, Topics: []string{row.Topic}},
		})
		live, stopped := len(r.Match("m1", row.Subject)) == 1, len(r.MatchStopped(row.Subject)) == 1
		if live != row.Follows || stopped != row.Follows {
			t.Errorf("%s on %s: live row matched %t, stopped row matched %t, want %t", row.Topic, row.Subject, live, stopped, row.Follows)
		}
	}
}
