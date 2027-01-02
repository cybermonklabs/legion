package displaymodel

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// CommentItem is one comment as /api/v2 gives it, read alone or as a row of a list.
type CommentItem struct {
	ID              string        `json:"id"`
	IssueKey        *string       `json:"issue_key"`
	ArtifactID      *string       `json:"artifact_id"`
	DirectSessionID *string       `json:"direct_session_id,omitempty" description:"The session whose direct conversation holds the comment, its own answers among them. Left out on a comment of an issue or of a document."`
	BroadcastID     *string       `json:"broadcast_id,omitempty" description:"The text to many agents that the comment is one copy of. Left out on every other comment."`
	Author          model.Actor   `json:"author"`
	Body            string        `json:"body"`
	BodyTree        DisplayTree   `json:"body_tree,omitempty"`
	Anchor          *model.Anchor `json:"anchor"`
	model.AnchorPosition
	ReplyTo       *string         `json:"reply_to"`
	Answers       *string         `json:"answers"`
	AskID         *string         `json:"ask_id"`
	Turn          *string         `json:"turn"`
	State         *string         `json:"state" enum:"open,resolved" description:"Whether the thread below the comment is open. An accepted or a rejected suggestion is resolved. Null on a reply, on a comment under a question and on a direct post, which have no state of their own."`
	ResolvedBy    *model.Actor    `json:"resolved_by"`
	ResolvedAt    *string         `json:"resolved_at"`
	CreatedAt     time.Time       `json:"created_at"`
	EditedAt      *string         `json:"edited_at"`
	DeletedAt     *time.Time      `json:"deleted_at"`
	DeletedBy     *model.Actor    `json:"deleted_by"`
	WordsRevision *string         `json:"words_revision" description:"The revision of the comment's words, for the words_revision of the next edit. Null on a comment whose words have none: its edit names none."`
	Suggestion    *SuggestionRead `json:"suggestion"`
	ReplyBlock    *ReplyBlockRead `json:"reply_block"`
	Mentions      []MentionItem   `json:"mentions" nullable:"false"`
	Deliveries    []DeliveryItem  `json:"deliveries,omitzero" description:"The comment's deliveries, one for each session or role that it was sent to. Empty where it was sent to nobody, and left out of a list that was not asked for them."`
	model.NamedDocument
}

// NewCommentItem is read, whose words are at revision, without its deliveries.
func NewCommentItem(read ShapedComment, revision string) CommentItem {
	item := CommentItem{
		ID: read.ID, IssueKey: read.IssueKey, ArtifactID: read.ArtifactID, Author: read.Author,
		DirectSessionID: read.DirectSessionID, BroadcastID: read.BroadcastID,
		Body: read.Body, BodyTree: read.BodyTree, Anchor: read.Anchor, AnchorPosition: read.AnchorPosition,
		ReplyTo: read.ReplyTo, Answers: read.Answers, AskID: read.AskID, Turn: read.Turn,
		State: commentState(read.Comment), ResolvedBy: read.ResolvedBy, ResolvedAt: read.ResolvedAt,
		CreatedAt: read.CreatedAt, EditedAt: read.EditedAt, DeletedAt: read.DeletedAt, DeletedBy: read.DeletedBy,
		WordsRevision: &revision, Suggestion: read.Suggestion, ReplyBlock: read.ReplyBlock,
		Mentions: make([]MentionItem, len(read.Mentions)), NamedDocument: read.NamedDocument,
	}
	for index, mention := range read.Mentions {
		item.Mentions[index] = MentionItem{Target: mention.Target, Delivery: mention.Delivery, Agent: mention.SessionID}
	}
	return item
}

func commentState(comment model.Comment) *string {
	if comment.ReplyTo != nil || comment.AskID != nil || comment.DirectSessionID != nil {
		return nil
	}
	if comment.Resolved || comment.Suggestion != nil && comment.Suggestion.Accepted != nil {
		return new("resolved")
	}
	return new("open")
}
