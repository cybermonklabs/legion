package api

import "github.com/sjawhar/envoy/internal/dispatch/rolesend"

type postsTestOptions struct {
	agentPublisher   AgentPublisher
	noAgentPublisher bool
	roleSender       rolesend.Sender
}

func postsTestInput(options postsTestOptions) PostsDepsInput {
	agentPublisher := options.agentPublisher
	switch {
	case options.noAgentPublisher:
		agentPublisher = nil
	case agentPublisher == nil:
		agentPublisher = NewAgentPublishRecorder()
	}
	return PostsDepsInput{AgentPublisher: agentPublisher, RoleSender: options.roleSender}
}
