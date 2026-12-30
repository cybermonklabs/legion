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
	BodyTree   DisplayTree     `json:"body_tree,omitempty"`
	Suggestion *SuggestionRead `json:"suggestion"`
	ReplyBlock *ReplyBlockRead `json:"reply_block"`
	model.NamedDocument
}
