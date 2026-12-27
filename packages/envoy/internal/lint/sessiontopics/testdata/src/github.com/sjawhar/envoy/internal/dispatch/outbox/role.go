package outbox

import wire "github.com/sjawhar/envoy/internal/contracts"

type roleForward struct{ holder string }

func (f roleForward) forward() string {
	kept := wire.LegacyAgentSubject(f.holder)
	_ = wire.LegacyAgentSubject(f.holder) // want `^sessiontopics: build direct agent subjects through addDirectSession`
	return kept
}
