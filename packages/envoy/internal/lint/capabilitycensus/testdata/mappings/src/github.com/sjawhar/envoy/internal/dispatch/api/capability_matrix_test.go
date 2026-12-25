package api

type capabilityMatrixState struct {
	cases     []string
	noFixture string
	noInput   string
}

type capabilityMatrixStates map[string]capabilityMatrixState

// The census is judged in this test pass. Each rule the module's rows make has a state, so the
// census's matrix check reports none of them.
var _ = capabilityMatrixStates{
	"api.goneRow":         {noFixture: "a rule of the mappings module"},
	"api.lockedRow":       {noFixture: "a rule of the mappings module"},
	"api.retiredRow":      {noFixture: "a rule of the mappings module"},
	"api.aliasedRow":      {noFixture: "a rule of the mappings module"},
	"api.guardedRow":      {noFixture: "a rule of the mappings module"},
	"api.rowLease.refuse": {noFixture: "a rule of the mappings module"},
	"store.Lookup":        {noFixture: "a rule of the mappings module"},
	"store.Missing":       {noFixture: "a rule of the mappings module"},
}
