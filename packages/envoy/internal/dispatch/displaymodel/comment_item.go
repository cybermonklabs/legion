package displaymodel

import (
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// CommentItem is one comment as /api/v2 gives it, read alone or as a row of a list.
type CommentItem struct {
	ID          string        `json:"id"`
	IssueKey    *string       `json:"issue_key"`
	ArtifactID  *string       `json:"artifact_id"`
	Agent       *string       `json:"agent" description:"The agent whose direct conversation holds the comment, its own answers among them. A comment has one of issue_key, artifact_id and agent, and the other two are null."`
	BroadcastID *string       `json:"broadcast_id"`
	Author      model.Actor   `json:"author"`
	Body        string        `json:"body"`
	BodyTree    DisplayTree   `json:"body_tree,omitempty"`
	Anchor      *model.Anchor `json:"anchor"`
	model.AnchorPosition
	ReplyTo       *string         `json:"reply_to"`
	Answers       *string         `json:"answers"`
	AskID         *string         `json:"ask_id"`
	Turn          *string         `json:"turn"`
	State         *string         `json:"state" enum:"open,resolved" description:"Whether the thread below the comment is open. An accepted or a rejected suggestion is resolved. Null on a reply, on a comment under a question and on a post of a direct conversation, which have no state of their own."`
	ResolvedBy    *model.Actor    `json:"resolved_by"`
	ResolvedAt    *string         `json:"resolved_at"`
	CreatedAt     time.Time       `json:"created_at"`
	EditedAt      *string         `json:"edited_at"`
	DeletedAt     *time.Time      `json:"deleted_at"`
	DeletedBy     *model.Actor    `json:"deleted_by"`
	WordsRevision string          `json:"words_revision" description:"The revision of the comment's words. A PATCH that changes the text alone sends it as words_revision."`
	Suggestion    *SuggestionRead `json:"suggestion"`
	ReplyBlock    *ReplyBlockRead `json:"reply_block"`
	Moved         bool            `json:"moved,omitempty" description:"True on a comment that was a message: a reply in its thread goes to the mentions it was written with, those with no added_at."`
	AddressedTo   string          `json:"addressed_to,omitempty" description:"The one session or role that the comment was sent to as a message is. A reply that names nobody goes there. Left out where there is none."`
	Mentions      []MentionItem   `json:"mentions"`
	Deliveries    []DeliveryItem  `json:"deliveries,omitzero" description:"With include=deliveries: the comment's deliveries, one for each session or role that it was sent to. Empty where it was sent to nobody."`
	model.NamedDocument
}

// MentionItem is a session or a role that a comment names.
type MentionItem struct {
	Target   string     `json:"target"`
	Delivery string     `json:"delivery"`
	Agent    *string    `json:"agent" description:"The agent that the target reached when the comment was written."`
	AddedAt  *time.Time `json:"added_at,omitempty" description:"When an edit or a retry added the mention. Left out on one that the comment was written with."`
}

// DeliveryItem is one comment to one receiver.
type DeliveryItem struct {
	ID       string        `json:"id" description:"The id of the comment, a colon and the target: it stays the same when a role moves to another agent."`
	Target   string        `json:"target"`
	Attempts []AttemptItem `json:"attempts" description:"Each try to deliver the comment to the target, in the order of attempt."`
}

// AttemptItem is one try of a delivery.
type AttemptItem struct {
	Attempt        int                                `json:"attempt"`
	Delivery       string                             `json:"delivery"`
	Agent          *string                            `json:"agent" description:"The agent that the try went to. Null where the target reached none."`
	EnvelopeID     *string                            `json:"envelope_id"`
	Duplicate      bool                               `json:"duplicate"`
	State          string                             `json:"state"`
	Error          *string                            `json:"error"`
	ResolveError   *string                            `json:"resolve_error"`
	ReplyID        *string                            `json:"reply_id"`
	CreatedAt      time.Time                          `json:"created_at"`
	RequestedBy    *model.Actor                       `json:"requested_by,omitempty"`
	AcceptedAt     *time.Time                         `json:"accepted_at,omitempty"`
	AcceptedAs     *string                            `json:"accepted_as,omitempty"`
	WithdrawnAt    *time.Time                         `json:"withdrawn_at,omitempty"`
	Urgency        *string                            `json:"urgency,omitempty" closedset:"urgency"`
	ConnectedOnly  bool                               `json:"connected_only,omitempty"`
	CommandOutcome *model.SessionAnswerCommandOutcome `json:"command_outcome,omitempty"`
	FirstTriedAt   *time.Time                         `json:"first_tried_at,omitempty" description:"When Dispatch first tried to send this failed attempt; a try includes looking up the session. Left out where Dispatch never tried it, and wherever stopped_at is."`
	StoppedAt      *time.Time                         `json:"stopped_at,omitempty" description:"When Dispatch gave up sending this failed attempt. Left out where the attempt has not failed, where Dispatch had recorded it as sent or kept before it failed, and where Dispatch did not keep the time."`
}

// NewCommentItem is read, whose words are at revision, without its deliveries.
func NewCommentItem(read ShapedComment, revision string) CommentItem {
	item := CommentItem{
		ID: read.ID, IssueKey: read.IssueKey, ArtifactID: read.ArtifactID, Agent: read.DirectSessionID,
		BroadcastID: read.BroadcastID, Author: read.Author, Body: read.Body, BodyTree: read.BodyTree,
		Anchor: read.Anchor, AnchorPosition: read.AnchorPosition,
		ReplyTo: read.ReplyTo, Answers: read.Answers, AskID: read.AskID, Turn: read.Turn,
		State: commentState(read.Comment), ResolvedBy: read.ResolvedBy, ResolvedAt: read.ResolvedAt,
		CreatedAt: read.CreatedAt, EditedAt: read.EditedAt, DeletedAt: read.DeletedAt, DeletedBy: read.DeletedBy,
		WordsRevision: revision, Suggestion: read.Suggestion, ReplyBlock: read.ReplyBlock,
		Moved: read.Moved, AddressedTo: read.AddressedTo, Mentions: make([]MentionItem, len(read.Mentions)),
		NamedDocument: read.NamedDocument,
	}
	for index, mention := range read.Mentions {
		item.Mentions[index] = MentionItem{
			Target: mention.Target, Delivery: mention.Delivery, Agent: mention.SessionID, AddedAt: mention.AddedAt,
		}
	}
	return item
}

func commentState(comment model.Comment) *string {
	direct := comment.IssueKey == nil && comment.ArtifactID == nil
	if direct || comment.ReplyTo != nil || comment.AskID != nil {
		return nil
	}
	if comment.Resolved || comment.Suggestion != nil && comment.Suggestion.Accepted != nil {
		return new("resolved")
	}
	return new("open")
}

// DeliveryID is the id of the one delivery of comment to target.
func DeliveryID(comment, target string) string {
	return comment + ":" + target
}

// DeliveriesOf are the attempts to deliver comment, grouped by their target and never nil.
func DeliveriesOf(comment string, attempts []model.CommentDelivery) []DeliveryItem {
	deliveries := []DeliveryItem{}
	for _, attempt := range attempts {
		at := slices.IndexFunc(deliveries, func(delivery DeliveryItem) bool { return delivery.Target == attempt.Target })
		if at < 0 {
			at = len(deliveries)
			deliveries = append(deliveries, DeliveryItem{ID: DeliveryID(comment, attempt.Target), Target: attempt.Target})
		}
		deliveries[at].Attempts = append(deliveries[at].Attempts, AttemptItem{
			Attempt: attempt.Attempt, Delivery: attempt.Delivery, Agent: attempt.SessionID, EnvelopeID: attempt.EnvelopeID,
			Duplicate: attempt.Duplicate, State: attempt.State, Error: attempt.Error, ResolveError: attempt.ResolveError,
			ReplyID: attempt.ReplyID, CreatedAt: attempt.CreatedAt, RequestedBy: attempt.RequestedBy,
			AcceptedAt: attempt.AcceptedAt, AcceptedAs: attempt.AcceptedAs, WithdrawnAt: attempt.WithdrawnAt,
			Urgency: attempt.Urgency, ConnectedOnly: attempt.ConnectedOnly, CommandOutcome: attempt.CommandOutcome,
			FirstTriedAt: attempt.FirstTriedAt, StoppedAt: attempt.StoppedAt,
		})
	}
	return deliveries
}
