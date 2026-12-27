package pmdoc

import (
	"sort"

	"github.com/reearth/ygo/crdt"
)

type ClockRun struct {
	From uint64
	To   uint64
}

type AuthoredText map[string][]ClockRun

func AuthoredTextRuns(frag *crdt.YXmlFragment, client crdt.ClientID, since uint64, only map[string]struct{}) (AuthoredText, error) {
	authored := AuthoredText{}
	if err := authored.collect(frag, client, "", false, since, only, 1); err != nil {
		return nil, err
	}
	for block, runs := range authored {
		authored[block] = normalizeRuns(runs)
	}
	return authored, nil
}

// collect walks frag's children through EachChild, which builds no slice of them, so a walk that
// reads the text of a few blocks allocates nothing for the others it passes. It passes every
// element, to refuse one past MaxTreeDepth as Read does, and reads the text items of a block in
// only, of every block inside a top-level block in only (within), or of every block where only is
// nil.
func (a AuthoredText) collect(frag *crdt.YXmlFragment, client crdt.ClientID, block string, within bool, since uint64, only map[string]struct{}, depth int) (err error) {
	frag.EachChild(func(_ int, child crdt.XMLNode) bool {
		switch node := child.(type) {
		case *crdt.YXmlElement:
			if err = treeDepthError(depth); err != nil {
				return false
			}
			inner := block
			if value, ok := node.GetAttributeValue(BlockIDAttr); ok {
				if id, ok := value.(string); ok && id != "" {
					inner = id
				}
			}
			inside := within
			if depth == 1 && only != nil {
				_, inside = only[inner]
			}
			if err = a.collect(&node.YXmlFragment, client, inner, inside, since, only, depth+1); err != nil {
				return false
			}
		case *crdt.YXmlText:
			if node.Len() > 0 {
				if err = treeDepthError(depth); err != nil {
					return false
				}
			}
			if only != nil && !within {
				if _, wanted := only[block]; !wanted {
					return true
				}
			}
			for item := yTextStart(node); item != nil; item = item.Right {
				if item.Deleted || item.ID.Client != client || item.ID.Clock < since {
					continue
				}
				content, isString := item.Content.(*crdt.ContentString)
				if !isString {
					continue
				}
				a[block] = append(a[block], ClockRun{From: item.ID.Clock, To: item.ID.Clock + uint64(content.Len())})
			}
		}
		return true
	})
	return err
}

func (want AuthoredText) Missing(have AuthoredText) map[string]struct{} {
	missing := map[string]struct{}{}
	for block, runs := range want {
		if len(subtractRuns(runs, have[block])) > 0 {
			missing[block] = struct{}{}
		}
	}
	return missing
}

// Without is want with the runs of gone taken out of each block's runs; a block left with no run
// is not in the answer.
func (want AuthoredText) Without(gone AuthoredText) AuthoredText {
	left := make(AuthoredText, len(want))
	for block, runs := range want {
		if rest := subtractRuns(runs, gone[block]); len(rest) > 0 {
			left[block] = rest
		}
	}
	return left
}

func normalizeRuns(runs []ClockRun) []ClockRun {
	if len(runs) < 2 {
		return runs
	}
	sort.Slice(runs, func(i, j int) bool { return runs[i].From < runs[j].From })
	merged := runs[:1]
	for _, run := range runs[1:] {
		last := &merged[len(merged)-1]
		if run.From <= last.To {
			if run.To > last.To {
				last.To = run.To
			}
			continue
		}
		merged = append(merged, run)
	}
	return merged
}

func subtractRuns(runs, from []ClockRun) []ClockRun {
	if len(runs) == 0 {
		return nil
	}
	runs, from = normalizeRuns(runs), normalizeRuns(from)
	var rest []ClockRun
	index := 0
	for _, run := range runs {
		at := run.From
		for index < len(from) && from[index].To <= at {
			index++
		}
		for cursor := index; cursor < len(from) && from[cursor].From < run.To; cursor++ {
			if from[cursor].From > at {
				rest = append(rest, ClockRun{From: at, To: from[cursor].From})
			}
			if from[cursor].To > at {
				at = from[cursor].To
			}
		}
		if at < run.To {
			rest = append(rest, ClockRun{From: at, To: run.To})
		}
	}
	return rest
}

// BlocksGainingText is the ids of the blocks of after that gain text against prior, a BlockText of
// the document before, and the BlockText of after. A block no edit read carries no id, so it gains
// nothing and is in neither answer.
func BlocksGainingText(prior map[string]string, after *SparseDocument) (ids []string, text map[string]string) {
	text = map[string]string{}
	forEachBlockText(after.node(), func(id, own string) {
		if id == "" {
			return
		}
		text[id] = own
		was, held := prior[id]
		if !held {
			if own != "" {
				ids = append(ids, id)
			}
			return
		}
		if _, _, insert := simpleDiff(was, own); insert != "" {
			ids = append(ids, id)
		}
	})
	return ids, text
}

func BlockText(tree *Node) map[string]string {
	text := map[string]string{}
	forEachBlockText(tree, func(id, own string) {
		if id != "" {
			text[id] = own
		}
	})
	return text
}

func forEachBlockText(tree *Node, visit func(id, text string)) {
	if tree == nil {
		return
	}
	if tree.Type != "doc" && !isInlineNodeType(tree.Type) {
		visit(tree.ID(), ownInlineText(tree))
	}
	if tree.Type == "text" || isInlineNodeType(tree.Type) {
		return
	}
	for _, child := range tree.Children {
		forEachBlockText(child, visit)
	}
}

func ownInlineText(node *Node) string {
	own := ""
	for _, child := range node.Children {
		if child.Type != "text" {
			continue
		}
		if own == "" {
			own = child.Text
			continue
		}
		own += child.Text
	}
	return own
}
