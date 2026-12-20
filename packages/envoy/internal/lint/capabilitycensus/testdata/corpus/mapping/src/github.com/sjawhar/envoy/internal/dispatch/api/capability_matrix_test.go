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
	"api.refuseForeign":   {noFixture: "a rule of the corpus's mapping tree"},
	"api.rowMissingAlias": {noFixture: "a rule of the corpus's mapping tree"},
	"api.readBodyRow":     {noFixture: "a rule of the corpus's mapping tree"},
	"api.readJudgedRow":   {noFixture: "a rule of the corpus's mapping tree"},
	"api.readHidden":      {noFixture: "a rule of the corpus's mapping tree"},
}
