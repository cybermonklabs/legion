// Package inboxsql holds the SQL fragments the Inbox's one read (package inbox) and the older reads
// of package api share: which asks wait on a person, which threads are a person's and which agent
// conversations hold a reply for them. Both read through these fragments, so the two cannot drift.
package inboxsql

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// AskRowColumns are docs.AskColumns plus the documents a block ask, a quoted anchor or an
// approval request names; every ask read carries whichever document applies. Queries selecting
// them read from AskRowFrom.
const AskRowColumns = docs.AskColumns + `, ba.id::text, ba.slug, ba.is_primary,
	aa.project_key, aa.slug, aa.name, aa.is_primary,
	pa.project_key, pa.slug, pa.name, pa.is_primary`

// AskRowFrom is a var, not a const, because its anchor join is built from store.CastableUUID: a
// stored anchor resolves to the document its artifact_id casts to, whatever the spelling, and one
// whose artifact_id casts to no uuid resolves to no document instead of failing the read with
// SQLSTATE 22P02.
var AskRowFrom = `from asks a
	left join artifacts ba on ba.id = a.block_artifact_id
	left join artifacts aa on aa.id = ` + store.CastableUUID(`a.anchor->>'artifact_id'`) + `
	left join artifacts pa on pa.id = (a.approval->>'artifact_id')::uuid`

// NewestReply selects the newest comment in the thread of the ask aliased a: the one that
// committed last, since a comment's created_at is when its insert ran (migration 0065) and every
// comment insert first takes the owner's lock. LastReplyJoin reads it for every ask read, and a
// hand-back records its id, so both agree on which reply is newest.
const NewestReply = `select c.id, c.author, c.created_at, c.turn from comments c
			where c.ask_id = a.id
			order by c.created_at desc, c.id desc
			limit 1`

// LastReplyJoin attaches the newest comment in the ask's thread as lr; the ask must be
// aliased a. AskReadFrom and listOpenAsks both read the reply through it.
const LastReplyJoin = `
		left join lateral (` + NewestReply + `) lr on true`

// ApprovalMoved says the ask aliased a is an approval request a version moved past the version its
// agent last handed to the human. A request that names two documents is moved when either of them
// is: each document of approval.documents carries its own version and requested_version, and the
// first of them is the pair approval.version and approval.requested_version repeat.
// WaitingOnExpression and describeAsk, which reads it for a reply's
// waiting_on (commentThreadTarget.waitingOnAfter), share it.
//
// An approval with no documents is a request as a build before requests held their documents
// wrote it (migration 20261102110100 filled them in each row with no event). Its one pair is
// approval.version and approval.requested_version, and it is moved when the second is below the
// first, as that build read it. Every stored row holds its documents (asks_approval_kind_check),
// so only a read at a cut meets such an approval, in the payload of an older event (the asks
// shadow), and every present read reads the documents alone: the case tests the key first, so a
// present read runs one path query for each row. A pair with no requested_version is from before
// migration 0064, which set it to the version the request named, so that request is not moved.
const ApprovalMoved = `(a.kind = 'approval'
		and case when a.approval ? 'documents'
			then jsonb_path_exists(a.approval, '$.documents[*] ? (@.requested_version < @.version)')
			else jsonb_path_exists(a.approval, '$ ? (@.requested_version < @.version)') end)`

// WaitingOnExpression is the one turn rule every open-ask read, the Inbox order, a document's
// awaiting approval and the approval route's hand-back decision share; a reply's own waiting_on
// applies it to the reply it just inserted (commentThreadTarget.waitingOnAfter). A moved approval
// request waits on its agent until that agent hands its current version back. A hand-back records
// the reply that was newest when it ran (handed_back_reply_id), so the request waits on the human
// until a newer reply's turn decides it. Every other ask follows its newest reply's turn.
const WaitingOnExpression = `case
	when ` + ApprovalMoved + `
	then 'agent'
	when a.kind = 'approval' and lr.id = a.handed_back_reply_id
	then 'human'
	else coalesce(lr.turn, 'human')
end`

// AskedOfPersonExpression is the one rule for which person a question reaches, resolved as the
// question is read, in three steps: its explicit recipient, the assignee of its issue when no
// recipient is named, and the default assignee of the question's project when the issue holds
// nobody or there is no issue, as for a question on a project document. Every
// project names a default and the column refuses nothing
// (store/migrations/20261111210103_projects_default_assignee_not_null.up.sql), so every question
// reaches a person.
//
// The expression requires the ask as a, its issue as i and its project as p. Build those joins
// from AskedOfPersonJoins: an issue-owned ask has no document row and a document-owned ask has no
// issue row, so the project must be reached through coalesce(i.project_key, ar.project_key).
// A missing join fails only at run time.
//
// It compares with = rather than wrapping either column in lower(btrim(...)): asks.asked_of,
// issues.assignee and projects.default_assignee all hold what model.CanonicalLogin returns, so
// the sides match as they are stored. The expression spans three tables, so no index on
// issues.assignee (store/migrations/0034_issue_assignee.up.sql:6) serves a filter on it.
const AskedOfPersonExpression = `coalesce(a.asked_of, i.assignee, p.default_assignee)`

// OwnerProjectJoin attaches the projects row as p for a row already joined to its issue as i and
// its document as ar. Both AskedOfPersonJoins and projectOfComment (api/project_scope.go) append
// it so the join has one spelling across the module.
const OwnerProjectJoin = `
	left join projects p on p.key = coalesce(i.project_key, ar.project_key)`

// AskOwnerProject is the project of the ask's joined issue i or its artifact ar: OwnerProjectJoin's
// key, cut from the join rather than spelled again, so the join keeps its one spelling.
var AskOwnerProject = ownerProjectKey()

func ownerProjectKey() string {
	const joined = "left join projects p on p.key = "
	projectKey, found := strings.CutPrefix(strings.TrimSpace(OwnerProjectJoin), joined)
	if !found {
		panic(fmt.Sprintf("inboxsql: OwnerProjectJoin %q no longer starts %q", OwnerProjectJoin, joined))
	}
	return projectKey
}

var askOwnerProjectByLookup = replacedOnce(AskOwnerProject, "ar.project_key",
	"(select ar.project_key from artifacts ar where ar.id = a.artifact_id)")

// AskedOfPersonJoins keeps the aliases required by AskedOfPersonExpression in one SQL fragment.
//
// Each is an outer join: an issue-owned ask has no document row and a document-owned ask has no
// issue row. The asks_one_owner constraint guarantees exactly one owner, so coalesce reaches the
// project either way. The leading newline lets callers append the fragment to `from <table> a`.
const AskedOfPersonJoins = `
	left join issues i on i.key = a.issue_key
	left join artifacts ar on ar.id = a.artifact_id` + OwnerProjectJoin

// AskedOfPersonLookup is AskedOfPersonExpression for a read that joins the ask's issue as i and
// neither its document nor its project: the same three steps, where the project's default, reached
// through OwnerProjectJoin's key with the document's project looked up rather than joined, is read
// only for an ask whose recipient and issue name nobody, since coalesce stops at the first person
// it reaches. projects.key and artifacts.id are keys, so each lookup reads one row or none, as
// AskedOfPersonJoins' outer joins do. It is written from AskedOfPersonExpression and
// OwnerProjectJoin, not spelled again, so the rule keeps its one spelling
// (TestOneExpressionDecidesWhoWaitsInOneSpelling). The Inbox number's count of waiting asks
// (package inbox) reads it, so the asks that name their person spend no join on a document or a
// project.
var AskedOfPersonLookup = askedOfPersonLookup()

func askedOfPersonLookup() string {
	return replacedOnce(AskedOfPersonExpression, "p.default_assignee",
		"(select p.default_assignee from projects p where p.key = "+askOwnerProjectByLookup+")")
}

// replacedOnce is text with its one old replaced by replacement. A fragment it is built from that no
// longer holds old exactly once is a change this package must answer, so it panics as the package
// loads, naming both, rather than build a read that names an alias nobody joined.
func replacedOnce(text, old, replacement string) string {
	if count := strings.Count(text, old); count != 1 {
		panic(fmt.Sprintf("inboxsql: %q holds %q %d times, want once", text, old, count))
	}
	return strings.Replace(text, old, replacement, 1)
}

// AskPlaceCase is a case over where the ask aliased a lives, read from its issue i and its file ar:
// onIssue for an ask on an issue, onConversation for an ask on a file an agent's conversation holds
// (ar.session_id), which is on no issue and in no project, and onDocument for an ask on a project
// document. AskItemRefExpression and the owner of each ask GET /api/v1/asks/open lists are written
// from it, so both meet an ask in the same three places.
func AskPlaceCase(onIssue, onConversation, onDocument string) string {
	return `case
	when i.key is not null then ` + onIssue + `
	when ar.session_id is not null then ` + onConversation + `
	else ` + onDocument + `
end`
}

// AskItemRefExpression is the SPA item route of the ask aliased a, whose issue is aliased i and
// whose file is aliased ar: an issue ask's `/issues/<key>/asks/<id>`, which lands an anchored ask
// on its document and an unanchored one on its Conversation turn (the bare issue page reads no
// `?ask=`), or a document ask's `?ask=` link. It is null for an ask on a file an agent's
// conversation holds. That ask's link is the conversation's live view (model.AgentLiveHref), whose
// session id is escaped in Go, not in SQL: a read that can meet such an ask selects
// AskItemRefColumns and names the ask with AskItemRef. The Replies read takes the expression
// alone, since every user_threads row has a project and so none is such an ask.
var AskItemRefExpression = AskPlaceCase(
	`'/issues/' || i.key || '/asks/' || a.id::text`,
	`null`,
	`'/projects/' || ar.project_key || '/documents/' || ar.slug || '?ask=' || a.id::text`,
)

// AskItemRefColumns are AskItemRefExpression as ref and the session whose conversation holds the
// ask's file as ref_session, the two values AskItemRef reads. listOpenAsks and listMyAnswers select
// them.
var AskItemRefColumns = AskItemRefExpression + ` as ref, ar.session_id as ref_session`

// AskItemRef is the link of an ask from its AskItemRefColumns: the route, else the live view of the
// conversation that holds the ask's file.
func AskItemRef(route, session *string) string {
	switch {
	case route != nil:
		return *route
	case session != nil:
		return model.AgentLiveHref(*session)
	default:
		return ""
	}
}

// AskReadColumns are AskRowColumns plus the newest comment in the ask's thread. WaitingOn derives
// from that reply with the moved and newly handed-back approval-request overrides in
// WaitingOnExpression, aliased waiting_on so a query ordering by it (the Inbox) names the column
// rather than evaluating the rule a second time; LastReply still names the newest comment.
// WaitingOnPerson is AskedOfPersonExpression, the person that turn waits on, aliased
// waiting_on_person for the same reason; every project names a default assignee, so it is null
// only for a question whose project row the read could not reach. node_answer is the ask's
// answer state as its node holds it (asks.NodeAnswerColumn), which scanAskRead lays over the row's:
// every read of an answer reads the node (R3). Queries selecting them read from AskReadFrom.
// Event payloads are built from AskRowColumns instead: they carry none of the three. So is the
// read a transition decides on under its owner's lock (readAskForTransition), whose state is the
// row's, as the one writer of an answer state checks the state it moves from against the row
// (asks.Settle, Change.From).
var AskReadColumns = AskRowColumns + `, lr.author, lr.created_at, ` + WaitingOnExpression +
	` as waiting_on, ` + AskedOfPersonExpression + ` as waiting_on_person, ` + asks.NodeAnswerColumn("a") + ` as node_answer`

// AskOpenOf checks both the row and node state. The row predicate (AskRowOpenOf) uses the
// asks_open partial index to select candidates; the node state decides whether the ask is open.
// During a rolling release, an older process can answer an ask on its row before catch-up updates
// the node, so the row predicate must also exclude answered asks.
func AskOpenOf(ask string) string {
	return AskRowOpenOf(ask) + ` and ` + asks.NodeStateOf(ask) + ` = '` + asks.StateOpen + `'`
}

// AskRowOpenOf is AskOpenOf's row predicate alone: the ask's own row says it is open, which the
// asks_open partial index holds. A read that narrows the open asks by a cheaper test first reads
// it to pick its candidates and then AskOpenOf in full on the rows it kept (package inbox's
// count of the reader's waiting asks), since the node state costs a probe of graph_tuples per ask.
func AskRowOpenOf(ask string) string {
	return ask + `.state = '` + asks.StateOpen + `'`
}

// AskReadFrom is AskRowFrom with the three joins AskedOfPersonExpression reads beside the ask
// (AskedOfPersonJoins) and the ask's newest reply. A query over it that wants the issue's or
// the document's own columns reads them from those joins rather than joining either table
// again, as the Inbox read does.
var AskReadFrom = AskRowFrom + AskedOfPersonJoins + LastReplyJoin

// InboxIssueOpen is the issue test of the Inbox's filter: the ask aliased a has no issue i, or an
// open one. A close withdraws its issue's open asks, so an open ask on a closed issue is one an
// older release left during a roll, and the Inbox does not list it.
const InboxIssueOpen = `(i.key is null or i.closed_at is null)`

// InboxOpenAsk is the part of the Inbox's filter (InboxListedAsks) that reads only the ask aliased
// a and its issue i: an open ask, as its row and its node both say (AskOpenOf), on an open issue
// where it has one (InboxIssueOpen). The recipients of a write (api/write_recipients.go) read it,
// and the Inbox number's count of the reader's waiting asks (package inbox) reads its two parts in
// two steps, so a condition added to either changes the list, the number and the recipients alike.
var InboxOpenAsk = AskOpenOf("a") + `
		  and ` + InboxIssueOpen

// InboxListedAsks is the filter of the asks the Inbox lists, over the ask aliased a, its issue i and
// its own document ar (the joins of AskReadFrom): an open ask on an open issue (InboxOpenAsk), of
// the project project names, or of any where project is empty, which the viewer bound at viewer
// sees (InboxAskVisible). listInbox reads it twice, as its own filter and as the filter of
// `subjects`, the issues its priority walk climbs from, so the walk climbs from the issue of every
// ask the read can list: a change of which asks the Inbox lists moves the walk with it, and no
// listed ask reads a resolved priority of null for want of a climb. The count reads take it as the
// filter of their one statement (inboxCountRowsStatement, api/inbox_counts.go), so they count the
// asks this read lists, and GET /api/v2/me/inbox's ask half takes it with no project.
func InboxListedAsks(project, viewer string) string {
	return InboxOpenAsk + `
		  and (` + project + ` = '' or ` + AskOwnerProject + ` = ` + project + `)
		  and ` + InboxAskVisible(viewer)
}

// InboxAskVisible checks the ask's joined project or conversation file.
func InboxAskVisible(viewer string) string {
	return access.ConversationFilePostClause(AskOwnerProject, "ar.session_id", viewer)
}

// InboxAskVisibleByLookup applies the same rule without joining the artifact when counting.
func InboxAskVisibleByLookup(viewer string) string {
	return access.ConversationFilePostClause(askOwnerProjectByLookup,
		"(select ar.session_id from artifacts ar where ar.id = a.artifact_id)", viewer,
	)
}

// ThreadVisible limits a stored thread to projects the viewer can read. Use the project of the
// thread itself for reads and for read or dismissal selectors.
func ThreadVisible(project, viewer string) string {
	return access.ProjectClause(project, viewer)
}

// AskThreadTypeOf is the type an ask's thread row carries (displaymodel.MyReplyRow.AskType) for the ask
// aliased alias, by the rule the Inbox types the ask's own row with (rowType and isDecisionAsk in
// the web app's features/inbox): a decision is an ask written as a document's ask block, which
// names its block and that block's document; else an approval request is an approval; else it is
// a question. The two write routes over these rows narrow by the same expression
// (inboxReplyMatchQuery, api/inbox_read.go), so a narrowing to one type takes the rows the list
// draws as that type.
func AskThreadTypeOf(alias string) string {
	return `case when ` + alias + `.block_id is not null and ` + alias + `.block_artifact_id is not null then 'decision'
		when ` + alias + `.kind = 'approval' then 'approval' else 'question' end`
}
