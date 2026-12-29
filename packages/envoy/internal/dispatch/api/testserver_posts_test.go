package api

type postsTestOptions struct {
	agentPublisher   AgentPublisher
	noAgentPublisher bool
}

func postsTestInput(options postsTestOptions) PostsDepsInput {
	agentPublisher := options.agentPublisher
	if options.noAgentPublisher {
		agentPublisher = nil
	}
	return PostsDepsInput{AgentPublisher: agentPublisher}
}
