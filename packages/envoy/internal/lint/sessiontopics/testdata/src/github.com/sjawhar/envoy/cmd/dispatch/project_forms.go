package main

import wire "github.com/sjawhar/envoy/internal/contracts"

func issue(key string) string {
	return wire.LegacyDispatchIssueSubject(key, "issue.updated") // want `^sessiontopics: use the project-token issue builder for publication`
}

func role(name string) string {
	return wire.RoleTopicPrefix + name // want `^sessiontopics: use the project-token role builder for publication`
}

func agent(session string) string {
	return wire.LegacyAgentSubject(session) // want `^sessiontopics: retain LegacyAgentSubject only at inventoried readers, matching keys and INFRA-9529 publication sites`
}

func queued(session string) string {
	return wire.AgentSendEnvelope(session) // want `^sessiontopics: retain AgentSendEnvelope only at the INFRA-9529 queued publication site`
}
