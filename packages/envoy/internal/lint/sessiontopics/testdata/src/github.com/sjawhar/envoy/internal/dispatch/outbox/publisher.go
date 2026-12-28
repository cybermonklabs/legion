package outbox

import (
	"fmt"
	"strings"

	wire "github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

func addDirectSession(sessionID string) string { return wire.LegacyAgentSubject(sessionID) }

func bypass(id string) string {
	return wire.LegacyAgentSubject(id) // want `^sessiontopics: build direct agent subjects through addDirectSession`
}

func qualified(id string) string {
	return wire.AgentSubject("TT", id) // want `^sessiontopics: build direct agent subjects through addDirectSession`
}

func concatenate(id string) string {
	return wire.AgentTopicPrefix + id // want `^sessiontopics: build direct agent subjects through addDirectSession`
}

func literal(id string) string {
	return "notifications.agent." + id // want `^sessiontopics: build direct agent subjects through addDirectSession`
}

func formatted(id string) string {
	return fmt.Sprintf("%s%s", wire.AgentTopicPrefix, id) // want `^sessiontopics: build direct agent subjects through addDirectSession`
}

func printed(id string) string {
	return fmt.Sprint(wire.AgentTopicPrefix, id) // want `^sessiontopics: build direct agent subjects through addDirectSession`
}

func joined(id string) string {
	return strings.Join([]string{wire.AgentTopicPrefix, id}, "") // want `^sessiontopics: build direct agent subjects through addDirectSession`
}

func built(id string) string {
	var b strings.Builder
	b.WriteString(wire.AgentTopicPrefix) // want `^sessiontopics: build direct agent subjects through addDirectSession`
	b.WriteString(id)
	return b.String()
}

func readSubject(subject string) bool {
	id, ok := strings.CutPrefix(subject, wire.AgentTopicPrefix)
	return ok && strings.HasPrefix(subject, wire.AgentTopicPrefix) && strings.TrimPrefix(subject, wire.AgentTopicPrefix) == id
}
