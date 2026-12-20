package asof

import (
	"fmt"
	"slices"
	"strings"
)

// AbsentField is one member that a past-time answer of a route can leave out, because the
// records at the cut cannot give it. Pointer is an RFC 6901 JSON Pointer into the answer, in
// which a segment * stands for every member of an array. Reason says why the records cannot
// give the member.
type AbsentField struct {
	Pointer string
	Reason  string
}

// Reasons a past-time answer can leave out a field.
//
// Letters used in comments:
// L: reasonLiveness.
// G: reasonGraph.
// M: reasonComponents.
// E: reasonNoEvent, reasonPullRequest, reasonDeliveryState, reasonSessionPublication,
// reasonReplyBlock, reasonAnchorBlock, reasonNoToken, reasonUntypedBlockID,
// reasonUndatedBlockIndex, reasonAnchorOrphaned, reasonAnchorBlockID, reasonAskWording and
// reasonReviewHashFill and reasonRewrite.
// P: reasonParts.
// D: reasonProjectDefault.
// B: reasonMigrationFill.
// T: reasonBody.
// H: reasonGitHub and reasonCurrentDeploy.
const (
	reasonLiveness   = "This field shows liveness now. The route roster and the Envoy listener keep no past state."
	reasonGraph      = "This field comes from the reference graph now. The graph keeps no history."
	reasonComponents = "This field comes from the present component model. The model keeps no history."
	reasonNoEvent    = "No event records this field."
	// reasonPullRequest applies to the pull request attributed to an issue.
	reasonPullRequest = "pull_request_heads keeps only the present state of each pull request, so no record gives the pull request attributed to the issue at the cut."
	// reasonDeliveryState applies to a delivery attempt.
	reasonDeliveryState = "No receipt event or reply event gives the time of the state of this delivery attempt."
	// reasonSessionPublication leaves out both items and total when the window contains a
	// matching human-authored event whose published_destinations name the session's topic
	// but whose published_at is unset or later than the cut. The outbox dates settlement,
	// not publication to each topic (sessionanswers.ErrPublicationAtCutUnknown).
	reasonSessionPublication = "An event in the window names the session's topic, but the outbox did not settle it by the cut. " +
		"No event records when the outbox reached that topic."
	// reasonReplyBlock covers text, removed and, for Dispatch-Trees: 1, text_tree. Reconciliation
	// dates its rewrite by the post's last edit (refs.IndexOwedItemBlocks), so an unchanged post
	// gives no proof either. A post deleted at any time gives a removed block with no text, not
	// an omission. A reply to an ask part has the same omissions for reasonParts.
	reasonReplyBlock = "Dispatch keeps no record of the blocks of a comment or a message at the cut: the block index rewrites them with no event. " +
		reasonParts
	// reasonAnchorBlock applies to the place of an anchored block.
	reasonAnchorBlock = "A stored document version records the id of a typed block only. " +
		"No record gives the place of this block in the document at the cut."
	// reasonNoToken applies to a document version.
	reasonNoToken = "Dispatch stored this version with no document token. All such versions are from before 2026-11-03."
	// reasonUntypedBlockID applies to a block ID.
	reasonUntypedBlockID = "A stored document version records the id of a typed block only. " +
		"The block index gives the id of an untyped block only for a version that document_indexed_versions holds, " +
		"and only where no other block of that version has the same text. It gives no id of a table row or a table cell."
	// reasonUndatedBlockIndex applies at every cut, even if the index now holds the version.
	// A write can defer indexing to reconciliation when a version has more than 2,000 blocks
	// (docs.deferBlockIndexBlocks) or its tree does not render as the saved Markdown.
	// Reconciliation re-indexes a version in place.
	reasonUndatedBlockIndex = "The block index can be written after a version is saved, and no record gives the time of that write. " +
		"So at a cut no record gives a check's version, its digest, or whether its words moved after a result."
	// reasonAnchorOrphaned applies when the newest event at the cut gives the mark as present,
	// but the record shows it gone before the next comment event with no refresh to date it
	// (CommentAnchorsOrphanedNotGivenStatement). An accept or reject could record it gone before
	// 409 ANCHOR_ORPHANED appended its own event. A suggestion delete can still record it gone
	// with no event dating the change; earlier cuts cannot tell that delete from an older 409.
	reasonAnchorOrphaned = "No record gives the time at which the mark of this anchor went out of the document. " +
		"Only an anchor refresh event gives that time."
	// reasonAnchorBlockID applies when the newest event at the cut names no block and the
	// first state event after the cut (or the current row if there is none) names one. A read
	// of one ask or comment also omits anchor_block, which depends on the id. Otherwise the
	// answer keeps the event's unpinned anchor or the id that event already named, never the
	// current row's id. Event logs keep their original anchors. See backfill-anchor-blocks
	// (docs.Service.BackfillAnchorBlocks), CommentAnchorBlocksNotGivenStatement and
	// AskAnchorBlocksNotGivenStatement.
	reasonAnchorBlockID = "The backfill of anchor blocks writes this field with no event. " +
		"No record gives the time of the backfill, so no record gives whether the anchor named a block at the cut."
	// reasonAskWording applies when the wording of the newest event at the cut differs from
	// the first record after it: the next edit's previous wording, the next other state
	// event's wording, or the current row if no event follows (AsksWordingUnknownStatement).
	// This also affects derived fields: an agent answer's ask question and an ask search hit's
	// snippet, with its tree for Dispatch-Trees: 1. Event logs keep their original wording.
	// GET /api/v1/asks/open omits no wording; see that route's entry below.
	reasonAskWording = "The restore of a decided ask's wording changes this field with no event. " +
		"No record gives the time of the restore, so no record gives the wording at the cut."
	// reasonReviewHashFill omits content_sha256 and content_sha256_source from the approval at
	// every cut when the latest review's source is backfill (docs.FillReviewContentHashes).
	// An insert pin is known at the cut; a review with no pin gives neither field. The fill
	// leaves review event payloads alone. GET /api/v1/artifacts/{id}/reviews does not serve as_of.
	reasonReviewHashFill = "The fill at boot pinned the content hash of this review with no event. " +
		"No record gives the time of the fill, so no record gives whether the review held the hash at the cut."
	// reasonRewrite applies to the rewrite of an ask.
	reasonRewrite = "ask_rewrites keeps only the newest Rewrite of each ask, and no record gives whether it was still running at the cut. " +
		"So no record gives the rewrite of the ask at the cut."
	// reasonParts applies to all asks in past-time answers and to ask events, even if the
	// ask has not changed since the cut.
	reasonParts          = "No writer stores an ask's revision or part ids in its events, so at a cut no record gives them."
	reasonProjectDefault = "The person comes from a project default from before the first event of that default."
	reasonMigrationFill  = "A migration filled this value with no event. " +
		"The records do not give it for an ask whose newest event at the cut is older than 2026-11-04T16:42Z."
	reasonBody = "The records at the cut do not give the body. " +
		"Its event cut the body at 32,000 UTF-16 units and an edit after the cut replaced it before post_body_history began, " +
		"or the author deleted the post after the cut."
	reasonGitHub = "This field is a GitHub read now. A past-time answer makes no GitHub read."
	// reasonCurrentDeploy covers not_counted for results of production or graph checks read
	// after merge or on the default branch (api's readsTheLiveDeploy).
	reasonCurrentDeploy = "This field compares the result with the program's current deploy now. A past-time answer reads no current deploy."
)

// AbsentFields is, by route ("<method> <pattern>" as in api/routes_table.go), each member that a
// past-time answer of the route can leave out. It holds the plan's list "Absent fields, by
// route", and beside it the members that the list does not name for a field the records at the
// cut do not give (decision 5): the delivery mode and the session of a delivery attempt and the
// text of the block that a reply names (commentFields, messageFields), whether the mark of a
// comment's anchor was gone (commentFields), the block id of an anchor that the backfill of anchor
// blocks wrote with no event (commentFields, askFields), the wording of an ask that a restore
// changed with no event, in each answer that gives it (an ask's, askWordingFields; the question of
// the ask of an agent's answer; the snippet of an ask hit, searchFields), the route's status
// reason of an ask's reach (routeReachFields), each reply of an ask's thread (commentFields), the
// documents of an approval request in the inbox (askFields), the content hash of a document's
// latest review and its source where the fill at boot pinned the review with no event
// (documentFields), the place of an anchored block, and of the blocks that the text route gives,
// the anchored counts and the ids of a table's rows and cells, which the block routes leave out
// too (blockFields), whether a result of a check that reads the program's current deploy counts
// (not_counted, reasonCurrentDeploy), and the rewrite of each ask (askFields, reasonRewrite). The
// list's snippet tree of a search result is here for an ask hit alone, whose wording at the cut no
// record may give (searchFields): a past-time search draws every other snippet tree from the
// headline of the text at the cut. A route that the plan lists with no field has an empty list. A
// past-time answer names a member in the Dispatch-As-Of-Absent header only when it leaves that
// member out, and it names only members this table holds for its route (WriteHeaders, which tests
// check with ValidAbsent).
//
// The members beside the plan's list include /pull_request for an issue read.
// pull_request_heads keeps only the present state of each pull request (reasonPullRequest).
//
// The comment beside a route whose entry names no member of an ask's wording says why the route
// gives none that can be unknown at the cut.
//
// Each /api/v2 route that answers at a cut holds the members
// of the /api/v1 rows of kind answers that name it as their successor, or as the route that answers
// for their deletion, each at its pointer into the /api/v2 answer and with its reason: a list's
// rows are its items, the one row of a single read is the answer itself, the reach of an issue's
// route and its claim's liveness are its read's reach (include=reach), and an ask's thread is its
// thread (include=thread). Two members of those rows have no /api/v2 member at a cut: the pull
// request of an issue read, which GET /api/v2/issues/{key} does not answer, and the snooze of an
// inbox row, which is the caller's mark (include=mark), a form a cut refuses. Each member such an
// entry names is optional in the /api/v2 document, and is in each present answer that holds it now.
var AbsentFields = map[string][]AbsentField{
	"GET /api/v1/issues/{key}": slices.Concat([]AbsentField{
		{"/route_status", reasonLiveness},
		{"/route_holder", reasonLiveness},
		{"/route_status_reason", reasonLiveness},
		{"/holder_state", reasonLiveness},
		{"/last_seen", reasonLiveness},
		{"/takeable_at", reasonLiveness},
		{"/design_gates", reasonNoEvent},
		{"/pull_request", reasonPullRequest},
		{"/referenced_by_count", reasonGraph},
		{"/open_asks/*/referenced_by_count", reasonGraph},
		{"/components/ids", reasonComponents},
		{"/components/unknown", reasonComponents},
		{"/open_asks/*/revision", reasonParts},
		{"/open_asks/*/options/*/id", reasonParts},
		{"/open_asks/*/answer/id", reasonParts},
		{"/open_asks/*/waiting_on_person", reasonProjectDefault},
		{"/open_asks/*/approval/documents", reasonMigrationFill},
		{"/open_asks/*/anchor/block_id", reasonAnchorBlockID},
		{"/open_asks/*/rewrite", reasonRewrite},
	}, documentFields("/artifacts/*"), documentFields("/approval_gate/*"), askWordingFields("/open_asks/*")),
	// An unpaged listing is an array of issues; a paged one holds them under issues. The listing
	// counts an issue's open asks and resolve answers keys: neither gives an ask's wording.
	"GET /api/v1/issues":         slices.Concat(issueListingFields("/*"), issueListingFields("/issues/*")),
	"GET /api/v1/issues/resolve": {},

	// An ask event's payload gives the wording that the event wrote, which is a record.
	"GET /api/v1/issues/{key}/events":   eventLogFields("/*"),
	"GET /api/v1/artifacts/{id}/events": eventLogFields("/*"),
	"GET /api/v1/events/log":            eventLogFields("/*"),

	// A post gives no ask's wording: a comment gives only the id of the ask whose thread holds it,
	// and the text of the block that a reply names, a part of an ask too, is left out at every cut
	// (reasonReplyBlock).
	"GET /api/v1/issues/{key}/comments":   commentFields("/*"),
	"GET /api/v1/artifacts/{id}/comments": commentFields("/*"),
	"GET /api/v1/comments/{id}": slices.Concat(commentFields("/comment"), commentFields("/replies/*"), []AbsentField{
		{"/comment/anchor_block", reasonAnchorBlock},
	}),
	"GET /api/v1/comments/{id}/history":      {},
	"GET /api/v1/messages/{id}/history":      {},
	"GET /api/v1/issues/{key}/messages":      slices.Concat(messageFields("/*/message"), messageFields("/*/replies/*")),
	"GET /api/v1/issues/{key}/messages/{id}": slices.Concat(messageFields("/message"), messageFields("/replies/*")),
	"GET /api/v1/messages/{id}":              slices.Concat(messageFields("/message"), messageFields("/replies/*")),

	// ?thread=1 gives each ask of the list its thread.
	"GET /api/v1/issues/{key}/asks":   slices.Concat(askFields("/*"), routeReachFields("/*/thread"), commentFields("/*/thread/replies/*")),
	"GET /api/v1/artifacts/{id}/asks": askFields("/*"),
	"GET /api/v1/asks/{id}": slices.Concat(askFields("/ask"), routeReachFields(""), commentFields("/replies/*"), []AbsentField{
		{"/ask/anchor_block", reasonAnchorBlock},
	}),
	// Each ask the route lists is open at the cut, and the record gives an open ask's wording: the
	// restore writes only an ask whose decision came before the edit it undoes, so it writes an ask
	// open at the cut after the ask's first state event after the cut, which holds the wording then.
	"GET /api/v1/asks/open": {
		{"/asks/*/waiting_on_person", reasonProjectDefault},
	},
	"GET /api/v1/inbox": slices.Concat([]AbsentField{
		{"/*/snoozed_until", reasonNoEvent},
	}, askFields("/*"), routeReachFields("/*/thread"), commentFields("/*/thread/replies/*"), documentFields("/*/approval_gate/*")),
	"GET /api/v1/agents/{session_id}/answers": sessionAnswerFields(),

	// A document gives the id of an approval request's ask and no wording. A version's markdown,
	// an ask's block in it too, is a record: the restore's settlement writes a new version.
	"GET /api/v1/issues/{key}/artifacts":               documentFields("/*"),
	"GET /api/v1/issues/{key}/artifacts/{slug}":        documentFields(""),
	"GET /api/v1/projects/{key}/artifacts":             documentFields("/*"),
	"GET /api/v1/projects/{key}/artifacts/{slug}":      documentFields(""),
	"GET /api/v1/agents/{session_id}/artifacts/{slug}": documentFields(""),
	"GET /api/v1/artifacts/{id}":                       documentFields(""),
	// ?blocks=true gives the blocks, each as the block routes give it.
	"GET /api/v1/artifacts/{id}/text": slices.Concat([]AbsentField{
		{"/token", reasonNoToken},
	}, blockFields("/blocks/*")),
	"GET /api/v1/issues/{key}/artifacts/{slug}/blocks":   blockFields("/*"),
	"GET /api/v1/projects/{key}/artifacts/{slug}/blocks": blockFields("/*"),
	"GET /api/v1/artifacts/{id}/versions/{number}":       {},

	// A check names no ask.
	"GET /api/v1/issues/{key}/results": checkFields("/checks/*"),

	"GET /api/v1/search":         searchFields("/results/*"),
	"GET /api/v1/search/results": searchFields("/results/*"),

	// GET /api/v1/issues/{key}, with the reach of the issue's route and its claim's liveness under
	// reach (include=reach). GET /api/v2/issues/{key} answers no pull request and no approval gate.
	"GET /api/v2/issues/{key}": slices.Concat(routeReachFields("/reach"), []AbsentField{
		{"/reach/holder_state", reasonLiveness},
		{"/reach/last_seen", reasonLiveness},
		{"/reach/takeable_at", reasonLiveness},
		{"/design_gates", reasonNoEvent},
		{"/referenced_by_count", reasonGraph},
		{"/open_asks/*/referenced_by_count", reasonGraph},
		{"/components/ids", reasonComponents},
		{"/components/unknown", reasonComponents},
		{"/open_asks/*/revision", reasonParts},
		{"/open_asks/*/options/*/id", reasonParts},
		{"/open_asks/*/answer/id", reasonParts},
		{"/open_asks/*/waiting_on_person", reasonProjectDefault},
		{"/open_asks/*/approval/documents", reasonMigrationFill},
		{"/open_asks/*/anchor/block_id", reasonAnchorBlockID},
		{"/open_asks/*/rewrite", reasonRewrite},
	}, documentFields("/artifacts/*"), askWordingFields("/open_asks/*")),
	// GET /api/v1/issues, both its unpaged and its paged listing, and GET /api/v1/issues/resolve.
	"GET /api/v2/issues": issueListingFields("/items/*"),

	"GET /api/v2/issues/{key}/events":   eventLogFields("/items/*"),
	"GET /api/v2/artifacts/{id}/events": eventLogFields("/items/*"),
	"GET /api/v2/events":                eventLogFields("/items/*"),

	"GET /api/v2/issues/{key}/comments":   commentFields("/items/*"),
	"GET /api/v2/artifacts/{id}/comments": commentFields("/items/*"),
	// GET /api/v1/comments/{id}, the comment's own members at the top.
	"GET /api/v2/comments/{id}": slices.Concat(commentFields(""), commentFields("/replies/*"), []AbsentField{
		{"/anchor_block", reasonAnchorBlock},
	}),
	"GET /api/v2/comments/{id}/corrections": {},
	"GET /api/v2/messages/{id}/corrections": {},
	// GET /api/v1/issues/{key}/messages, each thread's root message's members at the top of its item.
	"GET /api/v2/issues/{key}/messages": slices.Concat(messageFields("/items/*"), messageFields("/items/*/replies/*")),
	// GET /api/v1/messages/{id} and GET /api/v1/issues/{key}/messages/{id}, the root message's
	// members at the top.
	"GET /api/v2/messages/{id}": slices.Concat(messageFields(""), messageFields("/replies/*")),

	// GET /api/v1/issues/{key}/asks, each ask's thread with include=thread.
	"GET /api/v2/issues/{key}/asks":   slices.Concat(askFields("/items/*"), routeReachFields("/items/*/thread"), commentFields("/items/*/thread/replies/*")),
	"GET /api/v2/artifacts/{id}/asks": askFields("/items/*"),
	// GET /api/v1/asks/{id}, the ask's own members at the top and its thread with include=thread.
	"GET /api/v2/asks/{id}": slices.Concat(askFields(""), routeReachFields("/thread"), commentFields("/thread/replies/*"), []AbsentField{
		{"/anchor_block", reasonAnchorBlock},
	}),
	// GET /api/v1/asks/open and GET /api/v1/inbox, each ask's thread with include=thread. The
	// inbox's snooze is the caller's mark, include=mark, which a cut refuses, and GET /api/v2/asks
	// answers no approval gate.
	"GET /api/v2/asks":                        slices.Concat(askFields("/items/*"), routeReachFields("/items/*/thread"), commentFields("/items/*/thread/replies/*")),
	"GET /api/v2/agents/{session_id}/answers": sessionAnswerFields(),

	// GET /api/v1/issues/{key}/artifacts, GET /api/v1/issues/{key}/artifacts/{slug} (slug=) and GET
	// /api/v1/issues/{key}/artifacts/{slug}/blocks (slug= with include=blocks), and the same three
	// of a project (issue=none).
	"GET /api/v2/issues/{key}/artifacts":   slices.Concat(documentFields("/items/*"), blockFields("/items/*/blocks/*")),
	"GET /api/v2/projects/{key}/artifacts": slices.Concat(documentFields("/items/*"), blockFields("/items/*/blocks/*")),
	// GET /api/v1/agents/{session_id}/artifacts/{slug} (slug=).
	"GET /api/v2/agents/{session_id}/artifacts": documentFields("/items/*"),
	// GET /api/v1/artifacts/{id}, and GET /api/v1/artifacts/{id}/text (include=text, and its blocks
	// with include=blocks).
	"GET /api/v2/artifacts/{id}": slices.Concat(documentFields(""), []AbsentField{
		{"/token", reasonNoToken},
	}, blockFields("/blocks/*")),
	"GET /api/v2/artifacts/{id}/versions/{number}": {},

	// GET /api/v1/issues/{key}/results, its checks the items.
	"GET /api/v2/issues/{key}/checks": checkFields("/items/*"),

	// GET /api/v1/search and GET /api/v1/search/results, the results the items.
	"GET /api/v2/search-results": searchFields("/items/*"),
}

// issueListingFields are the fields of an issue in the listing, each issue at prefix.
func issueListingFields(prefix string) []AbsentField {
	return []AbsentField{
		{prefix + "/route_status", reasonLiveness},
		{prefix + "/route_holder", reasonLiveness},
		{prefix + "/route_status_reason", reasonLiveness},
		{prefix + "/components/ids", reasonComponents},
		{prefix + "/components/unknown", reasonComponents},
	}
}

// eventLogFields are the fields of an event of the three event logs, each event at prefix. A
// deleted post's own events lose their body, as attachPostMarks marks them.
func eventLogFields(prefix string) []AbsentField {
	return []AbsentField{
		{prefix + "/payload/referenced_by_count", reasonGraph},
		{prefix + "/payload/revision", reasonParts},
		{prefix + "/payload/options/*/id", reasonParts},
		{prefix + "/payload/answer/id", reasonParts},
		{prefix + "/payload/body", reasonBody},
	}
}

// UndatedCommentAttempt is the members of a comment's delivery attempt that a past-time answer
// leaves out where no receipt or reply event at the cut dates the attempt (reasonDeliveryState):
// the state, the members that a send writes with it, and the delivery mode and session that a
// send resolves with no event.
func UndatedCommentAttempt() []string { return slices.Clone(undatedCommentAttempt) }

// UndatedMessageAttempt is UndatedCommentAttempt for a message's delivery attempt.
func UndatedMessageAttempt() []string { return slices.Clone(undatedMessageAttempt) }

var (
	undatedCommentAttempt = []string{"state", "reply_id", "envelope_id", "resolve_error", "created_at", "delivery", "session_id"}
	undatedMessageAttempt = []string{"state", "reply_id", "envelope_id", "created_at", "requested_by", "delivery", "session_id"}
)

// commentFields are the fields of a comment at prefix: of a comment route's comment, and of each
// reply of an ask's thread. Not in the plan's list: the text of the block that the reply names,
// which the block index rewrites with no event as it rewrites whether the block is removed, and the
// tree of that text, which an answer carries for a request with display trees; the delivery mode
// and the session of an attempt, which a send resolves with no event, so for an attempt that no
// event at the cut dates they are absent too (decision 5); and whether the mark of the comment's
// anchor was gone, where a write with no event that dates it orphaned the anchor
// (CommentAnchorsOrphanedNotGivenStatement). The block id of the comment's anchor is absent where
// the backfill of anchor blocks wrote it with no event that dates it
// (CommentAnchorBlocksNotGivenStatement).
func commentFields(prefix string) []AbsentField {
	return append(postFields(prefix, undatedCommentAttempt),
		AbsentField{prefix + "/anchor/orphaned", reasonAnchorOrphaned},
		AbsentField{prefix + "/anchor/block_id", reasonAnchorBlockID})
}

// messageFields are the fields of an issue message at prefix, with the block that the reply names
// and the delivery mode and the session of an attempt for the reasons commentFields gives.
func messageFields(prefix string) []AbsentField {
	return postFields(prefix, undatedMessageAttempt)
}

// postFields are the fields of a post at prefix: its body, the block that it replies to, and the
// members attempt of each of its delivery attempts.
func postFields(prefix string, attempt []string) []AbsentField {
	fields := []AbsentField{
		{prefix + "/body", reasonBody},
		{prefix + "/reply_block/text", reasonReplyBlock},
		{prefix + "/reply_block/removed", reasonReplyBlock},
		{prefix + "/reply_block/text_tree", reasonReplyBlock},
	}
	for _, member := range attempt {
		fields = append(fields, AbsentField{prefix + "/deliveries/*/" + member, reasonDeliveryState})
	}
	return fields
}

// askFields are the fields of an ask at prefix. The block id of the ask's anchor is absent where
// the backfill of anchor blocks wrote it with no event that dates it
// (AskAnchorBlocksNotGivenStatement). The rewrite of the ask is absent at every cut
// (reasonRewrite).
func askFields(prefix string) []AbsentField {
	return append([]AbsentField{
		{prefix + "/referenced_by_count", reasonGraph},
		{prefix + "/revision", reasonParts},
		{prefix + "/options/*/id", reasonParts},
		{prefix + "/answer/id", reasonParts},
		{prefix + "/waiting_on_person", reasonProjectDefault},
		{prefix + "/approval/documents", reasonMigrationFill},
		{prefix + "/anchor/block_id", reasonAnchorBlockID},
		{prefix + "/rewrite", reasonRewrite},
	}, askWordingFields(prefix)...)
}

// askWordingFields are the wording of an ask at prefix, which is unknown at a cut where a write
// with no event changed it at a time that no record gives (AsksWordingUnknownStatement): the
// question, the options, multiple and the urgency, and the question's tree, which an answer
// carries for a request with display trees. The trees of an option's label and description are
// members of the option, so they go out with the options. Not in the plan's list.
func askWordingFields(prefix string) []AbsentField {
	return []AbsentField{
		{prefix + "/question", reasonAskWording},
		{prefix + "/options", reasonAskWording},
		{prefix + "/multiple", reasonAskWording},
		{prefix + "/urgency", reasonAskWording},
		{prefix + "/question_tree", reasonAskWording},
	}
}

// routeReachFields are the reach of a route at prefix, an ask's or an issue's, which the route
// roster gives now. The route's status reason is not in the plan's list for an ask: it gives the
// reason for a status, and a past-time answer gives no status.
func routeReachFields(prefix string) []AbsentField {
	return []AbsentField{
		{prefix + "/route_status", reasonLiveness},
		{prefix + "/route_holder", reasonLiveness},
		{prefix + "/route_status_reason", reasonLiveness},
	}
}

// checkFields are the fields of a check at prefix and of each of its results: what the present
// read takes from GitHub, the not_counted of a result that the present read compares with the
// program's current deploy, and the check's version and digest and whether its words moved after
// a result, which no record gives at the cut.
func checkFields(prefix string) []AbsentField {
	return []AbsentField{
		{prefix + "/compared_with", reasonGitHub},
		{prefix + "/compared_nothing", reasonGitHub},
		{prefix + "/pass_stands", reasonGitHub},
		{prefix + "/ci", reasonGitHub},
		{prefix + "/results/*/commit_stands", reasonGitHub},
		{prefix + "/results/*/currency", reasonGitHub},
		{prefix + "/results/*/not_counted", reasonCurrentDeploy},
		{prefix + "/version", reasonUndatedBlockIndex},
		{prefix + "/sha256", reasonUndatedBlockIndex},
		{prefix + "/results/*/check_words_moved", reasonUndatedBlockIndex},
	}
}

// sessionAnswerFields are the fields of a session's answers, the page and each answer's ask's
// question.
func sessionAnswerFields() []AbsentField {
	return []AbsentField{
		{"/items", reasonSessionPublication},
		{"/items/*/ask/question", reasonAskWording},
		{"/total", reasonSessionPublication},
	}
}

// documentFields are the fields of a document at prefix: the documents of the approval request
// that its approval awaits, and the content hash of its latest review and that hash's source,
// which the fill at boot pinned with no event at a time that no record gives.
func documentFields(prefix string) []AbsentField {
	return []AbsentField{
		{prefix + "/approval/documents", reasonMigrationFill},
		{prefix + "/approval/content_sha256", reasonReviewHashFill},
		{prefix + "/approval/content_sha256_source", reasonReviewHashFill},
	}
}

// blockFields are the fields of each block at prefix: of the two block routes' blocks, and of the
// blocks the text route gives.
func blockFields(prefix string) []AbsentField {
	return []AbsentField{
		{prefix + "/token", reasonNoEvent},
		{prefix + "/embedding", reasonNoEvent},
		{prefix + "/id", reasonUntypedBlockID},
		{prefix + "/table/rows/*/id", reasonUntypedBlockID},
		{prefix + "/table/rows/*/cells/*/id", reasonUntypedBlockID},
		{prefix + "/references", reasonGraph},
	}
}

// searchFields are the fields of a search answer, each result at results. An ask hit's href links
// the ask's typed block only while the block is a node of the reference graph, which is the graph
// now: it is left out where the block's document changed after the cut. An ask hit's snippet, and
// its tree in an answer with display trees, come from the keyword table's version of the ask at the
// cut, which holds the wording of the ask's newest event at the cut: they are left out where the
// ask's wording at the cut no record gives (AsksWordingUnknownStatement). The plan's list names the
// snippet tree, and not the snippet.
func searchFields(results string) []AbsentField {
	return []AbsentField{
		{results + "/href", reasonGraph},
		{results + "/snippet", reasonAskWording},
		{results + "/snippet_tree", reasonAskWording},
		{results + "/snippet_tree_task_comments", reasonAskWording},
	}
}

// Absent reports whether AbsentFields holds pointer for route.
func Absent(route, pointer string) bool {
	return slices.ContainsFunc(AbsentFields[route], func(field AbsentField) bool { return field.Pointer == pointer })
}

// HeaderValue is the value of the Dispatch-As-Of-Absent header (contracts.DispatchAsOfAbsentHeader)
// that names pointers: each once, sorted, joined by commas.
func HeaderValue(pointers []string) string {
	names := slices.Clone(pointers)
	slices.Sort(names)
	return strings.Join(slices.Compact(names), ",")
}

// ValidAbsent refuses pointers that AbsentFields does not hold for route, and names each one.
func ValidAbsent(route string, pointers []string) error {
	var unknown []string
	for _, pointer := range pointers {
		if !Absent(route, pointer) {
			unknown = append(unknown, pointer)
		}
	}
	if len(unknown) == 0 {
		return nil
	}
	return fmt.Errorf("asof: AbsentFields holds no %s for %s", strings.Join(unknown, ", "), route)
}
