package pmdoc

// Spellings is the spellings one write makes (Form.Spell), so that the write spells each of its
// trees once: a tree spelled again in the same form, its room included, is given the first
// spelling where it is the tree first spelled, node for node with each node's block id and the
// rung its markdown wrote it at (its seed, source), all of which a spelling turns on. It compares
// against a copy of each tree it spelled, so a write that changes a tree in place spells it again.
// A spelling given again shares its slices and its layout with the first, which no write changes.
// The zero Spellings is empty, and one Spellings is one write's: it is not safe for concurrent use.
type Spellings struct {
	spelled []spelledTree
}

// spelledTree is one spelling of Spellings: the form and a copy of the tree it spelled, and whether
// the spelling's tree was the tree given (Spell's tree where nothing of it is lost), which the
// tree given again stands in for.
type spelledTree struct {
	form     Form
	tree     *Node
	given    bool
	spelling DocumentSpelling
}

// Spell is form's spelling of tree (Form.Spell), the one s made already of the same tree in the
// same form where s made it. A tree holding no candidate is spelled each time, which renders
// nothing, and a spelling that fails is not kept.
func (s *Spellings) Spell(form Form, tree *Node) (DocumentSpelling, error) {
	for _, spelled := range s.spelled {
		if spelled.form == form && spelledAs(spelled.tree, tree) {
			spelling := spelled.spelling
			if spelled.given {
				spelling.Tree = tree
			}
			return spelling, nil
		}
	}
	spelling, err := form.Spell(tree)
	if err != nil || !spelling.Rendered {
		return spelling, err
	}
	s.spelled = append(s.spelled, spelledTree{form: form, tree: copySeeded(tree), given: spelling.Tree == tree, spelling: spelling})
	return spelling, nil
}

// Spelled is how many trees s spelled, each holding a candidate: a spelling given again is not
// counted.
func (s *Spellings) Spelled() int { return len(s.spelled) }

// spelledAs reports whether Spell writes b as it writes a: the same document, block ids included
// (EqualWithBlockIDs), with each node seeded at the same rungs.
func spelledAs(a, b *Node) bool {
	return equalNode(a, b, func(x, y *Node) bool { return x.source == y.source && attrsEqual(x.Attrs, y.Attrs) })
}

// copySeeded is a copy of node and everything under it, each node's seed included, which cloneNode
// leaves out.
func copySeeded(node *Node) *Node {
	if node == nil {
		return nil
	}
	out := &Node{Type: node.Type, Attrs: cloneAttrs(node.Attrs), Text: node.Text, Marks: cloneMarks(node.Marks), source: node.source}
	if len(node.Children) > 0 {
		out.Children = make([]*Node, len(node.Children))
		for index, child := range node.Children {
			out.Children[index] = copySeeded(child)
		}
	}
	return out
}
