package api

type capabilityMatrixState struct {
	cases     []string
	noFixture string
	noInput   string
}

type capabilityMatrixStates map[string]capabilityMatrixState

// The census is judged in this test pass. The tree's one rule has a state, so the census's matrix
// check reports none.
var _ = capabilityMatrixStates{
	"api.refuseClosedForm": {noFixture: "the rule of the inert tree"},
}
