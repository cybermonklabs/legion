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

func indexMatches(x *subjectIndex, subject string) []string {
	var keys []string
	x.match(subject, func(key string) {
		if !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	})
	slices.Sort(keys)
	return keys
}

func routingMatches(items map[string][]string, subject string) []string {
	var keys []string
	for key, topics := range items {
		if slices.ContainsFunc(topics, func(pattern string) bool { return routing.Match(pattern, subject) }) {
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
		{"notifications.>.pr", "notifications.github", true},
		{"notifications.>.pr", "notifications.github.legion.issue", true},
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
		x.set("ses", []string{tc.pattern})
		if got := len(indexMatches(x, tc.subject)) == 1; got != tc.want {
			t.Errorf("index of %q matches %q: %v, want %v", tc.pattern, tc.subject, got, tc.want)
		}
	}
}

func randomTokens(rng *rand.Rand, alphabet []string) string {
	tokens := make([]string, 1+rng.IntN(5))
	for i := range tokens {
		tokens[i] = alphabet[rng.IntN(len(alphabet))]
	}
	return strings.Join(tokens, ".")
}

// If this test fails because it is brittle, delete it.
func TestSubjectIndexAgreesWithRoutingMatchOnGeneratedInterests(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(594, 10))
	patternTokens := []string{"a", "b", "c", "", "*", ">"}
	subjectTokens := []string{"a", "b", "c", ""}
	for round := range 200 {
		x := newSubjectIndex()
		items := map[string][]string{}
		randomTopics := func() []string {
			topics := make([]string, 1+rng.IntN(3))
			for i := range topics {
				topics[i] = randomTokens(rng, patternTokens)
			}
			return topics
		}
		compare := func(step string) {
			t.Helper()
			for range 40 {
				subject := randomTokens(rng, subjectTokens)
				if got, want := indexMatches(x, subject), routingMatches(items, subject); !slices.Equal(got, want) {
					t.Fatalf("round %d, %s: subject %q: index matched %v, routing.Match %v; topics %v", round, step, subject, got, want, items)
				}
			}
		}
		keys := []string{"s0", "s1", "s2", "s3", "s4", "s5", "s6", "s7"}
		for _, key := range keys {
			items[key] = randomTopics()
			x.set(key, items[key])
		}
		compare("added")
		for _, key := range keys[:4] {
			items[key] = randomTopics()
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
		if !x.root.empty() || len(x.entries) != 0 {
			t.Fatalf("round %d: with every session removed the index still holds %+v and %d entries", round, x.root, len(x.entries))
		}
	}
}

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

func requireOnlyNamingTopicsMatch(t *testing.T, kind, subject string, wildcards, named []string) {
	t.Helper()
	pr := contracts.GithubSubject("acme", "widgets", "pr.7")
	x := newSubjectIndex()
	var want, wantPR []string
	for index, topic := range slices.Concat(wildcards, named) {
		session := fmt.Sprintf("ses-%02d", index)
		x.set(session, []string{topic})
		if !routing.Match(topic, subject) {
			t.Fatalf("routing.Match does not match %s with %s, so this proves nothing", topic, subject)
		}
		if index >= len(wildcards) {
			want = append(want, session)
		} else if routing.Match(topic, pr) {
			wantPR = append(wantPR, session)
		}
	}
	if got := indexMatches(x, subject); !slices.Equal(got, want) {
		t.Errorf("the index matches %s with %v, want the sessions whose topic names %s, %v", subject, got, kind, want)
	}
	got := indexMatches(x, pr)
	for _, session := range wantPR {
		if !slices.Contains(got, session) {
			t.Errorf("the index matches %s with %v, which leaves out %s: a wildcard of the lane still follows its other subjects", pr, got, session)
		}
	}
}

type namedOnlyFollowFixture struct {
	Cases []struct {
		Topic   string `json:"topic"`
		Subject string `json:"subject"`
		Follows bool   `json:"follows"`
	} `json:"cases"`
}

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
		x := newSubjectIndex()
		x.set("ses", []string{row.Topic})
		if got := len(indexMatches(x, row.Subject)) == 1; got != row.Follows {
			t.Errorf("%s on %s matched %t, want %t", row.Topic, row.Subject, got, row.Follows)
		}
	}
}
