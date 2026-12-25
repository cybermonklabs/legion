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
	"api.refuseSameCode":    {noFixture: "a rule of the corpus's atcall tree"},
	"plantstore.Store.Hold": {noFixture: "a rule of the corpus's atcall tree that a judge of the nil-paired route reaches itself"},
}
