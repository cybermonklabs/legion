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
