package api

type capabilityMatrixState struct {
	cases     []string
	noFixture string
	noInput   string
}

type capabilityMatrixStates map[string]capabilityMatrixState

// The census is judged in this test pass. Each rule a row of the tree makes has a state, so the
// census's matrix check reports none of them.
var _ = capabilityMatrixStates{
	"api.refuseLayeredWrite":   {noFixture: "a rule of the corpus's layers tree"},
	"api.refuseAdmittedLayer":  {noFixture: "a rule of the corpus's layers tree"},
	"api.refuseWrapperDecided": {noFixture: "a rule of the corpus's layers tree"},
	"api.refuseSwappedA":       {noFixture: "a rule of the corpus's layers tree"},
	"api.refuseSwappedB":       {noFixture: "a rule of the corpus's layers tree"},
	"api.refuseAppliesLiteral": {noFixture: "a rule of the corpus's layers tree"},
}
