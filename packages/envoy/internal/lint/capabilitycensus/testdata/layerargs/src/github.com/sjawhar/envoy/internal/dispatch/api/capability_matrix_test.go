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
	"api.refuseLayeredWrite": {noFixture: "a rule of the census's layer table tree"},
}
