package api

type postsTestOptions struct {
	agentPublisher   AgentPublisher
	noAgentPublisher bool
}

func postsTestInput(options postsTestOptions) PostsDepsInput {
	agentPublisher := options.agentPublisher
	switch {
	case options.noAgentPublisher:
		agentPublisher = nil
	case agentPublisher == nil:
		agentPublisher = NewAgentPublishRecorder()
	}
	return PostsDepsInput{AgentPublisher: agentPublisher}
}
