package api

type capabilityMatrixState struct {
	cases     []string
	noFixture string
	noInput   string
}

type capabilityMatrixStates map[string]capabilityMatrixState

// The census is judged in this test pass. Each of the tree's rules has a state, so the census's
// matrix check reports none.
var _ = capabilityMatrixStates{
	"api.refuseClosedForm":          {noFixture: "the rule of the inert tree"},
	"api.refuseLateClosed":          {noFixture: "the rule of the inert tree's late route"},
	"api.refuseInstalledStep":       {noFixture: "the commit step of the inert tree's installs route"},
	"api.server.handleInertAudited": {noFixture: "the audit of the inert tree's audited route, which the census cannot follow"},
}
