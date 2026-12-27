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

const (
	reasonLiveness           = "This field shows liveness now. The route roster and the Envoy listener keep no past state."
	reasonGraph              = "This field comes from the reference graph now. The graph keeps no history."
	reasonComponents         = "This field comes from the present component model. The model keeps no history."
	reasonNoEvent            = "No event records this field."
	reasonPullRequest        = "pull_request_heads keeps only the present state of each pull request, so no record gives the pull request attributed to the issue at the cut."
	reasonDeliveryState      = "No receipt event or reply event gives the time of the state of this delivery attempt."
	reasonSessionPublication = "An event in the window names the session's topic, but the outbox did not settle it by the cut. " +
		"No event records when the outbox reached that topic."
	reasonReplyBlock = "Dispatch keeps no record of the blocks of a comment or a message at the cut: the block index rewrites them with no event. " +
		reasonParts
	reasonAnchorBlock = "A stored document version records the id of a typed block only. " +
		"No record gives the place of this block in the document at the cut."
	reasonNoToken        = "Dispatch stored this version with no document token. All such versions are from before 2026-11-03."
	reasonUntypedBlockID = "A stored document version records the id of a typed block only. " +
		"The block index gives the id of an untyped block only for a version that document_indexed_versions holds, " +
		"and only where no other block of that version has the same text. It gives no id of a table row or a table cell."
	reasonUndatedBlockIndex = "The block index can be written after a version is saved, and no record gives the time of that write. " +
		"So at a cut no record gives a check's version, its digest, or whether its words moved after a result."
	reasonCheckRepository = "A migration filled each project's default repository with no event. " +
		"So the records at a cut do not always give the repository that a check's issue resolved to."
	reasonAnchorOrphaned = "No record gives the time at which the mark of this anchor went out of the document. " +
		"Only an anchor refresh event gives that time."
	reasonAnchorBlockID = "The backfill of anchor blocks writes this field with no event. " +
		"No record gives the time of the backfill, so no record gives whether the anchor named a block at the cut."
	reasonAskWording = "The restore of a decided ask's wording changes this field with no event. " +
		"No record gives the time of the restore, so no record gives the wording at the cut."
	reasonReviewHashFill = "The fill at boot pinned the content hash of this review with no event. " +
		"No record gives the time of the fill, so no record gives whether the review held the hash at the cut."
	reasonRewrite = "ask_rewrites keeps only the newest Rewrite of each ask, and no record gives whether it was still running at the cut. " +
		"So no record gives the rewrite of the ask at the cut."
	reasonParts          = "No writer stores an ask's revision or part ids in its events, so at a cut no record gives them."
	reasonProjectDefault = "No event at the cut gives the project default, or a limited member cannot see the historical waiting person today."
	reasonMigrationFill  = "A migration filled this value with no event. " +
		"The records do not give it for an ask whose newest event at the cut is older than 2026-11-04T16:42Z."
	reasonBody = "The records at the cut do not give the body. " +
		"Its event cut the body at 32,000 UTF-16 units and an edit after the cut replaced it before post_body_history began, " +
		"or the author deleted the post after the cut."
	reasonGitHub        = "This field is a GitHub read now. A past-time answer makes no GitHub read."
	reasonCurrentDeploy = "This field compares the result with the program's current deploy now. A past-time answer reads no current deploy."
	reasonThreadMarks   = "user_threads and the agent conversation marks keep only the present state, so no record gives a thread entry at the cut."
	reasonPriorityRank  = "priority_members keeps only the present membership, so no record gives the priority an issue advanced at the cut."
	reasonHandoverFacts = "A trigger on events writes this field on the issues row, which keeps only its present value. " +
		"The issues row at the cut does not rebuild it from the events, so it gives no value for it."
)

// AbsentFields is, by route ("<method> <pattern>" as in api/routes_table.go), each member that a
// past-time answer of the route can leave out. It holds the plan's list "Absent fields, by
// route", and beside it the members that the list does not name for a field the records at the
// cut do not give (decision 5): the delivery mode and the session of a delivery attempt and the
// text of the block that a reply names (commentFields, messageFields), whether the mark of a
// comment's anchor was gone (commentFields), the block id of an anchor that the backfill of anchor
// blocks wrote with no event (commentFields, askFields), the wording of an ask that a restore
// changed with no event, in each answer that gives it (an ask's, askWordingFields; the question of
// the ask of an agent's answer, and its tree in an answer with display trees; the snippet of an
// ask hit, searchFields), the route's status reason of an ask's reach (routeReachFields), each
// reply of an ask's thread (commentFields), the documents of an approval request in the inbox
// (askFields), the content hash of a document's latest review and its source where the fill at
// boot pinned the review with no event (documentFields), the place of an anchored block, and of
// the blocks that the text route gives, the anchored counts and the ids of a table's rows and
// cells, which the block routes leave out too (blockFields), whether a result of a check that
// reads the program's current deploy counts (not_counted, reasonCurrentDeploy), the repository
// that a check's issue resolves to (repo, reasonCheckRepository), and the rewrite of each ask
// (askFields, reasonRewrite). The list's snippet tree of a search result is here for an ask hit
// alone, whose wording at the cut no record may give (searchFields): a past-time search draws
// every other snippet tree from the headline of the text at the cut. A route that the plan lists
// with no field has an empty list. A past-time answer names a member in the
// Dispatch-As-Of-Absent header only when it leaves that member out, and it names only members
// this table holds for its route (WriteHeaders, which tests check with ValidAbsent).
//
// The members beside the plan's list include /pull_request for an issue read.
// pull_request_heads keeps only the present state of each pull request (reasonPullRequest).
//
// The comment beside a route whose entry names no member of an ask's wording says why the route
// gives none that can be unknown at the cut.
var AbsentFields = map[string][]AbsentField{
	"GET /api/v1/issues/{key}": slices.Concat([]AbsentField{
		{"/route_status", reasonLiveness},
		{"/route_holder", reasonLiveness},
		{"/route_status_reason", reasonLiveness},
		{"/holder_state", reasonLiveness},
		{"/last_seen", reasonLiveness},
		{"/takeable_at", reasonLiveness},
		{"/status_seq", reasonHandoverFacts},
		{"/legion_label_seq", reasonHandoverFacts},
		{"/legion_label_by", reasonHandoverFacts},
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
	"GET /api/v1/issues":         slices.Concat(issueListingFields("/*"), issueListingFields("/issues/*")),
	"GET /api/v1/issues/resolve": {},

	"GET /api/v1/issues/{key}/events":   eventLogFields(),
	"GET /api/v1/artifacts/{id}/events": eventLogFields(),
	"GET /api/v1/events/log":            eventLogFields(),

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

	"GET /api/v1/issues/{key}/asks":   slices.Concat(askFields("/*"), routeReachFields("/*/thread"), commentFields("/*/thread/replies/*")),
	"GET /api/v1/artifacts/{id}/asks": askFields("/*"),
	"GET /api/v1/asks/{id}": slices.Concat(askFields("/ask"), routeReachFields(""), commentFields("/replies/*"), []AbsentField{
		{"/ask/anchor_block", reasonAnchorBlock},
	}),
	"GET /api/v1/asks/open": {
		{"/asks/*/waiting_on_person", reasonProjectDefault},
	},
	"GET /api/v1/inbox": slices.Concat([]AbsentField{
		{"/*/snoozed_until", reasonNoEvent},
	}, askFields("/*"), routeReachFields("/*/thread"), commentFields("/*/thread/replies/*"), documentFields("/*/approval_gate/*")),
	"GET /api/v2/me/inbox": slices.Concat([]AbsentField{
		{"/items/*/ask/snoozed_until", reasonNoEvent},
		{"/items/*/priority_rank", reasonPriorityRank},
		{"/items/*/thread", reasonThreadMarks},
		{"/total", reasonThreadMarks},
		{"/counts/asks_waiting", reasonNoEvent},
		{"/counts/threads_unread", reasonThreadMarks},
		{"/counts/needs_you", reasonThreadMarks},
		{"/counts/by_type", reasonThreadMarks},
	}, askFields("/items/*/ask"), routeReachFields("/items/*/ask/thread"), commentFields("/items/*/ask/thread/replies/*"),
		documentFields("/items/*/ask/approval_gate/*")),
	"GET /api/v1/agents/{session_id}/answers": {
		{"/items", reasonSessionPublication},
		{"/items/*/ask/question", reasonAskWording},
		{"/items/*/ask/question_tree", reasonAskWording},
		{"/total", reasonSessionPublication},
	},

	"GET /api/v1/issues/{key}/artifacts":               documentFields("/*"),
	"GET /api/v1/issues/{key}/artifacts/{slug}":        documentFields(""),
	"GET /api/v1/projects/{key}/artifacts":             documentFields("/*"),
	"GET /api/v1/projects/{key}/artifacts/{slug}":      documentFields(""),
	"GET /api/v1/agents/{session_id}/artifacts/{slug}": documentFields(""),
	"GET /api/v1/artifacts/{id}":                       documentFields(""),
	"GET /api/v1/artifacts/{id}/text": slices.Concat([]AbsentField{
		{"/token", reasonNoToken},
	}, blockFields("/blocks/*")),
	"GET /api/v1/issues/{key}/artifacts/{slug}/blocks":   blockFields("/*"),
	"GET /api/v1/projects/{key}/artifacts/{slug}/blocks": blockFields("/*"),
	"GET /api/v1/artifacts/{id}/versions/{number}":       {},

	"GET /api/v1/issues/{key}/results": {
		{"/checks/*/compared_with", reasonGitHub},
		{"/checks/*/compared_nothing", reasonGitHub},
		{"/checks/*/pass_stands", reasonGitHub},
		{"/checks/*/ci", reasonGitHub},
		{"/checks/*/results/*/commit_stands", reasonGitHub},
		{"/checks/*/results/*/currency", reasonGitHub},
		{"/checks/*/results/*/not_counted", reasonCurrentDeploy},
		{"/checks/*/version", reasonUndatedBlockIndex},
		{"/checks/*/sha256", reasonUndatedBlockIndex},
		{"/checks/*/results/*/check_words_moved", reasonUndatedBlockIndex},
		{"/checks/*/repo", reasonCheckRepository},
	},

	"GET /api/v1/search":         searchFields(),
	"GET /api/v1/search/results": searchFields(),
}

func issueListingFields(prefix string) []AbsentField {
	return []AbsentField{
		{prefix + "/route_status", reasonLiveness},
		{prefix + "/route_holder", reasonLiveness},
		{prefix + "/route_status_reason", reasonLiveness},
		{prefix + "/claim_liveness", reasonLiveness},
		{prefix + "/status_seq", reasonHandoverFacts},
		{prefix + "/legion_label_seq", reasonHandoverFacts},
		{prefix + "/legion_label_by", reasonHandoverFacts},
		{prefix + "/components/ids", reasonComponents},
		{prefix + "/components/unknown", reasonComponents},
	}
}

func eventLogFields() []AbsentField {
	return []AbsentField{
		{"/*/payload/referenced_by_count", reasonGraph},
		{"/*/payload/revision", reasonParts},
		{"/*/payload/options/*/id", reasonParts},
		{"/*/payload/answer/id", reasonParts},
		{"/*/payload/body", reasonBody},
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

func commentFields(prefix string) []AbsentField {
	return append(postFields(prefix, undatedCommentAttempt),
		AbsentField{prefix + "/anchor/orphaned", reasonAnchorOrphaned},
		AbsentField{prefix + "/anchor/block_id", reasonAnchorBlockID})
}

func messageFields(prefix string) []AbsentField {
	return postFields(prefix, undatedMessageAttempt)
}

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

func askWordingFields(prefix string) []AbsentField {
	return []AbsentField{
		{prefix + "/question", reasonAskWording},
		{prefix + "/options", reasonAskWording},
		{prefix + "/multiple", reasonAskWording},
		{prefix + "/urgency", reasonAskWording},
		{prefix + "/question_tree", reasonAskWording},
	}
}

func routeReachFields(prefix string) []AbsentField {
	return []AbsentField{
		{prefix + "/route_status", reasonLiveness},
		{prefix + "/route_holder", reasonLiveness},
		{prefix + "/route_status_reason", reasonLiveness},
	}
}

func documentFields(prefix string) []AbsentField {
	return []AbsentField{
		{prefix + "/approval/documents", reasonMigrationFill},
		{prefix + "/approval/content_sha256", reasonReviewHashFill},
		{prefix + "/approval/content_sha256_source", reasonReviewHashFill},
	}
}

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

func searchFields() []AbsentField {
	return []AbsentField{
		{"/results/*/href", reasonGraph},
		{"/results/*/snippet", reasonAskWording},
		{"/results/*/snippet_tree", reasonAskWording},
		{"/results/*/snippet_tree_task_comments", reasonAskWording},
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
