package model

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/checkinreport"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// DeletedPostMark reads a post's deleted_at and deleted_by columns into the mark every read of
// a deleted comment or message carries - the comment and message rows themselves, the event
// log's payloads, the Inbox's reply rows, a session's answers, the body history, the reference
// graph's comment and message nodes and their blocks' nodes (refs/node_loaders.go,
// refs/item_block_nodes.go), the block a reply quotes (refs.ReplyBlocks), an id prefix's
// candidates (refs/prefix.go) and a search hit (api.stampSearchPostMarks) - so that one decode
// stands behind all of them and no read of a deleted post can answer a mark of another shape. A
// deleted document's mark, the same two columns of its artifacts row, is read through it too: the
// row itself (docs.ScanArtifact), the document an ask's write would write
// (conversationkit's askServer.RefuseDeleted), a reference's document (nodes.loadArtifactsByRefKey), an issue
// summary's document (api/documents/issue_summary.go), a question map's document (refs.QuestionMap),
// the reference graph's document nodes (refs/node_loaders.go) and the names of a deleted document's
// blocks (refs/target_nodes.go). Both are nil for a post that stands, the time is answered in UTC as
// every other time a read answers is, and an author that deleted the post is read as the actor it
// was stored as. A mark with no actor stored (deleted_by null, which no delete of this build writes)
// is the time alone.
func DeletedPostMark(at *time.Time, by []byte) (*time.Time, *Actor, error) {
	if at == nil {
		return nil, nil, nil
	}
	deleted := at.UTC()
	if len(by) == 0 {
		return &deleted, nil, nil
	}
	var actor Actor
	if err := json.Unmarshal(by, &actor); err != nil {
		return nil, nil, fmt.Errorf("decode the actor that deleted a post: %w", err)
	}
	return &deleted, &actor, nil
}

// Comment is a collaboration comment, optionally with an edit suggestion. A comment
// replies to at most one of another comment (ReplyTo) or an ask (AskID). Comment
// threads store their root ID in ReplyTo, and ask threads store their ask ID in
// AskID, so both thread forms remain flat.
// Mention is one canonical session or role target resolved when its comment is created.
type Mention struct {
	Target    string  `json:"target"`
	Delivery  string  `json:"delivery"`
	SessionID *string `json:"session_id"`
	// AddedAt is the time of the edit that added the mention, or on an agent's answer of the Retry
	// that did, nil on one the comment was written with. A comment's read gives it; an event and a
	// frame do not, since a listener withholds a direct post's frame that holds a member it does not
	// know.
	AddedAt *time.Time `json:"-"`
}

// AddressedTo is the one session or role the comment was sent to as a message is, "" where it was
// sent so to none or to several.
func (c Comment) AddressedTo() string {
	target := ""
	for index := range c.Deliveries {
		attempt := &c.Deliveries[index]
		if !attempt.QueuesUnknownSession || attempt.Target == target {
			continue
		}
		if target != "" {
			return ""
		}
		target = attempt.Target
	}
	return target
}

// WrittenTo is the party the comment was written to: the one mention it was written with, nil where
// it was written with none or with several. A thread's recipient is its first post's, whichever
// mentions an edit adds, as an edit never gave a message a target.
func (c Comment) WrittenTo() *string {
	var target *string
	for index := range c.Mentions {
		if c.Mentions[index].AddedAt != nil {
			continue
		}
		if target != nil {
			return nil
		}
		target = &c.Mentions[index].Target
	}
	return target
}

// DeliveryTakenStatesSQL is the two states that mean the listener took the message, as the SQL
// list an `in` test over a comment_deliveries or message_deliveries state column takes, so every
// query that asks it reads one definition rather than each spelling the pair.
const DeliveryTakenStatesSQL = "('" + DeliveryStateSent + "', '" + DeliveryStateQueued + "')"

// DeliveryTaken reports whether state is one of the two that mean the listener took the message,
// the Go reading of DeliveryTakenStatesSQL.
func DeliveryTaken(state string) bool {
	return state == DeliveryStateSent || state == DeliveryStateQueued
}

// PersonWordsEventTypesSQL is the five event types that carry a person's words to a session, as
// the SQL list an `in` test over an event's type takes: an answer (ask.answered), a comment
// (comment.created), a new message (message.created), a reply to a message (message.answered),
// and an ask's resolution (ask.resolved). Each query that asks it reads this one definition: the
// rule for the window that the agents' answers read is measured over and its sessions
// (answerswindow.DeliveredPersonEvent and answerswindow.SessionsQuery), whose predicates test the
// type alone and so hold for every ask.resolved, and the stored publication keys with their actor
// test (PersonWordsSQL). event_delivery_schedule and the index events_person_words_with_declines
// spell the same list in SQL; a change of this list must update those predicates.
const PersonWordsEventTypesSQL = "('ask.answered', 'comment.created', 'message.created', 'message.answered', 'ask.resolved')"

// PersonWordsSQL is the actor-and-type condition of PersonWordsEventTypesSQL, over the events row
// named alias. It answers false, never null, for an actor with no kind, since
// event_recipients.person_words is not null. Store's recipient catch-up pass spells it in SQL
// because store cannot import model.
func PersonWordsSQL(alias string) string {
	return "(" + alias + ".actor->>'kind' = 'user' and " + alias + ".type in " + PersonWordsEventTypesSQL + ") is true"
}

// CommentDelivery records one attempt to deliver a mention to its resolved session.
//
// WriteReceipt is the taking session's own word on whether the post is saved in its conversation,
// and WriteReceiptAt when the database stored its present value. Nil where no receipt was
// promised, which says nothing either way: WriteReceiptPending once the take promised one,
// WriteReceiptWritten once the session reported the post saved, WriteReceiptNotWritten once it
// reported the post not in its conversation, and WriteReceiptUnconfirmed once Dispatch found the
// session gone with the promise still open, which says nothing either way.
type CommentDelivery struct {
	CommentID    string    `json:"comment_id"`
	Target       string    `json:"target"`
	Attempt      int       `json:"attempt"`
	Delivery     string    `json:"delivery"`
	SessionID    *string   `json:"session_id"`
	EnvelopeID   *string   `json:"envelope_id"`
	Duplicate    bool      `json:"duplicate"`
	State        string    `json:"state"`
	Error        *string   `json:"error"`
	ResolveError *string   `json:"resolve_error"`
	ReplyID      *string   `json:"reply_id"`
	CreatedAt    time.Time `json:"created_at"`
	// RequestedBy is the actor whose write opened the attempt: the person who wrote a direct post
	// or retried a mention, or the session a bearer's Retry named. Absent on an attempt that records
	// nobody, which no take reads as a person's.
	RequestedBy *Actor `json:"requested_by,omitempty"`
	// AcceptedAt and AcceptedAs record that the attempt's session took a direct post as
	// AcceptedAs, "user_turn" (PUT /comments/{id}/deliveries/{attempt}/state). At most one attempt
	// of a comment is ever accepted.
	AcceptedAt *time.Time `json:"accepted_at,omitempty"`
	AcceptedAs *string    `json:"accepted_as,omitempty"`
	// WithdrawnAt records that a Stop removed the post from the attempt's session queue.
	WithdrawnAt *time.Time `json:"withdrawn_at,omitempty"`
	// Urgency and ConnectedOnly are what the attempt's sends carry: the urgency a person set on a
	// direct post, and its ask that only a running session take it.
	Urgency       *string `json:"urgency,omitempty" closedset:"urgency"`
	ConnectedOnly bool    `json:"connected_only,omitempty"`
	// CommandOutcome is what the attempt's session reported of the command line the post held:
	// ran, refused or not_sent (SessionAnswerCommandOutcome).
	CommandOutcome       *SessionAnswerCommandOutcome `json:"command_outcome,omitempty"`
	WriteReceipt         *string                      `json:"write_receipt,omitempty" enum:"pending,unconfirmed,written,not_written"`
	WriteReceiptAt       *time.Time                   `json:"write_receipt_at,omitempty"`
	QueuesUnknownSession bool                         `json:"-"`

	FirstTriedAt *time.Time `json:"first_tried_at,omitempty" description:"When Dispatch first tried to send this failed attempt; a try includes looking up the session. Left out where Dispatch never tried it, and wherever stopped_at is."`
	StoppedAt    *time.Time `json:"stopped_at,omitempty" description:"When Dispatch gave up sending this failed attempt. Left out where the attempt has not failed, where Dispatch had recorded it as sent or kept before it failed, and where Dispatch did not keep the time."`
}

// CommentAcceptedEventPayload is `comment.accepted`: the session an attempt of a direct post went
// to took the post as AcceptedAs. It is never a second `comment.delivery` receipt; the attempt's
// send still appends its own. DirectSessionID is the conversation's session, which owns the event.
type CommentAcceptedEventPayload struct {
	CommentID       string `json:"comment_id"`
	Attempt         int    `json:"attempt"`
	SessionID       string `json:"session_id"`
	AcceptedAs      string `json:"accepted_as"`
	Target          string `json:"target"`
	DirectSessionID string `json:"direct_session_id,omitempty"`
}

// CommentWrittenEventPayload is `comment.written`: the write receipt of an attempt of a direct post
// moved forward (CommentDelivery.WriteReceipt). WriteReceipt is its new value and WriteReceiptAt
// when the database stored it. DirectSessionID is the conversation's session, which owns the event.
type CommentWrittenEventPayload struct {
	CommentID       string    `json:"comment_id"`
	Attempt         int       `json:"attempt"`
	SessionID       string    `json:"session_id"`
	Target          string    `json:"target"`
	DirectSessionID string    `json:"direct_session_id,omitempty"`
	WriteReceipt    string    `json:"write_receipt"`
	WriteReceiptAt  time.Time `json:"write_receipt_at"`
}

// CommentWithdrawnEventPayload is `comment.withdrawn`: a Stop removed the post from SessionID's
// queue, on the latest attempt to it. DirectSessionID is the session of the direct conversation
// the post is of, which owns the event where no issue and no document does; absent on an issue's
// or a document's comment.
type CommentWithdrawnEventPayload struct {
	CommentID       string `json:"comment_id"`
	Attempt         int    `json:"attempt"`
	SessionID       string `json:"session_id"`
	Target          string `json:"target"`
	TurnID          string `json:"turn_id"`
	DirectSessionID string `json:"direct_session_id,omitempty"`
}

type Comment struct {
	ID         string  `json:"id"`
	IssueKey   *string `json:"issue_key"`
	ArtifactID *string `json:"artifact_id"`
	// DirectSessionID is the session whose direct conversation holds the comment: set on each of
	// its posts (its root, a reply in it, a broadcast's copy, a side question), the session's own
	// replies among them, and null on a comment of an issue or of a document. A comment has
	// exactly one of IssueKey, ArtifactID and DirectSessionID.
	DirectSessionID *string `json:"direct_session_id"`
	BroadcastID     *string `json:"broadcast_id"`
	Moved           bool    `json:"-"`
	Note            bool    `json:"-"`
	Author          Actor   `json:"author"`
	Body            string  `json:"body"`
	Anchor          *Anchor `json:"anchor"`
	AnchorPosition
	ReplyTo        *string            `json:"reply_to"`
	Answers        *string            `json:"answers"`
	AskID          *string            `json:"ask_id"`
	Turn           *string            `json:"turn"`
	Resolved       bool               `json:"resolved"`
	ResolvedBy     *Actor             `json:"resolved_by"`
	ResolvedAt     *string            `json:"resolved_at"`
	EditedAt       *string            `json:"edited_at"`
	DeletedAt      *time.Time         `json:"deleted_at"`
	DeletedBy      *Actor             `json:"deleted_by"`
	Suggestion     *Suggestion        `json:"suggestion"`
	CreatedAt      time.Time          `json:"created_at"`
	Mentions       []Mention          `json:"mentions"`
	Deliveries     []CommentDelivery  `json:"deliveries"`
	ReplyBlock     *ReplyBlock        `json:"reply_block"`
	CheckInReport  *CheckInReportMark `json:"check_in_report,omitempty"`
	RepliesToBlock *string            `json:"-"`
	// BroadcastPosition is a broadcast copy's place in the order its sender listed the sessions
	// (comments.broadcast_position), which a broadcast's read orders its copies by; nil on every
	// other comment. No answer carries it.
	BroadcastPosition *int `json:"-"`
	// AnswerTarget is the target of the attempt that the comment, a session's answer or its
	// follow-up, answers, which a message's answer was written to; nil on every other comment. Only a
	// message route reads it.
	AnswerTarget *string   `json:"-"`
	Scope        TextScope `json:"-"`
}

// CheckInReportMark marks the comment that an agent session wrote as its report at a check-in: the
// check-in and the due time the report counts for. A comment and its events carry the mark alone;
// the fields are read from the text (Comment.CheckInReportRead), so no event carries words past
// its body's bound or words a delete removed.
type CheckInReportMark struct {
	CheckInID string    `json:"check_in_id"`
	DueAt     time.Time `json:"due_at" description:"The due time of the check-in that the report counts for. A check-in has one report for each due time."`
}

// CommentCheckInReport is the mark of a check-in report with the fields that its comment's text
// reads back as (checkinreport.Parse).
type CommentCheckInReport struct {
	CheckInReportMark
	Fields *checkinreport.Report `json:"fields,omitempty" description:"The report's fields as its text reads back. Absent where an edit of the text or a delete left no report in it; the comment then stays, with its text."`
}

// CheckInReportRead is the comment's check-in report as an answer gives it: the mark, and the
// fields that its body reads back as, none where the comment is deleted or its body reads as no
// report.
func (c Comment) CheckInReportRead() *CommentCheckInReport {
	if c.CheckInReport == nil {
		return nil
	}
	read := &CommentCheckInReport{CheckInReportMark: *c.CheckInReport}
	if fields, err := checkinreport.Parse(c.Body); err == nil && c.DeletedAt == nil {
		read.Fields = &fields
	}
	return read
}

// ReplyBlock is the block a reply answers: its node id ('<item kind>/<item id>#<block id>') and
// reference (none for a block of a direct message, which has no address), its id, its stored
// excerpt (its text as refs.BlockExcerpt cuts it, the last text it held once removed), and
// whether its item's current revision no longer holds it.
//
// EditedAt, DeletedAt and DeletedBy are the marks of the quoted post, read from its own row, so a
// read that prints the reply without its parent (GET /api/v1/comments/{id} or GET
// /api/v1/issues/{key}/messages/{id} of the reply, and GET /api/v2/comments/{id} or GET
// /api/v2/messages/{id}) still says the post was edited or deleted.
// EditedAt is the time its author last edited it, absent on a post nobody edited, as the delete
// mark is absent while the post stands: contracts' ReplyBlockSchema is held to this shape's
// document (dispatch-api-owned.ts) and must read a frame written before a mark as it did
// (dispatch-inbound-parity.test.ts), which together leave a mark optional, never null. DeletedAt
// and DeletedBy mark a comment or a message its author deleted: the delete clears every excerpt
// its blocks stored (refs.TombstoneItem), so the block reads removed with no text, and the mark
// is what says the post itself is gone rather than the one block. All three are absent on a part
// of an ask, which no correction marks. An event's reply_block keeps the marks the write that
// appended it read. A reply's delete event (comment.deleted, message.deleted) carries the block
// with every field but its text, quote and occurrence: its text is empty and the other two are
// absent, because a delete event carries no text of another post.
//
// Quote and Occurrence are the words of the block the reply quotes and which of their matches in
// the block's plain text they are, counted from 0, as the reply stored them
// (comments.replies_to_quote and replies_to_occurrence, and the same two of messages): both or
// neither, absent on a reply that quotes nothing, as the marks are absent where the post holds
// none. A read leaves both out once the quoted post is deleted (refs.ReplyBlocks), as they are
// words of that post, and QuoteWithheld then says that the reply stored a quote. Only the reads
// give it (api's replyBlockRead): an event's reply_block keeps to the fields of contracts' strict
// WrittenReplyBlockSchema.
type ReplyBlock struct {
	Node       string     `json:"node"`
	Ref        string     `json:"ref,omitempty"`
	BlockID    string     `json:"block_id"`
	Text       string     `json:"text"`
	Removed    bool       `json:"removed"`
	EditedAt   *time.Time `json:"edited_at,omitempty"`
	DeletedAt  *time.Time `json:"deleted_at,omitempty"`
	DeletedBy  *Actor     `json:"deleted_by,omitempty"`
	Quote      *string    `json:"quote,omitempty"`
	Occurrence *int       `json:"occurrence,omitempty"`
	Scope      TextScope  `json:"-"`

	QuoteWithheld bool `json:"-"`
}

// Suggestion carries a proposed document replacement and its resolution.
type Suggestion struct {
	ReplaceWith string `json:"replace_with"`
	Accepted    *bool  `json:"accepted"`
}

// EventBody is the body an event carries and whether that is only its first part. A body is
// bounded block by block now (itemblocks.Check, contracts.DispatchBlockUnits on each block and
// contracts.DispatchItemBlocks on how many blocks it holds), so one body can be far longer than
// any single NATS payload: an event carries the first contracts.DispatchEventBodyMax UTF-16
// units of it and says so, and every reader gets the rest from the server by reading the item
// itself (GET /api/v1/comments/{id} or GET /api/v2/comments/{id}, GET /api/v1/messages/{id} or GET
// /api/v2/messages/{id}).
//
// A body of at most that many units rides whole and answers false. A longer one is cut at the
// last blank line inside the bound, else at the last line break inside it, else at the last
// character boundary, and answers true; a cut that would leave nothing falls through to the rule
// after it. The head is text.HeadUnits16's, of whole characters, so a character whose UTF-16 form
// is a surrogate pair is carried whole or not at all, and a byte that is not valid UTF-8 reads as
// U+FFFD and counts as the one unit the JSON encoder writes for it.
func EventBody(body string) (string, bool) {
	return EventBodyWithin(body, contracts.DispatchEventBodyMax)
}

// EventBodyWithin is EventBody under a bound of its caller's, in UTF-16 units: the cut of an event
// that carries several texts under one share of contracts.DispatchEventBodyMax each
// (NodeChangedEventPayload).
func EventBodyWithin(body string, bound int) (string, bool) {
	head, cut := text.HeadUnits16(body, bound)
	if !cut {
		return body, false
	}
	if cut := strings.LastIndex(head, "\n\n"); cut > 0 {
		return head[:cut], true
	}
	if cut := strings.LastIndexByte(head, '\n'); cut > 0 {
		return head[:cut], true
	}
	return head, true
}

// CommentEventPayload is the wire payload of comment.* and suggestion.* events:
// the comment's own fields plus the anchored artifact's name. Comment is
// embedded so the JSON stays flat, which is the shape every consumer reads.
// NoBody marks a payload read from a stored one whose body is absent or null.
// Under is the canonical dispatch:// address of the node of its issue's conversation tree a
// `comment.created` names as the place its comment was written under, and empty on every
// other event and on a reply, which its reply fields place.
type CommentEventPayload struct {
	Comment
	NoBody             bool      `json:"-"`
	ReplyBlockProjects *[]string `json:"reply_block_projects,omitempty"`

	BodyTruncated            bool     `json:"body_truncated,omitempty"`
	ArtifactName             string   `json:"artifact_name"`
	ProjectKey               string   `json:"project_key,omitempty"`
	ArtifactSlug             string   `json:"artifact_slug,omitempty"`
	AskQuestion              string   `json:"ask_question,omitempty"`
	AskState                 string   `json:"ask_state,omitempty"`
	AskWaitingOn             string   `json:"ask_waiting_on,omitempty"`
	AskSessions              []string `json:"ask_sessions,omitzero"`
	ThreadRootID             string   `json:"thread_root_id,omitempty"`
	SuppressRoute            bool     `json:"suppress_route"`
	SuppressedRoute          string   `json:"suppressed_route,omitempty"`
	SuppressedRouteSessionID *string  `json:"suppressed_route_session_id,omitempty"`
	MentionsDecideRoutes     bool     `json:"mentions_decide_routes,omitempty"`
	ReferenceChangesPayload
	ThreadLogins   []string        `json:"thread_logins,omitzero"`
	RenamedVersion *RenamedVersion `json:"renamed_version,omitempty"`
	ClearedBlockID string          `json:"cleared_block_id,omitempty"`
	OrphanedBefore *bool           `json:"orphaned_before,omitempty"`
	Under          string          `json:"under,omitempty"`
}

// Message is a short update, optionally linked to an issue and threaded under another message.
type Message struct {
	ID             string            `json:"id"`
	IssueKey       *string           `json:"issue_key"`
	Author         Actor             `json:"author"`
	Body           string            `json:"body"`
	Target         *string           `json:"target"`
	InReplyTo      *string           `json:"in_reply_to"`
	BroadcastID    *string           `json:"broadcast_id"`
	CreatedAt      time.Time         `json:"created_at"`
	EditedAt       *time.Time        `json:"edited_at"`
	DeletedAt      *time.Time        `json:"deleted_at"`
	DeletedBy      *Actor            `json:"deleted_by"`
	Deliveries     []MessageDelivery `json:"deliveries"`
	ReplyBlock     *ReplyBlock       `json:"reply_block"`
	RepliesToBlock *string           `json:"-"`
	Scope          TextScope         `json:"-"`
}

// MessageEventPayload wraps a Message with the reply target's body preview (first 160
// characters, ReplyBody), or the preview of the block it names (ReplyBlock), so a reply can
// render "re: <preview>" without a second lookup. A reply's message.deleted carries neither
// preview: no ReplyBody, and the ReplyBlock with its routing fields and no text, since a delete
// event carries no text of another post. NoBody marks a payload read from a stored one whose body
// is absent or null.
type MessageEventPayload struct {
	Message
	NoBody        bool   `json:"-"`
	BodyTruncated bool   `json:"body_truncated,omitempty"`
	ReplyBody     string `json:"reply_body,omitempty"`
	ThreadTarget  string `json:"thread_target,omitempty"`
	ReferenceChangesPayload
	ThreadLogins []string `json:"thread_logins,omitzero"`
}

// MessageDeliveryEventPayload is the user-visible result of one target delivery attempt.
type MessageDeliveryEventPayload struct {
	MessageID string `json:"message_id"`
	Attempt   int    `json:"attempt"`
	Delivery  string `json:"delivery"`
	SessionID string `json:"session_id"`
	Target    string `json:"target"`
	Title     string `json:"title"`
	State     string `json:"state"`
	Duplicate bool   `json:"duplicate,omitempty"`
	Error     string `json:"error,omitempty"`
}

// MessageAcceptedEventPayload is `message.accepted`: the session an attempt went to took the
// message as AcceptedAs. It is never a second `message.delivery` receipt; the attempt's send
// still appends its own. Target is the message's own, `session:<recipient>` for a direct
// message, which is where an issue-less event takes its owner from.
type MessageAcceptedEventPayload struct {
	MessageID  string `json:"message_id"`
	Attempt    int    `json:"attempt"`
	SessionID  string `json:"session_id"`
	AcceptedAs string `json:"accepted_as"`
	Target     string `json:"target"`
}

// MessageWithdrawnEventPayload is message.withdrawn on the latest attempt to SessionID.
// Target is the original message target, including the session owning an issue-less event.
type MessageWithdrawnEventPayload struct {
	MessageID string `json:"message_id"`
	Attempt   int    `json:"attempt"`
	SessionID string `json:"session_id"`
	Target    string `json:"target"`
	TurnID    string `json:"turn_id"`
}
