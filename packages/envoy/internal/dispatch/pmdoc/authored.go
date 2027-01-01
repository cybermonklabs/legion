package pmdoc

import (
	"cmp"
	"math"
	"sort"
	"strings"

	"github.com/reearth/ygo/crdt"
)

type ClockRun struct {
	From uint64
	To   uint64
}

type AuthoredText map[string][]ClockRun

func AuthoredTextRuns(frag *crdt.YXmlFragment, client crdt.ClientID, since uint64, only map[string]struct{}) (AuthoredText, error) {
	authored := AuthoredText{}
	if err := authored.collect(frag, client, "", since, only, 1); err != nil {
		return nil, err
	}
	for block, runs := range authored {
		authored[block] = normalizeRuns(runs)
	}
	return authored, nil
}

// AuthoredTextSince is AuthoredTextRuns for every block, for a caller that knows that what stood in frag before
// clock since is no deeper than a document may be. It reads the top-level blocks that hold an item which client
// wrote at since or later. The caller keeps the document from changing.
func AuthoredTextSince(frag *crdt.YXmlFragment, client crdt.ClientID, since uint64) (AuthoredText, error) {
	written := crdt.NewIDSet()
	written.Add(client, since, math.MaxUint64-since)
	holding, _ := frag.ChildrenHolding(written)
	var wanted []int
	items := 0
	frag.EachChildItem(func(item crdt.ID, _ uint64, deleted bool) bool {
		if deleted {
			return true
		}
		if holding.HasID(item) {
			wanted = append(wanted, items)
		}
		items++
		return true
	})
	authored := AuthoredText{}
	children := 0
	var refused error
	frag.EachChild(func(index int, child crdt.XMLNode) bool {
		children++
		if len(wanted) > 0 && wanted[0] == index {
			wanted = wanted[1:]
			refused = authored.collectChild(child, client, "", since, nil, 1)
		}
		return refused == nil
	})
	if refused != nil {
		return nil, refused
	}
	if children != items {
		return AuthoredTextRuns(frag, client, since, nil)
	}
	for block, runs := range authored {
		authored[block] = normalizeRuns(runs)
	}
	return authored, nil
}

func (a AuthoredText) collect(frag *crdt.YXmlFragment, client crdt.ClientID, block string, since uint64, only map[string]struct{}, depth int) error {
	for _, child := range frag.Children() {
		if err := a.collectChild(child, client, block, since, only, depth); err != nil {
			return err
		}
	}
	return nil
}

func (a AuthoredText) collectChild(child crdt.XMLNode, client crdt.ClientID, block string, since uint64, only map[string]struct{}, depth int) error {
	countTreeWork(1)
	switch node := child.(type) {
	case *crdt.YXmlElement:
		if err := treeDepthError(depth); err != nil {
			return err
		}
		return a.collect(&node.YXmlFragment, client, cmp.Or(blockIDOf(node), block), since, only, depth+1)
	case *crdt.YXmlText:
		if node.Len() > 0 {
			if err := treeDepthError(depth); err != nil {
				return err
			}
		}
		if only != nil {
			if _, wanted := only[block]; !wanted {
				return nil
			}
		}
		if runs := authoredRuns(node, client, since); len(runs) > 0 {
			a[block] = append(a[block], runs...)
		}
	}
	return nil
}

func blockIDOf(node *crdt.YXmlElement) string {
	value, _ := node.GetAttributeValue(BlockIDAttr)
	id, _ := value.(string)
	return id
}

func authoredRuns(text *crdt.YXmlText, client crdt.ClientID, since uint64) []ClockRun {
	var runs []ClockRun
	for item := yTextStart(text); item != nil; item = item.Right {
		if item.Deleted || item.ID.Client != client || item.ID.Clock < since {
			continue
		}
		if content, isString := item.Content.(*crdt.ContentString); isString {
			runs = append(runs, ClockRun{From: item.ID.Clock, To: item.ID.Clock + uint64(content.Len())})
		}
	}
	return runs
}

// TextHolders are the elements and texts around one client's text in a document, outermost first.
type TextHolders []textHolder

type textHolder struct {
	item  crdt.ID
	block string
	inner TextHolders
}

// Holders answers the elements and texts around the runs of want in frag, where client wrote them at clock since
// or later. It reads the top-level blocks that hold a run, and answers false where frag no longer holds each run
// in its block. The caller keeps the document from changing.
func (want AuthoredText) Holders(frag *crdt.YXmlFragment, client crdt.ClientID, since uint64) (TextHolders, bool) {
	runs := crdt.NewIDSet()
	for _, written := range want {
		for _, run := range written {
			runs.Add(client, run.From, run.To-run.From)
		}
	}
	blocks, untraced := frag.ChildrenHolding(runs)
	if !untraced.IsEmpty() {
		return nil, false
	}
	walk := holderWalk{client: client, since: since, want: want, have: AuthoredText{}}
	holders, whole := walk.holders(frag, "", 1, blocks.HasID)
	return holders, whole && len(want.Missing(walk.have)) == 0
}

type holderWalk struct {
	client     crdt.ClientID
	since      uint64
	want, have AuthoredText
}

func (w *holderWalk) holders(frag *crdt.YXmlFragment, block string, depth int, reads func(crdt.ID) bool) (TextHolders, bool) {
	children := frag.Children()
	items, paired := childItems(frag, len(children))
	if !paired || len(children) > 0 && treeDepthError(depth) != nil {
		return nil, false
	}
	var holders TextHolders
	for index, child := range children {
		if reads != nil && !reads(items[index]) {
			continue
		}
		switch node := child.(type) {
		case *crdt.YXmlElement:
			id := blockIDOf(node)
			inner, whole := w.holders(&node.YXmlFragment, cmp.Or(id, block), depth+1, nil)
			if !whole {
				return nil, false
			}
			if len(inner) > 0 {
				holders = append(holders, textHolder{item: items[index], block: id, inner: inner})
			}
		case *crdt.YXmlText:
			if _, wanted := w.want[block]; !wanted {
				continue
			}
			if runs := authoredRuns(node, w.client, w.since); len(runs) > 0 {
				w.have[block] = append(w.have[block], runs...)
				holders = append(holders, textHolder{item: items[index]})
			}
		}
	}
	return holders, true
}

func childItems(frag *crdt.YXmlFragment, children int) ([]crdt.ID, bool) {
	items := make([]crdt.ID, 0, children)
	frag.EachChildItem(func(item crdt.ID, _ uint64, deleted bool) bool {
		if !deleted {
			items = append(items, item)
		}
		return true
	})
	return items, len(items) == children
}

// StandIn answers whether frag still holds each holder where it was, each element under the same block id. seen is
// the state vector of frag's document: a holder that this document has not seen stands, since nothing in it can
// have removed it. The caller keeps the document from changing.
func (holders TextHolders) StandIn(frag *crdt.YXmlFragment, seen crdt.StateVector) bool {
	known := make(map[crdt.ID]textHolder, len(holders))
	for _, holder := range holders {
		if holder.item.Clock < seen[holder.item.Client] {
			known[holder.item] = holder
		}
	}
	if len(known) == 0 {
		return true
	}
	children := frag.Children()
	items, paired := childItems(frag, len(children))
	if !paired {
		return false
	}
	standing := 0
	for index, child := range children {
		holder, held := known[items[index]]
		if !held {
			continue
		}
		if node, element := child.(*crdt.YXmlElement); element && (blockIDOf(node) != holder.block || !holder.inner.StandIn(&node.YXmlFragment, seen)) {
			return false
		}
		standing++
	}
	return standing == len(known)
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

func BlocksGainingText(prior map[string]string, after *Node) (ids []string, text map[string]string) {
	text = map[string]string{}
	forEachBlockText(after, func(id, own string) {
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
		if was == own {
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
	countTreeWork(1)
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
	texts := make([]string, 0, len(node.Children))
	for _, child := range node.Children {
		if child.Type == "text" {
			texts = append(texts, child.Text)
		}
	}
	return strings.Join(texts, "")
}
