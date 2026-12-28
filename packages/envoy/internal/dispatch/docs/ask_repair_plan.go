package docs

import (
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func askRepairStep(plan askRepairPlan) string {
	step := ", so delete the blocks to drop, all in one document edit (dispatch doc-edit, deleting a block " +
		"by its id; one edit holding one delete per block), which keeps the question's paragraphs and the " +
		"first list after them, and keeps the same of every decision nested in the blocks it keeps, deleting " +
		"whole a nested decision the rule leaves nothing of" +
		"; the blocks to delete are " + strings.Join(plan.drop, ", ")
	if plan.decision {
		step += "; a decision among them whose ask is still open cannot be deleted by a document edit, so " +
			"answer or resolve that ask, or repair the decision in the document editor, before this delete"
	}
	return step + "; then edit the ask"
}

type askRepairPlan struct {
	drop     []string
	decision bool
	blocked  error
	holder   bool
}

func planAskRepair(schema pmdoc.SchemaContext, tree, ask *pmdoc.Node) askRepairPlan {
	drop, changed := askRepairDrops(schema, ask)
	if len(drop) == 0 {
		return askRepairPlan{}
	}
	dropped := make(map[*pmdoc.Node]struct{}, len(drop))
	for _, node := range drop {
		dropped[node] = struct{}{}
	}
	repaired := asksByBlockID(schema, withoutNodes(tree, dropped))
	for _, id := range askHolderIDs(schema, tree, ask) {
		if node, found := repaired[id]; found {
			if reason := readAskBlockStrictlyForSchema(schema, node); reason != nil {
				return askRepairPlan{holder: true}
			}
		}
	}
	for _, id := range changed {
		if node, found := repaired[id]; found {
			if reason := readAskBlockStrictlyForSchema(schema, node); reason != nil {
				return askRepairPlan{blocked: reason}
			}
		}
	}
	return askRepairPlan{drop: droppedBlockIDs(ask, dropped), decision: dropsADecision(schema, dropped)}
}

func askRepairDrops(schema pmdoc.SchemaContext, ask *pmdoc.Node) (drop []*pmdoc.Node, changed []string) {
	if schema.AskContentError(ask) == nil {
		return nil, nil
	}
	kept := ask.Children
	if askBreaksItsOwnRule(schema, ask) {
		var own []*pmdoc.Node
		content, _ := schema.TypedContent(ask)
		own, kept = askBlocksToDrop(content)
		drop = append(drop, own...)
	}
	var nested []string
	for _, inner := range nestedAsks(schema, kept) {
		if askRepairKeepsNothingOfItsOwn(schema, inner) {
			drop = append(drop, inner)
			continue
		}
		innerDrop, innerChanged := askRepairDrops(schema, inner)
		drop = append(drop, innerDrop...)
		nested = append(nested, innerChanged...)
	}
	if len(drop) == 0 {
		return nil, nil
	}
	return drop, append([]string{ask.ID()}, nested...)
}

func askRepairKeepsNothingOfItsOwn(schema pmdoc.SchemaContext, ask *pmdoc.Node) bool {
	if !askBreaksItsOwnRule(schema, ask) {
		return false
	}
	content, _ := schema.TypedContent(ask)
	_, kept := askBlocksToDrop(content)
	return len(kept) == 0
}

func dropsADecision(schema pmdoc.SchemaContext, dropped map[*pmdoc.Node]struct{}) bool {
	for node := range dropped {
		if len(nestedAsks(schema, []*pmdoc.Node{node})) > 0 {
			return true
		}
	}
	return false
}

func askBreaksItsOwnRule(schema pmdoc.SchemaContext, ask *pmdoc.Node) bool {
	types := make([]*pmdoc.Node, len(ask.Children))
	for index, child := range ask.Children {
		if child != nil {
			types[index] = &pmdoc.Node{Type: child.Type}
		}
	}
	return schema.AskContentError(withChildren(ask, types)) != nil
}

func nestedAsks(schema pmdoc.SchemaContext, blocks []*pmdoc.Node) []*pmdoc.Node {
	var found []*pmdoc.Node
	var collect func(node *pmdoc.Node)
	collect = func(node *pmdoc.Node) {
		switch {
		case node == nil:
		case schema.TypeWaitsOnPerson(node.Type):
			found = append(found, node)
		default:
			for _, child := range node.Children {
				collect(child)
			}
		}
	}
	for _, block := range blocks {
		collect(block)
	}
	return found
}

func askBlocksToDrop(children []*pmdoc.Node) (drop, kept []*pmdoc.Node) {
	first := slices.IndexFunc(children, func(child *pmdoc.Node) bool {
		return child.Type == "paragraph" && strings.TrimSpace(pmdoc.TextContent(child)) != ""
	})
	if first < 0 {
		return children, nil
	}
	end := first
	for end < len(children) && children[end].Type == "paragraph" {
		end++
	}
	if end < len(children) && children[end].Type == "bullet_list" {
		end++
	}
	drop = make([]*pmdoc.Node, 0, len(children)-(end-first))
	drop = append(drop, children[:first]...)
	return append(drop, children[end:]...), children[first:end]
}

func withChildren(node *pmdoc.Node, children []*pmdoc.Node) *pmdoc.Node {
	copied := *node
	copied.Children = children
	return &copied
}

func withoutNodes(node *pmdoc.Node, dropped map[*pmdoc.Node]struct{}) *pmdoc.Node {
	if _, drop := dropped[node]; drop {
		return nil
	}
	if len(node.Children) == 0 {
		return node
	}
	children := make([]*pmdoc.Node, 0, len(node.Children))
	changed := false
	for _, child := range node.Children {
		kept := child
		if child != nil {
			kept = withoutNodes(child, dropped)
		}
		changed = changed || kept != child
		if kept != nil {
			children = append(children, kept)
		}
	}
	if !changed {
		return node
	}
	return withChildren(node, children)
}

func asksByBlockID(schema pmdoc.SchemaContext, tree *pmdoc.Node) map[string]*pmdoc.Node {
	found := map[string]*pmdoc.Node{}
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if !schema.TypeWaitsOnPerson(node.Type) {
			return true
		}
		if id := node.ID(); id != "" {
			found[id] = node
		}
		return true
	})
	return found
}

func askHolderIDs(schema pmdoc.SchemaContext, tree, ask *pmdoc.Node) []string {
	var holders []string
	var find func(node *pmdoc.Node, holding []string) bool
	find = func(node *pmdoc.Node, holding []string) bool {
		if node == ask {
			holders = holding
			return true
		}
		if schema.TypeWaitsOnPerson(node.Type) {
			if id := node.ID(); id != "" {
				holding = append(slices.Clone(holding), id)
			}
		}
		for _, child := range node.Children {
			if child != nil && find(child, holding) {
				return true
			}
		}
		return false
	}
	find(tree, nil)
	return holders
}

func droppedBlockIDs(ask *pmdoc.Node, dropped map[*pmdoc.Node]struct{}) []string {
	ids := make([]string, 0, len(dropped))
	var collect func(node *pmdoc.Node)
	collect = func(node *pmdoc.Node) {
		if _, drop := dropped[node]; drop {
			ids = append(ids, strconv.Quote(node.ID()))
			return
		}
		for _, child := range node.Children {
			if child != nil {
				collect(child)
			}
		}
	}
	collect(ask)
	return ids
}
