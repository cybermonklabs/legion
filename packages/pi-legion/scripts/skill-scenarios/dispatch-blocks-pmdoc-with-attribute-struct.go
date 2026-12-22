// This file is the skill-scenario rig's, not Dispatch's: one of the two forms of the block-id glue
// through which dispatch-blocks.go and dispatch-blocks-docs.go read and write a node's block id,
// the form for a commit whose pmdoc package declares Attrs as a struct, with the methods
// (n *Node) ID() string, which reads the block id it holds, and (n *Node) SetID(id string), which
// replaces it. dispatch-blocks-glue.ts blockIdGlue selects this form from those declarations, and
// dispatch-blocks.ts buildDispatchBlocks adds it to the pmdoc package (`go build -overlay`);
// dispatch-blocks-pmdoc-with-attribute-map.go is the other form. It holds the calls of Dispatch's
// own methods alone.

package pmdoc

// SkillScenariosBlockID is node's block id (Node.ID): "" where it holds none.
func SkillScenariosBlockID(node *Node) string {
	return node.ID()
}

// SkillScenariosSetBlockID gives node the block id id (Node.SetID), in place of any it holds, a
// malformed one among them.
func SkillScenariosSetBlockID(node *Node, id string) {
	node.SetID(id)
}
