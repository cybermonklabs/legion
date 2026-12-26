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
	{read: "carriageReturnComposition", function: "CarriageReturnComposition", statement: "carriageReturnComposition"},
	{read: "verticalTabComposition", function: "VerticalTabComposition", statement: "verticalTabComposition"},
	{read: "registeredStatementAlias", function: "RegisteredStatementAlias", statement: "registeredStatementAlias"},                      // want `^headsreads: the read registeredStatementAlias registers registeredStatementAlias, which reaches another inventoried statement without a distinct SQL composition$`
	{read: "registeredParenthesizedAlias", function: "RegisteredParenthesizedAlias", statement: "registeredParenthesizedAlias"},          // want `^headsreads: the read registeredParenthesizedAlias registers registeredParenthesizedAlias, which reaches another inventoried statement without a distinct SQL composition$`
	{read: "registeredFunctionAlias", function: "RegisteredFunctionAlias", statement: "registeredFunctionAlias"},                         // want `^headsreads: the read registeredFunctionAlias registers registeredFunctionAlias, which reaches another inventoried statement without a distinct SQL composition$`
	{read: "registeredFunctionCallAlias", function: "RegisteredFunctionCallAlias", statement: "registeredFunctionCallAlias"},             // want `^headsreads: the read registeredFunctionCallAlias registers registeredFunctionCallAlias, which reaches another inventoried statement without a distinct SQL composition$`
	{read: "registeredEmptyComposition", function: "RegisteredEmptyComposition", statement: "registeredEmptyComposition"},                // want `^headsreads: the read registeredEmptyComposition registers registeredEmptyComposition, which reaches another inventoried statement without a distinct SQL composition$`
	{read: "registeredWhitespaceComposition", function: "RegisteredWhitespaceComposition", statement: "registeredWhitespaceComposition"}, // want `^headsreads: the read registeredWhitespaceComposition registers registeredWhitespaceComposition, which reaches another inventoried statement without a distinct SQL composition$`
	{read: "registeredCommentComposition", function: "RegisteredCommentComposition", statement: "registeredCommentComposition"},          // want `^headsreads: the read registeredCommentComposition registers registeredCommentComposition, which reaches another inventoried statement without a distinct SQL composition$`
	{read: "registeredCarriageReturnComment", function: "RegisteredCarriageReturnComment", statement: "registeredCarriageReturnComment"}, // want `^headsreads: the read registeredCarriageReturnComment registers registeredCarriageReturnComment, which reaches another inventoried statement without a distinct SQL composition$`
	{read: "registeredLineFeedComment", function: "RegisteredLineFeedComment", statement: "registeredLineFeedComment"},                   // want `^headsreads: the read registeredLineFeedComment registers registeredLineFeedComment, which reaches another inventoried statement without a distinct SQL composition$`
	{read: "registeredTerminatedComposition", function: "RegisteredTerminatedComposition", statement: "registeredTerminatedComposition"}, // want `^headsreads: the read registeredTerminatedComposition registers registeredTerminatedComposition, which reaches another inventoried statement without a distinct SQL composition$`
	{read: "registeredSplitComment", function: "RegisteredSplitComment", statement: "registeredSplitComment"},                            // want `^headsreads: the read registeredSplitComment registers registeredSplitComment, which reaches another inventoried statement without a distinct SQL composition$`
	{read: "registeredCommentSuffix", function: "RegisteredCommentSuffix", statement: "registeredCommentSuffix"},                         // want `^headsreads: the read registeredCommentSuffix registers registeredCommentSuffix, which reaches another inventoried statement without a distinct SQL composition$`
	{read: "registeredCalledComposition", function: "RegisteredCalledComposition", statement: "registeredCalledComposition"},             // want `^headsreads: the read registeredCalledComposition registers registeredCalledComposition, which reaches another inventoried statement without a distinct SQL composition$`
	{read: "staleCompositionQuery", function: "StaleComposition", statement: "staleCompositionQuery"},
	{read: "DelegatedCanonical", function: "DelegatedCanonical", statement: "delegatedCanonicalQuery"},
	{read: "delegatedDerivedQuery", function: "DelegatedDerived", statement: "delegatedDerivedQuery"},
	{read: "IndirectAliasCanonical", function: "IndirectAliasCanonical", statement: "indirectAliasCanonicalQuery"},
	{read: "indirectAliasDerivedQuery", function: "indirectAliasOwner", statement: "indirectAliasDerivedQuery"},
	{read: "IndirectHelperCanonical", function: "IndirectHelperCanonical", statement: "indirectHelperCanonicalQuery"},
	{read: "indirectHelperDerivedQuery", function: "indirectHelperOwner", statement: "indirectHelperDerivedQuery"},
	{read: "MixedOwnerCanonical", function: "MixedOwnerCanonical", statement: "mixedOwnerCanonicalQuery"},
	{read: "mixedOwnerDerivedQuery", function: "mixedCompositionOwner", statement: "mixedOwnerDerivedQuery"},
	{read: "privateCanonicalQuery", function: "privateCanonicalOwner", statement: "privateCanonicalQuery"},
	{read: "PrivateAliasCanonical", function: "PrivateAliasCanonical", statement: "privateAliasCanonicalQuery"},
	{read: "privateAliasQuery", function: "privateAliasOwner", statement: "privateAliasQuery"}, // want `^headsreads: the read privateAliasQuery registers privateAliasQuery, which reaches another inventoried statement without a distinct SQL composition$`
	{read: "PrivateDerivedCanonical", function: "PrivateDerivedCanonical", statement: "privateDerivedCanonicalQuery"},
	{read: "privateDerivedQuery", function: "privateDerivedOwner", statement: "privateDerivedQuery"},
	{read: "pairedVarDerivedQuery", function: "PairedVarDerived", statement: "pairedVarDerivedQuery"},
	{read: "pairedVarOtherDerivedQuery", function: "PairedVarOtherDerived", statement: "pairedVarOtherDerivedQuery"},
	{read: "pairedConstPrivateQuery", function: "pairedConstPrivateOwner", statement: "pairedConstPrivateQuery"},
	{read: "PairedConstCanonical", function: "PairedConstCanonical", statement: "pairedConstCanonicalQuery"},
	{read: "pairedConstDerivedQuery", function: "PairedConstDerived", statement: "pairedConstDerivedQuery"},
	{read: "pairedConstOtherDerivedQuery", function: "PairedConstOtherDerived", statement: "pairedConstOtherDerivedQuery"},
	{read: "InheritedCanonical", function: "InheritedCanonical", statement: "inheritedCanonicalQuery"},
	{read: "inheritedDerivedQuery", function: "InheritedDerived", statement: "inheritedDerivedQuery"},
	{read: "UnpairedCanonical", function: "UnpairedCanonical", statement: "unpairedCanonicalQuery"},
	{read: "MixedFieldCanonical", function: "MixedFieldCanonical", statement: "mixedFieldCanonicalQuery"},
	{read: "mixedFieldDerivedQuery", function: "mixedFieldOwner", statement: "mixedFieldDerivedQuery"},
	{read: "ReverseMixedFieldCanonical", function: "ReverseMixedFieldCanonical", statement: "reverseMixedFieldCanonicalQuery"},
	{read: "reverseMixedFieldDerivedQuery", function: "reverseMixedFieldOwner", statement: "reverseMixedFieldDerivedQuery"},
	{read: "UnderlyingFieldCanonical", function: "UnderlyingFieldCanonical", statement: "underlyingFieldCanonicalQuery"},
	{read: "underlyingFieldDerivedQuery", function: "UnderlyingFieldOwner", statement: "underlyingFieldDerivedQuery"},
	{read: "ReverseUnderlyingFieldCanonical", function: "ReverseUnderlyingFieldCanonical", statement: "reverseUnderlyingFieldCanonicalQuery"},
	{read: "reverseUnderlyingFieldDerivedQuery", function: "ReverseUnderlyingFieldOwner", statement: "reverseUnderlyingFieldDerivedQuery"},
	{read: "privatePlainCanonicalQuery", function: "privatePlainCanonicalOwner", statement: "privatePlainCanonicalQuery"},
	{read: "OmittedOwnerCanonical", function: "OmittedOwnerCanonical", statement: "omittedOwnerCanonicalQuery"},
	{read: "omittedOwnerDerivedQuery", function: "OmittedOwnerComposition", statement: "omittedOwnerDerivedQuery"},
	{read: "blankSiblingCanonicalQuery", function: "blankSiblingCanonicalOwner", statement: "blankSiblingCanonicalQuery"},
	{read: "elidedBlankSiblingCanonicalQuery", function: "elidedBlankSiblingCanonicalOwner", statement: "elidedBlankSiblingCanonicalQuery"},
	{read: "BlankClosureCanonical", function: "BlankClosureCanonical", statement: "blankClosureCanonicalQuery"},
	{read: "blankClosureDerivedQuery", function: "BlankClosureOwner", statement: "blankClosureDerivedQuery"},
	{read: "omittedPlainCanonicalQuery", function: "omittedPlainCanonicalOwner", statement: "omittedPlainCanonicalQuery"},
	{read: "MixedInheritedCanonical", function: "MixedInheritedCanonical", statement: "mixedInheritedCanonicalQuery"},
	{read: "mixedInheritedDerivedQuery", function: "mixedInheritedOwner", statement: "mixedInheritedDerivedQuery"},
	{read: "StoredReassembly", function: "StoredReassembly", statement: "storedReassemblyQuery"},
	{read: "storedReassemblyOuterQuery", function: "StoredReassemblyOuter", statement: "storedReassemblyOuterQuery"},
	{read: "storedReassemblyCTEQuery", function: "StoredReassemblyCTE", statement: "storedReassemblyCTEQuery"},
	{read: "storedReassemblyValuesQuery", function: "StoredReassemblyValues", statement: "storedReassemblyValuesQuery"},
	{read: "storedReassemblyTableQuery", function: "StoredReassemblyTable", statement: "storedReassemblyTableQuery"},
	{read: "registeredStoredReassembly", function: "RegisteredStoredReassembly", statement: "registeredStoredReassembly"}, // want `^headsreads: the read registeredStoredReassembly registers registeredStoredReassembly, which reaches another inventoried statement without a distinct SQL composition$`
	{read: "registeredStoredComment", function: "RegisteredStoredComment", statement: "registeredStoredComment"},          // want `^headsreads: the read registeredStoredComment registers registeredStoredComment, which reaches another inventoried statement without a distinct SQL composition$`
	{read: "registeredStoredInnerQuery", function: "RegisteredStoredInnerQuery", statement: "registeredStoredInnerQuery"}, // want `^headsreads: the read registeredStoredInnerQuery registers registeredStoredInnerQuery, which reaches another inventoried statement without a distinct SQL composition$`
	{read: "NoSuchRead", function: "Attributor.HeadsAttributedTo", statement: "headsAttributedQuery"},                     // want `^headsreads: resultsHeadsReads names the read NoSuchRead, which the package does not declare$`
	{read: "landingQuery", function: "NoSuchFunction", statement: "landingQuery"},                                         // want `^headsreads: the read landingQuery names its function NoSuchFunction, which is no function of the package$`
	{read: "HeadStoredAt", function: "HeadStoredAt", statement: "noStatement"},                                            // want `^headsreads: the read HeadStoredAt names its statement "noStatement", which is no constant or variable of the package$`
	{read: plannedRead, function: "HeadStoredAt", statement: "headStoredAtQuery"},                                         // want `^headsreads: a row of resultsHeadsReads whose read field the rule cannot read as a string constant$`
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
