package natsgrant_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
)

// grantPatterns is every subject an entry of a grant of grantTable names, allow and deny, publish
// and subscribe, a subscribe entry's queue group left off, each once.
func grantPatterns(t *testing.T) []string {
	t.Helper()
	var patterns []string
	for _, grant := range grantTable(t) {
		for _, entry := range slices.Concat(grant.Publish, grant.PublishDeny, grant.Subscribe, grant.SubscribeDeny) {
			if fields := strings.Fields(entry); len(fields) > 0 && !slices.Contains(patterns, fields[0]) {
				patterns = append(patterns, fields[0])
			}
		}
	}
	return patterns
}

// subjectsNear is literal subjects pattern matches and literal subjects next to them it may not:
// each wildcard filled with one token, a last `>` with one token and with two, the filled subject
// with a token more and a token less, and with its first literal token changed.
func subjectsNear(pattern string) []string {
	tokens := strings.Split(pattern, ".")
	fill := func(wide string) string {
		filled := slices.Clone(tokens)
		for i, token := range filled {
			switch token {
			case "*":
				filled[i] = "x"
			case ">":
				filled[i] = wide
			}
		}
		return strings.Join(filled, ".")
	}
	one := fill("x")
	near := []string{one, fill("x.y"), one + ".z"}
	if cut := strings.LastIndex(one, "."); cut > 0 {
		near = append(near, one[:cut])
	}
	for i, token := range tokens {
		if token != "*" && token != ">" {
			changed := strings.Split(one, ".")
			changed[i] += "q"
			near = append(near, strings.Join(changed, "."))
			break
		}
	}
	return near
}

// A grant's one publish entry admits exactly the literal subjects the reference matcher matches
// it to, for every subject an entry of a grant of this package names (grantTable) against every
// literal subject near any of them (subjectsNear): the subjects each entry admits, a token more or
// less, another literal token. No such entry has a `>` before its last token. An entry that has
// one is no subject nats-server takes, which the reference matcher still reads as ending at that
// `>`, so it admits nothing, which the control rows show.
func TestPublishesAgreesWithTheReferenceMatcherOnGrantPatterns(t *testing.T) {
	t.Parallel()
	patterns := grantPatterns(t)
	require.Greater(t, len(patterns), 100, "the grants name too few subjects for this to read: %q", patterns)
	var subjects []string
	for _, pattern := range patterns {
		subjects = append(subjects, subjectsNear(pattern)...)
	}
	matched, refused := 0, 0
	for _, pattern := range patterns {
		tokens := strings.Split(pattern, ".")
		require.NotContains(t, tokens[:len(tokens)-1], ">", "a grant names %q, whose `>` is not last", pattern)
		grant := natsgrant.Permissions{Publish: []string{pattern}}
		for _, subject := range subjects {
			want := listenerwire.Match(pattern, subject)
			if want {
				matched++
			} else {
				refused++
			}
			if got := grant.Publishes(subject); got != want {
				t.Fatalf("Permissions{Publish: [%q]}.Publishes(%q) = %t; listenerwire.Match = %t", pattern, subject, got, want)
			}
		}
	}
	require.NotZero(t, matched, "no subject matched any pattern, so the agreement read nothing")
	require.NotZero(t, refused, "every subject matched every pattern, so the agreement read nothing")

	for _, row := range []struct{ pattern, subject string }{
		{"notifications.>.agent", "notifications.x.agent"},
		{">.agent", "notifications.agent"},
		{"notifications.>.>", "notifications.x.y"},
	} {
		require.True(t, listenerwire.Match(row.pattern, row.subject), "control %q: the reference matcher reads it as matching %q", row.pattern, row.subject)
		require.False(t, natsgrant.Permissions{Publish: []string{row.pattern}}.Publishes(row.subject),
			"control %q, whose `>` is not last, admits %q", row.pattern, row.subject)
	}
}

// A subject a deny entry matches is refused however many allow entries admit it, Dispatch's own
// grant among them: it publishes every agent subject and refuses GitHub's lane and the listener's
// resume lane, which its notifications.> admits too. A publish list with no entry is every subject
// but the denied ones, as nats-server reads a user whose allow list is empty.
func TestADenyWinsOverAnAllow(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		grant     natsgrant.Permissions
		subject   string
		publishes bool
	}{
		{"an allow alone", natsgrant.Permissions{Publish: []string{"notifications.>"}}, "notifications.agent.INFRA.ses_a", true},
		{"a deny of the subject's family", natsgrant.Permissions{Publish: []string{"notifications.>"}, PublishDeny: []string{"notifications.agent.>"}}, "notifications.agent.INFRA.ses_a", false},
		{"a deny of the subject itself", natsgrant.Permissions{Publish: []string{"notifications.agent.*.ses_a"}, PublishDeny: []string{"notifications.agent.INFRA.ses_a"}}, "notifications.agent.INFRA.ses_a", false},
		{"a deny of another subject", natsgrant.Permissions{Publish: []string{"notifications.>"}, PublishDeny: []string{"notifications.agent.INFRA.ses_b"}}, "notifications.agent.INFRA.ses_a", true},
		{"no allow entry", natsgrant.Permissions{PublishDeny: []string{"notifications.github.>"}}, "notifications.agent.INFRA.ses_a", true},
		{"no allow entry, a denied subject", natsgrant.Permissions{PublishDeny: []string{"notifications.github.>"}}, "notifications.github.acme.widgets.push", false},
		{"Dispatch: an agent subject under a project", natsgrant.Dispatch("example-dispatch"), contracts.AgentSubject("INFRA", "ses_a"), true},
		{"Dispatch: an agent subject under no project", natsgrant.Dispatch("example-dispatch"), contracts.AgentSubject(contracts.NoProject, "ses_a"), true},
		{"Dispatch: GitHub's lane", natsgrant.Dispatch("example-dispatch"), contracts.GithubTopicPrefix + "acme.widgets.push", false},
		{"Dispatch: the resume lane", natsgrant.Dispatch("example-dispatch"), "notifications.envoy.resume.ses_a", false},
	} {
		require.Equal(t, row.publishes, row.grant.Publishes(row.subject), "%s: Publishes(%q)", row.name, row.subject)
	}
}

// Dispatch's grant read with no machine id holds every entry of Dispatch's grant for a machine id
// but those that name that machine, and nothing else, so a subject it publishes Dispatch publishes
// on every machine: an agent subject under a project or under none, and not a lane Dispatch's
// grant denies.
func TestDispatchOfAnyMachineIsDispatchsGrantLessItsMachinesNames(t *testing.T) {
	t.Parallel()
	const machineID = "example-dispatch"
	unplaced, placed := natsgrant.DispatchOfAnyMachine(), natsgrant.Dispatch(machineID)
	for _, list := range []struct {
		name              string
		unplaced, placed  []string
		namesTheMachineID bool
	}{
		{"publish", unplaced.Publish, placed.Publish, true},
		{"subscribe", unplaced.Subscribe, placed.Subscribe, true},
		{"publish deny", unplaced.PublishDeny, placed.PublishDeny, false},
		{"subscribe deny", unplaced.SubscribeDeny, placed.SubscribeDeny, false},
	} {
		for _, entry := range list.unplaced {
			require.Contains(t, list.placed, entry, "the %s entry %q is not Dispatch(%q)'s", list.name, entry, machineID)
		}
		left := slices.DeleteFunc(slices.Clone(list.placed), func(entry string) bool { return slices.Contains(list.unplaced, entry) })
		for _, entry := range left {
			require.Contains(t, entry, machineID, "the %s entry %q of Dispatch(%q) names no machine, and is left out", list.name, entry, machineID)
		}
		require.Equal(t, list.namesTheMachineID, len(left) > 0, "the %s entries left out: %q", list.name, left)
	}
	for _, subject := range []string{
		contracts.AgentSubject("INFRA", "ses_a"),
		contracts.AgentSubject(contracts.NoProject, "ses_a"),
		contracts.LegacyAgentSubject("ses_a"),
		contracts.GithubTopicPrefix + "acme.widgets.push",
		"notifications.envoy.resume.ses_a",
	} {
		require.Equal(t, placed.Publishes(subject), unplaced.Publishes(subject), "Publishes(%q)", subject)
	}
}
