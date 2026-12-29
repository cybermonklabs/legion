package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
)

type postsTestOptions struct {
	agentPublisher   AgentPublisher
	noAgentPublisher bool
	sessionCopyForm  subjectnames.SessionCopyForm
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
	return PostsDepsInput{AgentPublisher: agentPublisher, SessionCopyForm: options.sessionCopyForm, RoleSender: options.roleSender}
}
