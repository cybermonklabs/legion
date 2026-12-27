package docs

import (
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// kept for one release: decisions-step
const decisionsPartTitle = "Decisions"

// kept for one release: decisions-step
const decisionsPartLevel = 2

// kept for one release: decisions-step
func headingLevel(node *pmdoc.Node) int {
	if node.Type != "heading" {
		return 0
	}
	return pmdoc.HeadingLevel(node)
}

// kept for one release: decisions-step
func decisionsPart(tree *pmdoc.Node) (int, int) {
	if tree == nil {
		return -1, -1
	}
	for index, child := range tree.Children {
		if headingLevel(child) != decisionsPartLevel ||
			!strings.EqualFold(strings.TrimSpace(pmdoc.TextContent(child)), decisionsPartTitle) {
			continue
		}
		end := index + 1
		for end < len(tree.Children) {
			if level := headingLevel(tree.Children[end]); level > 0 && level <= decisionsPartLevel {
				break
			}
			end++
		}
		return index, end
	}
	return -1, -1
}

// kept for one release: decisions-step
func hasDecisionsPart(tree *pmdoc.Node) bool {
	start, _ := decisionsPart(tree)
	return start >= 0
}

// kept for one release: decisions-step
func withoutDecisionsPartBlocks(tree *pmdoc.Node, drop func(*pmdoc.Node) bool, stepsHeading bool) (*pmdoc.Node, bool) {
	start, end := decisionsPart(tree)
	if start < 0 {
		return tree, false
	}
	kept := make([]*pmdoc.Node, 0, len(tree.Children))
	kept = append(kept, tree.Children[:start]...)
	part := make([]*pmdoc.Node, 0, end-start-1)
	for _, child := range tree.Children[start+1 : end] {
		if !drop(child) {
			part = append(part, child)
		}
	}
	took := len(part) < end-start-1
	if stepsHeading && len(part) == 0 {
		took = true
	} else {
		kept = append(kept, tree.Children[start])
		kept = append(kept, part...)
	}
	kept = append(kept, tree.Children[end:]...)
	if !took {
		return tree, false
	}
	copied := *tree
	copied.Children = kept
	return &copied, true
}

// kept for one release: decisions-step
func withoutAddedShapedPointers(tree *pmdoc.Node, added map[string][]string, decided map[string]bool) (*pmdoc.Node, bool) {
	return withoutAddedShapedPointersForSchema(pmdoc.CurrentSchemaContext(), tree, added, decided)
}

// kept for one release: decisions-step
func withoutAddedShapedPointersForSchema(schema pmdoc.SchemaContext, tree *pmdoc.Node, added map[string][]string, decided map[string]bool) (*pmdoc.Node, bool) {
	if len(added) == 0 {
		return tree, false
	}
	return withBlocksOfTypeChanged(tree, schema.TypeWaitsOnPerson, func(node *pmdoc.Node) (*pmdoc.Node, bool) {
		id := node.ID()
		taken := added[id]
		if len(taken) == 0 || !decided[id] {
			return node, false
		}
		held := shapedPointersOf(node)
		kept := make([]string, 0, len(held))
		for _, pointer := range held {
			if !slices.Contains(taken, pointer) {
				kept = append(kept, pointer)
			}
		}
		if len(kept) == len(held) {
			return node, false
		}
		return withShapedPointers(node, kept), true
	})
}

// kept for one release: decisions-step
const shapedAttribute = "shaped"

// kept for one release: decisions-step
func shapedPointersOf(node *pmdoc.Node) []string {
	held, _ := pmdoc.AskOf(node).Shaped()
	return slices.Clone(held)
}

// kept for one release: decisions-step
func withShapedPointers(node *pmdoc.Node, pointers []string) *pmdoc.Node {
	shown := *node
	shown.Attrs.Block = maps.Clone(node.Attrs.Block)
	view := pmdoc.AskOf(&shown)
	if len(pointers) == 0 {
		view.ClearShaped()
	} else {
		view.SetShaped(pointers)
	}
	return &shown
}

// kept for one release: decisions-step
type restoredShape struct {
	added []string
	moved map[string]string
}

// kept for one release: decisions-step
func (shape restoredShape) approvedBlock(node *pmdoc.Node) *pmdoc.Node {
	held := shapedPointersOf(node)
	if len(shape.moved) == 0 || len(held) == 0 {
		return node
	}
	pointers := make([]string, 0, len(held))
	for _, pointer := range held {
		if to, moved := shape.moved[pointer]; moved {
			pointer = to
		}
		if pointer != "" {
			pointers = appendUnique(pointers, pointer)
		}
	}
	return withShapedPointers(node, pointers)
}

// kept for one release: decisions-step
func (shape restoredShape) writtenBlock(node *pmdoc.Node) *pmdoc.Node {
	if len(shape.added) == 0 {
		return node
	}
	held := shapedPointersOf(node)
	count := len(held)
	kept := slices.DeleteFunc(held, func(pointer string) bool { return slices.Contains(shape.added, pointer) })
	if len(kept) == count {
		return node
	}
	return withShapedPointers(node, kept)
}

// kept for one release: decisions-step
func decidedAskBlocks(shown versionAsks) map[string]bool {
	decided := map[string]bool{}
	for id := range shown.nodes {
		if row, indexed := shown.rows[id]; indexed {
			decided[id] = row.State == asks.StateAnswered
			continue
		}
		if source, copied := shown.sources[id]; copied {
			decided[id] = source.ask.State == asks.StateAnswered
		}
	}
	return decided
}

// kept for one release: decisions-step
func restoredAskBlocks(approved, version *pmdoc.Node, written map[string]bool, shaped map[string]restoredShape) map[string]bool {
	return restoredAskBlocksForSchema(pmdoc.CurrentSchemaContext(), approved, version, written, shaped)
}

// kept for one release: decisions-step
func restoredAskBlocksForSchema(schema pmdoc.SchemaContext, approved, version *pmdoc.Node, written map[string]bool, shaped map[string]restoredShape) map[string]bool {
	start, end := decisionsPart(version)
	if start < 0 {
		return nil
	}
	before, _ := askNodesForSchema(schema, approved)
	restored := map[string]bool{}
	for _, child := range version.Children[start+1 : end] {
		id := child.ID()
		if !schema.TypeWaitsOnPerson(child.Type) || !written[id] {
			continue
		}
		if held, approvedHeld := before[id]; approvedHeld && !sameAskBytesForSchema(schema, shaped[id].approvedBlock(held), shaped[id].writtenBlock(child)) {
			continue
		}
		restored[id] = true
	}
	return restored
}

// kept for one release: decisions-step
func sameAskBytes(a, b *pmdoc.Node) bool {
	return sameAskBytesForSchema(pmdoc.CurrentSchemaContext(), a, b)
}

// kept for one release: decisions-step
func sameAskBytesForSchema(schema pmdoc.SchemaContext, a, b *pmdoc.Node) bool {
	first, err := askBytesForSchema(schema, a)
	if err != nil {
		return false
	}
	second, err := askBytesForSchema(schema, b)
	return err == nil && first == second
}

// kept for one release: decisions-step
func askBytes(node *pmdoc.Node) (string, error) {
	return askBytesForSchema(pmdoc.CurrentSchemaContext(), node)
}

// kept for one release: decisions-step
func askBytesForSchema(schema pmdoc.SchemaContext, node *pmdoc.Node) (string, error) {
	attrs := node.Attrs
	attrs.Block = maps.Clone(node.Attrs.Block)
	for _, name := range schema.ServerAttributes(node.Type) {
		delete(attrs.Block, name)
	}
	content, _ := schema.TypedContent(node)
	return schema.Render(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{{Type: node.Type, Attrs: attrs, Children: content}}})
}

// kept for one release: decisions-step
func blockMarkdown(node *pmdoc.Node) (string, error) {
	return pmdoc.Render(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{node}})
}

// kept for one release: decisions-step
var pointerLineLead = regexp.MustCompile(`^(see|see (the )?decisions (in|at)|(the )?decisions( this spec rests on)? (are|live) (in|at))?$`)

// kept for one release: decisions-step
func isPointerLine(node *pmdoc.Node, documents map[string]bool, origins text.Origins, count pmdoc.WholeRenderCount) bool {
	if node.Type != "paragraph" || len(documents) == 0 {
		return false
	}
	if count != nil {
		count()
	}
	markdown, err := blockMarkdown(node)
	if err != nil {
		return false
	}
	cited := text.Extract(markdown, origins)
	if len(cited) != 1 || cited[0].Kind != "artifact" || !documents[text.TargetID(cited[0])] {
		return false
	}
	words := strings.Fields(strings.TrimSuffix(strings.TrimSpace(markdown), "."))
	if len(words) == 0 || len(text.Extract(words[len(words)-1], origins)) != 1 {
		return false
	}
	return pointerLineLead.MatchString(strings.ToLower(strings.Join(words[:len(words)-1], " ")))
}
