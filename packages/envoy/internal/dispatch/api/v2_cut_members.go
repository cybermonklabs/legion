package api

// v2_cut_members.go is the /api/v2 shapes of the members an answer at a cut can leave out
// (asof.AbsentFields). Each such member is a field the marshaller
// leaves out only where nothing set it, which only an answer at a cut does: a pointer with
// omitempty for a member the present answers as a value, never null, and, for one the present may
// answer as null, a field an embedded pointer carries (openAPIThroughPointer), written null while
// that pointer is set. So dispatch-openapi-v2.json marks each optional, and every present answer
// holds each with the value it has now: each constructor here sets every such field. A model type
// that /api/v1 answers too keeps its own tags, so dispatch-openapi.json does not change: a small
// one is copied here field by field, in its order, and a /api/v2 shape that embeds a large one
// shadows the member with a field of its own (openAPIShadowed), which the marshaller writes after
// the fields of the type it embeds.

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// anchorV2 is a post's or an ask's anchor (model.Anchor) as /api/v2 answers it: its block id and
// whether its mark was gone are left out where a cut does not give them.
type anchorV2 struct {
	ArtifactID string `json:"artifact_id"`
	*AnchorBlockV2
	MarkID   string `json:"mark_id"`
	Version  int    `json:"version"`
	Quote    string `json:"quote"`
	Orphaned *bool  `json:"orphaned,omitempty"`
}

// AnchorBlockV2 carries an anchor's block id, null for an anchor that names no block.
type AnchorBlockV2 struct {
	BlockID *string `json:"block_id"`
}

// newAnchorV2 is anchor as /api/v2 answers it, nil for none.
func newAnchorV2(anchor *model.Anchor) *anchorV2 {
	if anchor == nil {
		return nil
	}
	orphaned := anchor.Orphaned
	return &anchorV2{
		ArtifactID: anchor.ArtifactID, AnchorBlockV2: &AnchorBlockV2{BlockID: anchor.BlockID},
		MarkID: anchor.MarkID, Version: anchor.Version, Quote: anchor.Quote, Orphaned: &orphaned,
	}
}

// replyBlockV2 is the block a reply answers (replyBlockRead) as /api/v2 answers it: its text and
// whether it was removed are left out where a cut does not give them.
type replyBlockV2 struct {
	Node       string            `json:"node"`
	Ref        string            `json:"ref,omitempty"`
	BlockID    string            `json:"block_id"`
	Text       *string           `json:"text,omitempty"`
	Removed    *bool             `json:"removed,omitempty"`
	EditedAt   *time.Time        `json:"edited_at,omitempty"`
	DeletedAt  *time.Time        `json:"deleted_at,omitempty"`
	DeletedBy  *model.Actor      `json:"deleted_by,omitempty"`
	Quote      *string           `json:"quote,omitempty"`
	Occurrence *int              `json:"occurrence,omitempty"`
	TextTree   model.DisplayTree `json:"text_tree,omitempty"`
}

// newReplyBlockV2 is block as /api/v2 answers it, nil for none. Its tree is the one the request's
// reader resolved into block, so it is built once the reader has resolved.
func newReplyBlockV2(block *replyBlockRead) *replyBlockV2 {
	if block == nil {
		return nil
	}
	text, removed := block.Text, block.Removed
	return &replyBlockV2{
		Node: block.Node, Ref: block.Ref, BlockID: block.BlockID, Text: &text, Removed: &removed,
		EditedAt: block.EditedAt, DeletedAt: block.DeletedAt, DeletedBy: block.DeletedBy,
		Quote: block.Quote, Occurrence: block.Occurrence, TextTree: block.TextTree,
	}
}

// The members of a delivery attempt that the present may answer as null, each carried by an
// embedded pointer, so an attempt a cut does not date leaves them out (asof.UndatedCommentAttempt,
// asof.UndatedMessageAttempt).
type (
	// DeliverySessionV2 carries the session a comment's attempt resolved to, null for none yet.
	DeliverySessionV2 struct {
		SessionID *string `json:"session_id"`
	}
	// DeliveryEnvelopeV2 carries the envelope an attempt's send minted, null for none.
	DeliveryEnvelopeV2 struct {
		EnvelopeID *string `json:"envelope_id"`
	}
	// DeliveryResolveErrorV2 carries why a comment's attempt resolved to no session, null for none.
	DeliveryResolveErrorV2 struct {
		ResolveError *string `json:"resolve_error"`
	}
	// DeliveryReplyV2 carries the reply that answered an attempt, null for none.
	DeliveryReplyV2 struct {
		ReplyID *string `json:"reply_id"`
	}
	// DeliveryRequesterV2 carries who opened a message's attempt, null where no record names one.
	DeliveryRequesterV2 struct {
		RequestedBy *model.Actor `json:"requested_by"`
	}
)

// commentDeliveryV2 is one attempt to deliver a comment's mention (model.CommentDelivery) as
// /api/v2 answers it.
type commentDeliveryV2 struct {
	CommentID string  `json:"comment_id"`
	Target    string  `json:"target"`
	Attempt   int     `json:"attempt"`
	Delivery  *string `json:"delivery,omitempty"`
	*DeliverySessionV2
	*DeliveryEnvelopeV2
	Duplicate bool    `json:"duplicate"`
	State     *string `json:"state,omitempty"`
	Error     *string `json:"error"`
	*DeliveryResolveErrorV2
	*DeliveryReplyV2
	CreatedAt *time.Time `json:"created_at,omitempty"`
}

// newCommentDeliveriesV2 is attempts as /api/v2 answers them, nil for nil.
func newCommentDeliveriesV2(attempts []model.CommentDelivery) []commentDeliveryV2 {
	if attempts == nil {
		return nil
	}
	answered := make([]commentDeliveryV2, len(attempts))
	for index := range attempts {
		attempt := &attempts[index]
		answered[index] = commentDeliveryV2{
			CommentID: attempt.CommentID, Target: attempt.Target, Attempt: attempt.Attempt, Delivery: &attempt.Delivery,
			DeliverySessionV2:      &DeliverySessionV2{SessionID: attempt.SessionID},
			DeliveryEnvelopeV2:     &DeliveryEnvelopeV2{EnvelopeID: attempt.EnvelopeID},
			Duplicate:              attempt.Duplicate,
			State:                  &attempt.State,
			Error:                  attempt.Error,
			DeliveryResolveErrorV2: &DeliveryResolveErrorV2{ResolveError: attempt.ResolveError},
			DeliveryReplyV2:        &DeliveryReplyV2{ReplyID: attempt.ReplyID},
			CreatedAt:              &attempt.CreatedAt,
		}
	}
	return answered
}

// messageDeliveryV2 is one attempt to reach a session with a message (model.MessageDelivery) as
// /api/v2 answers it.
type messageDeliveryV2 struct {
	MessageID string  `json:"message_id"`
	Attempt   int     `json:"attempt"`
	Delivery  *string `json:"delivery,omitempty"`
	SessionID *string `json:"session_id,omitempty"`
	*DeliveryEnvelopeV2
	Duplicate bool    `json:"duplicate"`
	State     *string `json:"state,omitempty"`
	Error     *string `json:"error"`
	*DeliveryReplyV2
	CreatedAt *time.Time `json:"created_at,omitempty"`
	*DeliveryRequesterV2
	AcceptedAt *time.Time `json:"accepted_at"`
	AcceptedAs *string    `json:"accepted_as"`
	// WithdrawnAt is when a stop removed the message from the attempt's session queue, left out,
	// as model.MessageDelivery leaves it out, for an attempt no stop withdrew, and at a cut before
	// the withdrawal (messageDeliveriesShadow).
	WithdrawnAt *time.Time `json:"withdrawn_at,omitempty"`
}

// newMessageDeliveriesV2 is attempts as /api/v2 answers them, nil for nil.
func newMessageDeliveriesV2(attempts []model.MessageDelivery) []messageDeliveryV2 {
	if attempts == nil {
		return nil
	}
	answered := make([]messageDeliveryV2, len(attempts))
	for index := range attempts {
		attempt := &attempts[index]
		answered[index] = messageDeliveryV2{
			MessageID: attempt.MessageID, Attempt: attempt.Attempt, Delivery: &attempt.Delivery, SessionID: &attempt.SessionID,
			DeliveryEnvelopeV2:  &DeliveryEnvelopeV2{EnvelopeID: attempt.EnvelopeID},
			Duplicate:           attempt.Duplicate,
			State:               &attempt.State,
			Error:               attempt.Error,
			DeliveryReplyV2:     &DeliveryReplyV2{ReplyID: attempt.ReplyID},
			CreatedAt:           &attempt.CreatedAt,
			DeliveryRequesterV2: &DeliveryRequesterV2{RequestedBy: attempt.RequestedBy},
			AcceptedAt:          attempt.AcceptedAt,
			AcceptedAs:          attempt.AcceptedAs,
			WithdrawnAt:         attempt.WithdrawnAt,
		}
	}
	return answered
}

// commentV2 is a comment as a /api/v2 read answers it (shapedComment): its body, its anchor's
// block id and mark, its attempts' undated members and the text of the block it answers are left
// out where a cut does not give them.
type commentV2 struct {
	shapedComment
	Body       *string             `json:"body,omitempty"`
	Anchor     *anchorV2           `json:"anchor"`
	Deliveries []commentDeliveryV2 `json:"deliveries"`
	ReplyBlock *replyBlockV2       `json:"reply_block"`
}

// newCommentsV2 is comments as a /api/v2 read answers them, an absent list staying absent. Each
// comment's trees are the ones the request's reader resolved into comments, so they are built once
// the reader has resolved.
func newCommentsV2(comments []shapedComment) []commentV2 {
	if comments == nil {
		return nil
	}
	answered := make([]commentV2, len(comments))
	for index := range comments {
		answered[index] = newCommentV2(comments[index])
	}
	return answered
}

// newCommentV2 is comment as a /api/v2 read answers it.
func newCommentV2(comment shapedComment) commentV2 {
	body := comment.Comment.Body
	return commentV2{
		shapedComment: comment, Body: &body, Anchor: newAnchorV2(comment.Comment.Anchor),
		Deliveries: newCommentDeliveriesV2(comment.Comment.Deliveries), ReplyBlock: newReplyBlockV2(comment.ReplyBlock),
	}
}

// messageV2 is a message as a /api/v2 read answers it (shapedMessage): its body, its attempts'
// undated members and the text of the block it answers are left out where a cut does not give
// them.
type messageV2 struct {
	shapedMessage
	Body       *string             `json:"body,omitempty"`
	Deliveries []messageDeliveryV2 `json:"deliveries"`
	ReplyBlock *replyBlockV2       `json:"reply_block"`
}

// newMessagesV2 is messages as a /api/v2 read answers them, an absent list staying absent, built
// once the request's reader has resolved their trees.
func newMessagesV2(messages []shapedMessage) []messageV2 {
	if messages == nil {
		return nil
	}
	answered := make([]messageV2, len(messages))
	for index := range messages {
		answered[index] = newMessageV2(messages[index])
	}
	return answered
}

// newMessageV2 is message as a /api/v2 read answers it.
func newMessageV2(message shapedMessage) messageV2 {
	body := message.Message.Body
	return messageV2{
		shapedMessage: message, Body: &body, Deliveries: newMessageDeliveriesV2(message.Message.Deliveries),
		ReplyBlock: newReplyBlockV2(message.ReplyBlock),
	}
}

// askThreadV2 is an ask's thread (askThread) as /api/v2 answers it, with include=thread: its
// replies as a /api/v2 read answers a comment, and the reach of its route left out where a cut
// does not give it.
type askThreadV2 struct {
	Replies   []commentV2               `json:"replies"`
	Edits     []askEditRead             `json:"edits"`
	Answers   []model.AskAnswerWithTree `json:"answers"`
	Followers []model.AskFollower       `json:"followers"`
	askReachV2
}

// askReachV2 is who besides the followers a person's answer and replies on an ask reach
// (askReach), the route's reach carried by an embedded pointer.
type askReachV2 struct {
	Claimant *string `json:"claimant"`
	Route    *string `json:"route"`
	*model.IssueRouteReach
}

// newAskThreadV2 is thread as /api/v2 answers it, nil for none, built once the request's reader
// has resolved its trees.
func newAskThreadV2(thread *askThread) *askThreadV2 {
	if thread == nil {
		return nil
	}
	reach := thread.IssueRouteReach
	return &askThreadV2{
		Replies: newCommentsV2(thread.Replies), Edits: thread.Edits, Answers: thread.Answers, Followers: thread.Followers,
		askReachV2: askReachV2{Claimant: thread.Claimant, Route: thread.Route, IssueRouteReach: &reach},
	}
}

// AskOptionsV2 carries an ask's options as an ask row answers them (shapedAsk's), so a cut that
// does not give the ask's wording leaves them out.
type AskOptionsV2 struct {
	Options []askOptionRead `json:"options"`
}

// askApprovalV2 is what an approval ask names (model.AskApproval) as /api/v2 answers it, its lead
// fields taken from its first document as model.AskApproval's MarshalJSON writes them: its
// documents are left out where a cut does not give them.
type askApprovalV2 struct {
	ArtifactID       string                      `json:"artifact_id"`
	Name             string                      `json:"name"`
	Version          int                         `json:"version"`
	RequestedVersion int                         `json:"requested_version"`
	Approved         *model.AskApprovalApproved  `json:"approved,omitempty"`
	Documents        []model.AskApprovalDocument `json:"documents,omitzero"`
}

// newAskApprovalV2 is approval as /api/v2 answers it, nil for none. A request names at least one
// document (asks_approval_kind_check), so its documents are never nil.
func newAskApprovalV2(approval *model.AskApproval) *askApprovalV2 {
	if approval == nil {
		return nil
	}
	answered := &askApprovalV2{
		ArtifactID: approval.ArtifactID, Name: approval.Name, Version: approval.Version,
		RequestedVersion: approval.RequestedVersion, Approved: approval.Approved, Documents: approval.Documents,
	}
	if len(approval.Documents) > 0 {
		lead := approval.Documents[0]
		answered.ArtifactID, answered.Name, answered.Version, answered.RequestedVersion = lead.ArtifactID, lead.Name, lead.Version, lead.RequestedVersion
	}
	return answered
}

// componentsV2 is an issue's component attachment (model.IssueComponents) as /api/v2 answers it:
// the components it names and those it names that no component holds are left out where a cut
// does not give them.
type componentsV2 struct {
	Mode string `json:"mode"`
	*ComponentListsV2
	Reason        *string `json:"reason"`
	InheritedFrom *string `json:"inherited_from"`
}

// ComponentListsV2 carries the components an issue's attachment names and those of them no
// component holds.
type ComponentListsV2 struct {
	IDs     []string `json:"ids"`
	Unknown []string `json:"unknown"`
}

// newComponentsV2 is components as /api/v2 answers them.
func newComponentsV2(components model.IssueComponents) componentsV2 {
	return componentsV2{
		Mode: components.Mode, ComponentListsV2: &ComponentListsV2{IDs: components.IDs, Unknown: components.Unknown},
		Reason: components.Reason, InheritedFrom: components.InheritedFrom,
	}
}

// issueSummaryV2 is an issue as GET /api/v2/issues lists it (model.IssueSummary): its route's
// reach, carried by an embedded pointer, and its components are left out where a cut does not give
// them.
type issueSummaryV2 struct {
	model.IssueSummary
	*model.IssueRouteReach
	Components componentsV2 `json:"components"`
}

// newIssueSummariesV2 is issues as GET /api/v2/issues lists them.
func newIssueSummariesV2(issues []model.IssueSummary) []issueSummaryV2 {
	if issues == nil {
		return nil
	}
	answered := make([]issueSummaryV2, len(issues))
	for index := range issues {
		reach := issues[index].IssueRouteReach
		answered[index] = issueSummaryV2{
			IssueSummary: issues[index], IssueRouteReach: &reach, Components: newComponentsV2(issues[index].Components),
		}
	}
	return answered
}

// artifactBlockV2 is one block of a document (model.ArtifactBlock) as /api/v2 answers it, with
// include=blocks: its id, its token, its anchored counts and the ids of a table's rows and cells
// are left out where a cut does not give them.
type artifactBlockV2 struct {
	ID         *string                     `json:"id,omitempty"`
	Type       string                      `json:"type"`
	From       int                         `json:"from"`
	To         int                         `json:"to"`
	Token      *string                     `json:"token,omitempty"`
	References *model.BlockReferences      `json:"references,omitempty"`
	Attributes []model.BlockAttributeValue `json:"attributes,omitempty"`
	Table      *blockTableV2               `json:"table,omitempty"`
	Embedding  string                      `json:"embedding,omitempty"`
}

// blockTableV2, blockTableRowV2 and blockTableCellV2 are a table block's rows and cells
// (model.BlockTable) as /api/v2 answers them.
type (
	blockTableV2 struct {
		Rows []blockTableRowV2 `json:"rows"`
	}
	blockTableRowV2 struct {
		ID    *string            `json:"id,omitempty"`
		Index int                `json:"index"`
		Cells []blockTableCellV2 `json:"cells"`
	}
	blockTableCellV2 struct {
		ID     *string `json:"id,omitempty"`
		Row    int     `json:"row"`
		Column int     `json:"column"`
		Header string  `json:"header"`
		Text   string  `json:"text"`
	}
)

// newArtifactBlocksV2 is blocks as /api/v2 answers them, nil for nil.
func newArtifactBlocksV2(blocks *[]model.ArtifactBlock) *[]artifactBlockV2 {
	if blocks == nil {
		return nil
	}
	var answered []artifactBlockV2
	if *blocks != nil {
		answered = make([]artifactBlockV2, len(*blocks))
	}
	for index := range *blocks {
		block := &(*blocks)[index]
		answered[index] = artifactBlockV2{
			ID: &block.ID, Type: block.Type, From: block.From, To: block.To, Token: &block.Token, References: &block.References,
			Attributes: block.Attributes, Table: newBlockTableV2(block.Table), Embedding: block.Embedding,
		}
	}
	return &answered
}

// newBlockTableV2 is table as /api/v2 answers it, nil for none.
func newBlockTableV2(table *model.BlockTable) *blockTableV2 {
	if table == nil {
		return nil
	}
	answered := &blockTableV2{}
	if table.Rows != nil {
		answered.Rows = make([]blockTableRowV2, len(table.Rows))
	}
	for index := range table.Rows {
		row := &table.Rows[index]
		answered.Rows[index] = blockTableRowV2{ID: &row.ID, Index: row.Index}
		if row.Cells != nil {
			answered.Rows[index].Cells = make([]blockTableCellV2, len(row.Cells))
		}
		for column := range row.Cells {
			cell := &row.Cells[column]
			answered.Rows[index].Cells[column] = blockTableCellV2{ID: &cell.ID, Row: cell.Row, Column: cell.Column, Header: cell.Header, Text: cell.Text}
		}
	}
	return answered
}

// searchResultV2 is one hit of a search (model.SearchResult) as GET /api/v2/search-results answers
// it: an ask hit's link and snippet are left out where a cut does not give them.
type searchResultV2 struct {
	model.SearchResult
	Snippet *string `json:"snippet,omitempty"`
	Href    *string `json:"href,omitempty"`
}

// newSearchResultsV2 is results as GET /api/v2/search-results answers them.
func newSearchResultsV2(results []model.SearchResult) []searchResultV2 {
	if results == nil {
		return nil
	}
	answered := make([]searchResultV2, len(results))
	for index := range results {
		answered[index] = searchResultV2{SearchResult: results[index], Snippet: &results[index].Snippet, Href: &results[index].Href}
	}
	return answered
}

// searchQueryReadingV2 is how a search read its query (model.SearchQueryReading) as GET
// /api/v2/search-results answers it: whether it broadened is left out at a cut, which never
// broadens.
type searchQueryReadingV2 struct {
	Operators []string `json:"operators"`
	Broadened *bool    `json:"broadened,omitempty"`
}

// newSearchQueryReadingV2 is reading as GET /api/v2/search-results answers it.
func newSearchQueryReadingV2(reading model.SearchQueryReading) searchQueryReadingV2 {
	broadened := reading.Broadened
	return searchQueryReadingV2{Operators: reading.Operators, Broadened: &broadened}
}

// sessionAnswerV2 is one answer a session was delivered (model.SessionAnswer) as GET
// /api/v2/agents/{session_id}/answers answers it: the question of the ask it answers is left out
// where a cut does not give the ask's wording.
type sessionAnswerV2 struct {
	model.SessionAnswer
	Ask *sessionAnswerAskV2 `json:"ask,omitempty"`
}

// sessionAnswerAskV2 is the ask an answer answers (model.SessionAnswerAsk) as /api/v2 answers it.
type sessionAnswerAskV2 struct {
	ID       string  `json:"id"`
	Question *string `json:"question,omitempty"`
}

// newSessionAnswersV2 is answers as GET /api/v2/agents/{session_id}/answers answers them.
func newSessionAnswersV2(answers []model.SessionAnswer) []sessionAnswerV2 {
	if answers == nil {
		return nil
	}
	answered := make([]sessionAnswerV2, len(answers))
	for index := range answers {
		answered[index] = sessionAnswerV2{SessionAnswer: answers[index]}
		if ask := answers[index].Ask; ask != nil {
			question := ask.Question
			answered[index].Ask = &sessionAnswerAskV2{ID: ask.ID, Question: &question}
		}
	}
	return answered
}
