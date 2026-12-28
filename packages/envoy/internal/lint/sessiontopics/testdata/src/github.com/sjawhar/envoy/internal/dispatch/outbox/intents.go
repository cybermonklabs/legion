package outbox

import wire "github.com/cybermonklabs/legion/packages/envoy/internal/contracts"

func intentKey(intent struct{ Addressee string }, roleHolder, other string) string {
	if roleHolder != "" {
		return wire.LegacyAgentSubject(roleHolder)
	}
	_ = wire.LegacyAgentSubject(other) // want `^sessiontopics: build direct agent subjects through addDirectSession`
	return wire.LegacyAgentSubject(intent.Addressee)
}
