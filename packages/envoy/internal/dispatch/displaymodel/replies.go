package displaymodel

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type ReplyBlockRead struct {
	model.ReplyBlock
	TextTree DisplayTree `json:"text_tree,omitempty"`
	model.NamedDocument
}

type SuggestionRead struct {
	model.Suggestion
	ReplaceWithTree DisplayTree `json:"replace_with_tree,omitempty"`
}

type ShapedComment struct {
	model.Comment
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

// DeletedComment is the answer to a delete of a comment: the comment as the delete leaves it.
type DeletedComment struct {
	model.Comment
	CheckInReport *model.CommentCheckInReport `json:"check_in_report,omitempty"`
}
