package api

import "github.com/sjawhar/envoy/internal/dispatch/agentstream"

// agentsTestOptions holds the agents module's part of testServerOptions.
type agentsTestOptions struct {
	// agentStream is the live agent conversation relay; nil is the deployment with no NATS,
	// where an agent view is refused STREAM_UNAVAILABLE.
	agentStream agentstream.Source
}

func agentsTestInput(options agentsTestOptions, input *DepsInput) {
	input.AgentStream = options.agentStream
}
