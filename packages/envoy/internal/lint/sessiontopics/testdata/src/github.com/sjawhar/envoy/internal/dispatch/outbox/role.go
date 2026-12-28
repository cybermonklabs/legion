package outbox

import wire "github.com/sjawhar/envoy/internal/contracts"

func forward(f struct{ holder string }) string {
	_ = wire.LegacyAgentSubject(f.holder)
	return wire.LegacyAgentSubject(f.holder) // want `^sessiontopics: build direct agent subjects through addDirectSession`
}
