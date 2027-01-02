package route

import (
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// DirectNames is the filters of the subjects that name session itself, by the kind of message, in the order in which
// fan-out's mark of a new session counts them.
func DirectNames(session string) [native.FanoutNewSessionNames][]string {
	return [...][]string{
		{contracts.LegacyAgentSubject(session), contracts.AgentSubject("*", session)},
		{native.DispatchAgentPrefix + "*." + session},
		{native.NoticePrefix + "*." + session},
		{native.GithubMergeStatePrefix + session + ".>"},
		{native.BrokerWakePrefix + session},
	}
}
