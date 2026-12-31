package asof

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/platform/absent"
)

// AbsentField is absent.Field, which a route's policy names without importing asof.
//
// Each route of kind answers states its list on its own declaration (the AbsentFields of package
// api's routeDecl, or of its routeRow for a /api/v2 row with a read class of its own), from the
// builders and the reasons below. The lists hold the plan's list
// "Absent fields, by route", and beside it the members that the list does not name for a field
// the records at the cut do not give (decision 5): the delivery mode and the session of a
// delivery attempt and the text of the block that a reply names (CommentFields, MessageFields),
// whether the mark of a comment's anchor was gone (CommentFields), the block id of an anchor that
// the backfill of anchor blocks wrote with no event (CommentFields, AskFields), the wording of an
// ask that a restore changed with no event, in each answer that gives it (an ask's,
// AskWordingFields; the question of the ask of an agent's answer, and its tree in an answer with
// display trees; the snippet of an ask hit,
// SearchFields), the route's status reason of an ask's reach (RouteReachFields), each reply of an
// ask's thread (CommentFields), the documents of an approval request in the inbox (AskFields), the
// content hash of a document's latest review and its source where the fill at boot pinned the
// review with no event (DocumentFields), the place of an anchored block, and of the blocks that
// the text route gives, the anchored counts and the ids of a table's rows and cells, which the
// block routes leave out too (BlockFields), whether a result counts where that depends on the
// current deploy or workflow (not_counted, ReasonResultQualification), the repository that a
// check's issue resolved to (ReasonCheckRepository), and the rewrite of each ask
// (AskFields, ReasonRewrite). The list's snippet tree of a search result is in a search route's
// list for an ask hit alone (SearchFields); the comment beside that list says why. A route
// that the plan lists with no field states an empty list. A past-time answer names a member in
// the Dispatch-As-Of-Absent header only when it leaves that member out, and it names only members
// its route's list holds (WriteHeaders, which tests check with ValidAbsent).
//
// The members beside the plan's list include /pull_request for an issue read.
// pull_request_heads keeps only the present state of each pull request (ReasonPullRequest).
//
//go:fix inline
type AbsentField = absent.Field

const (
	ReasonLiveness   = "This field shows liveness now. The route roster and the Envoy listener keep no past state."
	ReasonGraph      = "This field comes from the reference graph now. The graph keeps no history."
	ReasonComponents = "This field comes from the present component model. The model keeps no history."
	ReasonNoEvent    = "No event records this field."
	// ReasonPullRequest applies to the pull request attributed to an issue.
	ReasonPullRequest   = "pull_request_heads keeps only the present state of each pull request, so no record gives the pull request attributed to the issue at the cut."
	reasonDeliveryState = "No receipt event or reply event gives the time of the state of this delivery attempt."
	// ReasonSessionPublication leaves out both items and total when the window contains a
	// matching human-authored event whose published_destinations name the session's topic
	// but whose published_at is unset or later than the cut. The outbox dates settlement,
	// not publication to each topic (sessionanswers.ErrPublicationAtCutUnknown).
	ReasonSessionPublication = "An event in the window names the session's topic, but the outbox did not settle it by the cut. " +
		"No event records when the outbox reached that topic."
	reasonReplyBlock = "Dispatch keeps no record of the blocks of a comment or a message at the cut: the block index rewrites them with no event. " +
		ReasonParts
	// ReasonAnchorBlock applies to the place of an anchored block.
	ReasonAnchorBlock = "A stored document version records the id of a typed block only. " +
		"No record gives the place of this block in the document at the cut."
	// ReasonNoToken applies to a document version.
	ReasonNoToken         = "Dispatch stored this version with no document token. All such versions are from before 2026-11-03."
	ReasonCheckRepository = "A migration filled each project's default repository with no event. " +
		"So the records at a cut do not always give the repository that a check's issue resolved to."
	reasonUntypedBlockID = "A stored document version records the id of a typed block only. " +
		"The block index gives the id of an untyped block only for a version that document_indexed_versions holds, " +
		"and only where no other block of that version has the same text. It gives no id of a table row or a table cell."
	// ReasonUndatedBlockIndex applies at every cut, even if the index now holds the version.
	// A write can defer indexing to reconciliation when a version has more than 2,000 blocks
	// (docs.deferBlockIndexBlocks) or its tree does not render as the saved Markdown.
	// Reconciliation re-indexes a version in place.
	ReasonUndatedBlockIndex = "The block index can be written after a version is saved, and no record gives the time of that write. " +
		"So at a cut no record gives a check's version, its digest, or whether its words moved after a result."
	reasonAnchorOrphaned = "No record gives the time at which the mark of this anchor went out of the document. " +
		"Only an anchor refresh event gives that time."
	// ReasonAnchorBlockID applies when the newest event at the cut names no block and the
	// first state event after the cut (or the current row if there is none) names one. A read
	// of one ask or comment also omits anchor_block, which depends on the id. Otherwise the
	// answer keeps the event's unpinned anchor or the id that event already named, never the
	// current row's id. Event logs keep their original anchors. See backfill-anchor-blocks
	// (docs.Service.BackfillAnchorBlocks), CommentAnchorBlocksNotGivenStatement and
	// AskAnchorBlocksNotGivenStatement.
	ReasonAnchorBlockID = "The backfill of anchor blocks writes this field with no event. " +
		"No record gives the time of the backfill, so no record gives whether the anchor named a block at the cut."
	// ReasonAskWording applies when the wording of the newest event at the cut differs from
	// the first record after it: the next edit's previous wording, the next other state
	// event's wording, or the current row if no event follows (AsksWordingUnknownStatement).
	// This also affects derived fields: an agent answer's ask question and an ask search hit's
	// snippet, with its tree for Dispatch-Trees: 1. Event logs keep their original wording.
	ReasonAskWording = "The restore of a decided ask's wording changes this field with no event. " +
		"No record gives the time of the restore, so no record gives the wording at the cut."
	reasonReviewHashFill = "The fill at boot pinned the content hash of this review with no event. " +
		"No record gives the time of the fill, so no record gives whether the review held the hash at the cut."
	// ReasonRewrite applies to the rewrite of an ask.
	ReasonRewrite = "ask_rewrites keeps only the newest Rewrite of each ask, and no record gives whether it was still running at the cut. " +
		"So no record gives the rewrite of the ask at the cut."
	// ReasonParts applies to all asks in past-time answers and to ask events, even if the
	// ask has not changed since the cut.
	ReasonParts          = "No writer stores an ask's revision or part ids in its events, so at a cut no record gives them."
	ReasonProjectDefault = "No event at the cut gives the project default, or a limited member cannot see the historical waiting person today."
	ReasonMigrationFill  = "A migration filled this value with no event. " +
		"The records do not give it for an ask whose newest event at the cut is older than 2026-11-04T16:42Z."
	reasonBody = "The records at the cut do not give the body. " +
		"Its event cut the body at 32,000 UTF-16 units and an edit after the cut replaced it before post_body_history began, " +
		"or the author deleted the post after the cut."
	ReasonGitHub              = "This field is a GitHub read now. A past-time answer makes no GitHub read."
	ReasonResultQualification = "This field depends on the program's current deploy or the issue's current workflow steps, plan and role holders. " +
		"A past-time answer reads none of that current state."
	ReasonThreadMarks  = "user_threads and the agent conversation marks keep only the present state, so no record gives a thread entry at the cut."
	ReasonPriorityRank = "priority_members keeps only the present membership, so no record gives the priority an issue advanced at the cut."
)

// StillRequiring is fields with why as the StillRequired of each member that pointers name. It panics
// where fields hold no member of that pointer, so a row that names one stands for what it leaves out.
func StillRequiring(why string, fields []AbsentField, pointers ...string) []AbsentField {
	marked := slices.Clone(fields)
	for _, pointer := range pointers {
		at := slices.IndexFunc(marked, func(field AbsentField) bool { return field.Pointer == pointer })
		if at < 0 {
			panic("asof.StillRequiring: no member " + pointer + " is left out")
		}
		marked[at].StillRequired = why
	}
	return marked
}

// IssueListingFields are the fields of an issue in the listing, each issue at prefix.
func IssueListingFields(prefix string) []AbsentField {
	return []AbsentField{
		{Pointer: prefix + "/route_status", Reason: ReasonLiveness},
		{Pointer: prefix + "/route_holder", Reason: ReasonLiveness},
		{Pointer: prefix + "/route_status_reason", Reason: ReasonLiveness},
		{Pointer: prefix + "/claim_liveness", Reason: ReasonLiveness},
		{Pointer: prefix + "/components/ids", Reason: ReasonComponents},
		{Pointer: prefix + "/components/unknown", Reason: ReasonComponents},
	}
}

// EventLogFields are the fields of an event of an event log whose events are the elements of the
// array at prefix. A deleted post's own events lose their body, as attachPostMarks marks them.
func EventLogFields(prefix string) []AbsentField {
	return []AbsentField{
		{Pointer: prefix + "/*/payload/referenced_by_count", Reason: ReasonGraph},
		{Pointer: prefix + "/*/payload/revision", Reason: ReasonParts},
		{Pointer: prefix + "/*/payload/options/*/id", Reason: ReasonParts},
		{Pointer: prefix + "/*/payload/answer/id", Reason: ReasonParts},
		{Pointer: prefix + "/*/payload/body", Reason: reasonBody},
	}
}

func UndatedCommentAttempt() []string { return slices.Clone(undatedCommentAttempt) }

func UndatedMessageAttempt() []string { return slices.Clone(undatedMessageAttempt) }

var (
	undatedCommentAttempt = []string{"state", "reply_id", "envelope_id", "resolve_error", "created_at", "delivery", "session_id"}
	undatedMessageAttempt = []string{"state", "reply_id", "envelope_id", "created_at", "requested_by", "delivery", "session_id"}
)

// CommentFields are the fields of a comment at prefix: of a comment route's comment, and of each
// reply of an ask's thread. Not in the plan's list: the text of the block that the reply names,
// which the block index rewrites with no event as it rewrites whether the block is removed, and the
// tree of that text, which an answer carries for a request with display trees; the delivery mode
// and the session of an attempt, which a send resolves with no event, so for an attempt that no
// event at the cut dates they are absent too (decision 5); and whether the mark of the comment's
// anchor was gone, where a write with no event that dates it orphaned the anchor
// (CommentAnchorsOrphanedNotGivenStatement). The block id of the comment's anchor is absent where
// the backfill of anchor blocks wrote it with no event that dates it
// (CommentAnchorBlocksNotGivenStatement).
func CommentFields(prefix string) []AbsentField {
	return append(postFields(prefix, undatedCommentAttempt),
		AbsentField{Pointer: prefix + "/anchor/orphaned", Reason: reasonAnchorOrphaned},
		AbsentField{Pointer: prefix + "/anchor/block_id", Reason: ReasonAnchorBlockID})
}

// MessageFields are the fields of an issue message at prefix, with the block that the reply names
// and the delivery mode and the session of an attempt for the reasons CommentFields gives.
func MessageFields(prefix string) []AbsentField {
	return postFields(prefix, undatedMessageAttempt)
}

func postFields(prefix string, attempt []string) []AbsentField {
	fields := []AbsentField{
		{Pointer: prefix + "/body", Reason: reasonBody},
		{Pointer: prefix + "/reply_block/text", Reason: reasonReplyBlock},
		{Pointer: prefix + "/reply_block/removed", Reason: reasonReplyBlock},
		{Pointer: prefix + "/reply_block/text_tree", Reason: reasonReplyBlock},
	}
	for _, member := range attempt {
		fields = append(fields, AbsentField{Pointer: prefix + "/deliveries/*/" + member, Reason: reasonDeliveryState})
	}
	return fields
}

// AskFields are the fields of an ask at prefix. The block id of the ask's anchor is absent where
// the backfill of anchor blocks wrote it with no event that dates it
// (AskAnchorBlocksNotGivenStatement). The rewrite of the ask is absent at every cut
// (ReasonRewrite).
func AskFields(prefix string) []AbsentField {
	return append([]AbsentField{
		{Pointer: prefix + "/referenced_by_count", Reason: ReasonGraph},
		{Pointer: prefix + "/revision", Reason: ReasonParts},
		{Pointer: prefix + "/options/*/id", Reason: ReasonParts},
		{Pointer: prefix + "/answer/id", Reason: ReasonParts},
		{Pointer: prefix + "/waiting_on_person", Reason: ReasonProjectDefault},
		{Pointer: prefix + "/approval/documents", Reason: ReasonMigrationFill},
		{Pointer: prefix + "/anchor/block_id", Reason: ReasonAnchorBlockID},
		{Pointer: prefix + "/rewrite", Reason: ReasonRewrite},
	}, AskWordingFields(prefix)...)
}

// AskWordingFields are the wording of an ask at prefix, which is unknown at a cut where a write
// with no event changed it at a time that no record gives (AsksWordingUnknownStatement): the
// question, the options, multiple and the urgency, and the question's tree, which an answer
// carries for a request with display trees. The trees of an option's label and description are
// members of the option, so they go out with the options. Not in the plan's list.
func AskWordingFields(prefix string) []AbsentField {
	return []AbsentField{
		{Pointer: prefix + "/question", Reason: ReasonAskWording},
		{Pointer: prefix + "/options", Reason: ReasonAskWording},
		{Pointer: prefix + "/multiple", Reason: ReasonAskWording},
		{Pointer: prefix + "/urgency", Reason: ReasonAskWording},
		{Pointer: prefix + "/question_tree", Reason: ReasonAskWording},
	}
}

// RouteReachFields are the reach of an ask's route at prefix, which the route roster gives now.
// The route's status reason is not in the plan's list for an ask: it gives the reason for a
// status, and a past-time answer gives no status.
func RouteReachFields(prefix string) []AbsentField {
	return []AbsentField{
		{Pointer: prefix + "/route_status", Reason: ReasonLiveness},
		{Pointer: prefix + "/route_holder", Reason: ReasonLiveness},
		{Pointer: prefix + "/route_status_reason", Reason: ReasonLiveness},
	}
}

// DocumentFields are the fields of a document at prefix: the documents of the approval request
// that its approval awaits, and the content hash of its latest review and that hash's source,
// which the fill at boot pinned with no event at a time that no record gives.
func DocumentFields(prefix string) []AbsentField {
	return []AbsentField{
		{Pointer: prefix + "/approval/documents", Reason: ReasonMigrationFill},
		{Pointer: prefix + "/approval/content_sha256", Reason: reasonReviewHashFill},
		{Pointer: prefix + "/approval/content_sha256_source", Reason: reasonReviewHashFill},
	}
}

// BlockFields are the fields of each block at prefix: of the two block routes' blocks, and of the
// blocks the text route gives.
func BlockFields(prefix string) []AbsentField {
	return []AbsentField{
		{Pointer: prefix + "/token", Reason: ReasonNoEvent},
		{Pointer: prefix + "/embedding", Reason: ReasonNoEvent},
		{Pointer: prefix + "/id", Reason: reasonUntypedBlockID},
		{Pointer: prefix + "/table/rows/*/id", Reason: reasonUntypedBlockID},
		{Pointer: prefix + "/table/rows/*/cells/*/id", Reason: reasonUntypedBlockID},
		{Pointer: prefix + "/references", Reason: ReasonGraph},
	}
}

// CheckFields are the fields of a check at prefix, with the results recorded against it.
func CheckFields(prefix string) []AbsentField {
	return []AbsentField{
		{Pointer: prefix + "/compared_with", Reason: ReasonGitHub},
		{Pointer: prefix + "/compared_nothing", Reason: ReasonGitHub},
		{Pointer: prefix + "/pass_stands", Reason: ReasonGitHub},
		{Pointer: prefix + "/ci", Reason: ReasonGitHub},
		{Pointer: prefix + "/ci_unread", Reason: ReasonGitHub},
		{Pointer: prefix + "/results/*/commit_stands", Reason: ReasonGitHub},
		{Pointer: prefix + "/results/*/currency", Reason: ReasonGitHub},
		{Pointer: prefix + "/results/*/not_counted", Reason: ReasonResultQualification},
		{Pointer: prefix + "/version", Reason: ReasonUndatedBlockIndex},
		{Pointer: prefix + "/sha256", Reason: ReasonUndatedBlockIndex},
		{Pointer: prefix + "/results/*/check_words_moved", Reason: ReasonUndatedBlockIndex},
		{Pointer: prefix + "/repo", Reason: ReasonCheckRepository},
	}
}

// SessionAnswersFields are the fields of an answer that lists what people wrote to a session.
func SessionAnswersFields() []AbsentField {
	return []AbsentField{
		{Pointer: "/items", Reason: ReasonSessionPublication},
		{Pointer: "/items/*/ask/question", Reason: ReasonAskWording},
		{Pointer: "/items/*/ask/question_tree", Reason: ReasonAskWording},
		{Pointer: "/total", Reason: ReasonSessionPublication},
	}
}

// SearchFields are the fields of a search hit at prefix. An ask hit's href links the ask's typed block
// only while the block is a node of the reference graph, which is the graph now: it is left out
// where the block's document changed after the cut. An ask hit's snippet, and its tree in an
// answer with display trees, come from the keyword table's version of the ask at the cut, which
// holds the wording of the ask's newest event at the cut: they are left out where the ask's
// wording at the cut no record gives (AsksWordingUnknownStatement). The plan's list names the
// snippet tree, and not the snippet.
func SearchFields(prefix string) []AbsentField {
	return []AbsentField{
		{Pointer: prefix + "/href", Reason: ReasonGraph},
		{Pointer: prefix + "/snippet", Reason: ReasonAskWording},
		{Pointer: prefix + "/snippet_tree", Reason: ReasonAskWording},
		{Pointer: prefix + "/snippet_tree_task_comments", Reason: ReasonAskWording},
	}
}

// Absent reports whether fields, a route's list, holds pointer.
func Absent(fields []AbsentField, pointer string) bool {
	return slices.ContainsFunc(fields, func(field AbsentField) bool { return field.Pointer == pointer })
}

// HeaderValue is the value of the Dispatch-As-Of-Absent header (contracts.DispatchAsOfAbsentHeader)
// that names pointers: each once, sorted, joined by commas.
func HeaderValue(pointers []string) string {
	names := slices.Clone(pointers)
	slices.Sort(names)
	return strings.Join(slices.Compact(names), ",")
}

// ValidAbsent refuses pointers that fields, the list the route named route declares, does not
// hold, and names each one with the route.
func ValidAbsent(route string, fields []AbsentField, pointers []string) error {
	var unknown []string
	for _, pointer := range pointers {
		if !Absent(fields, pointer) {
			unknown = append(unknown, pointer)
		}
	}
	if len(unknown) == 0 {
		return nil
	}
	return fmt.Errorf("asof: %s declares no absent field %s", route, strings.Join(unknown, ", "))
}
