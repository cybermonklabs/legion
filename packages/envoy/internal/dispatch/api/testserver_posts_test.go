package api

import "github.com/sjawhar/envoy/internal/dispatch/rolesend"

type postsTestOptions struct {
	agentPublisher   AgentPublisher
	noAgentPublisher bool
	roleSender       rolesend.Sender
}

func postsTestInput(options postsTestOptions) PostsDepsInput {
	agentPublisher := options.agentPublisher
	if options.noAgentPublisher {
		agentPublisher = nil
	}
	return PostsDepsInput{AgentPublisher: agentPublisher, RoleSender: options.roleSender}
}
