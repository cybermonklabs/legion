package api

import "github.com/sjawhar/envoy/internal/dispatch/agentstream"

type agentsTestOptions struct {
	agentStream agentstream.Source
	podView     PodReader
}

func agentsTestInput(options agentsTestOptions) AgentsDepsInput {
	return AgentsDepsInput{AgentStream: options.agentStream, PodView: options.podView}
}
