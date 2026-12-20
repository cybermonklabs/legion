package api

import "github.com/sjawhar/envoy/internal/dispatch/agentstream"

type agentsTestOptions struct {
	// agentStream is the live agent conversation relay; nil is the deployment with no NATS,
	// where an agent view is refused STREAM_UNAVAILABLE.
	agentStream agentstream.Source
}

func agentsTestInput(options agentsTestOptions) AgentsDepsInput {
	return AgentsDepsInput{AgentStream: options.agentStream}
}
