package main

// The outcome table: every test and benchmark the plan's section 9 adds, with the outcome each
// tree is held to. The plan's section 3 names three kinds, and this file is their list:
//
//   - parity, a test that keeps a behaviour: a pass in both trees;
//   - newBehaviour, a test that compiles at the base and fails there on the row named beside it,
//     printed through the EDITCOST-EXPECTED marker, and passes at the head;
//   - headOnly, a test no base seam can fail: it runs at the head alone;
//   - benchmark, which the bench mode reads and this mode holds only to a package that passed.
//
// In the baseline mode nothing of production has changed, so a new-behaviour test fails on its row
// in both trees (section 10); in the acceptance mode it fails at the base and passes at the head.
// A test this table does not name - an existing test an $EXISTING_* alternation runs, or a test of
// dispatch://INFRA-7451 or dispatch://INFRA-7452 - is held to a pass in every tree that runs it.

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

// plannedTest is one row of the table: the test, the package whose command runs it, its kind and,
// for a test of new behaviour, the row it fails on at the base (the plan's outcome list).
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

// sectionNine is the plan's section 9 and section 18, test by test.
var sectionNine = []plannedTest{
	// docs: the benchmark and the edit's own tests (agent_edit_bench_test.go, agent_edit_test.go).
	{"BenchmarkAgentEdit", docsPkg, benchmark, ""},
	{"TestAnAgentEditReadsTheForkOnceAndTouchesOnlyItsBlocks", docsPkg, newBehaviour, "forkTrees.read growing by one for an edit (the base's two)"},
	{"TestAnEditsPointerCheckAllocatesInProportion", docsPkg, newBehaviour, "its allocation row"},
	{"TestAGuardedEditRendersWholeAndSaysSo", docsPkg, parity, ""},
	{"TestARefusedOrRolledBackEditLeavesTheLiveRoomUnchanged", docsPkg, parity, ""},
	{"TestTheGrowthWeighAnswersFromTheLayout", docsPkg, parity, ""},
	{"TestADecodableStatePastTheClockThresholdIsNotCopied", docsPkg, newBehaviour, "its first assertion, the allocation below half the encoded state's length"},
	{"TestARefusedContentDocumentTakesTheWholePath", docsPkg, headOnly, ""},
	{"TestEveryTextContentTypeHasAFlagRow", docsPkg, headOnly, ""},
	{"TestAStoredAskAttributeIsStrippedBySplice", docsPkg, parity, ""},
	{"TestTheAskWordingDigestMatchesAsTheWordingMatch", docsPkg, parity, ""},
	{"TestAnApprovalCarriesOverAnUntouchedMarkedCheck", docsPkg, parity, ""},
	{"TestAListItemSelectorEditsWithoutAWholeRead", docsPkg, parity, ""},
	{"TestARepeatedPhraseReadsOnlyTheChosenOccurrence", docsPkg, parity, ""},
	// Head only by the architect's decision (dispatch://INFRA-7453/comment/a80a4003-c3a2-4b48-bfca-3d9d61ff7075):
	// the base already meets its bound, so no base seam fails it.
	{"TestARepeatedPhraseAllocatesNothingPerUnselectedMatch", docsPkg, headOnly, ""},
	{"TestAnEarlierOperationsReadBackRefusalStands", docsPkg, parity, ""},
	{"TestARepeatedBlockIDIsJudgedOverTheWholeDocument", docsPkg, parity, ""},
	{"TestAMoveInPlaceIsNamedWithoutReadingUntouchedBlocks", docsPkg, parity, ""},
	{"TestTheLayoutsAddedBytesOnTheProseFixture", docsPkg, headOnly, ""},
	{"TestAnAgentEditLogsItsPath", docsPkg, headOnly, ""},
	{"TestTheRecorderSeesAWholeRenderOnEveryPath", docsPkg, headOnly, ""},
	// docs: the read point (read_point_test.go).
	{"TestALaterOperationSeesTheEarlierOnes", docsPkg, parity, ""},
	{"TestALaterOperationOverABlockChangedSinceTheReadIsReleased", docsPkg, newBehaviour, "the second operation answering errForkReleased (the base commits it on its fork)"},
	{"TestALaterStructuralOperationAfterAStructuralCommitIsReleased", docsPkg, newBehaviour, "the second operation answering errForkReleased (the base commits it on its fork)"},
	{"TestABrowserEditOfAnotherBlockBetweenTwoOperationsLandsBesideThem", docsPkg, parity, ""},
	{"TestABrowserEditParkedBeforeTheWriteStaysOutOfItsVersion", docsPkg, parity, ""},
	{"TestALaterOperationOnTheWritesStoredStateSeesItsOwnText", docsPkg, parity, ""},
	{"TestAColdWritesLaterOperationMeetsTheGuardsOfARoomThatOpened", docsPkg, newBehaviour, "its first row, the target edited and the operation released"},
	{"TestTheReadPointTakesItsStateVectorWithItsPosition", docsPkg, parity, ""},
	{"TestTheReadPointClockIsTheReadPointsWhenACommitFollows", docsPkg, headOnly, ""},
	{"TestAParkedBrowserEditBetweenTwoOperationsStaysOutOfTheVersion", docsPkg, parity, ""},
	{"TestSuccessiveFormattedOperationsStoreTheBasesText", docsPkg, parity, ""},
	{"TestAConditionalTableEditReadsOnlyItsTable", docsPkg, parity, ""},
	{"TestAMixedConditionalBatchGivesTheBasesFirstError", docsPkg, parity, ""},
	{"TestTableDeletesCheckTheirAnchorsAsTheBaseDoes", docsPkg, parity, ""},
	{"TestAReplacedRoomIsNotTheReadPoint", docsPkg, newBehaviour, "the replacement room's commit to the target releasing the second operation"},
	{"TestAFailedRoomRefusesTheWritesNextOperation", docsPkg, parity, ""},
	{"TestARefusalBeforeTheMutationAbandonsNothing", docsPkg, parity, ""},
	{"TestAFreshReadFollowsAnAbandonBeforeAnyAppend", docsPkg, parity, ""},
	{"TestAMarginOperationAfterABrowserCommitLands", docsPkg, parity, ""},
	// Rows of TestABrowserEditOfAnotherBlockBetweenTwoOperationsLandsBesideThem and
	// TestALaterOperationOnTheWritesStoredStateSeesItsOwnText whose fixtures differ, as tests of their own.
	{"TestABrowserEditOfAFootnoteDefinitionBetweenTwoOperationsLandsBesideThem", docsPkg, parity, ""},
	{"TestAFirstOperationThatChangesNothingKeepsTheRoomsUnstoredText", docsPkg, parity, ""},
	// docs: the inventories, the shadow, the replay, the index, the loss verdict and the fixtures.
	{"TestEveryRouteThatOpensTwoLiveOperationsIsListed", docsPkg, parity, ""},
	{"TestAWindowCommitIsMeasuredOnTheStoredPrefix", docsPkg, parity, ""},
	{"TestAWindowClassWhosePrefixWasFoldedStandsAsObserved", docsPkg, newBehaviour, "the folded prefix's row: the class its room's observer recorded"},
	{"TestAgentEditsStoreTheBasesVersions", docsPkg, parity, ""},
	{"TestAgentEditsRecordNoWholeWork", docsPkg, headOnly, ""},
	{"TestAgentEditsTouchOnlyTheirBlocks", docsPkg, headOnly, ""},
	{"TestAnEditsIndexWritesWhatTheWholeIndexWrites", docsPkg, parity, ""},
	{"TestAnEditsIndexAllocatesInProportion", docsPkg, newBehaviour, "its allocation row"},
	{"TestAColdWritesLossVerdictLoadsNothingWhenTheHeadIsItsOwn", docsPkg, parity, ""},
	{"TestTheProseFixturesMeasureAsPlanned", docsPkg, parity, ""},
	// docs: the rows of sections 6 and 18.
	{"TestTheTailRuleTouchesNoYoungerRow", docsPkg, newBehaviour, "its first row, the young row below an old row of a higher version"},
	{"TestALiveWritesRowsAreStampedAtTheCommit", docsPkg, newBehaviour, "its bare-path row, the row's created_at before the sampled clock_timestamp()"},
	{"TestTreesAtVersionsRenderEachVersionsMarkdown", docsPkg, headOnly, ""},
	// pmdoc: the primitives, over the corpus (pmdoc/edit_cost_test.go).
	{"TestTheStreamedTokenEqualsTokenJSON", pmdocPkg, parity, ""},
	{"TestBlockReadsEqualTheWholeRead", pmdocPkg, parity, ""},
	{"TestTheLocatorsAnswerWhatTheWholeTreeAnswers", pmdocPkg, parity, ""},
	{"TestTouchedBlockParseEqualsTheWholeParse", pmdocPkg, parity, ""},
	{"TestPathCopyOperationsEqualTheWholeOperations", pmdocPkg, parity, ""},
	{"TestPathCopyOperationsShareUntouchedNodes", pmdocPkg, newBehaviour, "its first sharing row"},
	{"TestTheStreamedAnchorQuotesEqualFindMarks", pmdocPkg, parity, ""},
	{"TestTheIndexedIdsAreTheRenderedOffsets", pmdocPkg, parity, ""},
	{"TestEveryEditOperationHasABlockPath", pmdocPkg, parity, ""},
	{"TestSpliceEqualsTheWholeRender", pmdocPkg, parity, ""},
	{"TestTheSpliceDecidesAsPlanned", pmdocPkg, newBehaviour, "the already-charged table"},
	{"TestLayoutReadBackPaddingIsTheParsersCount", pmdocPkg, parity, ""},
	{"TestTouchedBlockReadBackVerdictEqualsTheWholeVerdict", pmdocPkg, parity, ""},
	{"TestTheBlocksDecideReadBackAsTheWholeDocument", pmdocPkg, parity, ""},
	{"TestTheBlocksMentionsEqualTheWholeScan", pmdocPkg, parity, ""},
	{"TestTheBlocksSinceEqualsDocumentSince", pmdocPkg, parity, ""},
	{"TestThePrimitivesAllocateInProportion", pmdocPkg, newBehaviour, "P1 on the 1 MiB document within 64 KiB"},
	{"TestTheRoomSpliceBesideVerbatimTextEqualsTheWholeRender", pmdocPkg, parity, ""},
	{"TestTheReadBackRendersNoWholeDocument", pmdocPkg, headOnly, ""},
	{"TestEveryVerbatimWriterIsFlagged", pmdocPkg, headOnly, ""},
	{"TestTheFragmentParseReadsFrontMatterOnlyAtTheStart", pmdocPkg, headOnly, ""},
	// Section 19's diagnostic, which marks what the narrowed verbatim rule would not read back.
	{"TestNarrowedVerbatimBlocksMarksWhatDoesNotReadBack", pmdocPkg, headOnly, ""},
	// api: the read-back's rows, the released write, the commit error and the route benchmark.
	{"BenchmarkAgentEditRoute", apiPkg, benchmark, ""},
	{"TestDocumentEditReadBackNamesEachTopLevelChange", apiPkg, parity, ""},
	// No route opens a live operation that can meet a guard (its later operations are margin
	// marks), so the released write answers 503 through the docs.API wrapper in both trees.
	{"TestAReleasedWriteAnswersServiceUnavailable", apiPkg, parity, ""},
	{"TestACommitErrorAnswersAServerError", apiPkg, parity, ""},
	// cmd/dispatch and the scanner: section 18's command.
	{"TestAgentEditShareCountsAndSharesTheFlaggedEdits", dispatchPkg, newBehaviour, "the exit status 2 and the unknown-subcommand message of the base's runSubcommand"},
	{"TestAgentEditSharePrintsItsFilter", dispatchPkg, newBehaviour, "the exit status 2 and the unknown-subcommand message of the base's runSubcommand"},
	{"TestTheAgentEditTallyCountsEachPathAndCause", dispatchPkg, newBehaviour, "the exit status 2 and the unknown-subcommand message of the base's runSubcommand"},
	// Section 19 changes this command's controls, so the diagnostic is a new-behaviour row of the
	// same base failure as the three above it: the base holds no agent-edit-share subcommand.
	{"TestAgentEditShareDiagnosticCountsTheUnknownStates", dispatchPkg, newBehaviour, "the exit status 2 and the unknown-subcommand message of the base's runSubcommand"},
	{"TestAgentEditShareReadsTheAccessLogLines", agentEditPkg, headOnly, ""},
	// The verdict's own tests, head only like the program.
	{"TestTheVerdictReadsEachCapturedOutcome", verdictPkg, headOnly, ""},
	{"TestTheReplayRenameIsABijectionOverMintedIds", verdictPkg, headOnly, ""},
}

// planned indexes sectionNine by test name.
var planned = func() map[string]plannedTest {
	byName := make(map[string]plannedTest, len(sectionNine))
	for _, test := range sectionNine {
		byName[test.Name] = test
	}
	return byName
}()

// expectation is what one tree's run must answer for one test: a pass, or the failure a test of
// new behaviour makes at the base on Row, printed through the marker.
type expectation struct {
	Pass bool
	Row  string
}

// expect is the outcome the table holds name to in tree under mode. A name the table does not hold
// is an existing test, or a sibling issue's, and is held to a pass.
func expect(name, tree, mode string) expectation {
	test, known := planned[name]
	if !known {
		return expectation{Pass: true}
	}
	if test.Kind != newBehaviour {
		return expectation{Pass: true}
	}
	if tree == "head" && mode == "acceptance" {
		return expectation{Pass: true}
	}
	// The base, and the tests-only head of a baseline run, which holds no production change.
	return expectation{Row: test.Row}
}
