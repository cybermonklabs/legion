package api

// goingTestOptions holds the going module's part of testServerOptions.
type goingTestOptions struct {
	// answerer answers a going request's question; nil (every test but the going
	// routes' own) is the deployment with no model configured, where a run is recorded and its
	// stream carries the no-model-configured error.
	answerer Answerer
}

func goingTestInput(options goingTestOptions, input *DepsInput) {
	input.Answerer = options.answerer
}
