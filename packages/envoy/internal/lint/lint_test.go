package lint_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/lint"
)

// deletedTest is a test deleted, or cut to the part that reads no Go source, because an analyzer
// of lint.Analyzers holds its rule.
type deletedTest struct {
	// file is the test's file, relative to packages/envoy.
	file string
	// test is the test function's name.
	test string
	// analyzer is the name of the analyzer that holds the test's rule.
	analyzer string
}

// deletedTests is every test deleted, or cut to the part that reads no Go source, because an
// analyzer holds its rule: each test that checked a rule of Go code by parsing the source or
// reading it as text, each control that proved such a test saw a planted fault, the t.Parallel
// rule of package testparallel, and the import rule of specgraph.
var deletedTests = []deletedTest{
	// The files that imported go/parser or go/ast.
	{"cmd/dispatch/document_gone_test.go", "TestNoReadReachesTheDecisionsDocument", "decisionsdoc"},
	{"cmd/dispatch/one_answer_test.go", "TestAnAnswerIsHeldOnceOnTheAskNode", "deletedwriters"},
	{"internal/dispatch/api/api_codes_test.go", "TestNoSourceMakesACodeOrAnErrorBodyOutsideItsWriters", "errorbody"},
	{"internal/dispatch/api/approval_reader_inventory_test.go", "TestEveryEnvoyReviewHolderIsInTheApprovalInventory", "approvalreaders"},
	{"internal/dispatch/api/approval_reader_inventory_test.go", "TestEveryEnvoyReviewSelectIsInTheApprovalInventory", "approvalreaders"},
	{"internal/dispatch/api/comment_mention_lock_sites_test.go", "TestTheLockSiteListNamesTheSendersLocks", "senderlocks"},
	{"internal/dispatch/api/copy_lock_order_test.go", "TestCopyLockComesBeforeEveryPendingRowAndEvent", "copylockorder"},
	{"internal/dispatch/api/copy_lock_order_test.go", "TestCopyLockOrderGuardFollowsTheLockTakers", "copylockorder"},
	{"internal/dispatch/api/decision_block_route_guard_test.go", "TestEveryRouteThatTakesABodyRefusesADecisionBlock", "decisionblock"},
	{"internal/dispatch/api/decision_block_route_guard_test.go", "TestTheDecisionBlockGuardSeesWhatItGuards", "decisionblock"},
	{"internal/dispatch/api/decision_block_route_guard_test.go", "TestTheGuardReadsABodyStringOffARequestType", "decisionblock"},
	{"internal/dispatch/api/event_insert_guard_test.go", "TestOnlyTheBrokerInsertsEvents", "eventinsert"},
	{"internal/dispatch/api/issue_route_writer_guard_test.go", "TestOnlyTheIssuePatchWritesTheRoute", "issueroute"},
	{"internal/dispatch/api/issue_route_writer_guard_test.go", "TestTheRouteWriterGuardSeesAPlantedWriter", "issueroute"},
	{"internal/dispatch/api/issue_route_writer_guard_test.go", "TestNoServerPackageImportsTheFixtureWriters", "fixtureimports"},
	{"internal/dispatch/api/issue_route_writer_guard_test.go", "TestOnlyTheJudgedWritersWriteAnIssuesStatusLabelsOrParent", "issuecolumns"},
	{"internal/dispatch/api/issue_route_writer_guard_test.go", "TestTheJudgedWriterGuardSeesAPlantedWriter", "issuecolumns"},
	{"internal/dispatch/api/item_writer_census_test.go", "TestEveryWriterOfAnItemRowIsOnTheOwnerLockCensus", "itemwriters"},
	{"internal/dispatch/api/keyed_write_guard_test.go", "TestEveryKeyedWriteCommitsInsideATransactionTheMarkHooks", "keyedwrite"},
	{"internal/dispatch/api/keyed_write_guard_test.go", "TestTheKeyedWriteGuardSeesWhatItGuards", "keyedwrite"},
	{"internal/dispatch/api/keyed_write_guard_test.go", "TestTheKeyedWriteGuardFollowsAKeyedHandlerIntoTheMentionSendersLanes", "keyedwrite"},
	{"internal/dispatch/api/lock_level_test.go", "TestNoForUpdateOnOwnerTables", "ownerlocks"},
	{"internal/dispatch/api/one_expression_guard_test.go", "TestOneExpressionDecidesWhoWaitsInOneSpelling", "askedofexpr"},
	{"internal/dispatch/api/own_dismiss_test.go", "TestTheWritersOwnAnswerOrDeclineDismissesTheThreadAndTheirReplyKeepsIt", "threadwrites"},
	{"internal/dispatch/api/projection_store_test.go", "TestNoProjectionRowIsWrittenWithoutTheStore", "projectionwrites"},
	{"internal/dispatch/api/results_line_test.go", "TestThePlainPunctuationIsWhatItsDocCommentLists", "punctdoc"},
	{"internal/dispatch/api/review_order_guard_test.go", "TestEveryReviewReadOrdersByReviewOrder", "revieworder"},
	{"internal/dispatch/api/review_order_guard_test.go", "TestTheReviewOrderGuardReadsBothOrders", "revieworder"},
	{"internal/dispatch/api/review_order_guard_test.go", "TestTheCrossOwnerReviewOrderExceptionIsNamedAndOrdered", "revieworder"},
	{"internal/dispatch/api/review_write_guard_test.go", "TestOnlyQueueReviewWritesReviews", "reviewwrite"},
	{"internal/dispatch/api/review_write_guard_test.go", "TestTheReviewWriterPatternsReadEveryNameOfTheTable", "reviewwrite"},
	{"internal/dispatch/api/review_write_guard_test.go", "TestTheReviewWriterScanFindsAnIdentifierNamingTheTable", "reviewwrite"},
	{"internal/dispatch/api/route_facts_layout_test.go", "TestNoTableOutsideARouteFileIsKeyedByAV2Route", "routefacts"},
	{"internal/dispatch/api/routes_query_key_forms_test.go", "TestTheQueryKeyWalkSeesEveryFormThisPackageReadsAKeyIn", "querykeys"},
	{"internal/dispatch/api/routes_query_keys_test.go", "TestEveryQueryKeyAHandlerReadsIsNamedByItsParameters", "querykeys"},
	{"internal/dispatch/api/routes_table_test.go", "TestEachRouteIsDeclaredInTheFileItsNameNames", "routefiles"},
	{"internal/dispatch/api/routes_v2_raw_query_test.go", "TestNoV2HandlerReadsTheRawQuery", "v2rawquery"},
	{"internal/dispatch/api/search_label_guard_test.go", "TestNothingMovesASearchItemToAnotherProject", "searchlabel"},
	{"internal/dispatch/api/search_label_guard_test.go", "TestTheSearchLabelGuardSeesAPlantedMove", "searchlabel"},
	{"internal/dispatch/api/spec_form_guard_test.go", "TestOnlyTheFormGateOpensOrAnswersAPersonsApproval", "formgate"},
	{"internal/dispatch/delivery/read_only_fold_test.go", "TestEachHeadsReadOnTheResultsPathIsOneStatement", "headsreads"},
	{"internal/dispatch/docs/commit_classification_test.go", "TestEveryLiveCommitSiteHasARow", "livecommits"},
	{"internal/dispatch/docs/review_order_plan_test.go", "TestEveryNewestReviewQueryIsPlanned", "newestreview"},
	{"internal/dispatch/evals/independent/imports_test.go", "TestTheReadingImportsNothingItIsComparedWith", "evalsimports"},
	{"internal/dispatch/graphstore/append_only_test.go", "TestNoStatementDeletesANodeOrATuple", "appendonly"},
	{"internal/dispatch/graphstore/store_writers_test.go", "TestEveryStoreWriteCallSiteIsListed", "storewriters"},
	{"internal/dispatch/outbox/copyrule/copyrule_test.go", "TestOnlyHolderReadsTheCopyRule", "copyrule"},
	{"internal/dispatch/outbox/expects_reply_never_false_test.go", "TestNoDispatchServerPathWritesExpectsReplyFalse", "expectsreply"},
	{"internal/dispatch/pmdoc/schemanodes/atomic_schema_test.go", "TestTheInstalledSchemaIsOneAtomicValue", "schemawake"},
	{"internal/dispatch/refs/heads_test.go", "TestEveryHeadCutOfDispatchTextIsListed", "headcuts"},
	{"internal/dispatch/refs/visibility_census_test.go", "TestEveryNodeKindAnswersAVisibilityPredicate", "storereads"},
	{"internal/dispatch/specform/boundary_test.go", "TestEveryPatternOfTheRulesIsBuiltThroughTheGuard", "regexguard"},
	{"internal/dispatch/specgraph/members_test.go", "TestEachHistoryOfThePackageIsAnInputType", "historytypes"},

	// The files that imported go/ast to read the change kinds, the change log's lock takers and
	// the callers of runSearch.
	{"internal/dispatch/api/delivery_live_issue_facts_test.go", "TestTouchedByHasAnArmForEveryChangeKind", "changekindarms"},
	{"internal/dispatch/api/search_record_test.go", "TestEveryCallerOfRunSearchIsAnEntryPointTheRecordTestDrives", "searchcallers"},
	{"internal/dispatch/delivery/change_outbox_test.go", "TestEveryChangeKindIsAdmittedByTheChangeLog", "changekinds"},
	{"internal/dispatch/delivery/change_outbox_test.go", "TestEveryTakerOfTheChangeLogLockIsListed", "changelocktakers"},

	// The server tests that read Go source by other means.
	{"internal/dispatch/api/comment_names_test.go", "TestEveryGateNameACommentNamesExists", "gatenames"},
	{"internal/dispatch/api/legion_board_read_path_test.go", "TestNoCodeOnTheBoardsReadPathComputesAFact", "boardreadpath"},
	{"internal/dispatch/api/node_visibility_test.go", "TestNoReadAnswersANodeTheActingPersonMayNotSee", "goingauthorrule"},
	{"internal/dispatch/docs/block_index_fence_test.go", "TestAStaleWriteCannotAssertAParentANewerEditReplaced", "revisionfence"},
	{"internal/dispatch/docs/block_index_writers_test.go", "TestTheIndexPassesAreStoreWritersAndNoRepairExists", "indexwriters"},
	{"internal/dispatch/graphstore/lock_order_test.go", "TestEveryStoreWriteTakesOneLockOrder", "lockorderdoc"},

	// The t.Parallel rule of package testparallel, one test in each package of the module that
	// called that package's Require, and cmd/dispatch's test of its tests behind the memory tag.
	{"cmd/cipherd/parallel_rule_test.go", "TestEveryTestCallsParallelOrSaysWhyNot", "paralleltests"},
	{"cmd/dispatch/parallel_rule_memory_test.go", "TestEveryMemoryTestCallsParallelOrSaysWhyNot", "paralleltests"},
	{"cmd/listener/parallel_rule_test.go", "TestEveryTestCallsParallelOrSaysWhyNot", "paralleltests"},
	{"internal/bus/parallel_rule_test.go", "TestEveryTestCallsParallelOrSaysWhyNot", "paralleltests"},
	{"internal/cipher/api/parallel_rule_test.go", "TestEveryTestCallsParallelOrSaysWhyNot", "paralleltests"},
	{"internal/cipher/helper/parallel_rule_test.go", "TestEveryTestCallsParallelOrSaysWhyNot", "paralleltests"},
	{"internal/cipher/natscallout/parallel_rule_test.go", "TestEveryTestCallsParallelOrSaysWhyNot", "paralleltests"},
	{"internal/cipher/oauth/parallel_rule_test.go", "TestEveryTestCallsParallelOrSaysWhyNot", "paralleltests"},
	{"internal/cipher/requests/parallel_rule_test.go", "TestEveryTestCallsParallelOrSaysWhyNot", "paralleltests"},
	{"internal/cipherclient/parallel_rule_test.go", "TestEveryTestCallsParallelOrSaysWhyNot", "paralleltests"},
	{"internal/cmdtest/parallel_rule_test.go", "TestEveryTestCallsParallelOrSaysWhyNot", "paralleltests"},
	{"internal/contracts/parallel_rule_test.go", "TestEveryTestCallsParallelOrSaysWhyNot", "paralleltests"},
	{"internal/dispatch/api/parallel_rule_test.go", "TestEveryTestCallsParallelOrSaysWhyNot", "paralleltests"},
	{"internal/dispatch/architecture/notes/parallel_rule_test.go", "TestEveryTestCallsParallelOrSaysWhyNot", "paralleltests"},
	{"internal/dispatch/architecture/parallel_rule_test.go", "TestEveryTestCallsParallelOrSaysWhyNot", "paralleltests"},
	{"internal/dispatch/boardrank/parallel_rule_test.go", "TestEveryTestCallsParallelOrSaysWhyNot", "paralleltests"},
	{"internal/dispatch/delivery/parallel_rule_test.go", "TestEveryTestCallsParallelOrSaysWhyNot", "paralleltests"},
	{"internal/dispatch/docs/parallel_rule_test.go", "TestEveryTestCallsParallelOrSaysWhyNot", "paralleltests"},
	{"internal/dispatch/duty/parallel_rule_test.go", "TestEveryTestCallsParallelOrSaysWhyNot", "paralleltests"},
	{"internal/dispatch/events/parallel_rule_test.go", "TestEveryTestCallsParallelOrSaysWhyNot", "paralleltests"},
	{"internal/dispatch/files/parallel_rule_test.go", "TestEveryTestCallsParallelOrSaysWhyNot", "paralleltests"},
	{"internal/dispatch/issuelist/parallel_rule_test.go", "TestEveryTestCallsParallelOrSaysWhyNot", "paralleltests"},
	{"internal/dispatch/mergebot/mergebotstore/parallel_rule_test.go", "TestEveryTestCallsParallelOrSaysWhyNot", "paralleltests"},
	{"internal/dispatch/processes/parallel_rule_test.go", "TestEveryTestCallsParallelOrSaysWhyNot", "paralleltests"},
	{"internal/dispatch/redeliver/parallel_rule_test.go", "TestEveryTestCallsParallelOrSaysWhyNot", "paralleltests"},
	{"internal/dispatch/refs/parallel_rule_test.go", "TestEveryTestCallsParallelOrSaysWhyNot", "paralleltests"},
	{"internal/dispatch/routes/parallel_rule_test.go", "TestEveryTestCallsParallelOrSaysWhyNot", "paralleltests"},
	{"internal/dispatch/sessionanswers/parallel_rule_test.go", "TestEveryTestCallsParallelOrSaysWhyNot", "paralleltests"},
	{"internal/dispatch/startup/parallel_rule_test.go", "TestEveryTestCallsParallelOrSaysWhyNot", "paralleltests"},
	{"internal/dispatch/store/dpopreplay/parallel_rule_test.go", "TestEveryTestCallsParallelOrSaysWhyNot", "paralleltests"},
	{"internal/dispatch/store/parallel_rule_test.go", "TestEveryTestCallsParallelOrSaysWhyNot", "paralleltests"},
	{"internal/dispatch/store/peoplestore/parallel_rule_test.go", "TestEveryTestCallsParallelOrSaysWhyNot", "paralleltests"},
	{"internal/dispatch/store/projectowners/parallel_rule_test.go", "TestEveryTestCallsParallelOrSaysWhyNot", "paralleltests"},
	{"internal/dispatch/textversions/parallel_rule_test.go", "TestEveryTestCallsParallelOrSaysWhyNot", "paralleltests"},
	{"internal/integration/parallel_rule_test.go", "TestEveryTestCallsParallelOrSaysWhyNot", "paralleltests"},
	{"internal/pglisten/parallel_rule_test.go", "TestEveryTestCallsParallelOrSaysWhyNot", "paralleltests"},
	{"internal/session/parallel_rule_test.go", "TestEveryTestCallsParallelOrSaysWhyNot", "paralleltests"},
	{"internal/textcheck/parallel_rule_test.go", "TestEveryTestCallsParallelOrSaysWhyNot", "paralleltests"},
	{"natsversion/cmd/natsfloor/parallel_rule_test.go", "TestEveryTestCallsParallelOrSaysWhyNot", "paralleltests"},
	{"natsversion/parallel_rule_test.go", "TestEveryTestCallsParallelOrSaysWhyNot", "paralleltests"},

	// The import rule of specgraph, which go list -deps checked.
	{"internal/dispatch/specgraph/imports_test.go", "TestSpecgraphReachesNoStore", "specgraphimports"},
}

// TestEachDeletedTestHasItsAnalyzer holds that the analyzer each row of the inventory names is in
// lint.Analyzers, and that no deleted test, by its file and its name, has two rows.
func TestEachDeletedTestHasItsAnalyzer(t *testing.T) {
	t.Parallel()
	analyzers := make(map[string]bool, len(lint.Analyzers))
	for _, analyzer := range lint.Analyzers {
		analyzers[analyzer.Name] = true
	}
	type named struct{ file, test string }
	rows := make(map[named]bool, len(deletedTests))
	for _, row := range deletedTests {
		key := named{row.file, row.test}
		if rows[key] {
			t.Errorf("%s %s is named twice", row.file, row.test)
		}
		rows[key] = true
		if !analyzers[row.analyzer] {
			t.Errorf("%s %s: its rule's analyzer %s is not in lint.Analyzers", row.file, row.test, row.analyzer)
		}
	}
}

// TestEveryAnalyzerHasAViolationAndAnAllowedForm holds that each analyzer's analysistest data,
// the files under internal/lint/<name>/testdata, hold a violation it must report (a line with a
// "// want" comment) and a form the rule allows (a line with an "// allowed:" comment), so no
// analyzer is tested only on one side of its rule.
func TestEveryAnalyzerHasAViolationAndAnAllowedForm(t *testing.T) {
	t.Parallel()
	for _, analyzer := range lint.Analyzers {
		dir := filepath.Join(analyzer.Name, "testdata")
		var wants, allowed int
		err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			text, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for line := range strings.Lines(string(text)) {
				if strings.Contains(line, "// want") {
					wants++
				}
				if strings.Contains(line, "// allowed:") {
					allowed++
				}
			}
			return nil
		})
		switch {
		case err != nil:
			t.Errorf("analyzer %s: read its testdata: %v", analyzer.Name, err)
		case wants == 0:
			t.Errorf("analyzer %s: no line of %s has a // want comment", analyzer.Name, dir)
		case allowed == 0:
			t.Errorf("analyzer %s: no line of %s has an // allowed: comment", analyzer.Name, dir)
		}
	}
}
