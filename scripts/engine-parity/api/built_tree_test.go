//go:build engineparity

package pmdoc

// The write of a tree a client built, held to the document bound (RenderBuiltTree, the writer of
// the route that writes a posted tree): whether it writes, or its refusal. write:markdown compares
// the bytes Render writes. It answers a tree input alone, since no stored text reaches it, and a
// revision without it leaves this file out.
func init() {
	parityTreeWriteFacts["built_tree"] = func(tree *Node) (any, error) {
		_, err := RenderBuiltTree(tree)
		return err == nil, err
	}
}
