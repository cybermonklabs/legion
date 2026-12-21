// Package messagetables holds the rule that the module's Go code reads and writes no message
// table and no column that names a message, but under the exemptions Exemptions names and in the
// readers Allowed lists. Every stored message is a comment with the same id, and the triggers of
// the migrations that made the comment side keep the message tables equal to it for a build that
// still reads them, so a Go statement that reads a message table reads what a comment already
// holds, and one that writes it writes past the comment side.
//
// The rule reads every Go string of each non-test file of the module, but those of a helper
// package of tests (a package whose name ends in test, such as storetest) and of the migrations,
// as package sqltext folds it, and refuses:
//
//   - a message table (Tables) after from, join, into, update, table, references or using, or
//     after a comma in a from list;
//   - a qualified column x.message_id or x.question_message, or messages.<column>;
//   - a bare message_id or question_message in a statement whose table after into, update, from
//     or join is one of ColumnTables;
//   - a string literal whose whole value is a message table's name, which a builder of SQL takes
//     as a table's name, but in the three shapes that name no table: the Resource of a route row,
//     the plural after its singular in a call that counts a noun, and an operand of == or !=.
//
// A route's path segment (/messages/{id}), a struct tag and a JSON key of a stored event or a
// recovery point ('message_id') name no table, and the rule matches none of them. NamesMessage is
// the rule's reading of a statement, which the tests that read the statements a server sends match
// them by too.
package messagetables

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/token"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

// Analyzer reports each Go string of a non-test file that names a message table or a column that
// names a message outside Exemptions and Allowed, and each entry of Allowed that names none.
var Analyzer = newAnalyzer(Allowed)

// newAnalyzer is the rule over allowed, the readers it lets name a message table: the module's
// own (Allowed), or a test's.
func newAnalyzer(allowed []string) *analysis.Analyzer {
	return &analysis.Analyzer{
		Name:     "messagetables",
		Doc:      "reports, in a non-test file of a package that is no helper of tests, a Go string whose SQL names a message table or a column that names a message (messagetables.Tables, messagetables.ColumnTables) outside messagetables.Exemptions and messagetables.Allowed, and an entry of messagetables.Allowed that names none",
		Requires: []*analysis.Analyzer{sqltext.Analyzer},
		Run:      func(pass *analysis.Pass) (any, error) { return nil, run(pass, allowed) },
	}
}

// Tables is every message table, each of which a stored message's comment twins.
var Tables = []string{
	"messages",
	"message_deliveries",
	"message_blocks",
	"message_block_state",
	"message_block_refs",
	"message_send_request_keys",
	"user_agent_thread_dismissed",
}

// ColumnTables is every table that holds a column naming a message beside the rows of other
// posts, whose message_id or question_message a statement on the table names bare.
var ColumnTables = []string{
	"post_body_history",
	"going_request_posts",
	"ask_rewrites",
	"outbox_role_undelivered_notes",
	"user_agent_thread_dismissed",
}

// Exemption is a place of the module that may name a message table: Holder, the function (by the
// name sqltext gives it, "Recv.Name" for a method) or package-level value, of any file of the
// package in the directory Package, within packages/envoy; with the reason.
type Exemption struct {
	Package, Holder, Reason string
}

// Exemptions is every place that may name a message table for as long as the message tables
// exist. No entry is reported for naming none: an exemption outlasts any one reader.
var Exemptions = []Exemption{
	{"internal/dispatch/docs", "CopyMovedEmbeddings", "it copies the moved posts' message-kind windows to their comments until the message tables are deleted"},
	{"internal/dispatch/asof", "shadows", "the list of the tables a past-time read shadows names each table the database holds while it holds it"},
	{"internal/dispatch/asof", "CutReadTables", "the list of the tables a past-time read reads under a predicate names each table the database holds while it holds it"},
	{"internal/lint/itemwriters", "itemRowTables", "a code rule's own list of the tables it holds writers of"},
	{"internal/lint/searchlabel", "Columns", "a code rule's own list of the tables it holds writers of"},
	{"internal/lint/messagetables", "Tables", "this rule's own list of the tables it refuses"},
	{"internal/lint/messagetables", "ColumnTables", "this rule's own list of the tables it refuses"},
}

// Allowed is every reader of a message table that the base release this one stands on holds and
// this release has not moved to comments yet, by its file within packages/envoy, ": " and the
// function that holds the statement as package sqltext names it ("Recv.Name" for a method) or,
// outside any function, the package-level value. Each is removed, or moved to comments, by the
// change that owns its reader, and the list is empty once every one is.
var Allowed = []string{
	"cmd/dispatch-seed/report.go: reportTables",
	"cmd/dispatch-seed/report.go: seedRun.distributionReadings",
	"cmd/dispatch-seed/report.go: seedRun.reportExpertPressCounts",
	"cmd/dispatch-seed/run.go: seedRun.do",
	"cmd/dispatch-seed/settle.go: owedWorkCounts",
	"cmd/dispatch-seed/settle.go: seedRun.checkNoOwedWork",
	"cmd/dispatch-seed/term_statistics.go: searchTermItemsBeforeSnapshotsSQL",
	"cmd/dispatch-seed/term_statistics.go: searchTermItemsBeforeSnapshotsTSStat",
	"cmd/dispatch-seed/write_deliveries.go: messagePayload",
	"cmd/dispatch-seed/write_items.go: seedRun.writeMessages",
	"internal/dispatch/access/items.go: BroadcastClause",
	"internal/dispatch/api/agent_interrupts.go: server.recordWithdrawals",
	"internal/dispatch/api/agents_known.go: knownSessionsStatement",
	"internal/dispatch/api/agents_known.go: server.knownSessionsOf",
	"internal/dispatch/api/ask_rewrite.go: server.awaitRewriteSideQuestion",
	"internal/dispatch/api/ask_rewrite.go: server.awaitSideAnswer",
	"internal/dispatch/api/ask_rewrite.go: server.startAskRewrite",
	"internal/dispatch/api/ask_rewrite.go: server.waitingAskRewriteQuestion",
	"internal/dispatch/api/broadcasts.go: server.broadcastSummaries",
	"internal/dispatch/api/broadcasts.go: server.loadBroadcastRecipients",
	"internal/dispatch/api/broadcasts.go: server.writeBroadcast",
	"internal/dispatch/api/delegation_policy.go: server.delegationMessageDelivery",
	"internal/dispatch/api/going.go: server.recordGoingPosts",
	"internal/dispatch/api/going_items.go: goingItemText",
	"internal/dispatch/api/going_items.go: goingItemTextQuery",
	"internal/dispatch/api/inbox_dismiss.go: checkInboxDismissAgentRoots",
	"internal/dispatch/api/inbox_dismiss.go: inboxDismissAgentByID",
	"internal/dispatch/api/inbox_dismiss.go: inboxDismissAgentThreads",
	"internal/dispatch/api/inbox_dismiss.go: inboxDismissCheckAgentRoots",
	"internal/dispatch/api/inbox_dismiss.go: inboxDismissLockAgentRoots",
	"internal/dispatch/api/inbox_dismiss.go: inboxDismissLockAgentThreads",
	"internal/dispatch/api/inbox_dismiss.go: inboxDismissMarkAgentThreads",
	"internal/dispatch/api/inbox_dismiss.go: inboxDismissPlanOf",
	"internal/dispatch/api/inbox_dismiss.go: inboxRestoreAgentThreadRows",
	"internal/dispatch/api/inbox_dismiss.go: inboxRestoreAgentThreads",
	"internal/dispatch/api/inbox_dismiss.go: inboxRestoreAgentThreadsByID",
	"internal/dispatch/api/inbox_dismiss.go: server.dismissInboxAgentThreads",
	"internal/dispatch/api/inbox_dismiss.go: server.dismissInboxThreadsIn",
	"internal/dispatch/api/inbox_read.go: inboxAgentRootsQuery",
	"internal/dispatch/api/inbox_read.go: inboxReadAgentThreads",
	"internal/dispatch/api/inbox_read.go: inboxReadMarkAgentReplies",
	"internal/dispatch/api/inbox_read.go: server.markInboxReadAgentReplies",
	"internal/dispatch/api/item_blocks.go: itemBlockRowsQueries",
	"internal/dispatch/api/message_corrections.go: server.editMessageAs",
	"internal/dispatch/api/message_corrections.go: server.lockedMessageForCorrection",
	"internal/dispatch/api/message_delivery.go: acceptByAuthor",
	"internal/dispatch/api/message_delivery.go: acceptDirect",
	"internal/dispatch/api/message_delivery.go: loadMessageDeliveryAttempt",
	"internal/dispatch/api/message_delivery.go: server.acceptDeliveryAs",
	"internal/dispatch/api/message_delivery.go: server.answerMessageDelivery",
	"internal/dispatch/api/message_delivery.go: server.insertMessageDeliveryAttempt",
	"internal/dispatch/api/message_delivery.go: server.insertSessionReply",
	"internal/dispatch/api/message_delivery.go: server.keptMessageReplier",
	"internal/dispatch/api/message_delivery.go: server.loadMessageDeliveries",
	"internal/dispatch/api/message_delivery.go: server.recordPendingMessageDelivery",
	"internal/dispatch/api/message_delivery.go: server.replyAfterAnswer",
	"internal/dispatch/api/messages.go: agentConversationRootsCTE",
	"internal/dispatch/api/messages.go: issueMessageByIDSQL",
	"internal/dispatch/api/messages.go: listIssueRootMessagesQuery",
	"internal/dispatch/api/messages.go: loadMessageReplyParent",
	"internal/dispatch/api/messages.go: messageByIDSQL",
	"internal/dispatch/api/messages.go: messageThreadCTE",
	"internal/dispatch/api/messages.go: planMessageNode",
	"internal/dispatch/api/messages.go: replyThreadTarget",
	"internal/dispatch/api/messages.go: server.createStoredMessage",
	"internal/dispatch/api/messages.go: server.issueRootMessages",
	"internal/dispatch/api/messages.go: server.listAgentMessages",
	"internal/dispatch/api/messages.go: server.loadMessage",
	"internal/dispatch/api/messages.go: server.loadMessageReplyChains",
	"internal/dispatch/api/messages.go: server.readableThreadAs",
	"internal/dispatch/api/messages.go: server.sendRequestKeys",
	"internal/dispatch/api/messages.go: threadRootDelivery",
	"internal/dispatch/api/own_dismiss.go: ownAgentReplyLockRoot",
	"internal/dispatch/api/own_dismiss.go: ownAgentReplyMarksRead",
	"internal/dispatch/api/post_history.go: messageAttemptsRead",
	"internal/dispatch/api/post_history.go: server.clearDeletedPostBody",
	"internal/dispatch/api/project_scope.go: messageProject",
	"internal/dispatch/api/related_terms.go: probeRelatedCandidates",
	"internal/dispatch/api/related_terms.go: refreshSearchTermStats",
	"internal/dispatch/api/related_terms.go: relatedProbeSQL",
	"internal/dispatch/api/related_terms.go: relatedTermsSQL",
	"internal/dispatch/api/related_terms.go: searchTermItemsSQL",
	"internal/dispatch/api/related_terms.go: searchTermItemsTSStat",
	"internal/dispatch/api/related_terms.go: searchTermQueuedItemSQL",
	"internal/dispatch/api/related_terms.go: searchTermStatsStep",
	"internal/dispatch/api/related_terms.go: server.pickRelatedTerms",
	"internal/dispatch/api/relay_message_intent.go: lockMessageAttemptTx",
	"internal/dispatch/api/relay_message_intent.go: messageIntentClaimSQL",
	"internal/dispatch/api/relay_message_intent.go: messageRelay.inspectAndClaim",
	"internal/dispatch/api/relay_message_intent.go: messageRelay.readRow",
	"internal/dispatch/api/relay_message_intent.go: messageRelay.settleRow",
	"internal/dispatch/api/relay_message_intent.go: server.newerMessageAttemptInAnotherModeStands",
	"internal/dispatch/api/relay_message_intent.go: server.prepareMessageIntentSend",
	"internal/dispatch/api/relay_message_intent.go: server.unpinStoppedMessageIntent",
	"internal/dispatch/api/replies.go: myAgentDismissedForwardCut",
	"internal/dispatch/api/replies.go: myAgentDismissedForwardQuery",
	"internal/dispatch/api/replies.go: myDismissedReachesQuery",
	"internal/dispatch/api/replies.go: myRepliesDismissedForwardQuery",
	"internal/dispatch/api/replies.go: myRepliesDismissedFromQuery",
	"internal/dispatch/api/replies.go: myRepliesDismissedPageQuery",
	"internal/dispatch/api/replies.go: myRepliesInboxPageQuery",
	"internal/dispatch/api/replies.go: myRepliesPageQuery",
	"internal/dispatch/api/replies.go: myRepliesPageRest",
	"internal/dispatch/api/replies.go: myRepliesQueries",
	"internal/dispatch/api/replies_agent.go: agentThreadCTE",
	"internal/dispatch/api/replies_agent.go: myAgentCountedInboxRowsQuery",
	"internal/dispatch/api/replies_agent.go: myAgentCountedRowsQuery",
	"internal/dispatch/api/replies_agent.go: myAgentCountedRowsSelect",
	"internal/dispatch/api/replies_agent.go: myAgentDismissedCursor",
	"internal/dispatch/api/replies_agent.go: myAgentDismissedFrom",
	"internal/dispatch/api/replies_agent.go: myAgentDismissedFromQuery",
	"internal/dispatch/api/replies_agent.go: myAgentDismissedPage",
	"internal/dispatch/api/replies_agent.go: myAgentDismissedPageCut",
	"internal/dispatch/api/replies_agent.go: myAgentDismissedRootSet",
	"internal/dispatch/api/replies_agent.go: myAgentDismissedRoots",
	"internal/dispatch/api/replies_agent.go: myAgentDismissedRootsHead",
	"internal/dispatch/api/replies_agent.go: myAgentDismissedRowsQuery",
	"internal/dispatch/api/replies_agent.go: myAgentInboxRoots",
	"internal/dispatch/api/replies_agent.go: myAgentInboxRowsQuery",
	"internal/dispatch/api/replies_agent.go: myAgentPageQuery",
	"internal/dispatch/api/replies_agent.go: myAgentRootFilter",
	"internal/dispatch/api/replies_agent.go: myAgentRootIsOneOff",
	"internal/dispatch/api/replies_agent.go: myAgentRootsWithFacts",
	"internal/dispatch/api/replies_agent.go: myAgentRowFacts",
	"internal/dispatch/api/replies_agent.go: myAgentRowsQuery",
	"internal/dispatch/api/replies_agent.go: myAgentRowsSelect",
	"internal/dispatch/api/replies_agent.go: myAgentUnreadRoots",
	"internal/dispatch/api/reply_blocks.go: queueReplyParentMessageLock",
	"internal/dispatch/api/request_keys.go: answerEndedQuery",
	"internal/dispatch/api/request_keys.go: server.answerEndedByDelete",
	"internal/dispatch/api/search.go: buildSearchKeywordLegs",
	"internal/dispatch/api/search.go: buildSearchMeaningBody",
	"internal/dispatch/api/search.go: searchMeaningArms",
	"internal/dispatch/api/search.go: searchPageAndTailReading",
	"internal/dispatch/api/search.go: searchPageAndTailSQL",
	"internal/dispatch/api/search.go: searchPresentTexts",
	"internal/dispatch/api/search.go: searchQueryBody",
	"internal/dispatch/api/search.go: server.stampSearchPostMarks",
	"internal/dispatch/api/search_as_of.go: searchAsOfBoundedPosts",
	"internal/dispatch/api/search_as_of.go: searchAsOfMeaningBody",
	"internal/dispatch/api/search_as_of.go: searchAsOfPostArms",
	"internal/dispatch/api/search_as_of.go: searchAsOfPosts",
	"internal/dispatch/api/search_as_of.go: searchAsOfVersions",
	"internal/dispatch/api/search_ask.go: attachItemAuthors",
	"internal/dispatch/api/search_bm25.go: searchBM25Legs",
	"internal/dispatch/api/search_bm25.go: searchBM25OwnerFilter",
	"internal/dispatch/api/state.go: pruneAgentReplies",
	"internal/dispatch/api/state.go: server.loadUserAgentStates",
	"internal/dispatch/api/state.go: server.writeUserAgentStateIn",
	"internal/dispatch/api/state.go: userAgentStatesQuery",
	"internal/dispatch/api/suggestion_outcomes.go: suggestionActedOnByCitation",
	"internal/dispatch/api/suggestion_outcomes.go: suggestionRules",
	"internal/dispatch/api/system_message.go: server.systemMessagePosted",
	"internal/dispatch/api/thread_logins.go: directThreadLogins",
	"internal/dispatch/api/thread_logins.go: messageThreadRoot",
	"internal/dispatch/api/thread_pages.go: messageThreadPageQuery",
	"internal/dispatch/api/thread_pages.go: server.readMessageThreadPage",
	"internal/dispatch/api/unread_replies.go: unreadDirectRepliesCTE",
	"internal/dispatch/api/v2_logs.go: server.dismissedAfterWritten",
	"internal/dispatch/api/v2_me.go: lockMarkThreads",
	"internal/dispatch/api/v2_me.go: messageMarksQuery",
	"internal/dispatch/api/v2_me.go: server.marksOf",
	"internal/dispatch/api/v2_me.go: server.requireThreadV2",
	"internal/dispatch/api/v2_threads.go: server.deliveryAttemptV2",
	"internal/dispatch/api/v2_threads.go: server.listAgentMessagesV2",
	"internal/dispatch/api/v2_threads.go: server.requireMessageV2",
	"internal/dispatch/api/write_recipients.go: server.addHumanWriteRecipients",
	"internal/dispatch/api/write_recipients.go: server.addRecordedWriteRecipients",
	"internal/dispatch/asof/shadows_posts.go: messageDeliveriesShadow",
	"internal/dispatch/asof/shadows_posts.go: messagesShadow",
	"internal/dispatch/docs/block_index.go: Service.ReconcileBlockIndex",
	"internal/dispatch/graphcensus/backfill_roles.go: readRoleRows",
	"internal/dispatch/graphcensus/census_authors.go: addressedRoles",
	"internal/dispatch/graphcensus/census_authors.go: recordedSessions",
	"internal/dispatch/graphcensus/census_authors.go: roleNames",
	"internal/dispatch/graphcensus/census_projections.go: projections",
	"internal/dispatch/graphcensus/moves.go: danglingCitations",
	"internal/dispatch/graphcensus/moves.go: danglingRead",
	"internal/dispatch/graphcensus/object_pass_owed.go: EventsOweObjectPass",
	"internal/dispatch/graphcensus/object_pass_owed.go: eventsOweObjectPass",
	"internal/dispatch/graphcensus/projects.go: scopedRows",
	"internal/dispatch/graphcensus/projects.go: scopedRowsSQL",
	"internal/dispatch/graphcensus/projects_backfill.go: objectKinds",
	"internal/dispatch/graphcensus/sizing_kinds.go: readStoreKinds",
	"internal/dispatch/graphcensus/sizing_kinds.go: sizingWritesWith",
	"internal/dispatch/graphcensus/sizing_kinds.go: storeKinds",
	"internal/dispatch/graphstore/interaction.go: RunWithdrawnSQL",
	"internal/dispatch/model/model.go: OwedMessageAttemptSQL",
	"internal/dispatch/outbox/intents.go: Outbox.nextIntentPass",
	"internal/dispatch/outbox/intents_adoption.go: Outbox.adoptAttempt",
	"internal/dispatch/outbox/intents_adoption.go: Outbox.readOwedAttempts",
	"internal/dispatch/outbox/intents_adoption.go: nextAdoptableAttemptSQL",
	"internal/dispatch/outbox/intents_claims.go: Outbox.renewPendingIntentClaims",
	"internal/dispatch/outbox/lookups.go: loadMessageAuthors",
	"internal/dispatch/outbox/role_expiry_notices.go: keptMessageAttempts",
	"internal/dispatch/outbox/role_undelivered_notes.go: markUndeliveredWindowPosted",
	"internal/dispatch/refs/backlink_counts.go: backlinkArms",
	"internal/dispatch/refs/graph.go: loadMessageNodes",
	"internal/dispatch/refs/item_block_nodes.go: CurrentItemBlockText",
	"internal/dispatch/refs/item_block_nodes.go: loadMessageBlockNodes",
	"internal/dispatch/refs/item_blocks.go: ItemIndexing.queueBlocks",
	"internal/dispatch/refs/item_blocks.go: ItemKind.tables",
	"internal/dispatch/refs/item_blocks.go: OwedItemBlocks",
	"internal/dispatch/refs/prefix.go: messagePrefixCandidates",
	"internal/dispatch/refs/rebuild.go: RebuildAll",
	"internal/dispatch/refs/rebuild.go: goneSourceOwed",
	"internal/dispatch/refs/rebuild.go: sourceOwner",
	"internal/dispatch/refs/rebuild.go: sourceRead",
	"internal/dispatch/refs/rebuild.go: sweepOrphans",
	"internal/dispatch/refs/reply_blocks.go: PlanItemIfOwed",
	"internal/dispatch/refs/scope.go: ScopeSources",
	"internal/dispatch/refs/scope.go: scopeOf",
	"internal/dispatch/refs/scope.go: scopeSourcesQuery",
	"internal/dispatch/refs/target_prefixes.go: messageShortIDCandidates",
	"internal/dispatch/refs/target_texts.go: messageBlockTexts",
	"internal/dispatch/reviewer/record.go: messageThread",
	"internal/dispatch/reviewer/record.go: writerTexts",
	"internal/dispatch/sessionanswers/sessionanswers.go: currentQuery",
	"internal/dispatch/sessionanswers/sessionanswers.go: directCommandThread",
	"internal/dispatch/sessionanswers/sessionanswers.go: itemRows",
	"internal/dispatch/sessionanswers/sessionanswers.go: itemSources",
	"internal/dispatch/sessionanswers/sessionanswers.go: queryAtCut",
	"internal/dispatch/store/search_items.go: searchItemSources",
	"internal/dispatch/store/text_versions.go: TextVersions.SQL",
	"internal/dispatch/texttreefill/texttreefill.go: treeSources",
	"internal/dispatch/textversions/bodies.go: postBodyReads",
	"internal/dispatch/textversions/fill.go: eventsCandidatesSQL",
	"internal/dispatch/textversions/fill.go: filler.readEvents",
	"internal/dispatch/textversions/fill.go: readEventsQuery",
	"internal/dispatch/textversions/fill.go: rereadEventsQuery",
	"internal/dispatch/textversions/reread.go: filler.rereadBatch",
}

// tablesPattern is the alternation of a list of tables as a statement names one (sqltext's
// TablePattern), the table its first group.
func tablesPattern(tables []string) string {
	patterns := make([]string, len(tables))
	for index, table := range tables {
		patterns[index] = sqltext.TablePattern(table)
	}
	return `(` + strings.Join(patterns, "|") + `)`
}

// The words of each pattern are apart by \s or \s?, which on a folded statement, whose whitespace
// is one space, read that space.
var (
	// tableAfterKeyword is a message table after a keyword that names a table.
	tableAfterKeyword = regexp.MustCompile(`\b(?:from|join|into|update|table|references|using)\s(?:only\s)?` + tablesPattern(Tables))
	// tableInFromList is a message table after a comma of a from list: each entry before it a name,
	// qualified or not, with or without an alias.
	tableInFromList = regexp.MustCompile(`\bfrom\s(?:"?\w+"?(?:\."?\w+"?)?(?:\s(?:as\s)?\w+)?\s?,\s?)+` + tablesPattern(Tables))
	// qualifiedColumn is a column that names a message, qualified by its table or an alias.
	qualifiedColumn = regexp.MustCompile(`\b\w+\.(?:message_id|question_message)\b`)
	// messagesColumn is a column of the messages table qualified by its name, not a word of a
	// path or a dotted name, such as api/messages.go.
	messagesColumn = regexp.MustCompile(`(?:^|[^\w/.])"?messages"?\.\w+`)
	// columnTable is a table of ColumnTables after a keyword that names the table a statement
	// writes or reads.
	columnTable = regexp.MustCompile(`\b(?:into|update|from|join)\s(?:only\s)?` + tablesPattern(ColumnTables))
	// bareColumn is a column that names a message neither qualified nor quoted as a JSON key.
	bareColumn = regexp.MustCompile(`(?:^|[^\w'".])(message_id|question_message)(?:$|[^\w'"])`)
)

// NamesMessage is the first place where statement, lower-cased with its whitespace collapsed,
// names a message table or a column that names a message, and false where it names none.
func NamesMessage(statement string) (string, bool) {
	for _, pattern := range []*regexp.Regexp{tableAfterKeyword, tableInFromList, qualifiedColumn, messagesColumn} {
		if match := pattern.FindString(statement); match != "" {
			return strings.TrimSpace(match), true
		}
	}
	if columnTable.MatchString(statement) {
		if match := bareColumn.FindStringSubmatch(statement); match != nil {
			return match[1], true
		}
	}
	return "", false
}

// readComments is what a refused statement does instead.
const readComments = "every stored message is a comment with the same id, which the migrations' triggers keep the message tables equal to: " +
	"read and write the comment side, or, for a reader of the base release that its own change has not moved yet, name it in messagetables.Allowed"

func run(pass *analysis.Pass, allowed []string) error {
	if !report.InModule(pass.Pkg.Path()) || strings.HasSuffix(pass.Pkg.Name(), "test") {
		return nil
	}
	folded := pass.ResultOf[sqltext.Analyzer].(*sqltext.Result)
	seen := map[string]bool{}
	files := map[string]*ast.File{}
	directory := ""
	for _, file := range folded.Files {
		if file.Test {
			continue
		}
		site, ok := report.SiteOf(pass, file.Syntax.Package)
		if !ok || strings.HasPrefix(site.Path, "internal/dispatch/store/migrations/") {
			continue
		}
		files[site.Path] = file.Syntax
		directory = path.Dir(site.Path)
		judge := func(pos token.Pos, holder, format string, args ...any) {
			if exempt(directory, holder) {
				return
			}
			where := holderPlace(site.Path, holder)
			if slices.Contains(allowed, where) {
				seen[where] = true
				return
			}
			report.Reportf(pass, pos, "%s %s. %s", where, fmt.Sprintf(format, args...), readComments)
		}
		named := namesNoTable(file.Syntax)
		for _, statement := range file.Statements() {
			if declares(pass, statement.Expr) {
				continue
			}
			if match, ok := NamesMessage(statement.Text); ok {
				judge(statement.Expr.Pos(), cmp.Or(statement.Function, statement.Value), "names a message table or a column that names a message, %q, in %q", match, statement.Text)
			}
		}
		ast.Inspect(file.Syntax, func(node ast.Node) bool {
			literal, ok := node.(*ast.BasicLit)
			if !ok || literal.Kind != token.STRING || named[literal] {
				return true
			}
			if value, err := strconv.Unquote(literal.Value); err == nil && slices.Contains(Tables, value) {
				judge(literal.Pos(), holderOf(file.Syntax, literal.Pos()), "names the message table %q as a string, which a builder of SQL takes as a table's name", value)
			}
			return true
		})
	}
	if directory == "" {
		return nil
	}
	for _, where := range allowed {
		file, holder, _ := strings.Cut(where, ": ")
		if path.Dir(file) != directory || seen[where] {
			continue
		}
		function := holder
		if dot := strings.LastIndex(holder, "."); dot >= 0 {
			function = holder[dot+1:]
		}
		report.Absence(pass, astread.DeclarationOf(files[file], function),
			"%s is an entry of messagetables.Allowed, and the rule no longer sees it name a message table or a column that names a message: take it off the list", where)
	}
	return nil
}

// holderPlace is the entry of Allowed that names holder in the file at path: "<path>: <holder>",
// or the path alone for a string outside any function and value.
func holderPlace(path, holder string) string {
	if holder == "" {
		return path
	}
	return path + ": " + holder
}

// exempt is whether an exemption covers holder in the package in directory.
func exempt(directory, holder string) bool {
	return slices.ContainsFunc(Exemptions, func(exemption Exemption) bool {
		return exemption.Package == directory && exemption.Holder == holder
	})
}

// declares is whether expression is the name a package-level declaration declares, which the
// fold reads as its value's text: the value is judged where it is written, once.
func declares(pass *analysis.Pass, expression ast.Expr) bool {
	name, ok := expression.(*ast.Ident)
	return ok && pass.TypesInfo.Defs[name] != nil
}

// namesNoTable is each string literal of file whose whole value would name a message table and
// that names none: a struct tag, an import path, the Resource of a route row, the plural after its
// singular in a call that counts a noun (a count that is no string, then the singular, then the
// plural, as quantity(n, "message", "messages")), and an operand of == or !=.
func namesNoTable(file *ast.File) map[*ast.BasicLit]bool {
	named := map[*ast.BasicLit]bool{}
	literal := func(expression ast.Expr) (*ast.BasicLit, string) {
		basic, ok := expression.(*ast.BasicLit)
		if !ok || basic.Kind != token.STRING {
			return nil, ""
		}
		value, err := strconv.Unquote(basic.Value)
		if err != nil {
			return nil, ""
		}
		return basic, value
	}
	ast.Inspect(file, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.Field:
			if node.Tag != nil {
				named[node.Tag] = true
			}
		case *ast.ImportSpec:
			named[node.Path] = true
		case *ast.KeyValueExpr:
			if key, ok := node.Key.(*ast.Ident); ok && key.Name == "Resource" {
				if basic, _ := literal(node.Value); basic != nil {
					named[basic] = true
				}
			}
		case *ast.CallExpr:
			for index := 2; index < len(node.Args); index++ {
				count, _ := literal(node.Args[index-2])
				_, singular := literal(node.Args[index-1])
				plural, value := literal(node.Args[index])
				if count == nil && plural != nil && singular != "" && value == singular+"s" {
					named[plural] = true
				}
			}
		case *ast.BinaryExpr:
			if node.Op == token.EQL || node.Op == token.NEQ {
				for _, operand := range []ast.Expr{node.X, node.Y} {
					if basic, _ := literal(operand); basic != nil {
						named[basic] = true
					}
				}
			}
		}
		return true
	})
	return named
}

// holderOf is the function or package-level value of file that holds pos, as package sqltext
// names a statement's: "F" or "Recv.Name" for a function, the name of a value, the names of a
// declaration of several comma-joined where its values are not one per name, and none elsewhere.
func holderOf(file *ast.File, pos token.Pos) string {
	for _, declared := range file.Decls {
		if pos < declared.Pos() || pos >= declared.End() {
			continue
		}
		switch declared := declared.(type) {
		case *ast.FuncDecl:
			return astread.FuncName(declared)
		case *ast.GenDecl:
			for _, spec := range declared.Specs {
				values, ok := spec.(*ast.ValueSpec)
				if !ok || pos < spec.Pos() || pos >= spec.End() {
					continue
				}
				names := make([]string, len(values.Names))
				for index, name := range values.Names {
					names[index] = name.Name
				}
				if len(values.Values) == len(values.Names) {
					for index, value := range values.Values {
						if pos >= value.Pos() && pos < value.End() {
							return names[index]
						}
					}
				}
				return strings.Join(names, ", ")
			}
		}
	}
	return ""
}
