package delivery

// Red stubs (INFRA-3663 on main, the delivery tests' red commit): the smallest names the delivery
// tests compile against, with today's behaviour. The delivery fix replaces this file.

const (
	headRepositoryRule    = AttributionRuleVersion + 1
	RuleRaiseCallsPerPass = 60
)

var errOwnPullRequestUnread = ErrPullRequestNotFound

type storedHead struct {
	name, readVia, own string
	id                 int64
	issueKey           string
}

type identitySource int

const (
	identityEvent identitySource = iota
	identityGitHubRead
	identityStoredPass
)

type identityAnswer int

const (
	identitySame identityAnswer = iota
	identityOther
	identityUnknown
)

type identityIn struct {
	rowKey, pullRepo, headName string
	headID                     int64
	stored                     storedHead
	source                     identitySource
}

type identityOut struct {
	answer              identityAnswer
	fork                bool
	heldName, keptIssue string
	writeName           string
	writeID             int64
}

func headIdentity(identityIn) identityOut { return identityOut{} }

func storedPassIdentity(string, *string, storedHead) (identityIn, bool) { return identityIn{}, false }

type recheckOutcome int

const (
	recheckSameRow recheckOutcome = iota
	recheckAgrees
	recheckOvertaken
)

func identityRecheck(identityOut, identityOut, storedHead, storedHead, bool, func(string, string) bool) recheckOutcome {
	return recheckSameRow
}
