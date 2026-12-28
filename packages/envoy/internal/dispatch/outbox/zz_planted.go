package outbox

import "github.com/sjawhar/envoy/internal/contracts"

func plantedSubject(session string) string { return contracts.LegacyAgentSubject(session) }
