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
	"api.blankRefusal":               {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.mapSharedMove":              {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.laterMapper":                {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.unboundRefusal":             {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.unnamedRefusal":             {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.unwrappedRefusal":           {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.oneDownRefusal":             {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.goneRefusal":                {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.draftRefusal":               {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.capturedRefusal":            {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.returnedRefusal":            {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.ifInitRefusal":              {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.nextStatementRefusal":       {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.orCondRefusal":              {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.wrappedRefusal":             {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.callbackDroppedRefusal":     {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.callbackRefusal":            {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.writeOnlyRefusal":           {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.groupRefusal":               {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.droppedConflictOf":          {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.parentConflictOf":           {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.claimRefusal":               {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.heldClaimRefusal":           {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.droppedAnchorRefusal":       {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.atCallScopeRefusal":         {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.claimOutcome":               {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.closedIssueRefusal":         {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.retiredRefusal":             {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.contendedRefusal":           {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.keptScopeRefusal":           {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.aliasedOwnerRefusal":        {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.aliasedPreconditionRefusal": {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.answeredRefusal":            {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.forgottenDraftRefusal":      {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.claimContext":               {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.refusalValueContext":        {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.boundedRefusal":             {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.conditionalWatchRefusal":    {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.followerRefusal":            {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.joinedRefusal":              {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.asRefusal":                  {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.isOtherRefusal":             {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.assignedRefusal":            {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.bareRefusal":                {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.flowChecker.refusal":        {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.closedRule.refuses":         {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.sentRefusal":                {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.fieldRefusal":               {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.packageVarRefusal":          {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.pointerRefusal":             {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.closureRefusal":             {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.assertedRefusal":            {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.switchedRefusal":            {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.panickedRefusal":            {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.goVariableRefusal":          {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.goChannelRefusal":           {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.waitGroupRefusal":           {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.concreteRefusal":            {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.loggedRefusal":              {noFixture: "a rule of the corpus's judgecarry tree"},
	"api.scopeCode":                  {noFixture: "a rule of the corpus's judgecarry tree"},
}
