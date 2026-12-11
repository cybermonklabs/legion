package main

// The outcome table lists the edit-cost tests and benchmarks and the result each tree must give.
// Parity tests pass in both trees. New-behaviour tests fail on a named EDITCOST-EXPECTED row at
// the base, and pass at the acceptance head. Head-only tests require production symbols or
// accounting absent at the base. Benchmarks require a passing package and are measured separately.
// A baseline head contains no production change, so its new-behaviour tests must still fail.
// Existing tests and child-cost tests not listed here must pass wherever they run.
type testKind int

const (
	parity testKind = iota
	newBehaviour
	headOnly
	benchmark
)

func (k testKind) String() string {
	switch k {
	case parity:
		return "parity"
	case newBehaviour:
		return "new behaviour"
	case headOnly:
		return "head only"
	case benchmark:
		return "benchmark"
	}
	return "unknown"
}

// plannedTest names a test, its package and kind, and the exact row its base failure emits.
type plannedTest struct {
	Name string
	Pkg  string
	Kind testKind
	Row  string
}

const (
	docsPkg      = "./internal/dispatch/docs/"
	pmdocPkg     = "./internal/dispatch/pmdoc/"
	apiPkg       = "./internal/dispatch/api/"
	dispatchPkg  = "./cmd/dispatch/"
	agentEditPkg = "./internal/dispatch/accesslog/agentedits/"
	verdictPkg   = "./scripts/edit-cost-job/verdict/"
)

var sectionNine = []plannedTest{
	// Document edits and allocation.
	{"BenchmarkAgentEdit", docsPkg, benchmark, ""},
	{"TestAnAgentEditReadsTheForkOnceAndTouchesOnlyItsBlocks", docsPkg, newBehaviour, "fork reads warm"},
	{"TestAnEditsPointerCheckAllocatesInProportion", docsPkg, newBehaviour, "pointer check allocation 100 blocks against 10,000"},
	{"TestAGuardedEditRendersWholeAndSaysSo", docsPkg, parity, ""},
	{"TestARefusedOrRolledBackEditLeavesTheLiveRoomUnchanged", docsPkg, parity, ""},
	{"TestTheGrowthWeighAnswersFromTheLayout", docsPkg, parity, ""},
	{"TestADecodableStatePastTheClockThresholdIsNotCopied", docsPkg, newBehaviour, "stored state copy a decodable state past the clock threshold"},
	{"TestARefusedContentDocumentTakesTheWholePath", docsPkg, headOnly, ""},
	{"TestEveryTextContentTypeHasAFlagRow", docsPkg, headOnly, ""},
	{"TestAStoredAskAttributeIsStrippedBySplice", docsPkg, parity, ""},
	{"TestTheAskWordingDigestMatchesAsTheWordingMatch", docsPkg, parity, ""},
	{"TestAnApprovalCarriesOverAnUntouchedMarkedCheck", docsPkg, parity, ""},
	{"TestAListItemSelectorEditsWithoutAWholeRead", docsPkg, parity, ""},
	{"TestARepeatedPhraseReadsOnlyTheChosenOccurrence", docsPkg, parity, ""},
	// The base already meets this bound, so no base seam fails it.
	{"TestARepeatedPhraseAllocatesNothingPerUnselectedMatch", docsPkg, headOnly, ""},
	{"TestAnEarlierOperationsReadBackRefusalStands", docsPkg, parity, ""},
	{"TestARepeatedBlockIDIsJudgedOverTheWholeDocument", docsPkg, parity, ""},
	{"TestAMoveInPlaceIsNamedWithoutReadingUntouchedBlocks", docsPkg, parity, ""},
	{"TestTheLayoutsAddedBytesOnTheProseFixture", docsPkg, headOnly, ""},
	{"TestAnAgentEditLogsItsPath", docsPkg, headOnly, ""},
	{"TestTheRecorderSeesAWholeRenderOnEveryPath", docsPkg, headOnly, ""},
	// Read points.
	{"TestALaterOperationSeesTheEarlierOnes", docsPkg, parity, ""},
	{"TestALaterOperationOverABlockChangedSinceTheReadIsReleased", docsPkg, newBehaviour, "the release of a later operation a browser edit of the block the second operation targets"},
	{"TestALaterStructuralOperationAfterAStructuralCommitIsReleased", docsPkg, newBehaviour, "the release of a later operation a structural commit between two structural operations"},
	{"TestABrowserEditOfAnotherBlockBetweenTwoOperationsLandsBesideThem", docsPkg, parity, ""},
	{"TestABrowserEditParkedBeforeTheWriteStaysOutOfItsVersion", docsPkg, parity, ""},
	{"TestALaterOperationOnTheWritesStoredStateSeesItsOwnText", docsPkg, parity, ""},
	{"TestAColdWritesLaterOperationMeetsTheGuardsOfARoomThatOpened", docsPkg, newBehaviour, "the release of a cold write's later operation the browser edited the block the second operation targets"},
	{"TestTheReadPointTakesItsStateVectorWithItsPosition", docsPkg, parity, ""},
	{"TestTheReadPointClockIsTheReadPointsWhenACommitFollows", docsPkg, headOnly, ""},
	{"TestAParkedBrowserEditBetweenTwoOperationsStaysOutOfTheVersion", docsPkg, parity, ""},
	{"TestSuccessiveFormattedOperationsStoreTheBasesText", docsPkg, parity, ""},
	{"TestAConditionalTableEditReadsOnlyItsTable", docsPkg, parity, ""},
	{"TestAMixedConditionalBatchGivesTheBasesFirstError", docsPkg, parity, ""},
	{"TestTableDeletesCheckTheirAnchorsAsTheBaseDoes", docsPkg, parity, ""},
	{"TestAReplacedRoomIsNotTheReadPoint", docsPkg, newBehaviour, "the release of an operation after the room was replaced a commit of the replacement room to the second operation's target"},
	{"TestAFailedRoomRefusesTheWritesNextOperation", docsPkg, parity, ""},
	{"TestARefusalBeforeTheMutationAbandonsNothing", docsPkg, parity, ""},
	{"TestAFreshReadFollowsAnAbandonBeforeAnyAppend", docsPkg, parity, ""},
	{"TestAMarginOperationAfterABrowserCommitLands", docsPkg, parity, ""},
	{"TestABrowserEditOfAFootnoteDefinitionBetweenTwoOperationsLandsBesideThem", docsPkg, parity, ""},
	{"TestAFirstOperationThatChangesNothingKeepsTheRoomsUnstoredText", docsPkg, parity, ""},
	// Inventories, shadow, replay, indexing and carry.
	{"TestEveryRouteThatOpensTwoLiveOperationsIsListed", docsPkg, parity, ""},
	{"TestAWindowCommitIsMeasuredOnTheStoredPrefix", docsPkg, parity, ""},
	{"TestAWindowClassWhosePrefixWasFoldedStandsAsObserved", docsPkg, newBehaviour, "a window class whose prefix was folded stands as observed the stored class"},
	{"TestAgentEditsStoreTheBasesVersions", docsPkg, parity, ""},
	{"TestAgentEditsRecordNoWholeWork", docsPkg, headOnly, ""},
	{"TestAgentEditsTouchOnlyTheirBlocks", docsPkg, headOnly, ""},
	{"TestAnEditsIndexWritesWhatTheWholeIndexWrites", docsPkg, parity, ""},
	{"TestAnEditsIndexAllocatesInProportion", docsPkg, newBehaviour, "the index allocation the warm edit's index"},
	// These rows require the head's owed-index accounting and deferral rules.
	{"TestAnOwedIndexIsPaidInsideTheEditsTransaction", docsPkg, headOnly, ""},
	{"TestAnOwedIndexAboveTheWriteBoundIsReconciled", docsPkg, headOnly, ""},
	{"TestAMarginCommitOnANonIncrementalLayoutRendersNothing", docsPkg, headOnly, ""},
	{"TestACarryReadsNoUntouchedBlock", docsPkg, headOnly, ""},
	{"TestTheBlockCarryEqualsTheWholeCarry", docsPkg, headOnly, ""},
	{"TestAColdWritesLossVerdictLoadsNothingWhenTheHeadIsItsOwn", docsPkg, parity, ""},
	{"TestTheProseFixturesMeasureAsPlanned", docsPkg, parity, ""},
	{"TestTheTailRuleTouchesNoYoungerRow", docsPkg, newBehaviour, "the tail rule touches no younger row a young row below an old row of a higher version"},
	{"TestALiveWritesRowsAreStampedAtTheCommit", docsPkg, newBehaviour, "a live write's rows are stamped at the commit bare path"},
	{"TestTreesAtVersionsRenderEachVersionsMarkdown", docsPkg, headOnly, ""},
	// Per-block primitives.
	{"TestTheStreamedTokenEqualsTokenJSON", pmdocPkg, parity, ""},
	{"TestBlockReadsEqualTheWholeRead", pmdocPkg, parity, ""},
	{"TestTheLocatorsAnswerWhatTheWholeTreeAnswers", pmdocPkg, parity, ""},
	{"TestTouchedBlockParseEqualsTheWholeParse", pmdocPkg, parity, ""},
	{"TestPathCopyOperationsEqualTheWholeOperations", pmdocPkg, parity, ""},
	{"TestPathCopyOperationsShareUntouchedNodes", pmdocPkg, newBehaviour, "TestPathCopyOperationsShareUntouchedNodes/replace-beside-untouched-paragraphs"},
	{"TestTheStreamedAnchorQuotesEqualFindMarks", pmdocPkg, parity, ""},
	{"TestTheIndexedIdsAreTheRenderedOffsets", pmdocPkg, parity, ""},
	{"TestEveryEditOperationHasABlockPath", pmdocPkg, parity, ""},
	{"TestSpliceEqualsTheWholeRender", pmdocPkg, parity, ""},
	{"TestTheSpliceDecidesAsPlanned", pmdocPkg, newBehaviour, "TestTheSpliceDecidesAsPlanned/already-charged-table"},
	{"TestLayoutReadBackPaddingIsTheParsersCount", pmdocPkg, parity, ""},
	{"TestTouchedBlockReadBackVerdictEqualsTheWholeVerdict", pmdocPkg, parity, ""},
	{"TestTheBlocksDecideReadBackAsTheWholeDocument", pmdocPkg, parity, ""},
	{"TestTheBlocksMentionsEqualTheWholeScan", pmdocPkg, parity, ""},
	{"TestTheBlocksSinceEqualsDocumentSince", pmdocPkg, parity, ""},
	{"TestThePrimitivesAllocateInProportion", pmdocPkg, newBehaviour, "TestThePrimitivesAllocateInProportion/the-streamed-token-on-a-1-MiB-document"},
	{"TestTheRoomSpliceBesideVerbatimTextEqualsTheWholeRender", pmdocPkg, newBehaviour, "TestTheRoomSpliceBesideVerbatimTextEqualsTheWholeRender"},
	{"TestTheReadBackRendersNoWholeDocument", pmdocPkg, headOnly, ""},
	{"TestEveryVerbatimWriterIsFlagged", pmdocPkg, headOnly, ""},
	{"TestTheFragmentParseReadsFrontMatterOnlyAtTheStart", pmdocPkg, headOnly, ""},
	{"TestTheNarrowedVerbatimRuleIsSound", pmdocPkg, headOnly, ""},
	{"TestEveryReadingRefusalIsClassed", pmdocPkg, headOnly, ""},
	{"TestNarrowedVerbatimBlocksMarksWhatDoesNotReadBack", pmdocPkg, headOnly, ""},
	// Routes and the measurement command.
	{"BenchmarkAgentEditRoute", apiPkg, benchmark, ""},
	{"TestDocumentEditReadBackNamesEachTopLevelChange", apiPkg, parity, ""},
	{"TestAReleasedWriteAnswersServiceUnavailable", apiPkg, parity, ""},
	{"TestACommitErrorAnswersAServerError", apiPkg, parity, ""},
	{"TestAgentEditShareCountsAndSharesTheFlaggedEdits", dispatchPkg, newBehaviour, "TestAgentEditShareCountsAndSharesTheFlaggedEdits/the counted line set's exit status"},
	{"TestAgentEditSharePrintsItsFilter", dispatchPkg, newBehaviour, "TestAgentEditSharePrintsItsFilter/the filter's exit status"},
	{"TestTheAgentEditTallyCountsEachPathAndCause", dispatchPkg, newBehaviour, "TestTheAgentEditTallyCountsEachPathAndCause/the tally's exit status"},
	{"TestAgentEditShareDiagnosticCountsTheUnknownStates", dispatchPkg, newBehaviour, "TestAgentEditShareDiagnosticCountsTheUnknownStates/the fixture's exit status"},
	{"TestAgentEditShareReadsTheAccessLogLines", agentEditPkg, headOnly, ""},
	{"TestTheVerdictReadsEachCapturedOutcome", verdictPkg, headOnly, ""},
	{"TestTheReplayRenameIsABijectionOverMintedIds", verdictPkg, headOnly, ""},
}

var planned = func() map[string]plannedTest {
	byName := make(map[string]plannedTest, len(sectionNine))
	for _, test := range sectionNine {
		byName[test.Name] = test
	}
	return byName
}()

// Subtests names the only failing subtests permitted at the base, in their original spelling.
// Passing expectations still retain this inventory so missing expected subtests cannot pass.
type expectation struct {
	Pass     bool
	Row      string
	Subtests []string
}

func expect(name, tree, mode string) expectation {
	test, known := planned[name]
	want := expectation{Pass: !known || test.Kind != newBehaviour || tree == "head" && mode == "acceptance", Row: test.Row}
	if name == "TestTheRoomSpliceBesideVerbatimTextEqualsTheWholeRender" {
		want.Subtests = []string{
			"a first front-matter node with no closing fence that a later rule closes",
			"a first front-matter node with no opener",
			"a first front-matter node with text after its closing fence",
		}
	}
	return want
}
