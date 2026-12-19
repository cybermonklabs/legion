package api

import "time"

// postsTestOptions holds the posts module's part of testServerOptions.
type postsTestOptions struct {
	// agentPublisher queues a targeted message for a session no store of the listener's holds
	// (Deps.AgentPublisher). Nil is a recorder of the server's own, as a deployment with NATS
	// queues every such message; a test reads it through the Deps newTestServer answers
	// (publishedBy). noAgentPublisher is the deployment with neither NATS nor test hooks, which
	// queues none.
	agentPublisher   AgentPublisher
	noAgentPublisher bool
	// mentionLookupBound is the server's bound on each listener lookup a comment's creation
	// makes, by the target looked up (server.mentionLookupBound); nil keeps production's
	// mentionLookupTimeout. A case that counts the lookups that read the bound passes a function
	// that notes each target and returns production's bound
	// (TestAListenerThatAnswersNoLookupDelaysARoutedCommentByOneTimeoutAtMost).
	mentionLookupBound func(target string) time.Duration
	// outboxPublishes is Deps.OutboxPublishes: the server's deployment has an outbox, so a
	// mention's send waits for the earlier events of its owner the outbox still owes its session.
	// False is the deployment with no outbox, which every test that runs none is.
	outboxPublishes bool
}

func postsTestInput(options postsTestOptions, input *DepsInput) {
	agentPublisher := options.agentPublisher
	switch {
	case options.noAgentPublisher:
		agentPublisher = nil
	case agentPublisher == nil:
		agentPublisher = NewAgentPublishRecorder()
	}
	input.AgentPublisher = agentPublisher
	input.OutboxPublishes = options.outboxPublishes
}

func postsTestServed(options postsTestOptions, served *server) {
	served.mentionLookupBound = options.mentionLookupBound
}
