package outbox

import wire "github.com/sjawhar/envoy/internal/contracts"

func dispatchFormKey(session, other string) string {
	_ = wire.LegacyAgentSubject(other) // want `^sessiontopics: build direct agent subjects through addDirectSession`
	_ = wire.LegacyAgentSubject(session)
	return wire.LegacyAgentSubject(session) // want `^sessiontopics: build direct agent subjects through addDirectSession`
}
