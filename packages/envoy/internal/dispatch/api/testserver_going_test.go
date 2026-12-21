package api

type goingTestOptions struct {
	// answerer answers a going request's question; nil (every test but the going
	// routes' own) is the deployment with no model configured, where a run is recorded and its
	// stream carries the no-model-configured error.
	answerer Answerer
	// goingFrozenSearch is the card's frozen seeding search (Deps.GoingFrozenSearch); nil, as a
	// deployment has it, seeds every card from the local search.
	goingFrozenSearch *GoingFrozenSearch
}

func goingTestInput(options goingTestOptions) GoingDepsInput {
	return GoingDepsInput{Answerer: options.answerer, GoingFrozenSearch: options.goingFrozenSearch}
}
