package outbox

import wire "github.com/sjawhar/envoy/internal/contracts"

func routeTopic(parsed struct{ ID string }) string {
	_ = wire.LegacyAgentSubject(parsed.ID)
	return wire.LegacyAgentSubject(parsed.ID) // want `^sessiontopics: build direct agent subjects through addDirectSession`
}
