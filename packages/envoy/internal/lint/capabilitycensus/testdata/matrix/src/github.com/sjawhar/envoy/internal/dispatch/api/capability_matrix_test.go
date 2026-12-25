package api

type capabilityMatrixCase struct{ tool, state string }

type capabilityMatrixState struct {
	cases     []string
	noFixture string
	noInput   string
}

type capabilityMatrixStates map[string]capabilityMatrixState

var unreadTool = "dispatch_unread"

var matrixCases = []capabilityMatrixCase{
	{tool: "dispatch_a", state: "one"},
	{tool: "dispatch_a", state: "three"},
	{tool: unreadTool, state: "unread"},
}

var oneCase = capabilityMatrixCase{tool: "dispatch_b", state: "three"}

var unreadRule = "api.refuseUnread"

// refuseOne asks a case of a tool bound to its route, and a case no literal declares; refuseTwo has
// no state; refuseThree asks a tool bound to one of its routes and holds a reason of its own on the
// other; refuseFour asks only a tool bound to another route; refuseSix names why no fixture can
// produce it; refuseFive, named at-call, and foreignSession, a rule of routeLayers, need none.
var _ = capabilityMatrixStates{
	"api.refuseOne":                    {cases: []string{"dispatch_a/one", "dispatch_a/ghost"}},
	"api.refuseThree":                  {cases: []string{"dispatch_a/three"}},
	"POST /api/v2/m/b api.refuseThree": {noInput: "the binding's fixed body reaches no branch of it"},
	"api.refuseFour":                   {cases: []string{"dispatch_a/one"}},
	"api.refuseSix":                    {noFixture: "no fixture can make it refuse"},
	unreadRule:                         {noFixture: "a key the census cannot read"},
}
