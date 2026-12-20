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
	"api.readBuiltEdited":   {noFixture: "a rule of the corpus's builtsql tree"},
	"api.readBuiltConst":    {noFixture: "a rule of the corpus's builtsql tree"},
	"api.readFilterRequest": {noFixture: "a rule of the corpus's builtsql tree"},
	"api.readLimitRequest":  {noFixture: "a rule of the corpus's builtsql tree"},
	"api.readLimitArgument": {noFixture: "a rule of the corpus's builtsql tree"},
	"api.readCountWhereOf":  {noFixture: "a rule of the corpus's builtsql tree"},
}
