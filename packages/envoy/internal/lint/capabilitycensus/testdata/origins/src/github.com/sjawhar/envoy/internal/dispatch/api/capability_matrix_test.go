package api

type capabilityMatrixState struct {
	cases     []string
	noFixture string
	noInput   string
}

type capabilityMatrixStates map[string]capabilityMatrixState

// The census is judged in this test pass. Each rule of the tree has a state, so the census's
// matrix check reports none.
var _ = capabilityMatrixStates{
	"api.checkBlock": {noFixture: "a rule of the census's origins tree"},
	"api.conflictOf": {noFixture: "a rule of the census's origins tree"},
	"the function literal #1 in api.transacted": {noFixture: "a rule of the census's origins tree"},
	"api.server.answerConversion":               {noFixture: "a rule of the census's origins tree"},
	"api.server.handleOpenField":                {noFixture: "a rule of the census's origins tree"},
	"api.server.handleSharedField":              {noFixture: "a rule of the census's origins tree"},
	"api.server.handleParamField":               {noFixture: "a rule of the census's origins tree"},
	"api.server.handleHeldField":                {noFixture: "a rule of the census's origins tree"},
	"api.server.handleHooked":                   {noFixture: "a rule of the census's origins tree"},
	"keeper.BadPointerError.NamedAt":            {noFixture: "a rule of the census's origins tree"},
	"keeper.Check":                              {noFixture: "a rule of the census's origins tree"},
	"keeper.Folded":                             {noFixture: "a rule of the census's origins tree"},
	"keeper.Gated":                              {noFixture: "a rule of the census's origins tree"},
	"keeper.Hooked":                             {noFixture: "a rule of the census's origins tree"},
	"keeper.Kept":                               {noFixture: "a rule of the census's origins tree"},
	"keeper.Transacted":                         {noFixture: "a rule of the census's origins tree"},
	"keeper.Viewed":                             {noFixture: "a rule of the census's origins tree"},
	"keeper.Write":                              {noFixture: "a rule of the census's origins tree"},
}
