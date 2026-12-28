#!/usr/bin/env bash
# The edit-cost measurement runs tests and benchmarks in the pull request's base and head trees,
# then judges their recorded outcomes with the verdict program beside this script.
#
#   job.sh render <baseline|acceptance> <base sha> <head sha>   prints the Job manifest to submit
#   job.sh run    <baseline|acceptance> <base sha> <head sha>   what the Job's container runs
#
# The two modes:
#
#   baseline    the run of the tests-only commit before any production change. It runs the
#               benchmark rows and the two-tree test commands, no command marked head only
#               and none of the child publish-rule rows, and it holds no bound: nothing of
#               production has changed, so each parity test passes in both trees and each
#               new-behaviour test fails in both on the row the verdict's table names.
#   acceptance  every later run, the one that records the result at the head. It runs every
#               command, and the verdict's two allocation bounds are mandatory at the head.
#
# Both trees are fetched from the public repository by SHA, with no credential. Every file the head
# ADDED since its merge base with the base that is a _test.go file or sits under a testdata/
# directory, in the four packages copyAdded names, is copied onto the base tree, less the files
# copySkipped names by hand, which name production code the head adds and are written to
# out/skipped.txt; writeBaseAdapters writes the base's own side of each skipped helper file. A
# production file and a file the head only modified are not copied either, so a test helper the
# head changed in place stays the base's at the base.
#
# Equality cases freeze their candidate inputs before either tree runs. The base executes its
# whole production implementation; the candidate executes its incremental implementation and
# its own whole oracle. equality-compare requires complete, input-matched semantic outputs.
# A base without the primitive supplies reference evidence, not an incremental parity pass.
#
# Environment: TAGS supplies complete build-tag flags; OMP_SESSION_ID labels the submitted Job.
# OUT_BUCKET is required by render; run uploads only when OUT_BUCKET and POD are nonempty, under
# gs://<out-bucket>/out/legion/edit-cost-<head short sha>/<pod>/ with the pod's metadata token.
# OUT, SRC and WORK name the output, source and work directories. FUZZTIME defaults to 10m.
# CHILD_BASE optionally names a second 40-character SHA for the acceptance child-cost controls.
# LINEAR_SAMPLES is the number of samples of each linear-walk point, 20 by default.
# No token is stored in the Job or this script.
set -euo pipefail

readonly repository=https://github.com/cybermonklabs/legion

usage() {
  printf 'usage: %s <render|run> <baseline|acceptance> <base sha> <head sha>\n' "$0" >&2
  exit 2
}

if (($# != 4)); then usage; fi
readonly action=$1 mode=$2 base=$3 head=$4
case "$action" in render | run) ;; *) usage ;; esac
case "$mode" in baseline | acceptance) ;; *) usage ;; esac
for sha in "$base" "$head"; do
  [[ $sha =~ ^[0-9a-f]{40}$ ]] || {
    printf '%s is no 40-character commit SHA: each tree is fetched by SHA\n' "$sha" >&2
    exit 2
  }
done
if [ -n "${CHILD_BASE:-}" ] && [[ ! $CHILD_BASE =~ ^[0-9a-f]{40}$ ]]; then
  printf 'CHILD_BASE must be a 40-character hexadecimal commit SHA\n' >&2
  exit 2
fi
readonly short=${head:0:12}

# Each command carries its own timeout: Go's own is ten minutes, and a package of these tests on a
# Postgres of its own runs longer than that, so the default would end the Job's evidence rather
# than measure it.
readonly testTimeout=60m

# Each benchmark row the bounds read runs in a process of its own, six samples of six iterations in
# the head and one in another tree, and the whole benchmark then runs once in one process as a
# diagnostic; each sample is followed by document compaction outside the timer. Benchmark runs
# have their own longer timeout; other commands keep testTimeout.
readonly benchTimeout=480m

# The benchstat that posts the linear-walk series. Its median intervals are the ones
# verdict/linear.go's medianOrders holds, so a change of this version regenerates that table.
readonly benchstatVersion=v0.0.0-20261209194708-331cfee220ce

# The names of internal/dispatch/pmdoc/testdata/corpus that the write corpus driver accepts, by
# chooseWriteCorpusQuotes and writeCorpusPhrase in docs/write_corpus_test.go:
# the driver needs three phrases, each found exactly once in the
# document (pmdoc.FindQuote) and each the opening of an unmarked text node - its first sentence, at
# most twelve words and at least five, written in letters, digits, spaces and the punctuation
# " ,.;:'?!()-" alone - of which at least two stand in top-level paragraphs and the third in a
# paragraph inside a list item or a table cell, or a third top-level paragraph where the shape has
# no nested one. The list was derived once by that rule over the 209 shapes; the other 201 are
# refused for want of such phrases (corpus/tasks.md, two one-word items, among them). The Job
# copies these into a directory of its own and names it in DISPATCH_TOKEN_CORPUS, so the write and
# token corpus differentials run on them; the 209 shapes stay one source and nothing is copied into
# the repository.
readonly -a write_corpus_shapes=(
  fenced-code-whitespace-lines-short-of-the-fence-indent.md
  footnote-block-indents.md
  footnote-placement.md
  footnote.md
  indented-code-trailing-whitespace-lines.md
  list-spacing-in-containers.md
  nested-code.md
  overlapping-marks.md
)

# The files whose tests make $EXISTING_DOCS, $EXISTING_API and $EXISTING_PMDOC in each
# tree. Named commands own their tests in the same runtime context; the alternation from
# each tree's own files holds the remaining tests.
readonly -a existing_docs_files=(
  internal/dispatch/docs/fork_reads_test.go
  internal/dispatch/docs/write_corpus_reads_test.go
  internal/dispatch/docs/render_reuse_test.go
  internal/dispatch/docs/livewrite_test.go
  internal/dispatch/docs/authors_test.go
  internal/dispatch/docs/panicked_fork_test.go
  internal/dispatch/docs/fork_released_test.go
  internal/dispatch/docs/cold_edit_test.go
  internal/dispatch/docs/fork_client_id_test.go
  internal/dispatch/docs/shadow_test.go
  internal/dispatch/docs/storedorder_test.go
  internal/dispatch/docs/room_query_test.go
  internal/dispatch/docs/mutation_test.go
  internal/dispatch/docs/upload_render_once_test.go
  internal/dispatch/docs/stored_text_read_test.go
  internal/dispatch/docs/compaction_test.go
  internal/dispatch/docs/compaction_queue_test.go
  internal/dispatch/docs/compaction_sweep_test.go
  internal/dispatch/docs/storedorder_equivalence_test.go
  internal/dispatch/docs/storedorder_format_test.go
  internal/dispatch/docs/storedorder_pending_test.go
  internal/dispatch/docs/storedorder_reference_test.go
)
readonly -a existing_api_files=(internal/dispatch/api/edit_read_back_test.go)
readonly -a existing_pmdoc_files=(internal/dispatch/pmdoc/display_test.go internal/dispatch/pmdoc/layout_test.go)

# The tests each named two-tree command runs, and the head-only tests, by package.
readonly docs_new='TestAnAgentEditReadsTheForkOnceAndTouchesOnlyItsBlocks|TestAnEditsPointerCheckAllocatesInProportion|TestTheReadPointTakesItsStateVectorWithItsPosition|TestTheTailRuleTouchesNoYoungerRow|TestAGuardedEditRendersWholeAndSaysSo|TestARefusedOrRolledBackEditLeavesTheLiveRoomUnchanged|TestALaterOperationSeesTheEarlierOnes|TestALaterOperationOverABlockChangedSinceTheReadIsReleased|TestALaterStructuralOperationAfterAStructuralCommitIsReleased|TestABrowserEditOfAnotherBlockBetweenTwoOperationsLandsBesideThem|TestABrowserEditParkedBeforeTheWriteStaysOutOfItsVersion|TestAMarginOperationAfterABrowserCommitLands|TestAFreshReadFollowsAnAbandonBeforeAnyAppend|TestAReplacedRoomIsNotTheReadPoint|TestAFailedRoomRefusesTheWritesNextOperation|TestARefusalBeforeTheMutationAbandonsNothing|TestSuccessiveFormattedOperationsStoreTheBasesText|TestAConditionalTableEditReadsOnlyItsTable|TestAMixedConditionalBatchGivesTheBasesFirstError|TestTableDeletesCheckTheirAnchorsAsTheBaseDoes|TestConditionalDocumentEditDoesNotOverwriteWriterDuringTableAnchorCheck|TestAParkedBrowserEditBetweenTwoOperationsStaysOutOfTheVersion|TestALaterOperationOnTheWritesStoredStateSeesItsOwnText|TestAColdWritesLaterOperationMeetsTheGuardsOfARoomThatOpened|TestTheGrowthWeighAnswersFromTheLayout|TestADecodableStatePastTheClockThresholdIsNotCopied|TestAStoredAskAttributeIsStrippedBySplice|TestTheAskWordingDigestMatchesAsTheWordingMatch|TestAnOrdinaryEditDoesNotReadAMatchedAskCopy|TestAnApprovalCarriesOverAnUntouchedMarkedCheck|TestAListItemSelectorEditsWithoutAWholeRead|TestARepeatedPhraseReadsOnlyTheChosenOccurrence|TestAnEarlierOperationsReadBackRefusalStands|TestARepeatedBlockIDIsJudgedOverTheWholeDocument|TestAMoveInPlaceIsNamedWithoutReadingUntouchedBlocks|TestEveryRouteThatOpensTwoLiveOperationsIsListed|TestAnEditsIndexWritesWhatTheWholeIndexWrites|TestAnEditsIndexAllocatesInProportion|TestAColdWritesLossVerdictLoadsNothingWhenTheHeadIsItsOwn|TestABrowserEditOfAFootnoteDefinitionBetweenTwoOperationsLandsBesideThem|TestAFirstOperationThatChangesNothingKeepsTheRoomsUnstoredText|TestABrowserCommitWhileAConditionalEditWaitsForTheDocumentLockFailsItsPrecondition|TestAConditionalEditAfterARefusedTableEditAndABrowserCommitFailsItsPrecondition|TestAnOperationOverABlockWithNoIDThatABrowserTypedInIsReleased|TestAConditionalReplacementOverABrowserEditSinceItsReadIsReleased|TestABrowsersNewParagraphReleasesNoOperationThatKeepsTheBlockList|TestAWriteIsRefusedWhenABrowserRemovesTheBlockAroundTextItWroteInANestedBlock|TestAWriteIsRefusedWhenABrowserRemovesTheTextItsOwnDeletionLeft|TestAWriteIsRefusedWhenABrowserRemovesTheOtherTextItsFirstOperationWrote|TestAWriteThatDeletesItsOwnTextInALaterOperationLosesNothing|TestAReleasedWriteVersionsAndCommitsNothing|TestAMoveToTheStartLandsBesideABrowserKeystrokeInABlockItPasses|TestAStampedBlockABrowserTypesInIsNoEditOfTheWrite|TestALaterEditOfAStampedBlockABrowserTypedInIsReleased'
readonly docs_publish='TestAWarmWritesPublishTakesItsRenderingOnlyOnItsForksState|TestAPublishThatReleasesAParkedEditIsClassifiedByItsState|TestEveryCommitIntoALiveRoomIsClassifiedOnce'
readonly docs_lost='TestAnEditIsRefusedWhenAConcurrentChangeRemovesItsTextBeforeTheVersion|TestAnEditReportsTextTheRoomLostBetweenTheVersionAndThePublish|TestABatchNamesOnlyTheOperationsWhoseTextWentMissing'
readonly docs_replay='TestAgentEditsStoreTheBasesVersionsOverCorpusPart1|TestAgentEditsStoreTheBasesVersionsOverCorpusPart2|TestAgentEditsStoreTheBasesVersionsOverCorpusPart3|TestAgentEditsStoreTheBasesVersionsOverCorpusPart4|TestAgentEditsStoreTheBasesVersionsOverCorpusPart5|TestAgentEditsStoreTheBasesVersionsOverCorpusPart6|TestAgentEditsStoreTheBasesVersionsOverCorpusPart7|TestAgentEditsStoreTheBasesVersionsOverCorpusPart8|TestAgentEditsStoreTheBasesVersionsOverATableSpendingTheWholeSpanBudget|TestAgentEditsStoreTheBasesVersionsOverATableSpendingACellPastTheSpanBudget|TestAgentEditsStoreTheBasesVersionsOverATableWhoseGapFillTheSpanBudgetStops|TestAgentEditsStoreTheBasesVersionsOverGuardedShapes|TestAgentEditsStoreTheBasesVersionsOverNamedShapes|TestAgentEditsStoreTheBasesVersionsAcrossSchemaInstalls'
readonly docs_head_only='TestTheLayoutsAddedBytesOnTheProseFixture|TestAgentEditsRecordNoWholeWork|TestARefusedContentDocumentTakesTheWholePath|TestEveryTextContentTypeHasAFlagRow|TestTheRecorderSeesAWholeRenderOnEveryPath|TestAnAgentEditLogsItsPath|TestAgentEditsTouchOnlyTheirBlocks|TestTheReadPointClockIsTheReadPointsWhenACommitFollows|TestARepeatedPhraseAllocatesNothingPerUnselectedMatch|TestAMarginCommitOnANonIncrementalLayoutRendersNothing|TestACarryReadsNoUntouchedBlock|TestAnAgentEditOfADocumentHoldingACopiedAskRendersNoUntouchedBlock|TestACopiedAskCarryNamesTheSameActorsOnBothBranches|TestACopiedAsksCarriedStateWriteNamesItsAnswerer|TestTheBlockCarryEqualsTheWholeCarry|TestAnOwedIndexIsPaidInsideTheEditsTransaction|TestAnOwedIndexAboveTheWriteBoundIsReconciled|TestAnEmptyTrailingChildKeepsTheFollowingTypedBlocksInTheirHolders|TestADerivedMentionScanKeepsLaterLeadingContentMarks|TestAnIndexResolvesAllScannedIssueKeysInOneRead|TestABrowserCommitAtAConditionalEditsReadPointWaitsForItsOperation|TestACommitAfterTheReadPointsDrainIsInTheEditsReadPoint|TestASchemaInstallRendersTheRoomWholeOnceAndTheNextEditSplices|TestAnInstallOfTheServedSchemaCostsTheNextEditNoWholeRender|TestAnEditAfterAReadTookTheWholeRenderLeavesAWholeIndex|TestAfterASchemaInstallTheResidentReadsRenderOnce|TestAWindowCommitIsMeasuredOnTheStoredPrefix|TestAWholeRenderCountsOnTheWriteThatMadeIt|TestAnAbandonedOperationLeavesItsWriteOwingNoIndex|TestTheOwedIndexPassMeasuresNoTotalsTheEditStored|TestACarriedTotalsEditStoresTheWholeRendersSchemaVersion|TestAVersionStripsUnderTheSchemaItsCaptureTook|TestTheVersionsOfAPinnedOperationKeepItsSchemaAcrossAnInstall'
readonly api_new='TestEditArtifactRollbackNeverReachesTheRoom|TestDocumentEditReadBackBoundIsCharactersNotBytes|TestDocumentEditReadBackNamesAMovedBlock|TestDocumentEditReadBackNamesEachTopLevelChange|TestAReleasedWriteAnswersServiceUnavailable'
readonly pmdoc_new='TestTheStreamedTokenEqualsTokenJSON|TestTheRoomSpliceBesideVerbatimTextEqualsTheWholeRender|TestThePrimitivesAllocateInProportion|TestBlockReadsEqualTheWholeRead|TestTheLocatorsAnswerWhatTheWholeTreeAnswers|TestTouchedBlockParseEqualsTheWholeParse|TestPathCopyOperationsEqualTheWholeOperations|TestPathCopyOperationsShareUntouchedNodes|TestEveryEditOperationHasABlockPath|TestTheIndexedIdsAreTheRenderedOffsets|TestTheStreamedAnchorQuotesEqualFindMarks|TestSpliceEqualsTheWholeRender|TestTheSpliceDecidesAsPlanned|TestLayoutReadBackPaddingIsTheParsersCount|TestTouchedBlockReadBackVerdictEqualsTheWholeVerdict|TestTheBlocksDecideReadBackAsTheWholeDocument|TestTheBlocksMentionsEqualTheWholeScan|TestTheBlocksSinceEqualsDocumentSince|TestIncrementalRenderMatchesTheWholeRenderOnTheFixtures|TestIncrementalRenderMatchesTheWholeRenderOnALargeDocument|TestIncrementalRenderGuards|TestIncrementalRenderLayoutRecordsBlocksAndSize|TestIncrementalRenderCorpus|TestRefuseMisreadWriteReadsStoredSpansBackOnABudgetOfTheirOwn|TestEncodeTokenJSONIsWhatEncodingJSONMakesOfEveryDocument|TestEncodeTokenJSONEncodesEveryValueAsEncodingJSON|TestEncodeTokenJSONWritesMarksInTheOrderOfTheirEncodings|TestEncodeTokenJSONLeavesOutServerOwnedAttributes|TestEncodeTokenJSONReportsTheAttributesErrorBeforeTheMarks|TestFindQuoteDisambiguatesByOccurrenceAndNearest|TestFindQuoteStripsInlineMarkdownFromQuote|TestFindQuoteDoesNotStripLiteralMarkdownCharacters|TestFindQuoteMissNamesThreeNearestBlocksInOrder|TestFindQuoteMissWithOneBlockNamesOne|TestFindQuoteMatchesHeadingWrittenWithATXMarker|TestFindQuoteHeadingMarkerToleratesInlineMarkdownAndWhitespace|TestFindQuoteHeadingMarkerMatchesWholeTitlesOnly|TestFindQuoteReadsNoTablePaddingInAQuote|TestReadForDisplayMatchesItsFixtures'
readonly pmdoc_head_only='TestTheReadBackRendersNoWholeDocument|TestTheFragmentParseReadsFrontMatterOnlyAtTheStart|TestEveryVerbatimWriterIsFlagged|TestTheNarrowedVerbatimRuleIsSound|TestEveryReadingRefusalIsClassed|TestNarrowedVerbatimBlocksMarksWhatDoesNotReadBack|TestBlockReadsRespectTheLeadingMarkPosition|TestBlockRecordsKeepLeadingContentMarks|TestCarryStreamSpellsContentMarksAtItsNewStart|TestCarryInputsAccountForLeadingMarkVariants|TestBlockScansRespectTheLeadingMarkPosition|TestBlocksThatHoldNoBlockReadAsTheWholeParse|TestStoredVerdictFromBlocksMatchesRefuseMisreadStored|TestMultilineCodeLanguageEqualsItsNormalizedBlock|TestAnOperationRendersUnderTheSchemaItTook|TestTheAgentSpliceTakesWhatR1DoesNotListAndNamesWhatItDoes|TestTheStreamedTokenDecodesNoMarkedRun|TestAMoveTowardTheStartWritesOnlyTheMovedBlock'
readonly cmd_new='TestAgentEditShareCountsAndSharesTheFlaggedEdits|TestAgentEditSharePrintsItsFilter|TestTheAgentEditTallyCountsEachPathAndCause|TestAgentEditShareDiagnosticCountsTheUnknownStates'
readonly cmd_head_only='TestAgentEditShareHoldsNoConnectionIdle|TestAgentEditShareJudgesNoWindowWithoutAnAgentEdit'
readonly verdict_tests='TestTheVerdictReadsEachCapturedOutcome|TestTheReplayRenameIsABijectionOverMintedIds|TestTheReplayRenameScopesMintedIdsToTheirShape|TestTheVerdictRequiresTheExpectedRow|TestTheVerdictJudgesEachSubtest|TestTheReplayComparesTaskProgress|TestTheReplayComparesTheIndexColumns|TestTheReplayEndsASequenceWhereTheBaseBreaksARule|TestTheReplayJudgesADirectorysFilesAsTheirUnion|TestTheBoundsRefuseANegativeDifference|TestAMissingLaterPassRowIsAMissingFigure|TestAMissingBaseRowFailsAnAcceptanceRun|TestTheRouteColdRowsSubtractTheirOwnArms|TestTheBaseTreesColdDifferencesArePrinted'
readonly generated_replay_cases=60 parity_cases=1000
readonly equality_tests='TestTheStreamedTokenEqualsTokenJSON|TestBlockReadsEqualTheWholeRead|TestTheLocatorsAnswerWhatTheWholeTreeAnswers|TestTheSubstitutedLocatorsAnswerWhatTheWholeTreeAnswers|TestMarkTreeRangeEqualsTheReadBackAfterMarkRange|TestTouchedBlockParseEqualsTheWholeParse|TestPathCopyOperationsEqualTheWholeOperations|TestTheStreamedAnchorQuotesEqualFindMarks|TestTheIndexedIdsAreTheRenderedOffsets|TestSpliceEqualsTheWholeRender|TestLayoutReadBackPaddingIsTheParsersCount|TestTouchedBlockReadBackVerdictEqualsTheWholeVerdict|TestTheBlocksDecideReadBackAsTheWholeDocument|TestTheBlocksMentionsEqualTheWholeScan|TestTheBlocksSinceEqualsDocumentSince'

# render prints the Job manifest beside this script with its placeholders filled.
render() {
  local template session line
  template="$(dirname "$0")/job.tmpl.yaml"
  session=${OMP_SESSION_ID:-}
  [ -n "$session" ] || {
    printf 'OMP_SESSION_ID is unset, and the Job carries the submitting session in its label\n' >&2
    exit 2
  }
  [ -n "${OUT_BUCKET:-}" ] || {
    printf 'OUT_BUCKET is required to render the Job artifact destination\n' >&2
    exit 2
  }
  while IFS= read -r line; do
    line=${line//SESSIONVALUE/$session}
    line=${line//MODEVALUE/$mode}
    line=${line//BASEVALUE/$base}
    line=${line//HEADVALUE/$head}
    line=${line//SHORTVALUE/$short}
    line=${line//TAGSVALUE/${TAGS:-}}
    line=${line//BUCKETVALUE/$OUT_BUCKET}
    line=${line//CHILDVALUE/${CHILD_BASE:-}}
    printf '%s\n' "$line"
  done < "$template"
}

if [ "$action" = render ]; then
  render
  exit 0
fi

readonly OUT=${OUT:-/tmp/out}
readonly SRC=${SRC:-/tmp/src}
readonly WORK=${WORK:-/tmp/work}
mkdir -p "$OUT" "$SRC" "$WORK"

# The arguments of $TAGS, split on spaces, which every `go test` below carries: the whole flag,
# not a tag list.
declare -a tags=()
if [ -n "${TAGS:-}" ]; then read -r -a tags <<< "${TAGS}"; fi

# token reads the pod's own Google token from the metadata server. It is never an argument of any
# command: put passes it on a file descriptor, so no process list holds it.
token() {
  curl -fsS -H 'Metadata-Flavor: Google' \
    http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token |
    tr ',' '\n' | grep '"access_token"' | cut -d'"' -f4
}

# put uploads one output, under the name its second argument gives or else its own base name, only
# when both the destination bucket and pod name are supplied.
put() {
  if [ -z "${OUT_BUCKET:-}" ] || [ -z "${POD:-}" ]; then
    return 0
  fi
  local path=$1 name=${2:-}
  [ -n "$name" ] || name=$(basename "$path")
  curl -fsS -X POST -H @/dev/fd/3 -H 'Content-Type: application/octet-stream' --data-binary @"$path" \
    "https://storage.googleapis.com/upload/storage/v1/b/$OUT_BUCKET/o?uploadType=media&name=out/legion/edit-cost-$short/$POD/$name" \
    >/dev/null 3<<EOF || printf 'the upload of %s failed\n' "$path" >&2
Authorization: Bearer $(token)
EOF
}

# say prints one line to the console and to the run's own record, which is uploaded as it grows.
say() {
  printf '%s\n' "$*" | tee -a "$OUT/rc.txt"
}

# fetch takes one tree of the public repository at a SHA, and leaves a tree already at that SHA as
# it is, so the manifest's own fetch of the head is not made twice.
fetch() {
  local sha=$1 dir=$2
  if [ "$(git -C "$dir" rev-parse HEAD 2>/dev/null || true)" = "$sha" ]; then
    say "the $dir tree already stands at $sha"
    return 0
  fi
  mkdir -p "$dir"
  git -C "$dir" init -q
  git -C "$dir" remote add origin "$repository" 2>/dev/null || true
  git -C "$dir" fetch -q --depth 1 origin "$sha"
  git -C "$dir" checkout -q FETCH_HEAD
  [ "$(git -C "$dir" rev-parse HEAD)" = "$sha" ] || {
    printf 'the %s tree is not at %s\n' "$dir" "$sha" >&2
    exit 1
  }
  say "fetched $sha into $dir"
}

# copySkipped are the head's added test files that are NOT copied onto the base tree. Each is a
# unit test of production code the head adds, or a helper file whose base side writeBaseAdapters
# writes, and names that code's own symbols, so a base tree holding it would not compile - and a
# base that does not compile is no evidence.
readonly -a copySkipped=(
  # BlockIDCensus and its stamp, which the base's parse does not hold.
  packages/envoy/internal/dispatch/pmdoc/block_id_census_test.go
  # The sparse document's StandIn and the batch over it, which the base does not hold.
  packages/envoy/internal/dispatch/pmdoc/sparse_test.go
  # StreamDocumentToken and the anchor marks one streamed pass reads.
  packages/envoy/internal/dispatch/pmdoc/stream_marks_test.go
  # The service's liveWrites counters, which the base has no stored-state path to count.
  packages/envoy/internal/dispatch/docs/live_write_paths_test.go
  # The head-only index, carry, read-back and refusal rows, whose symbols the base does not hold.
  packages/envoy/internal/dispatch/docs/index_alloc_head_test.go
  packages/envoy/internal/dispatch/pmdoc/block_carry_test.go
  packages/envoy/internal/dispatch/pmdoc/block_readback_stored_test.go
  packages/envoy/internal/dispatch/pmdoc/reading_refusals_test.go
  packages/envoy/internal/dispatch/pmdoc/stream_spelling_test.go
  packages/envoy/internal/dispatch/docs/approval_carry_stream_test.go
  packages/envoy/internal/dispatch/docs/approval_carry_copied_test.go
  packages/envoy/internal/dispatch/docs/correctness_hooks_test.go
  packages/envoy/internal/dispatch/docs/non_incremental_test.go
  # The multiline code language's equality, through the narrowing's VerbatimTextCause, followerOf and block reads.
  packages/envoy/internal/dispatch/pmdoc/multiline_code_language_test.go
  # The share test's narrowed boundary states, through docs.TreesAtVersions and agentEditNarrowedFlag.
  packages/envoy/cmd/dispatch/agent_edit_share_narrowed_test.go
  # The share command's connection seams, agentEditConnect and agentEditBetweenReads.
  packages/envoy/cmd/dispatch/agent_edit_share_idle_test.go
  # The benchmarks' cold load and render arms and owed-deferred row, through ColdLoadForTest, ColdLoadRenderingForTest and the write's block index bound.
  packages/envoy/internal/dispatch/docs/agent_edit_bench_hooks_test.go
  packages/envoy/internal/dispatch/api/agent_edit_route_bench_hooks_test.go
  # The conditional edit's read point inside its first speculation, through the head's afterForkRead and checkRendering seams.
  packages/envoy/internal/dispatch/docs/conditional_read_point_test.go
  # The version insert's byte splice and the re-read cache's latest version, through spliceRun, versionSplice and advanceLatest.
  packages/envoy/internal/dispatch/docs/version_splice_test.go
  # The sparse version's holder placement uses the head's versionTree and askBlockNodes.
  packages/envoy/internal/dispatch/docs/version_ask_strip_layout_test.go
  # Leading-mark regressions use the head's block reads, carry records and derived mention scan.
  packages/envoy/internal/dispatch/pmdoc/leading_mark_blocks_test.go
  packages/envoy/internal/dispatch/docs/index_mentions_bom_test.go
  # The version's stored states and totals, through storedVersionState, markdownSum and pmdoc.DocumentTotals.
  packages/envoy/internal/dispatch/docs/version_states_test.go
  packages/envoy/internal/dispatch/docs/version_totals_test.go
  packages/envoy/internal/dispatch/docs/version_totals_context_test.go
  # The layout's measured block records, carry census, carry stream, totals, ask wordings and version blocks, through MeasureBlocks, CarryStream and DocumentTotals.
  packages/envoy/internal/dispatch/pmdoc/layout_records_test.go
  packages/envoy/internal/dispatch/pmdoc/layout_reader_test.go
  packages/envoy/internal/dispatch/pmdoc/layout_reader_states_test.go
  packages/envoy/internal/dispatch/pmdoc/layout_transaction_reader_test.go
  packages/envoy/internal/dispatch/pmdoc/carry_records_test.go
  packages/envoy/internal/dispatch/pmdoc/carry_census_test.go
  packages/envoy/internal/dispatch/pmdoc/block_totals_test.go
  packages/envoy/internal/dispatch/pmdoc/block_totals_context_test.go
  packages/envoy/internal/dispatch/pmdoc/block_totals_delta_test.go
  packages/envoy/internal/dispatch/pmdoc/ask_wording_test.go
  packages/envoy/internal/dispatch/pmdoc/version_blocks_test.go
  # The narrowed verbatim rule's soundness, through the layout's MeasureBlocks and the measured layouts' sameLayout.
  packages/envoy/internal/dispatch/pmdoc/verbatim_soundness_test.go
  # The layout's added bytes per block; the base's layout_test.go holds its own TestIncrementalRenderLayoutRecordsBlocksAndSize and layoutSize.
  packages/envoy/internal/dispatch/pmdoc/layout_size_test.go
  # UpdateDocumentBlocks, the head's block writer, with the linear-walk rows only the head runs.
  packages/envoy/internal/dispatch/pmdoc/scattered_replace_blocks_bench_test.go
  packages/envoy/internal/dispatch/pmdoc/update_blocks_minutes_test.go
  # The streamed passes over a sparse document's stand-ins, through StandIn and LiveFinder.
  packages/envoy/internal/dispatch/pmdoc/stream_standin_test.go
  # The live write's layout and the ledger's pending question blocks, which the base's liveWrite and Ledger do not hold.
  packages/envoy/internal/dispatch/docs/pending_question_blocks_test.go
  # The version state's write, through documentOfTree, versionStateIn and the layout's VersionBlocks.
  packages/envoy/internal/dispatch/docs/version_states_bench_test.go
  # The cold socket's room taking the document its admission decoded, through Service.treeDecoding and preloadedDocument.doc.
  packages/envoy/internal/dispatch/docs/socket_admission_decode_test.go
  # The agent edit's log line, through recordVersionTotals, wholeCauseNoVersionState and createdEditCostDocument.
  packages/envoy/internal/dispatch/docs/agent_edit_log_test.go
  # The marked benchmark block's check, through pmdoc.VerbatimTextCause.
  packages/envoy/internal/dispatch/docs/agent_edit_bench_marked_test.go
  # Corpus read helpers at the comparison base retain that tree's historical read counts.
  packages/envoy/internal/dispatch/docs/write_corpus_test.go
  packages/envoy/internal/dispatch/docs/write_corpus_compat_test.go
  packages/envoy/internal/dispatch/docs/write_corpus_reads_test.go
  # The room heap test, through the layout the head's seedRendering returns.
  packages/envoy/internal/dispatch/docs/room_heap_test.go
  # Stored-task inventories and schema contexts use the head's parser and document service APIs.
  packages/envoy/internal/dispatch/pmdoc/stored_task_ids_test.go
  packages/envoy/internal/dispatch/pmdoc/stored_task_stages_test.go
  packages/envoy/internal/dispatch/pmdoc/schema_context_test.go
  packages/envoy/internal/dispatch/docs/stored_task_inventory_test.go
  # The schema-install rows the head runs alone: the operation-schema row, the edit-cost and
  # resident-read rows, and the head's held side of the install-gap and late-rendering rows,
  # through the SchemaContext, the block-work recorder and the load and build seams.
  packages/envoy/internal/dispatch/pmdoc/whole_incremental_parity_test.go
  packages/envoy/internal/dispatch/docs/schema_install_cost_test.go
  packages/envoy/internal/dispatch/docs/schema_install_reads_test.go
  packages/envoy/internal/dispatch/docs/schema_install_hold_test.go
  # The live write's shadow measure, through Service.shadowMeasures, roomShadow.rebuilt,
  # prefixRead and shadowReadBound, which the base's shadow does not hold.
  packages/envoy/internal/dispatch/docs/shadow_measure_test.go
  # The empty-window row of c-edit-cost-records, which runs at the head alone.
  packages/envoy/cmd/dispatch/agent_edit_share_empty_window_test.go
  # The read-point guard's SQL outside the speculation, the version write's unloadable path and
  # the per-write block-work count, through commitHooks.beforeVersionWrite and liveWrite's scope.
  packages/envoy/internal/dispatch/docs/speculation_sql_test.go
  packages/envoy/internal/dispatch/docs/unloadable_ask_write_test.go
  packages/envoy/internal/dispatch/docs/block_work_scope_test.go
  # The splice rows of c-edit-cost-records, which run at the head alone.
  packages/envoy/internal/dispatch/pmdoc/layout_splice_test.go
  # The version strip's schema rows, through the capture seams afterCaptureAuthorsTake and
  # afterCaptureFork, which the base does not hold.
  packages/envoy/internal/dispatch/docs/version_strip_schema_test.go
  # The head's calls of refuseBlockPointers, storableVersionTree, indexRenderedVersion,
  # treeOfUnshared, weighRendering, documentBlocks, docTree, storedTree and currentToken, through
  # pmdoc.WholeDocument, block offsets and the operation's SchemaContext; writeBaseAdapters writes
  # the base's own calls in its place.
  packages/envoy/internal/dispatch/docs/edit_cost_signatures_test.go
  # The head's calls of the installed manifest's parse, read, render, read-back and block-schema
  # methods, which the base declares as package functions, and the head's ValidDocument with its
  # SchemaContext; writeBaseAdapters writes the base's own calls in its place.
  packages/envoy/internal/dispatch/pmdoc/edit_cost_signatures_test.go
  # AuthoredText.Without, which the base's authored text does not hold.
  packages/envoy/internal/dispatch/pmdoc/authored_test.go
  # touchedTopLevel's rename of a block a whole-read operation re-minted, which the base does not hold.
  packages/envoy/internal/dispatch/docs/touched_top_level_test.go
)

# skipCopy answers whether copySkipped names this path.
skipCopy() {
  local path=$1 name
  for name in "${copySkipped[@]}"; do
    if [ "$name" = "$path" ]; then return 0; fi
  done
  return 1
}

# copyAdded copies onto the base tree every file the head added since its merge base with the base
# that is a test file or a fixture of the four packages its first case names, less the files
# copySkipped names: never a production file, and never a file the head only modified. The base
# need not be an ancestor of the head, and a diff from the base itself would count each file the
# base deleted or renamed after the merge base as one the head added. Both trees are fetched at
# depth 1, so the merge base is found in a repository of the two commits' history without trees or
# blobs, and the base tree then fetches the merge base's commit and trees without blobs; the blobs
# the diff's rename detection reads are fetched as it reads them. The head commit comes from the
# head tree already fetched.
copyAdded() {
  local path copied=0 skipped=0 since history="$WORK/history.git"
  rm -rf "$history"
  git init -q --bare "$history"
  git -C "$history" remote add origin "$repository"
  git -C "$history" fetch -q --filter=tree:0 --no-tags origin "$base" "$head"
  since=$(git -C "$history" merge-base "$base" "$head") || {
    printf 'the base %s and the head %s have no merge base\n' "$base" "$head" >&2
    exit 1
  }
  say "the head's added files are those it added since the merge base $since"
  git -C "$SRC/base" fetch -q --depth 1 "file://$SRC/head" "$head"
  git -C "$SRC/base" fetch -q --depth 1 --filter=blob:none origin "$since"
  restoreBaseEvidence
  git -C "$SRC/base" diff --name-only --diff-filter=A "$since" "$head" > "$OUT/added.txt"
  while IFS= read -r path; do
    case "$path" in
      packages/envoy/internal/dispatch/docs/* | packages/envoy/internal/dispatch/pmdoc/* | packages/envoy/internal/dispatch/api/* | packages/envoy/cmd/dispatch/*) ;;
      *) continue ;;
    esac
    case "$path" in
      *_test.go | */testdata/*) ;;
      *) continue ;;
    esac
    if skipCopy "$path"; then
      printf '%s\n' "$path" >> "$OUT/skipped.txt"
      skipped=$((skipped + 1))
      continue
    fi
    mkdir -p "$SRC/base/$(dirname "$path")"
    cp "$SRC/head/$path" "$SRC/base/$path"
    printf '%s\n' "$path" >> "$OUT/copied.txt"
    copied=$((copied + 1))
  done < "$OUT/added.txt"
  say "copied $copied of the head's added test files onto the base tree (out/copied.txt), and left $skipped of them out (out/skipped.txt)"
  cp "$SRC/head/packages/envoy/internal/dispatch/pmdoc/edit_cost_equality_test.go" \
    "$SRC/base/packages/envoy/internal/dispatch/pmdoc/edit_cost_equality_test.go"
  writeBaseAdapters
}

# restoreBaseEvidence supplies the comparison's corpus read check when the base holds no copy.
# Its expectations and helpers come from the last pre-deletion source, so the base keeps its
# historical read counts rather than the head's narrower counts. No production file is replaced.
restoreBaseEvidence() {
  local dir="$SRC/base/packages/envoy/internal/dispatch/docs"
  local source=410f53415b4891da5bf2889eb1c5c0f8f35a3017
  local prefix=packages/envoy/internal/dispatch/docs
  if ! grep -q '^func runWriteCorpus(' "$dir/"*_test.go ||
    ! grep -q '^func TestWriteCorpusReadsOnce(' "$dir/"*_test.go; then
    git -C "$SRC/base" fetch -q --depth 1 --filter=blob:none origin "$source"
  fi
  if ! grep -q '^func runWriteCorpus(' "$dir/"*_test.go; then
    git -C "$SRC/base" show "$source:$prefix/write_corpus_test.go" |
      awk '
        /^func (writeCorpusSha256|TestWriteCorpus)\(/ { omit = 1 }
        omit { if ($0 == "}") omit = 0; next }
        /^[[:space:]]*"(bufio|crypto\/sha256|encoding\/hex|encoding\/json|os|path\/filepath)"$/ { next }
        { print }
      ' > "$dir/write_corpus_compat_test.go"
    printf '%s:%s -> %s\n' "$source" "$prefix/write_corpus_test.go" \
      "$prefix/write_corpus_compat_test.go" >> "$OUT/compatibility-at-base.txt"
  fi
  if ! grep -q '^func TestWriteCorpusReadsOnce(' "$dir/"*_test.go; then
    git -C "$SRC/base" show "$source:$prefix/write_corpus_reads_test.go" \
      > "$dir/write_corpus_reads_test.go"
    printf '%s:%s -> %s\n' "$source" "$prefix/write_corpus_reads_test.go" \
      "$prefix/write_corpus_reads_test.go" >> "$OUT/compatibility-at-base.txt"
  fi
  if [ -f "$OUT/compatibility-at-base.txt" ]; then
    say "base: restored compatibility-only corpus evidence (out/compatibility-at-base.txt)"
    put "$OUT/compatibility-at-base.txt"
  fi
}

# writeBaseAdapters writes the base's side of each helper a copySkipped file defines at the head,
# where a two-tree test calls production code whose signature the head changed. Each calls the
# base's own function as the base declares it, so the base runs its own behaviour; each file is
# listed in out/compatibility-at-base.txt.
writeBaseAdapters() {
  local docs=packages/envoy/internal/dispatch/docs pmdoc=packages/envoy/internal/dispatch/pmdoc
  cat > "$SRC/base/$docs/edit_cost_signatures_test.go" <<'GO'
package docs

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func refuseTreeBlockPointers(ctx context.Context, tx pgx.Tx, artifactID string, tree, prior *pmdoc.Node, offsets []pmdoc.BlockOffset) error {
	return refuseBlockPointers(ctx, tx, artifactID, tree, prior, offsets)
}

func currentStorableVersionTree(tx pgx.Tx, artifactID string, tree *pmdoc.Node) (*pmdoc.Node, error) {
	return storableVersionTree(context.Background(), tx, artifactID, tree)
}

func indexVersionWithoutTree(ctx context.Context, tx pgx.Tx, service *Service, artifactID string, version int, versionAt time.Time, markdown string, blocks []model.ArtifactBlock, _ []pmdoc.BlockOffset) error {
	_, _, err := service.indexRenderedVersion(ctx, tx, artifactID, version, versionAt, markdown, blocks, nil, nil, nil)
	return err
}

func currentTreeOfUnshared(doc *crdt.Doc) (pmdoc.ValidDocument, error) {
	return treeOfUnshared(doc)
}

func currentWeighRendering(before, after string) error {
	return weighRendering(before, after)
}

func currentDocumentBlocks(tree *pmdoc.Node) (string, []model.ArtifactBlock, error) {
	return documentBlocks(tree)
}

func currentDocTreeOf(ctx context.Context, service *Service, artifactID string) (*pmdoc.Node, error) {
	return service.docTree(ctx, artifactID)
}

func currentStoredTreeOf(ctx context.Context, service *Service, artifactID string) (*pmdoc.Node, error) {
	return service.storedTree(ctx, artifactID)
}

func currentTokenOf(ctx context.Context, service *Service, artifactID string) (string, error) {
	return service.currentToken(ctx, artifactID)
}
GO
  cat > "$SRC/base/$pmdoc/edit_cost_signatures_test.go" <<'GO'
package pmdoc

import (
	"github.com/reearth/ygo/crdt"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
)

func currentParseMarkdown(reader markdownReader, markdown string, at origin, leading leadingMark, readFrontmatter bool, within string, budget *WriteBudget, read func(doc *Node, root ast.Node, source []byte, rest int, offsets markdownOffsets)) (*Node, error) {
	return parseMarkdown(reader, markdown, at, leading, readFrontmatter, within, budget, read)
}

func currentReadMarkdown(reader markdownReader, source []byte, unclosedFrontmatter bool, budget *WriteBudget, server int) (ast.Node, *parseCount, parser.Context, error) {
	return reader.read(source, unclosedFrontmatter, budget, server)
}

func currentParseSource(reader markdownReader, source []byte, unclosedFrontmatter bool, budget *WriteBudget, at origin) (ast.Node, error) {
	return reader.parse(source, unclosedFrontmatter, budget, at)
}

func currentReadElement(e *crdt.YXmlElement, readText textReader, depth int, copyAttrs bool) (*Node, error) {
	return readElement(e, readText, depth, copyAttrs)
}

func currentRender(doc *Node, spanCells int) (*renderer, error) {
	return render(doc, spanCells)
}

func currentAgreeWithReadBack(before, doc *Node, first, last int, halves bool) *Node {
	return AgreeWithReadBack(before, doc, first, last, halves)
}

func currentStaleSpreads(before *Node) (map[string]bool, bool) {
	return staleSpreads(before)
}

func currentDecodeNodeAttrs(nodeType string, raw map[string]any, live, own bool) Attrs {
	return decodeNodeAttrs(nodeType, raw, live, own)
}

func currentTypedBlock(name string) (BlockTypeSchema, bool) {
	return typedBlock(name)
}

func currentTypedBlockNames() []string {
	return typedBlockNames()
}

func currentDefaultAttributes(typ BlockTypeSchema) BlockValues {
	return defaultAttributes(typ)
}

func currentWithWrittenDefaults(typ BlockTypeSchema, attrs BlockValues) BlockValues {
	return withWrittenDefaults(typ, attrs)
}

func currentValidDocument(tree *Node) ValidDocument {
	return ValidDocument{doc: tree}
}

func validDocumentLike(_ ValidDocument, tree *Node) ValidDocument {
	return ValidDocument{doc: tree}
}
GO
  printf 'job.sh:writeBaseAdapters -> %s\n' "$docs/edit_cost_signatures_test.go" "$pmdoc/edit_cost_signatures_test.go" >> "$OUT/compatibility-at-base.txt"
  say "base: wrote the base's own calls of the head's signature helpers (out/compatibility-at-base.txt)"
  put "$OUT/compatibility-at-base.txt"
}

# alternation selects the existing tests each tree holds, less the scheduled names: a named command
# runs those in the same tree, package, modes and environment, so a second run would repeat the
# same inputs. A required base-side test must have its own executable check, including the corpus
# adapter restoreBaseEvidence supplies. The two logger-wording observations may be absent upstream;
# they are listed explicitly, not counted as parity passes. A missing source file is recorded too,
# but cannot waive another required test. Diagnostics go to standard error because standard output
# is the alternation.
alternation() {
  local tree=$1 scheduled=$2
  shift 2
  local dir="$SRC/$tree/packages/envoy" file test
  local -a held=()
  for file in "$@"; do
    if [ "$tree" = base ]; then
      while IFS= read -r test; do
        if grep -q "^func $test(" "$dir/$(dirname "$file")/"*_test.go; then continue; fi
        case "$test" in
          TestAStoreWritesToTheLoggerOfItsBuilder | TestEachLeasedLoopWritesItsLeaseLinesToTheServicesLogger)
            printf '%s:%s\n' "$file" "$test" >> "$OUT/missing-at-base.txt"
            say "base: $test is absent; its logger-wording observation is not a parity pass (out/missing-at-base.txt)" >&2
            ;;
          *)
            printf 'the base holds no executable equivalent of required existing test %s (%s)\n' "$test" "$file" >&2
            exit 1
            ;;
        esac
      done < <(grep '^func Test' "$SRC/head/packages/envoy/$file" | sed 's/^func \(Test[A-Za-z0-9_]*\).*/\1/')
    fi
    if [ -f "$dir/$file" ]; then
      held+=("$file")
    elif [ "$tree" = base ]; then
      printf '%s\n' "$file" >> "$OUT/missing-at-base.txt"
      say "base: the tree holds no $file, so its tests run at the head alone (out/missing-at-base.txt)" >&2
    else
      printf 'the tree at %s holds no %s\n' "$dir" "$file" >&2
      exit 1
    fi
  done
  if ((${#held[@]} > 0)); then
    (cd "$dir" && grep -h '^func Test' "${held[@]}" | sed 's/^func \(Test[A-Za-z0-9_]*\).*/\1/' |
      while IFS= read -r test; do
        case "|$scheduled|" in *"|$test|"*) ;; *) printf '%s\n' "$test" ;; esac
      done | paste -sd'|')
  fi
}

# writeCorpus copies the shapes the write corpus driver accepts into a directory of this run's own
# and prints its path, which DISPATCH_TOKEN_CORPUS names. Each copy is a regular file, since the
# driver's reader takes no symlink.
writeCorpus() {
  local tree=$1
  local from="$SRC/$tree/packages/envoy/internal/dispatch/pmdoc/testdata/corpus"
  local into="$WORK/$tree-write-corpus"
  local shape
  rm -rf "$into"
  mkdir -p "$into"
  for shape in "${write_corpus_shapes[@]}"; do
    [ -f "$from/$shape" ] || {
      printf 'the %s tree holds no corpus shape %s, which the write corpus list names\n' "$tree" "$shape" >&2
      exit 1
    }
    cp "$from/$shape" "$into/$shape"
  done
  printf '%s\n' "$into"
}

# runEnv holds the environment one command takes beyond the tree's own, and runArgs the flags its
# test binary takes after the package; both are emptied after it.
declare -a runEnv=() runArgs=()

# runOne runs one test command of the Job in one tree and records it: the tree, the name its output
# file takes, the package, the -run pattern, the trees the command runs in and the modes it runs
# in. Every further argument goes to `go test`. The run's output, its standard error and the record
# go to the bucket as the run ends.
runOne() {
  local tree=$1 name=$2 pkg=$3 runPattern=$4 trees=$5 modes=$6
  shift 6
  case ",$trees," in *",$tree,"*) ;; *)
    runEnv=() runArgs=()
    return 0
    ;;
  esac
  case "$modes" in
    both) ;;
    "$mode") ;;
    *)
      runEnv=() runArgs=()
      return 0
      ;;
  esac
  local file="$tree-$name.json" stderr="$tree-$name.stderr" status=0 started=$SECONDS
  (
    cd "$SRC/$tree/packages/envoy"
    env "${runEnv[@]}" go test "${tags[@]}" -json -count=1 -run "$runPattern" "$@" "$pkg" "${runArgs[@]}"
  ) > "$OUT/$file" 2> "$OUT/$stderr" || status=$?
  runEnv=() runArgs=()
  record "$tree" "$name" "$pkg" "$runPattern" '' "$trees" "$file" "$status" false
  say "$tree $name exit=$status wall=$((SECONDS - started))s"
  putRun "$file" "$stderr"
}

# runBench runs one selection of a benchmark in one tree, in a process of its own, from the tree's
# compiled test binary of the package (runTree builds it), and records it as runOne records a
# command: the tree, the name its output file takes, the package, the -bench pattern, how many runs
# of each row and whether the run is a diagnostic, which the verdict prints apart and reads for no
# bound. test2json writes the run as `go test -json` writes it.
runBench() {
  local tree=$1 name=$2 pkg=$3 benchPattern=$4 runs=$5 diagnostic=$6
  local file="$tree-$name.json" stderr="$tree-$name.stderr" status=0 started=$SECONDS
  local binary
  binary="$WORK/$tree-$(basename "$pkg").test"
  (
    cd "$SRC/$tree/packages/envoy/$pkg"
    go tool test2json -t -p "$pkg" "$binary" -test.v=test2json -test.paniconexit0 -test.run '^$' \
      -test.bench "$benchPattern" -test.benchmem -test.benchtime=6x -test.count="$runs" -test.timeout "$benchTimeout"
  ) > "$OUT/$file" 2> "$OUT/$stderr" || status=$?
  record "$tree" "$name" "$pkg" '^$' "$benchPattern" base,head "$file" "$status" "$diagnostic"
  say "$tree $name exit=$status wall=$((SECONDS - started))s"
  putRun "$file" "$stderr"
}

# record appends one command's record to runs.jsonl.
record() {
  printf '{"mode":"%s","tree":"%s","name":"%s","pkg":"%s","run":"%s","bench":"%s","trees":"%s","json":"%s","exit":%d,"diagnostic":%s}\n' \
    "$mode" "$1" "$2" "$3" "$4" "$5" "$6" "$7" "$8" "$9" >> "$OUT/runs.jsonl"
}

# putRun sends one command's output, its standard error and the records so far to the bucket.
putRun() {
  put "$OUT/$1"
  put "$OUT/$2"
  put "$OUT/runs.jsonl"
  put "$OUT/rc.txt"
}

# runTree runs every command of one tree: the measured benchmark rows first, each in a process of
# its own, then the in-order diagnostic, then each test command.
runTree() {
  local tree=$1
  local dir="$SRC/$tree/packages/envoy" corpus
  corpus=$(writeCorpus "$tree")
  export DISPATCH_RENDER_CORPUS="$dir/internal/dispatch/pmdoc/testdata/corpus"
  export DISPATCH_TOKEN_CORPUS="$corpus"
  say "$tree: DISPATCH_RENDER_CORPUS=$DISPATCH_RENDER_CORPUS"
  say "$tree: DISPATCH_TOKEN_CORPUS=$DISPATCH_TOKEN_CORPUS (${#write_corpus_shapes[@]} shapes: ${write_corpus_shapes[*]})"
  local existingDocs existingAPI existingPmdoc
  existingDocs=$(alternation "$tree" "$docs_new" "${existing_docs_files[@]}")
  existingAPI=$(alternation "$tree" "$api_new" "${existing_api_files[@]}")
  existingPmdoc=$(alternation "$tree" "$pmdoc_new" "${existing_pmdoc_files[@]}")
  if [ -f "$OUT/missing-at-base.txt" ]; then put "$OUT/missing-at-base.txt"; fi
  say "$tree: \$EXISTING_DOCS=$existingDocs"
  say "$tree: \$EXISTING_API=$existingAPI"
  say "$tree: \$EXISTING_PMDOC=$existingPmdoc"

  # Each tree compiles before any run, so a base that does not compile is named as such and not
  # read as a failed test. The docs and api packages compile to the test binaries every benchmark
  # run of the tree takes (runBench).
  local compiled=0 pkg
  for pkg in ./internal/dispatch/docs/ ./internal/dispatch/api/; do
    (cd "$dir" && go test "${tags[@]}" -c -o "$WORK/$tree-$(basename "$pkg").test" "$pkg") >> "$OUT/$tree-compile.txt" 2>&1 || compiled=$?
  done
  for pkg in ./internal/dispatch/pmdoc/ ./cmd/dispatch/; do
    (cd "$dir" && go test "${tags[@]}" -count=1 -run '^$' "$pkg") >> "$OUT/$tree-compile.txt" 2>&1 || compiled=$?
  done
  say "$tree compile exit=$compiled"
  put "$OUT/$tree-compile.txt"
  [ "$compiled" = 0 ] || {
    printf 'the %s tree does not compile, and a tree that does not compile is no evidence\n' "$tree" >&2
    exit 1
  }

  # A row's allocation moves with what its process ran before it, so each row the bounds read
  # (verdict bench-rows) runs alone at each size; only the head's rows hold the bounds, read from
  # the median of six runs, and another tree's rows run once. The whole benchmark then runs once
  # in one process, in its own order, as a diagnostic.
  local runs=1 bench row size
  [ "$tree" = head ] && runs=6
  for size in 100KiB 1MiB; do
    while read -r bench row; do
      case "$bench" in
        BenchmarkAgentEdit) pkg=./internal/dispatch/docs/ ;;
        BenchmarkAgentEditRoute) pkg=./internal/dispatch/api/ ;;
        *)
          printf 'verdict bench-rows named %s, which no package of this Job holds\n' "$bench" >&2
          exit 1
          ;;
      esac
      runBench "$tree" "bench-$bench-$size-${row//\//-}" "$pkg" "^$bench\$/^size=$size\$/^$row\$" "$runs" false
    done < "$OUT/bench-rows.txt"
  done
  runBench "$tree" bench-docs-in-order ./internal/dispatch/docs/ '^BenchmarkAgentEdit$' 1 true
  runBench "$tree" bench-route-in-order ./internal/dispatch/api/ '^BenchmarkAgentEditRoute$' 1 true
  runOne "$tree" docs-new ./internal/dispatch/docs/ "^($docs_new)\$" base,head both -timeout "$testTimeout"
  mkdir -p "$OUT/replay-$tree"
  runEnv=("AGENT_EDIT_REPLAY_DIR=$OUT/replay-$tree")
  runOne "$tree" docs-replay ./internal/dispatch/docs/ "^($docs_replay)\$" base,head both -timeout "$testTimeout"
  runEnv=("AGENT_EDIT_GENERATED_REPLAY_OUT=$OUT/generated-replay-$tree.jsonl" "AGENT_EDIT_GENERATED_REPLAY_CASES=$generated_replay_cases")
  runOne "$tree" docs-generated-replay ./internal/dispatch/docs/ '^TestGeneratedAgentEditsStoreTheBasesVersions$' base,head both -timeout "$testTimeout"
  runOne "$tree" docs-lost ./internal/dispatch/docs/ "^($docs_lost)\$" base,head both -timeout "$testTimeout"
  # An existing command whose files the tree holds none of, or whose every test a named command
  # runs, runs nothing, so it is not made.
  if [ -n "$existingDocs" ]; then
    runOne "$tree" docs-existing ./internal/dispatch/docs/ "^($existingDocs)\$" base,head both -timeout "$testTimeout"
  fi
  # Child publish-rule rows, which the baseline's base need not hold yet.
  runOne "$tree" docs-publish ./internal/dispatch/docs/ "^($docs_publish)\$" base,head acceptance -timeout "$testTimeout"
  runOne "$tree" api-new ./internal/dispatch/api/ "^($api_new)\$" base,head both -timeout "$testTimeout"
  if [ -n "$existingAPI" ]; then
    runOne "$tree" api-existing ./internal/dispatch/api/ "^($existingAPI)\$" base,head both -timeout "$testTimeout"
  fi
  runEnv=("PMDOC_EQUALITY_INPUT=$OUT/equality-inputs.jsonl" "PMDOC_EQUALITY_OUT=$OUT/equality-$tree.jsonl" "PMDOC_EQUALITY_SOURCE=$(git -C "$SRC/$tree" rev-parse HEAD)")
  runOne "$tree" pmdoc-new ./internal/dispatch/pmdoc/ "^($pmdoc_new)\$" base,head both -timeout "$testTimeout"
  runEnv=("PMDOC_EQUALITY_INPUT=$OUT/equality-inputs.jsonl" "PMDOC_EQUALITY_OUT=$OUT/equality-$tree.jsonl" "PMDOC_EQUALITY_SOURCE=$(git -C "$SRC/$tree" rev-parse HEAD)")
  runOne "$tree" pmdoc-equality-additional ./internal/dispatch/pmdoc/ '^(TestTheSubstitutedLocatorsAnswerWhatTheWholeTreeAnswers|TestMarkTreeRangeEqualsTheReadBackAfterMarkRange)$' base,head both -timeout "$testTimeout"
  if [ -n "$existingPmdoc" ]; then
    runOne "$tree" pmdoc-existing ./internal/dispatch/pmdoc/ "^($existingPmdoc)\$" base,head both -timeout "$testTimeout"
  fi
  runOne "$tree" docs-head-only ./internal/dispatch/docs/ "^($docs_head_only)\$" head acceptance -timeout "$testTimeout"
  # The commit-stamp row, in both trees: the base's named failure and the head's pass.
  runOne "$tree" docs-commit-stamp ./internal/dispatch/docs/ '^TestALiveWritesRowsAreStampedAtTheCommit$' base,head both -timeout "$testTimeout"
  # The folded-prefix row, in both trees, the same way.
  runOne "$tree" docs-folded-prefix ./internal/dispatch/docs/ '^TestAWindowClassWhosePrefixWasFoldedStandsAsObserved$' base,head both -timeout "$testTimeout"
  runOne "$tree" docs-trees-at-versions ./internal/dispatch/docs/ '^TestTreesAtVersionsRenderEachVersionsMarkdown$' head acceptance -timeout "$testTimeout"
  runOne "$tree" pmdoc-head-only ./internal/dispatch/pmdoc/ "^($pmdoc_head_only)\$" head acceptance -timeout "$testTimeout"
  runArgs=("-parity.cases=$parity_cases")
  runOne "$tree" pmdoc-generated-parity ./internal/dispatch/pmdoc/ '^TestTheIncrementalPathAnswersWhatTheWholePathAnswers$' head acceptance -timeout "$testTimeout"
  runOne "$tree" api-commit-error ./internal/dispatch/api/ '^TestACommitErrorAnswersAServerError$' base,head both -timeout "$testTimeout"
  runOne "$tree" cmd-agent-edit-share ./cmd/dispatch/ "^($cmd_new)\$" base,head both -timeout "$testTimeout"
  runOne "$tree" cmd-head-only ./cmd/dispatch/ "^($cmd_head_only)\$" head acceptance -timeout "$testTimeout"
  runOne "$tree" accesslog-agent-edits ./internal/dispatch/accesslog/agentedits/ '^TestAgentEditShareReadsTheAccessLogLines$' head acceptance -timeout "$testTimeout"
  runOne "$tree" verdict ./scripts/edit-cost-job/verdict/ "^($verdict_tests)\$" head acceptance -timeout "$testTimeout"
  runOne "$tree" verdict-equality ./scripts/edit-cost-job/verdict/ '^TestEqualityComparisonRejectsIncompleteOrChangedEvidence$' head acceptance -timeout "$testTimeout"
  if [ "$mode" = acceptance ] && [ "$tree" = head ]; then
    runEnv=("ROOM_HEAP_TREE=$head" "GODEBUG=${GODEBUG:+$GODEBUG,}checkfinalizers=1")
    runOne head c-one-copy ./internal/dispatch/docs/ '^TestAnEditedRoomHoldsOneCopyOfItsDocument$' head acceptance -timeout "$testTimeout"
    runOne head c-cached-render ./internal/dispatch/docs/ '^(TestAResidentRoomRendersOncePerVersion|TestAResidentBuildACommitOvertakesLeavesTheRoomNoEntry|TestAResidentReadAfterACommitTakesNoRenderingOfTheVersionBefore|TestAResidentReadAfterTwoUndrainedCommitsAnswersTheSecond|TestConcurrentFirstReadsOfOneVersionShareOneBuild|TestBlockPathAnswersAResidentRoomFromItsReadWithoutWalkingItsTree)$' head acceptance -timeout "$testTimeout"
    runOne head c-linear-walk-items ./internal/dispatch/pmdoc/ '^TestReplacingEveryOtherBlockKeepsTheKeptBlocksItems$' head acceptance -timeout "$testTimeout"
    local status=0
    (cd "$dir" && go test "${tags[@]}" -run '^$' -fuzz '^FuzzBlockReadsDetectEveryRefusal$' -fuzztime "${FUZZTIME:-10m}" ./internal/dispatch/pmdoc/) > "$OUT/head-pmdoc-fuzz.txt" 2>&1 || status=$?
    say "head pmdoc-fuzz exit=$status"
    put "$OUT/head-pmdoc-fuzz.txt"
    [ "$status" = 0 ] || extraFailed=1
  fi
}

# copyChildLinear supplies the benchmark and its shared test helpers without replacing production
# code. The helper matches linear_test.go's transaction byte for byte. The child base's
# UpdateDocument takes no held tree, so the copied writer calls it without one; a copy whose call
# no longer reads as the head's is refused rather than timed.
copyChildLinear() {
  local into="$SRC/child-base/packages/envoy/internal/dispatch/pmdoc"
  local held='UpdateDocument(txn, fragment, want, want.Node())'
  grep -qF "$held" "$SRC/head/packages/envoy/internal/dispatch/pmdoc/scattered_replace_bench_test.go" || {
    printf 'the head'\''s scattered_replace_bench_test.go no longer calls %s\n' "$held" >&2
    return 1
  }
  sed "s/UpdateDocument(txn, fragment, want, want.Node())/UpdateDocument(txn, fragment, want)/" \
    "$SRC/head/packages/envoy/internal/dispatch/pmdoc/scattered_replace_bench_test.go" \
    > "$into/scattered_replace_bench_test.go"
  cat > "$into/scattered_replace_helpers_test.go" <<'GO'
package pmdoc

import "github.com/reearth/ygo/crdt"

func updateDocument(doc *crdt.Doc, fragment *crdt.YXmlFragment, tree *Node) error {
	return doc.TransactE(func(txn *crdt.Transaction) error { return Update(txn, fragment, tree) })
}
GO
}

# The linear walk is read by `verdict linear` from each point's median and its confidence interval,
# so each point takes LINEAR_SAMPLES samples (default 20, at least 10 and at most 60) of 50
# iterations, in text form, which benchstat reads too. Each pass of the test binary takes one
# sample of every point, so a slow spell of the node falls across all points rather than on the
# points that ran during it. The head runs both writers and the control writer that walks the
# fragment once for each changed block; the child base has the first writer alone.
#
# The samples run with the collector off (GOGC=off), and only these: the benchmark collects before
# each write, so under GOGC=20 a 64-run write fits inside its headroom and pays no collection while
# a 512-run write pays about six, and the series reads a step that is no part of the walk. The
# verdict holds each writer's bytes per replaced run at 512 to 1.5 times those at 64 in its place,
# since collection cost follows allocation.
runChildLinear() {
  local tree=$1 dir="$SRC/$1/packages/envoy" status=0 binary="$WORK/$1-pmdoc.test"
  local benches='^BenchmarkUpdateReplacingEveryOtherBlock$'
  if [ "$tree" = head ]; then
    benches='^(BenchmarkUpdateReplacingEveryOtherBlock|BenchmarkUpdateDocumentBlocksReplacingEveryOtherBlock|BenchmarkUpdateDocumentBlocksWalkingPerChangedBlock)$'
  fi
  (
    cd "$dir" &&
      go test "${tags[@]}" -c -o "$binary" ./internal/dispatch/pmdoc/ &&
      cd internal/dispatch/pmdoc || exit
    for _ in $(seq 1 "${LINEAR_SAMPLES:-20}"); do
      GOGC=off "$binary" -test.run '^$' -test.bench "$benches" -test.benchmem -test.benchtime=50x -test.count=1 || exit
    done
  ) > "$OUT/$tree-c-linear-walk.txt" 2>&1 || status=$?
  say "$tree c-linear-walk exit=$status"
  put "$OUT/$tree-c-linear-walk.txt"
  [ "$status" = 0 ] || extraFailed=1
  status=0
  (cd "$OUT" && go run "golang.org/x/perf/cmd/benchstat@$benchstatVersion" "$tree-c-linear-walk.txt") > "$OUT/$tree-c-linear-walk-benchstat.txt" 2>&1 || status=$?
  say "$tree c-linear-walk benchstat exit=$status"
  put "$OUT/$tree-c-linear-walk-benchstat.txt"
  [ "$status" = 0 ] || extraFailed=1
  if [ "$tree" = child-base ]; then
    status=0
    (
      cd "$dir"
      go test "${tags[@]}" -count=1 -json -run '^TestReplacingEveryOtherBlockKeepsTheKeptBlocksItems$' ./internal/dispatch/pmdoc/
    ) > "$OUT/child-base-c-linear-walk-items.json" 2>&1 || status=$?
    say "child-base c-linear-walk-items exit=$status"
    put "$OUT/child-base-c-linear-walk-items.json"
    [ "$status" = 0 ] || extraFailed=1
  fi
}

say "edit-cost $mode: base $base, head $head, tags '${TAGS:-}'"
say "$(uname -m), $(nproc) processors"

fetch "$head" "$SRC/head"
fetch "$base" "$SRC/base"
copyAdded
if [ "$mode" = acceptance ] && [ -n "${CHILD_BASE:-}" ]; then
  fetch "$CHILD_BASE" "$SRC/child-base"
  copyChildLinear
fi
put "$OUT/added.txt"
if [ -f "$OUT/copied.txt" ]; then put "$OUT/copied.txt"; fi
if [ -f "$OUT/skipped.txt" ]; then put "$OUT/skipped.txt"; fi

# Every go command below runs on one processor (GOMAXPROCS=1) with a small heap target (GOGC=20),
# and builds and tests one package at a time (GOFLAGS' -p=1), so no command repeats -p=1.
export GOGC=20 GOMAXPROCS=1
export GOFLAGS="${GOFLAGS:-} -p=1"
# The tests run the fixtures the Verification checks name, not the smaller ones CI's parts run
# (DISPATCH_CHECK_FIXTURES in docs/agent_edit_alloc_test.go).
export DISPATCH_CHECK_FIXTURES=1
say "go $(cd "$SRC/head/packages/envoy" && go version)"

# Postgres answers on the sidecar before any test asks it. Postgres binds its port once it is
# ready to serve, and the two seconds after the first answer are for the connection the tests then
# make on the same socket. The probe opens its descriptor in a subshell of its own, which closes
# it as the subshell ends, so nothing here closes a descriptor of this shell.
answered=
for attempt in $(seq 1 300); do
  if (exec 3<> /dev/tcp/127.0.0.1/5432) 2>/dev/null; then
    answered=$attempt
    break
  fi
  sleep 1
done
[ -n "$answered" ] || {
  printf 'postgres did not answer on 127.0.0.1:5432 in 300 seconds\n' >&2
  exit 1
}
say "postgres answered after ${answered}s"
sleep 2

# The head's verdict program names the rows each tree measures in processes of their own, and
# judges every run afterwards.
verdict="$WORK/verdict"
(cd "$SRC/head/packages/envoy" && go build -o "$verdict" ./scripts/edit-cost-job/verdict)
"$verdict" bench-rows > "$OUT/bench-rows.txt"
put "$OUT/bench-rows.txt"

extraFailed=0
printf '%s\n' "$base" > "$OUT/equality-base-source.txt"
printf '%s\n' "$head" > "$OUT/equality-head-source.txt"
for equality_file in equality-inputs.jsonl equality-base.jsonl equality-head.jsonl; do
  if [ -e "$OUT/$equality_file" ]; then
    printf 'refusing existing equality artifact %s\n' "$OUT/$equality_file" >&2
    exit 1
  fi
done
(
  cd "$SRC/head/packages/envoy"
  PMDOC_EQUALITY_FREEZE_OUT="$OUT/equality-inputs.jsonl" PMDOC_EQUALITY_SOURCE="$head" \
    go test "${tags[@]}" -json -count=1 -parallel=1 -run "^($equality_tests)\$" -timeout "$testTimeout" ./internal/dispatch/pmdoc/
) > "$OUT/equality-freeze.json" 2> "$OUT/equality-freeze.stderr" || {
  say "equality input freeze failed"
  put "$OUT/equality-freeze.json"
  put "$OUT/equality-freeze.stderr"
  exit 1
}
put "$OUT/equality-inputs.jsonl"
put "$OUT/equality-freeze.json"
put "$OUT/equality-freeze.stderr"
put "$OUT/equality-base-source.txt"
put "$OUT/equality-head-source.txt"
runTree base
runTree head
if [ "$mode" = acceptance ]; then
  runChildLinear head
  if [ -n "${CHILD_BASE:-}" ]; then runChildLinear child-base; fi
fi

# The verdicts. Each runs whatever the one before it found, so one Job posts every answer, and the
# Job fails where any of them did.
failed=$extraFailed
judge() {
  local name=$1
  shift
  local status=0
  "$verdict" "$@" > "$OUT/verdict-$name.txt" 2>&1 || status=$?
  say "verdict $name exit=$status"
  cat "$OUT/verdict-$name.txt"
  put "$OUT/verdict-$name.txt"
  [ "$status" = 0 ] || failed=1
}

judge outcomes outcomes --mode "$mode" --out "$OUT" \
  --base-dir "$SRC/base/packages/envoy" --head-dir "$SRC/head/packages/envoy"
judge bench bench --mode "$mode" --out "$OUT"
judge replay replay-compare "$OUT/replay-base" "$OUT/replay-head"
for replayed in "$OUT"/replay-base/*.jsonl "$OUT"/replay-head/*.jsonl; do
  [ -e "$replayed" ] || continue
  put "$replayed" "$(basename "$(dirname "$replayed")")-$(basename "$replayed")"
done
judge generated-replay replay-compare "$OUT/generated-replay-base.jsonl" "$OUT/generated-replay-head.jsonl"
put "$OUT/generated-replay-base.jsonl"
put "$OUT/generated-replay-head.jsonl"
judge equality equality-compare --base-source "$base" --head-source "$head" \
  "$OUT/equality-inputs.jsonl" "$OUT/equality-base.jsonl" "$OUT/equality-head.jsonl"
put "$OUT/equality-base.jsonl"
put "$OUT/equality-head.jsonl"
if [ "$mode" = acceptance ]; then
  linearArgs=(linear --head "$OUT/head-c-linear-walk.txt")
  if [ -n "${CHILD_BASE:-}" ]; then linearArgs+=(--base "$OUT/child-base-c-linear-walk.txt"); fi
  judge linear "${linearArgs[@]}"
fi

say "edit-cost $mode: failed=$failed"
put "$OUT/rc.txt"
exit "$failed"
