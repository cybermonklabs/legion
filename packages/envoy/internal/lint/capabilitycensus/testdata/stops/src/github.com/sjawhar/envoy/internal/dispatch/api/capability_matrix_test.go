package api

type capabilityMatrixState struct {
	cases     []string
	noFixture string
	noInput   string
}

type capabilityMatrixStates map[string]capabilityMatrixState

// The census is judged in this test pass. Each rule planted beside a stop has a state, so the
// census reports only the plants.
var _ = capabilityMatrixStates{
	"api.answerWriter.refuseClosed":                  {noFixture: "a rule planted beside a walk stop"},
	"api.refuseForeignProject":                       {noFixture: "a rule planted in the file of a walk stop"},
	"api.server.limitName":                           {noFixture: "a rule a code passed into a walk stop makes"},
	"api.server.handleA":                             {noFixture: "a status written with no code"},
	"the function literal #1 in api.server.readBoth": {noFixture: "a rule an errgroup runs"},
}
