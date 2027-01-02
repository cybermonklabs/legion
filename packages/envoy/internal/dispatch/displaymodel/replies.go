package displaymodel

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type ReplyBlockRead struct {
	model.ReplyBlock
	TextTree      DisplayTree `json:"text_tree,omitempty"`
	QuoteWithheld bool        `json:"quote_withheld,omitempty" description:"True where the reply quotes words that this answer leaves out, because the post they are of was deleted or because the caller does not see the project that they name. The thread is then one that a list of threads with person=in holds."`
	model.NamedDocument
}

// MentionRead is a mention with the time at which an edit or a retry added it.
type MentionRead struct {
	model.Mention
	AddedAt *time.Time `json:"added_at,omitempty"`
}

type SuggestionRead struct {
	model.Suggestion
	ReplaceWithTree DisplayTree `json:"replace_with_tree,omitempty"`
}

type ShapedComment struct {
	model.Comment
	Moved         bool                        `json:"moved,omitempty" description:"True on a comment that was a message: a reply in its thread goes to the mentions it was written with, those with no added_at."`
	Note          bool                        `json:"note,omitempty" description:"True where an agent wrote this root for the issue's people, as the request's note says. The server sets it too on an agent's message to nobody and on the reason an agent gives for an issue's state."`
	AddressedTo   string                      `json:"addressed_to,omitempty" description:"The one session or role that the comment was sent to as a message is: one a message route wrote or carried, or a person's comment on an issue, with no ask and no anchor, whose request gave one entry in mentions and a delivery. A reply that names nobody goes there. Left out where there is none."`
	Mentions      []MentionRead               `json:"mentions"`
	BodyTree      DisplayTree                 `json:"body_tree,omitempty"`
	Suggestion    *SuggestionRead             `json:"suggestion"`
	ReplyBlock    *ReplyBlockRead             `json:"reply_block"`
	CheckInReport *model.CommentCheckInReport `json:"check_in_report,omitempty"`
	model.NamedDocument
}

// EditedComment is the answer to an edit of a comment's words.
type EditedComment struct {
	ShapedComment
	WordsRevision string `json:"words_revision" description:"The revision of the comment's words, for the words_revision of the next edit."`
}
