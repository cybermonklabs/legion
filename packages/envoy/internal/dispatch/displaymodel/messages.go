package displaymodel

import "github.com/sjawhar/envoy/internal/dispatch/model"

type ShapedMessage struct {
	model.Message
	BodyTree   DisplayTree     `json:"body_tree,omitempty"`
	ReplyBlock *ReplyBlockRead `json:"reply_block"`
	model.NamedDocument
}
