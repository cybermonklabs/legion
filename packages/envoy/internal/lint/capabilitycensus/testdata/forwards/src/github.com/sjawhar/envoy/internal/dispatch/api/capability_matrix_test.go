package api

type capabilityMatrixState struct {
	cases     []string
	noFixture string
	noInput   string
}

type capabilityMatrixStates map[string]capabilityMatrixState

// The census is judged in this test pass. Each rule of the module, a read whose not-found a route
// answers or a sentinel only a decide-helper maps, has a state, so the census's matrix check
// reports none of them.
var _ = capabilityMatrixStates{
	"api.readTitle":     {noFixture: "a read of the forwards module"},
	"api.readCount":     {noFixture: "a read of the forwards module"},
	"api.checkRetired":  {noFixture: "a rule of the forwards module"},
	"api.checkSchema":   {noFixture: "a rule of the forwards module"},
	"api.reclaimRow":    {noFixture: "a read of the forwards module"},
	"api.stalePinned":   {noFixture: "a read of the forwards module"},
	"api.scanKeyTwice":  {noFixture: "a read of the forwards module"},
	"indexer.ReadTitle": {noFixture: "a read of the forwards module"},
	"api.builtLimited":  {noFixture: "a read of the forwards module"},
	"api.updatedPinned": {noFixture: "a read of the forwards module"},
}
