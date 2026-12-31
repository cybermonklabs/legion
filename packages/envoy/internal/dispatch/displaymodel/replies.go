package displaymodel

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type ReplyBlockRead struct {
	model.ReplyBlock
	TextTree DisplayTree `json:"text_tree,omitempty"`
	model.NamedDocument
}

type ShapedComment struct {
	model.Comment
	BodyTree   DisplayTree     `json:"body_tree,omitempty"`
	ReplyBlock *ReplyBlockRead `json:"reply_block"`
	model.NamedDocument
}

// EditedComment is the answer to an edit of a comment's words.
type EditedComment struct {
	ShapedComment
	WordsRevision string `json:"words_revision" description:"The revision of the comment's words, for the words_revision of the next edit."`
}
