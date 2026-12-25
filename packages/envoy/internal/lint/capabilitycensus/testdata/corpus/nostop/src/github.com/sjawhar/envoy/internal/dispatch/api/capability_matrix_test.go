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
	"api.server.handleInline": {noFixture: "a rule of the corpus's nostop tree"},
	"api.refuseNamed":         {noFixture: "a rule of the corpus's nostop tree"},
	"api.refuseReached":       {noFixture: "a rule of the corpus's nostop tree"},
	"api.missingRow":          {noFixture: "a rule of the corpus's nostop tree"},
	"api.missingRowWrapped":   {noFixture: "a rule of the corpus's nostop tree"},
	"api.missingRowAlias":     {noFixture: "a rule of the corpus's nostop tree"},
	"api.missingRowInStruct":  {noFixture: "a rule of the corpus's nostop tree"},
	"api.server.handleOw00":   {noFixture: "a rule of the corpus's nostop tree"},
	"api.refuseUnlabeled":     {noFixture: "a rule of the corpus's nostop tree"},
	"api.refuseUntagged":      {noFixture: "a rule of the corpus's nostop tree"},
}
