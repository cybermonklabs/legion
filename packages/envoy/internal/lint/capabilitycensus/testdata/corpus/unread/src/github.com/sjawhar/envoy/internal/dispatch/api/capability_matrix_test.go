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
	"api.refuseMapped":                                 {noFixture: "a rule of the corpus's unread tree"},
	"api.closedCheck.Refuse":                           {noFixture: "a rule of the corpus's unread tree"},
	"api.refuseThreeDeep":                              {noFixture: "a rule of the corpus's unread tree"},
	"api.server.refuseClaimedValue":                    {noFixture: "a rule of the corpus's unread tree"},
	"api.refuseGeneric":                                {noFixture: "a rule of the corpus's unread tree"},
	"api.stateRule.Refuse":                             {noFixture: "a rule of the corpus's unread tree"},
	"api.observeApplied":                               {noFixture: "a rule of the corpus's unread tree"},
	"the function literal #1 in api.refuseInWaitGroup": {noFixture: "a rule of the corpus's unread tree"},
	"api.refuseInGoroutine":                            {noFixture: "a rule of the corpus's unread tree"},
	"api.refuseHeldIssue":                              {noFixture: "a rule of the corpus's unread tree"},
	"api.refuseReceived":                               {noFixture: "a rule of the corpus's unread tree"},
	"api.refuseCallback":                               {noFixture: "a rule of the corpus's unread tree"},
	"api.refuseUnnamedCallback":                        {noFixture: "a rule of the corpus's unread tree"},
	"api.refuseVariableCallback":                       {noFixture: "a rule of the corpus's unread tree"},
	"api.refuseLocalLiteralCallback":                   {noFixture: "a rule of the corpus's unread tree"},
	"api.refuseReturnedCallback":                       {noFixture: "a rule of the corpus's unread tree"},
	"api.refuseNamedReturnCallback":                    {noFixture: "a rule of the corpus's unread tree"},
	"api.refuseLocked":                                 {noFixture: "a rule of the corpus's unread tree"},
	"api.refuseLockDefault":                            {noFixture: "a rule of the corpus's unread tree"},
	"api.refuseLockStrict":                             {noFixture: "a rule of the corpus's unread tree"},
}
