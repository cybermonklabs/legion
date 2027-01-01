package pmdoc

import "errors"

// BlockFault is why one block of a document is outside the schema. Block is the id that the document
// stores for it, and empty where it stores none. The words are those of Err alone, so a caller that
// names the block reads Block.
type BlockFault struct {
	Block string
	Err   error
}

func (e *BlockFault) Error() string { return e.Err.Error() }

func (e *BlockFault) Unwrap() error { return e.Err }

func faultOfBlock(node *Node, err error) error {
	if _, held := errors.AsType[*BlockFault](err); held || node == nil || isInlineNodeType(node.Type) {
		return err
	}
	id, stored := storedBlockID(node)
	if !stored {
		id = ""
	}
	return &BlockFault{Block: id, Err: err}
}
