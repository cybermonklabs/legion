package delivery

type resultsHeadsRead struct {
	read      string
	function  string
	statement string
	text      string
}

var resultsHeadsReads = []resultsHeadsRead{
	{read: "headsAttributedQuery", function: "Attributor.HeadsAttributedTo", statement: "headsAttributedQuery", text: headsAttributedQuery},
	{read: "HeadStoredAt", function: "HeadStoredAt", statement: "headStoredAtQuery", text: headStoredAtQuery},
	{"mergeInQuery", "MergeIn", "mergeInQuery", mergeInQuery},
	{read: "LandingOf", function: "LandingOf", statement: "landingQuery"},
	{read: "NewestPullRequestHead", function: "NewestPullRequestHead", statement: "newestQuery"},
	{read: "sharedHeadRepoQuery", function: "SharedHeadRepo", statement: "sharedHeadRepoQuery"},
	{read: "directCompositionQuery", function: "CompositionDirect", statement: "directCompositionQuery"},
	{read: "localAliasCompositionQuery", function: "CompositionLocalAlias", statement: "localAliasCompositionQuery"},
	{read: "globalAliasCompositionQuery", function: "CompositionGlobalAlias", statement: "globalAliasCompositionQuery"},
	{read: "helperCompositionQuery", function: "CompositionHelper", statement: "helperCompositionQuery"},
	{read: "functionAliasCompositionQuery", function: "CompositionFunctionAlias", statement: "functionAliasCompositionQuery"},
	{read: "registeredStatementAlias", function: "RegisteredStatementAlias", statement: "registeredStatementAlias"},
	{read: "registeredParenthesizedAlias", function: "RegisteredParenthesizedAlias", statement: "registeredParenthesizedAlias"},
	{read: "registeredFunctionAlias", function: "RegisteredFunctionAlias", statement: "registeredFunctionAlias"},
	{read: "registeredFunctionCallAlias", function: "RegisteredFunctionCallAlias", statement: "registeredFunctionCallAlias"},
	{read: "registeredEmptyComposition", function: "RegisteredEmptyComposition", statement: "registeredEmptyComposition"},
	{read: "registeredWhitespaceComposition", function: "RegisteredWhitespaceComposition", statement: "registeredWhitespaceComposition"},
	{read: "registeredCommentComposition", function: "RegisteredCommentComposition", statement: "registeredCommentComposition"},
	{read: "registeredTerminatedComposition", function: "RegisteredTerminatedComposition", statement: "registeredTerminatedComposition"},
	{read: "registeredSplitComment", function: "RegisteredSplitComment", statement: "registeredSplitComment"},
	{read: "registeredCommentSuffix", function: "RegisteredCommentSuffix", statement: "registeredCommentSuffix"},
	{read: "registeredCalledComposition", function: "RegisteredCalledComposition", statement: "registeredCalledComposition"},
	{read: "staleCompositionQuery", function: "StaleComposition", statement: "staleCompositionQuery"},
	{read: "DelegatedCanonical", function: "DelegatedCanonical", statement: "delegatedCanonicalQuery"},
	{read: "delegatedDerivedQuery", function: "DelegatedDerived", statement: "delegatedDerivedQuery"},
	{read: "NoSuchRead", function: "Attributor.HeadsAttributedTo", statement: "headsAttributedQuery"}, // want `^headsreads: resultsHeadsReads names the read NoSuchRead, which the package does not declare$`
	{read: "landingQuery", function: "NoSuchFunction", statement: "landingQuery"},                     // want `^headsreads: the read landingQuery names its function NoSuchFunction, which is no function of the package$`
	{read: "HeadStoredAt", function: "HeadStoredAt", statement: "noStatement"},                        // want `^headsreads: the read HeadStoredAt names its statement "noStatement", which is no constant or variable of the package$`
	{read: plannedRead, function: "HeadStoredAt", statement: "headStoredAtQuery"},                     // want `^headsreads: a row of resultsHeadsReads whose read field the rule cannot read as a string constant$`
}

var plannedRead = "HeadStoredAt"

var answeredReads = []string{
	"headsStatement.query",
	"mergeIn",
	"gone", // want `^headsreads: answeredReads names gone, which is no function or method of the package$`
}

var answerShapes = []string{"HeadAnswers", "BranchCarry", "CommitPulls"}

var processHolds = map[string][]string{
	"Branches":        {"mu", "known"},
	"CommitPullReads": {"Mutex", "notBefore", "gone"}, // want `^headsreads: processHolds names CommitPullReads\.gone, which CommitPullReads does not hold$`
	"Missing":         {"mu"},                         // want `^headsreads: processHolds names Missing, which is no type of the package$`
	"notStruct":       {},
	"Listed":          listedFields, // want `^headsreads: processHolds's fields of Listed is no composite literal, so the rule cannot read the names it holds$`
}

var listedFields = []string{"mu"}

// testMemory is a test file's type that keeps answers, outside the rule.
type testMemory struct{ kept []HeadAnswers } // allowed: a test file is outside the rule

func readInATest(answers HeadAnswers) string { return headStoredAtQuery } // allowed: a test file is outside the rule
