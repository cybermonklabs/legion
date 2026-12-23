package outbox

import wire "github.com/sjawhar/envoy/internal/contracts"

func addDirectSession(id string) string { return wire.LegacyAgentSubject(id) }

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
