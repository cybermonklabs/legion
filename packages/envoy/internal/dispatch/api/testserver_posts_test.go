package api

import (
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
)

type postsTestOptions struct {
	agentPublisher   AgentPublisher
	noAgentPublisher bool
	roleSender       rolesend.Sender
	roleHolders      dispatchenvoy.RoleHolders
}

func postsTestInput(options postsTestOptions) PostsDepsInput {
	agentPublisher := options.agentPublisher
	switch {
	case options.noAgentPublisher:
		agentPublisher = nil
	case agentPublisher == nil:
		agentPublisher = NewAgentPublishRecorder()
	}
	return PostsDepsInput{AgentPublisher: agentPublisher, RoleSender: options.roleSender, RoleHolders: options.roleHolders}
}
