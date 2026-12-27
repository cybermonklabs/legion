package outbox

import wire "github.com/sjawhar/envoy/internal/contracts"

func issuePublication(key string) string {
	return wire.LegacyDispatchIssueSubject(key, "issue.updated") // want `^sessiontopics: use the project-token issue builder for publication`
}

func rolePublication(role string) string {
	return wire.RoleTopicPrefix + role // want `^sessiontopics: use the project-token role builder for publication`
}

func sendEnvelope(session string) string {
	return wire.AgentSendEnvelope(session) // want `^sessiontopics: retain AgentSendEnvelope only at the INFRA-9529 queued publication site`
}
