package main

// testKind selects the outcome contract for a test or benchmark.
type testKind int

const (
	parity testKind = iota
	newBehaviour
	headOnly
	benchmark
	measuredReference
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
	case measuredReference:
		return "measured reference + cross-tree equality"
	}
	return "unknown"
}

// plannedTest names a test, its package and kind, and the exact row its base failure emits.
// Subtests names the only subtests allowed to fail at the base, in their original spelling.
type plannedTest struct {
	Name     string
	Pkg      string
	Kind     testKind
	Row      string
	Subtests []string
}

const (
	docsPkg      = "./internal/dispatch/docs/"
	pmdocPkg     = "./internal/dispatch/pmdoc/"
	apiPkg       = "./internal/dispatch/api/"
	dispatchPkg  = "./cmd/dispatch/"
	agentEditPkg = "./internal/dispatch/accesslog/agentedits/"
	verdictPkg   = "./scripts/edit-cost-job/verdict/"
)

// plannedTests lists the tests and benchmarks and each tree's required outcome.
// Parity tests pass in both trees. New-behaviour tests emit a named EDITCOST-EXPECTED failure
// in the base tree and pass at the acceptance head. Head-only tests require production symbols
// or accounting absent at the base. Benchmarks require a passing package and are judged
// separately. In baseline mode new-behaviour tests still fail in both trees.
// Existing tests and child-cost tests not listed here must pass wherever they run.
var plannedTests = []plannedTest{
	// Document edits and allocation.
	{"BenchmarkAgentEdit", docsPkg, benchmark, "", nil},
	{"TestAnAgentEditReadsTheForkOnceAndTouchesOnlyItsBlocks", docsPkg, newBehaviour, "fork reads warm", nil},
	{"TestAnEditsPointerCheckAllocatesInProportion", docsPkg, newBehaviour, "pointer check allocation 100 blocks against 10,000", nil},
	{"TestAGuardedEditRendersWholeAndSaysSo", docsPkg, parity, "", nil},
	{"TestARefusedOrRolledBackEditLeavesTheLiveRoomUnchanged", docsPkg, parity, "", nil},
	{"TestTheGrowthWeighAnswersFromTheLayout", docsPkg, parity, "", nil},
	{"TestADecodableStatePastTheClockThresholdIsNotCopied", docsPkg, newBehaviour, "stored state copy a decodable state past the clock threshold", nil},
	{"TestARefusedContentDocumentTakesTheWholePath", docsPkg, headOnly, "", nil},
	{"TestEveryTextContentTypeHasAFlagRow", docsPkg, headOnly, "", nil},
	{"TestAStoredAskAttributeIsStrippedBySplice", docsPkg, parity, "", nil},
	{"TestTheAskWordingDigestMatchesAsTheWordingMatch", docsPkg, parity, "", nil},
	{"TestAnOrdinaryEditDoesNotReadAMatchedAskCopy", docsPkg, newBehaviour, "copy matching an untouched answered holder", nil},
	{"TestAnEmptyTrailingChildKeepsTheFollowingTypedBlocksInTheirHolders", docsPkg, headOnly, "", nil},
	{"TestAnApprovalCarriesOverAnUntouchedMarkedCheck", docsPkg, parity, "", nil},
	{"TestAListItemSelectorEditsWithoutAWholeRead", docsPkg, parity, "", nil},
	{"TestARepeatedPhraseReadsOnlyTheChosenOccurrence", docsPkg, parity, "", nil},
	// The base already meets this bound, so no base seam fails it.
	{"TestARepeatedPhraseAllocatesNothingPerUnselectedMatch", docsPkg, headOnly, "", nil},
	{"TestAnEarlierOperationsReadBackRefusalStands", docsPkg, parity, "", nil},
	{"TestARepeatedBlockIDIsJudgedOverTheWholeDocument", docsPkg, parity, "", nil},
	{"TestAMoveInPlaceIsNamedWithoutReadingUntouchedBlocks", docsPkg, parity, "", nil},
	{"TestTheLayoutsAddedBytesOnTheProseFixture", docsPkg, headOnly, "", nil},
	{"TestAnAgentEditLogsItsPath", docsPkg, headOnly, "", nil},
	{"TestTheRecorderSeesAWholeRenderOnEveryPath", docsPkg, headOnly, "", nil},
	// Read points.
	{"TestALaterOperationSeesTheEarlierOnes", docsPkg, parity, "", nil},
	{"TestALaterOperationOverABlockChangedSinceTheReadIsReleased", docsPkg, newBehaviour, "the release of a later operation a browser edit of the block the second operation targets", nil},
	{"TestALaterStructuralOperationAfterAStructuralCommitIsReleased", docsPkg, newBehaviour, "the release of a later operation a structural commit between two structural operations", nil},
	{"TestABrowserEditOfAnotherBlockBetweenTwoOperationsLandsBesideThem", docsPkg, parity, "", nil},
	{"TestABrowserEditParkedBeforeTheWriteStaysOutOfItsVersion", docsPkg, parity, "", nil},
	{"TestALaterOperationOnTheWritesStoredStateSeesItsOwnText", docsPkg, parity, "", nil},
	{"TestAColdWritesLaterOperationMeetsTheGuardsOfARoomThatOpened", docsPkg, newBehaviour, "the release of a cold write's later operation the browser edited the block the second operation targets", nil},
	{"TestTheReadPointTakesItsStateVectorWithItsPosition", docsPkg, parity, "", nil},
	{"TestTheReadPointClockIsTheReadPointsWhenACommitFollows", docsPkg, headOnly, "", nil},
	{"TestAParkedBrowserEditBetweenTwoOperationsStaysOutOfTheVersion", docsPkg, parity, "", nil},
	{"TestSuccessiveFormattedOperationsStoreTheBasesText", docsPkg, parity, "", nil},
	{"TestAConditionalTableEditReadsOnlyItsTable", docsPkg, parity, "", nil},
	{"TestAMixedConditionalBatchGivesTheBasesFirstError", docsPkg, parity, "", nil},
	{"TestTableDeletesCheckTheirAnchorsAsTheBaseDoes", docsPkg, parity, "", nil},
	{"TestABrowserCommitWhileAConditionalEditWaitsForTheDocumentLockFailsItsPrecondition", docsPkg, parity, "", nil},
	{"TestAConditionalEditAfterARefusedTableEditAndABrowserCommitFailsItsPrecondition", docsPkg, parity, "", nil},
	{"TestABrowserCommitAtAConditionalEditsReadPointWaitsForItsOperation", docsPkg, headOnly, "", nil},
	{"TestACommitAfterTheReadPointsDrainIsInTheEditsReadPoint", docsPkg, headOnly, "", nil},
	{"TestAReplacedRoomIsNotTheReadPoint", docsPkg, newBehaviour, "the release of an operation after the room was replaced a commit of the replacement room to the second operation's target", nil},
	{"TestAFailedRoomRefusesTheWritesNextOperation", docsPkg, parity, "", nil},
	{"TestARefusalBeforeTheMutationAbandonsNothing", docsPkg, parity, "", nil},
	{"TestAFreshReadFollowsAnAbandonBeforeAnyAppend", docsPkg, parity, "", nil},
	{"TestAMarginOperationAfterABrowserCommitLands", docsPkg, parity, "", nil},
	{"TestABrowserEditOfAFootnoteDefinitionBetweenTwoOperationsLandsBesideThem", docsPkg, parity, "", nil},
	{"TestAFirstOperationThatChangesNothingKeepsTheRoomsUnstoredText", docsPkg, parity, "", nil},
	// The read-point guard's rows (c-read-point-guard): rows 1 and 2 are new behaviour, row 3 keeps it.
	{"TestAnOperationOverABlockWithNoIDThatABrowserTypedInIsReleased", docsPkg, newBehaviour, "the release of an operation over a block with no id a browser typed in the paragraph", nil},
	{"TestAConditionalReplacementOverABrowserEditSinceItsReadIsReleased", docsPkg, newBehaviour, "TestAConditionalReplacementOverABrowserEditSinceItsReadIsReleased", []string{
		"a warm room",
		"a cold document",
	}},
	{"TestABrowsersNewParagraphReleasesNoOperationThatKeepsTheBlockList", docsPkg, parity, "", nil},
	{"TestAStampedBlockABrowserTypesInIsNoEditOfTheWrite", docsPkg, parity, "", nil},
	{"TestALaterEditOfAStampedBlockABrowserTypedInIsReleased", docsPkg, newBehaviour, "TestALaterEditOfAStampedBlockABrowserTypedInIsReleased", []string{
		"a paragraph with no id, a second operation of the paragraph",
		"a paragraph holding another's id, a second operation of the paragraph",
	}},
	// The loss check's and the move's rows (c-generated-parity).
	{"TestAWriteIsRefusedWhenABrowserRemovesTheBlockAroundTextItWroteInANestedBlock", docsPkg, parity, "", nil},
	{"TestAWriteIsRefusedWhenABrowserRemovesTheTextItsOwnDeletionLeft", docsPkg, parity, "", nil},
	{"TestAWriteIsRefusedWhenABrowserRemovesTheOtherTextItsFirstOperationWrote", docsPkg, newBehaviour, "TestAWriteIsRefusedWhenABrowserRemovesTheOtherTextItsFirstOperationWrote", nil},
	{"TestAWriteThatDeletesItsOwnTextInALaterOperationLosesNothing", docsPkg, newBehaviour, "TestAWriteThatDeletesItsOwnTextInALaterOperationLosesNothing", []string{
		"a delete by text, alone",
		"a delete by text, beside a browser keystroke in another paragraph",
		"a delete by block, alone",
		"a delete by block, beside a browser keystroke in another paragraph",
	}},
	{"TestAReleasedWriteVersionsAndCommitsNothing", docsPkg, newBehaviour, "the released operation", nil},
	{"TestAMoveToTheStartLandsBesideABrowserKeystrokeInABlockItPasses", docsPkg, newBehaviour, "a move to the start past the block a browser typed into", nil},
	{"TestAVersionStripsUnderTheSchemaItsCaptureTook", docsPkg, headOnly, "", nil},
	{"TestTheVersionsOfAPinnedOperationKeepItsSchemaAcrossAnInstall", docsPkg, headOnly, "", nil},
	// The real-loss rows the base already holds, which both trees pass alike.
	{"TestAnEditIsRefusedWhenAConcurrentChangeRemovesItsTextBeforeTheVersion", docsPkg, parity, "", nil},
	{"TestAnEditReportsTextTheRoomLostBetweenTheVersionAndThePublish", docsPkg, parity, "", nil},
	{"TestABatchNamesOnlyTheOperationsWhoseTextWentMissing", docsPkg, parity, "", nil},
	// Inventories, shadow, replay, indexing and carry.
	{"TestEveryRouteThatOpensTwoLiveOperationsIsListed", docsPkg, parity, "", nil},
	{"TestAWindowCommitIsMeasuredOnTheStoredPrefix", docsPkg, headOnly, "", nil},
	{"TestAWindowClassWhosePrefixWasFoldedStandsAsObserved", docsPkg, newBehaviour, "a window class whose prefix was folded stands as observed the stored class", nil},
	{"TestAgentEditsStoreTheBasesVersionsOverCorpusPart1", docsPkg, parity, "", nil},
	{"TestAgentEditsStoreTheBasesVersionsOverCorpusPart2", docsPkg, parity, "", nil},
	{"TestAgentEditsStoreTheBasesVersionsOverCorpusPart3", docsPkg, parity, "", nil},
	{"TestAgentEditsStoreTheBasesVersionsOverCorpusPart4", docsPkg, parity, "", nil},
	{"TestAgentEditsStoreTheBasesVersionsOverCorpusPart5", docsPkg, parity, "", nil},
	{"TestAgentEditsStoreTheBasesVersionsOverCorpusPart6", docsPkg, parity, "", nil},
	{"TestAgentEditsStoreTheBasesVersionsOverCorpusPart7", docsPkg, parity, "", nil},
	{"TestAgentEditsStoreTheBasesVersionsOverCorpusPart8", docsPkg, parity, "", nil},
	{"TestAgentEditsStoreTheBasesVersionsOverATableSpendingTheWholeSpanBudget", docsPkg, parity, "", nil},
	{"TestAgentEditsStoreTheBasesVersionsOverATableSpendingACellPastTheSpanBudget", docsPkg, parity, "", nil},
	{"TestAgentEditsStoreTheBasesVersionsOverATableWhoseGapFillTheSpanBudgetStops", docsPkg, parity, "", nil},
	{"TestAgentEditsStoreTheBasesVersionsOverGuardedShapes", docsPkg, parity, "", nil},
	{"TestAgentEditsStoreTheBasesVersionsOverNamedShapes", docsPkg, parity, "", nil},
	{"TestAgentEditsStoreTheBasesVersionsAcrossSchemaInstalls", docsPkg, parity, "", nil},
	{"TestGeneratedAgentEditsStoreTheBasesVersions", docsPkg, parity, "", nil},
	{"TestAgentEditsRecordNoWholeWork", docsPkg, headOnly, "", nil},
	{"TestAgentEditsTouchOnlyTheirBlocks", docsPkg, headOnly, "", nil},
	{"TestAnEditsIndexWritesWhatTheWholeIndexWrites", docsPkg, parity, "", nil},
	{"TestAnEditsIndexAllocatesInProportion", docsPkg, newBehaviour, "the index allocation the warm edit's index", nil},
	{"TestADerivedMentionScanKeepsLaterLeadingContentMarks", docsPkg, headOnly, "", nil},
	{"TestAnIndexResolvesAllScannedIssueKeysInOneRead", docsPkg, headOnly, "", nil},
	// These rows require the head's owed-index accounting and deferral rules.
	{"TestAnOwedIndexIsPaidInsideTheEditsTransaction", docsPkg, headOnly, "", nil},
	{"TestAnOwedIndexAboveTheWriteBoundIsReconciled", docsPkg, headOnly, "", nil},
	{"TestAnAbandonedOperationLeavesItsWriteOwingNoIndex", docsPkg, headOnly, "", nil},
	{"TestTheOwedIndexPassMeasuresNoTotalsTheEditStored", docsPkg, headOnly, "", nil},
	{"TestACarriedTotalsEditStoresTheWholeRendersSchemaVersion", docsPkg, headOnly, "", nil},
	{"TestAMarginCommitOnANonIncrementalLayoutRendersNothing", docsPkg, headOnly, "", nil},
	{"TestACarryReadsNoUntouchedBlock", docsPkg, headOnly, "", nil},
	{"TestAnAgentEditOfADocumentHoldingACopiedAskRendersNoUntouchedBlock", docsPkg, headOnly, "", nil},
	{"TestACopiedAskCarryNamesTheSameActorsOnBothBranches", docsPkg, headOnly, "", nil},
	{"TestACopiedAsksCarriedStateWriteNamesItsAnswerer", docsPkg, headOnly, "", nil},
	{"TestTheBlockCarryEqualsTheWholeCarry", docsPkg, headOnly, "", nil},
	{"TestAColdWritesLossVerdictLoadsNothingWhenTheHeadIsItsOwn", docsPkg, parity, "", nil},
	{"TestTheTailRuleTouchesNoYoungerRow", docsPkg, newBehaviour, "the tail rule touches no younger row a young row below an old row of a higher version", nil},
	{"TestALiveWritesRowsAreStampedAtTheCommit", docsPkg, newBehaviour, "a live write's rows are stamped at the commit bare path", nil},
	{"TestTreesAtVersionsRenderEachVersionsMarkdown", docsPkg, headOnly, "", nil},
	// The block-work scope row of c-edit-cost-records, and the schema-install rows the head runs alone.
	{"TestAWholeRenderCountsOnTheWriteThatMadeIt", docsPkg, headOnly, "", nil},
	{"TestASchemaInstallRendersTheRoomWholeOnceAndTheNextEditSplices", docsPkg, headOnly, "", nil},
	{"TestAnInstallOfTheServedSchemaCostsTheNextEditNoWholeRender", docsPkg, headOnly, "", nil},
	{"TestAnEditAfterAReadTookTheWholeRenderLeavesAWholeIndex", docsPkg, headOnly, "", nil},
	{"TestAfterASchemaInstallTheResidentReadsRenderOnce", docsPkg, headOnly, "", nil},
	// Per-block primitives.
	{"TestTheStreamedTokenEqualsTokenJSON", pmdocPkg, measuredReference, "", nil},
	{"TestBlockReadsEqualTheWholeRead", pmdocPkg, measuredReference, "", nil},
	{"TestTheLocatorsAnswerWhatTheWholeTreeAnswers", pmdocPkg, measuredReference, "", nil},
	{"TestTheSubstitutedLocatorsAnswerWhatTheWholeTreeAnswers", pmdocPkg, measuredReference, "", nil},
	{"TestMarkTreeRangeEqualsTheReadBackAfterMarkRange", pmdocPkg, measuredReference, "", nil},
	{"TestTouchedBlockParseEqualsTheWholeParse", pmdocPkg, measuredReference, "", nil},
	{"TestPathCopyOperationsEqualTheWholeOperations", pmdocPkg, measuredReference, "", nil},
	{"TestPathCopyOperationsShareUntouchedNodes", pmdocPkg, newBehaviour, "TestPathCopyOperationsShareUntouchedNodes/replace-beside-untouched-paragraphs", nil},
	{"TestTheStreamedAnchorQuotesEqualFindMarks", pmdocPkg, measuredReference, "", nil},
	{"TestTheIndexedIdsAreTheRenderedOffsets", pmdocPkg, measuredReference, "", nil},
	{"TestEveryEditOperationHasABlockPath", pmdocPkg, parity, "", nil},
	{"TestSpliceEqualsTheWholeRender", pmdocPkg, measuredReference, "", nil},
	{"TestTheSpliceDecidesAsPlanned", pmdocPkg, newBehaviour, "TestTheSpliceDecidesAsPlanned/already-charged-table", nil},
	{"TestLayoutReadBackPaddingIsTheParsersCount", pmdocPkg, measuredReference, "", nil},
	{"TestTouchedBlockReadBackVerdictEqualsTheWholeVerdict", pmdocPkg, measuredReference, "", nil},
	{"TestTheBlocksDecideReadBackAsTheWholeDocument", pmdocPkg, measuredReference, "", nil},
	{"TestTheBlocksMentionsEqualTheWholeScan", pmdocPkg, measuredReference, "", nil},
	{"TestTheBlocksSinceEqualsDocumentSince", pmdocPkg, measuredReference, "", nil},
	{"TestReadForDisplayMatchesItsFixtures", pmdocPkg, parity, "", nil},
	{"TestIncrementalRenderMatchesTheWholeRenderOnTheFixtures", pmdocPkg, parity, "", nil},
	{"TestIncrementalRenderMatchesTheWholeRenderOnALargeDocument", pmdocPkg, parity, "", nil},
	{"TestIncrementalRenderCorpus", pmdocPkg, parity, "", nil},
	{"TestIncrementalRenderGuards", pmdocPkg, parity, "", nil},
	{"TestThePrimitivesAllocateInProportion", pmdocPkg, newBehaviour, "TestThePrimitivesAllocateInProportion/the-streamed-token-on-a-1-MiB-document", nil},
	// Each subtest named here is a splice decline case - a first front-matter node the parser
	// does not read whole as closed front matter, or two labels the parser reads as one - which
	// the base's room splice takes and the head's declines.
	{"TestTheRoomSpliceBesideVerbatimTextEqualsTheWholeRender", pmdocPkg, newBehaviour, "TestTheRoomSpliceBesideVerbatimTextEqualsTheWholeRender", []string{
		"a first front-matter node with no closing fence that a later rule closes",
		"a first front-matter node with no opener",
		"a first front-matter node with text after its closing fence",
		"no splice: a paragraph and a rule inserted beside an unclosed first front matter",
		"no splice: an unclosed front matter inserted first",
		"no splice: the closer of the first front matter deleted in place",
		"no splice: the first front matter closed in its own block",
		"folded labels: the two definitions reversed",
		"folded labels: one definition deleted",
	}},
	{"TestTheReadBackRendersNoWholeDocument", pmdocPkg, headOnly, "", nil},
	{"TestEveryVerbatimWriterIsFlagged", pmdocPkg, headOnly, "", nil},
	{"TestTheFragmentParseReadsFrontMatterOnlyAtTheStart", pmdocPkg, headOnly, "", nil},
	{"TestTheNarrowedVerbatimRuleIsSound", pmdocPkg, headOnly, "", nil},
	{"TestEveryReadingRefusalIsClassed", pmdocPkg, headOnly, "", nil},
	{"TestBlocksThatHoldNoBlockReadAsTheWholeParse", pmdocPkg, headOnly, "", nil},
	{"TestStoredVerdictFromBlocksMatchesRefuseMisreadStored", pmdocPkg, headOnly, "", nil},
	{"TestMultilineCodeLanguageEqualsItsNormalizedBlock", pmdocPkg, headOnly, "", nil},
	{"TestAnOperationRendersUnderTheSchemaItTook", pmdocPkg, headOnly, "", nil},
	{"TestTheIncrementalPathAnswersWhatTheWholePathAnswers", pmdocPkg, headOnly, "", nil},
	{"TestTheAgentSpliceTakesWhatR1DoesNotListAndNamesWhatItDoes", pmdocPkg, headOnly, "", nil},
	{"TestTheStreamedTokenDecodesNoMarkedRun", pmdocPkg, headOnly, "", nil},
	{"TestNarrowedVerbatimBlocksMarksWhatDoesNotReadBack", pmdocPkg, headOnly, "", nil},
	{"TestBlockReadsRespectTheLeadingMarkPosition", pmdocPkg, headOnly, "", nil},
	{"TestBlockRecordsKeepLeadingContentMarks", pmdocPkg, headOnly, "", nil},
	{"TestCarryStreamSpellsContentMarksAtItsNewStart", pmdocPkg, headOnly, "", nil},
	{"TestCarryInputsAccountForLeadingMarkVariants", pmdocPkg, headOnly, "", nil},
	{"TestBlockScansRespectTheLeadingMarkPosition", pmdocPkg, headOnly, "", nil},
	{"TestAMoveTowardTheStartWritesOnlyTheMovedBlock", pmdocPkg, headOnly, "", nil},
	// Routes and the measurement command.
	{"BenchmarkAgentEditRoute", apiPkg, benchmark, "", nil},
	{"TestDocumentEditReadBackNamesAMovedBlock", apiPkg, parity, "", nil},
	{"TestDocumentEditReadBackBoundIsCharactersNotBytes", apiPkg, parity, "", nil},
	{"TestDocumentEditReadBackNamesEachTopLevelChange", apiPkg, parity, "", nil},
	{"TestAReleasedWriteAnswersServiceUnavailable", apiPkg, newBehaviour, "TestAReleasedWriteAnswersServiceUnavailable/block-second-target", []string{
		"block-second-target",
		"block-earlier-target",
		"fragment",
	}},
	{"TestACommitErrorAnswersAServerError", apiPkg, parity, "", nil},
	{"TestAgentEditShareCountsAndSharesTheFlaggedEdits", dispatchPkg, newBehaviour, "TestAgentEditShareCountsAndSharesTheFlaggedEdits/the counted line set's exit status", nil},
	{"TestAgentEditSharePrintsItsFilter", dispatchPkg, newBehaviour, "TestAgentEditSharePrintsItsFilter/the filter's exit status", nil},
	{"TestTheAgentEditTallyCountsEachPathAndCause", dispatchPkg, newBehaviour, "TestTheAgentEditTallyCountsEachPathAndCause/the tally's exit status", nil},
	{"TestAgentEditShareDiagnosticCountsTheUnknownStates", dispatchPkg, newBehaviour, "TestAgentEditShareDiagnosticCountsTheUnknownStates/the fixture's exit status", nil},
	{"TestAgentEditShareHoldsNoConnectionIdle", dispatchPkg, headOnly, "", nil},
	{"TestAgentEditShareJudgesNoWindowWithoutAnAgentEdit", dispatchPkg, headOnly, "", nil},
	{"TestAgentEditShareReadsTheAccessLogLines", agentEditPkg, headOnly, "", nil},
	{"TestTheVerdictReadsEachCapturedOutcome", verdictPkg, headOnly, "", nil},
	{"TestTheReplayRenameIsABijectionOverMintedIds", verdictPkg, headOnly, "", nil},
	{"TestTheReplayRenameScopesMintedIdsToTheirShape", verdictPkg, headOnly, "", nil},
	{"TestTheVerdictRequiresTheExpectedRow", verdictPkg, headOnly, "", nil},
	{"TestTheVerdictJudgesEachSubtest", verdictPkg, headOnly, "", nil},
	{"TestTheReplayComparesTaskProgress", verdictPkg, headOnly, "", nil},
	{"TestTheReplayComparesTheIndexColumns", verdictPkg, headOnly, "", nil},
	{"TestTheReplayEndsASequenceWhereTheBaseBreaksARule", verdictPkg, headOnly, "", nil},
	{"TestTheReplayJudgesADirectorysFilesAsTheirUnion", verdictPkg, headOnly, "", nil},
	{"TestTheBoundsRefuseANegativeDifference", verdictPkg, headOnly, "", nil},
	{"TestAMissingLaterPassRowIsAMissingFigure", verdictPkg, headOnly, "", nil},
	{"TestAMissingBaseRowFailsAnAcceptanceRun", verdictPkg, headOnly, "", nil},
	{"TestTheRouteColdRowsSubtractTheirOwnArms", verdictPkg, headOnly, "", nil},
	{"TestTheBaseTreesColdDifferencesArePrinted", verdictPkg, headOnly, "", nil},
	{"TestEqualityComparisonRejectsIncompleteOrChangedEvidence", verdictPkg, headOnly, "", nil},
}

var planned = func() map[string]plannedTest {
	byName := make(map[string]plannedTest, len(plannedTests))
	for _, test := range plannedTests {
		byName[test.Name] = test
	}
	return byName
}()

// expectation is the outcome one tree must give a test. Subtests is the test's row inventory of
// the only failing subtests permitted at the base, in their original spelling; a passing
// expectation retains it too, so a missing expected subtest cannot pass.
type expectation struct {
	Pass     bool
	Row      string
	Subtests []string
}

func expect(name, tree, mode string) expectation {
	test, known := planned[name]
	return expectation{
		Pass:     !known || test.Kind != newBehaviour || tree == "head" && mode == "acceptance",
		Row:      test.Row,
		Subtests: test.Subtests,
	}
}
