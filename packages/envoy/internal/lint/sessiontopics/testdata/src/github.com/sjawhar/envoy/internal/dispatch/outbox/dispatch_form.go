package outbox

import wire "github.com/sjawhar/envoy/internal/contracts"

func dispatchFormKey(session, other string) string {
	_ = wire.LegacyAgentSubject(other) // want `^sessiontopics: build direct agent subjects through addDirectSession`
	return wire.LegacyAgentSubject(session)
}
