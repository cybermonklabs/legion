package docs

// The counts-only inventory of LINUX-3425's transition assessment, part (5) "For a drained route"
// (dispatch://LINUX-3425/artifact/plan-md, block transition-assessment). It is a check script kept
// as evidence with its exact bytes, not merged (block delivery, "Check scripts"). It counts the
// stored documents whose room tree holds an item of LINUX-3425's class or LINUX-3830's shape, and
// the approved ones among them; and, split by plain item, checked task and unchecked task, the
// documents holding each item opening that LINUX-2406's root asked to count (transitionOpening).
// It reports counts and times only, never a document's text.
//
// Each document is loaded with PgVersioned.LoadDocument, which decodes it as a room load does, and
// its tree is read with pmdoc.Read of its prosemirror fragment. The class lives only in the room's
// tree: main writes its [empty paragraph, After] case as "- After", so versions and blocks cannot
// count the room's shape.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// transitionWrittenAsNothing restates the plan's paragraph shape: no node other than hardbreak.
// It does not call a writer's predicate.
func transitionWrittenAsNothing(node *pmdoc.Node) bool {
	if node.Type != "paragraph" {
		return false
	}
	for _, child := range node.Children {
		if child.Type != "hardbreak" {
			return false
		}
	}
	return true
}

// transitionClassItem restates LINUX-3425's class over the tree (plan v67, block class-writers,
// "The class, exactly"): a list_item whose first child is a paragraph written as nothing, and
// whose second child is any paragraph, empty or not. Later children do not decide membership.
func transitionClassItem(item *pmdoc.Node) bool {
	return item.Type == "list_item" && len(item.Children) >= 2 &&
		transitionWrittenAsNothing(item.Children[0]) && item.Children[1].Type == "paragraph"
}

// transitionLinux3830Item is LINUX-3830's writer shape, as its implementer gave it (Envoy message
// bf472948, 2026-12-14T00:57:23Z): a list_item whose spread is held true, with a child that is not
// its last and is a bullet_list or an ordered_list whose last child is a list_item holding exactly
// one child, a paragraph with no children; its checked state does not matter, and the child after
// the list may be any block.
func transitionLinux3830Item(item *pmdoc.Node) bool {
	if item.Type != "list_item" {
		return false
	}
	attrs, ok := item.Attrs.Core.(pmdoc.ListItemAttrs)
	if spread, held := attrs.Spread.Get(); !ok || !held || !spread {
		return false
	}
	for _, child := range item.Children[:max(len(item.Children)-1, 0)] {
		if (child.Type != "bullet_list" && child.Type != "ordered_list") || len(child.Children) == 0 {
			continue
		}
		last := child.Children[len(child.Children)-1]
		if last.Type == "list_item" && len(last.Children) == 1 &&
			last.Children[0].Type == "paragraph" && len(last.Children[0].Children) == 0 {
			return true
		}
	}
	return false
}

// transitionInventoryHolds is whether any node of tree, at any depth (in quotes, footnote
// definitions and typed blocks too), is an item of LINUX-3425's class and of LINUX-3830's shape.
func transitionInventoryHolds(tree *pmdoc.Node) (class, linux3830 bool) {
	var visit func(node *pmdoc.Node)
	visit = func(node *pmdoc.Node) {
		class = class || transitionClassItem(node)
		linux3830 = linux3830 || transitionLinux3830Item(node)
		for _, child := range node.Children {
			if class && linux3830 {
				return
			}
			visit(child)
		}
	}
	visit(tree)
	return class, linux3830
}

// transitionOpening is one of the openings of a list item that LINUX-2406's root asked LINUX-3425
// to count in live documents (dispatch://LINUX-2406/comment/10f3107a-1051-46d8-80e4-631d238cb927,
// dispatch://LINUX-2406/comment/a833fa23-b04c-4414-b4e9-8769515f468d). Each is an item's leading
// children followed by a paragraph that holds a node other than hardbreak. An empty paragraph holds
// no child at all.
type transitionOpening int

const (
	// transitionTwoEmpty: exactly two empty paragraphs.
	transitionTwoEmpty transitionOpening = iota
	// transitionThreeOrMoreEmpty: three or more empty paragraphs.
	transitionThreeOrMoreEmpty
	// transitionOneHardBreak: a first paragraph that holds exactly one hardbreak, not isInline.
	transitionOneHardBreak
	// transitionOneSoftBreak: a first paragraph that holds exactly one hardbreak with isInline
	// true, the editor's soft line break.
	transitionOneSoftBreak
	// transitionTwoOrMoreBreaks: a first paragraph that holds two or more hardbreaks and nothing
	// else, hard or soft.
	transitionTwoOrMoreBreaks
	transitionOpenings
)

var transitionOpeningNames = [transitionOpenings]string{"two-empty", "three-or-more-empty", "one-hard-break", "one-soft-break", "two-or-more-breaks"}

// transitionItemKind is a list item's kind by its checked attribute: held true, held false, or
// not held (a plain item).
type transitionItemKind int

const (
	transitionPlain transitionItemKind = iota
	transitionChecked
	transitionUnchecked
	transitionItemKinds
)

var transitionItemKindNames = [transitionItemKinds]string{"plain", "checked", "unchecked"}

func transitionItemKindOf(item *pmdoc.Node) transitionItemKind {
	attrs, _ := item.Attrs.Core.(pmdoc.ListItemAttrs)
	checked, held := attrs.Checked.Get()
	switch {
	case !held:
		return transitionPlain
	case checked:
		return transitionChecked
	default:
		return transitionUnchecked
	}
}

// transitionHoldsContent is a paragraph that holds a node other than hardbreak.
func transitionHoldsContent(node *pmdoc.Node) bool {
	return node.Type == "paragraph" && !transitionWrittenAsNothing(node)
}

// transitionOpeningOf is item's opening, where it has one of transitionOpenings.
func transitionOpeningOf(item *pmdoc.Node) (transitionOpening, bool) {
	if item.Type != "list_item" {
		return 0, false
	}
	children := item.Children
	empty := 0
	for empty < len(children) && children[empty].Type == "paragraph" && len(children[empty].Children) == 0 {
		empty++
	}
	switch {
	case empty >= 2:
		if empty == len(children) || !transitionHoldsContent(children[empty]) {
			return 0, false
		}
		if empty == 2 {
			return transitionTwoEmpty, true
		}
		return transitionThreeOrMoreEmpty, true
	case empty == 1 || len(children) < 2:
		return 0, false
	}
	first := children[0]
	if first.Type != "paragraph" || !transitionWrittenAsNothing(first) || !transitionHoldsContent(children[1]) {
		return 0, false
	}
	if len(first.Children) > 1 {
		return transitionTwoOrMoreBreaks, true
	}
	attrs, _ := first.Children[0].Attrs.Core.(pmdoc.HardbreakAttrs)
	if inline, held := attrs.IsInline.Get(); held && inline {
		return transitionOneSoftBreak, true
	}
	return transitionOneHardBreak, true
}

// transitionOpeningsHeld is which openings, of which item kinds, a tree holds at any depth.
type transitionOpeningsHeld [transitionOpenings][transitionItemKinds]bool

func transitionOpeningsOf(tree *pmdoc.Node) transitionOpeningsHeld {
	var held transitionOpeningsHeld
	var visit func(node *pmdoc.Node)
	visit = func(node *pmdoc.Node) {
		if opening, ok := transitionOpeningOf(node); ok {
			held[opening][transitionItemKindOf(node)] = true
		}
		for _, child := range node.Children {
			visit(child)
		}
	}
	visit(tree)
	return held
}

func (h transitionOpeningsHeld) String() string {
	var held []string
	for opening := range transitionOpenings {
		for kind := range transitionItemKinds {
			if h[opening][kind] {
				held = append(held, transitionOpeningNames[opening]+"/"+transitionItemKindNames[kind])
			}
		}
	}
	if len(held) == 0 {
		return "none"
	}
	return strings.Join(held, ",")
}

// transitionShapeCounts is how many documents hold an opening: in an item of each kind (a
// document can count under more than one kind), and, among the documents that hold it in any
// item, how many stand approved and how many are deleted.
type transitionShapeCounts struct {
	Plain, Checked, Unchecked, Approved, Deleted int
}

// transitionInventoryCounts is what the inventory reports: counts only.
type transitionInventoryCounts struct {
	Documents         int // the artifacts of kind doc
	NoStoredTree      int // no stored room history: no room has opened the document
	Unloadable        int // LoadDocument answered ErrDocumentUnloadable
	LoadFailed        int // LoadDocument answered another error
	TreeUnreadable    int // pmdoc.Read refused the room's tree
	Class             int // a room tree holding an item of LINUX-3425's class
	ClassApproved     int
	ClassDeleted      int
	Linux3830         int // a room tree holding an item of LINUX-3830's shape
	Linux3830Approved int
	Linux3830Deleted  int
	Both              int
	// DeletionsRead is whether the store has artifact_deletions to read the deleted counts from.
	// A schema older than that table holds no mark of a delete, so String writes its deleted
	// counts as not available rather than as 0.
	DeletionsRead bool
	Openings      [transitionOpenings]transitionShapeCounts
}

func (c transitionInventoryCounts) String() string {
	return fmt.Sprintf("documents=%d no-stored-tree=%d unloadable=%d load-failed=%d tree-unreadable=%d "+
		"class=%d class-approved=%d class-deleted=%s linux3830=%d linux3830-approved=%d linux3830-deleted=%s both=%d",
		c.Documents, c.NoStoredTree, c.Unloadable, c.LoadFailed, c.TreeUnreadable,
		c.Class, c.ClassApproved, c.deleted(c.ClassDeleted), c.Linux3830, c.Linux3830Approved, c.deleted(c.Linux3830Deleted), c.Both) +
		c.openingsString()
}

func (c transitionInventoryCounts) openingsString() string {
	var text strings.Builder
	for opening, shape := range c.Openings {
		fmt.Fprintf(&text, " %s=plain:%d,checked:%d,unchecked:%d,approved:%d,deleted:%s", transitionOpeningNames[opening],
			shape.Plain, shape.Checked, shape.Unchecked, shape.Approved, c.deleted(shape.Deleted))
	}
	return text.String()
}

func (c transitionInventoryCounts) deleted(count int) string {
	if !c.DeletionsRead {
		return "not-available"
	}
	return strconv.Itoa(count)
}

// transitionInventoryTimes is how long the inventory's reads took.
type transitionInventoryTimes struct {
	List, Loads, Slowest time.Duration
	Loaded               int
}

func (t transitionInventoryTimes) String() string {
	mean := time.Duration(0)
	if t.Loaded > 0 {
		mean = t.Loads / time.Duration(t.Loaded)
	}
	return fmt.Sprintf("list=%s loads=%s loaded=%d mean-load=%s slowest-load=%s", t.List, t.Loads, t.Loaded, mean, t.Slowest)
}

// transitionDeletedSQL is whether document a is deleted, on a schema that has artifact_deletions.
const transitionDeletedSQL = `exists (select 1 from artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null)`

// transitionInventoryDocuments lists each document, the first $1 by id where $1 is not null, with
// deleted, the SQL of whether it is deleted, and whether it stands approved as applyApprovals
// (api/reviews.go) decides it: its newest review in ReviewOrder is an approval of its latest
// version, and it is not retired.
func transitionInventoryDocuments(deleted string) string {
	return `
	select a.id::text,
	       ` + deleted + `,
	       coalesce((
	           select artifact_reviews.state = 'approved'
	              and artifact_reviews.version = (select max(v.number) from artifact_versions v where v.artifact_id = a.id)
	           from artifact_reviews
	           where artifact_reviews.artifact_id = a.id
	           order by ` + ReviewOrder + `
	           limit 1
	       ), false)
	       and not exists (select 1 from artifact_retirements r where r.artifact_id = a.id)
	from artifacts a
	where a.kind = 'doc'
	order by a.id
	limit $1`
}

// countTransitionInventory counts the first limit documents of database by id, or every document
// where limit is 0 or less. observe, where set, hears each document's outcome by its id alone.
func countTransitionInventory(ctx context.Context, database *store.Store, limit int, observe func(id, outcome string)) (transitionInventoryCounts, transitionInventoryTimes, error) {
	var counts transitionInventoryCounts
	var times transitionInventoryTimes
	var bound any
	if limit > 0 {
		bound = limit
	}
	type listed struct {
		id                string
		deleted, approved bool
	}
	started := time.Now()
	if err := database.Pool.QueryRow(ctx, `select to_regclass('artifact_deletions') is not null`).Scan(&counts.DeletionsRead); err != nil {
		return counts, times, fmt.Errorf("read whether the store has artifact_deletions: %w", err)
	}
	// Without the table the column is false for every document; String writes the deleted counts
	// as not available, so those zeros reach no report.
	deleted := "false"
	if counts.DeletionsRead {
		deleted = transitionDeletedSQL
	}
	rows, err := database.Pool.Query(ctx, transitionInventoryDocuments(deleted), bound)
	if err != nil {
		return counts, times, fmt.Errorf("list the documents: %w", err)
	}
	documents, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (listed, error) {
		var document listed
		err := row.Scan(&document.id, &document.deleted, &document.approved)
		return document, err
	})
	if err != nil {
		return counts, times, fmt.Errorf("list the documents: %w", err)
	}
	times.List = time.Since(started)
	versioned := NewPgVersioned(database)
	for _, document := range documents {
		counts.Documents++
		began := time.Now()
		loaded, err := versioned.LoadDocument(ctx, document.id)
		took := time.Since(began)
		times.Loads += took
		times.Slowest = max(times.Slowest, took)
		times.Loaded++
		outcome := ""
		switch {
		case errors.Is(err, ErrDocumentUnloadable):
			counts.Unloadable++
			outcome = "unloadable"
		case err != nil && ctx.Err() != nil:
			return counts, times, ctx.Err()
		case err != nil:
			counts.LoadFailed++
			outcome = "load-failed"
		case loaded.Doc == nil:
			counts.NoStoredTree++
			outcome = "no-stored-tree"
		}
		if outcome == "" {
			tree, err := pmdoc.Read(loaded.Doc.GetXmlFragment(fragmentName))
			if err != nil {
				counts.TreeUnreadable++
				outcome = "tree-unreadable"
			} else {
				class, linux3830 := transitionInventoryHolds(tree)
				openings := transitionOpeningsOf(tree)
				outcome = fmt.Sprintf("class=%t linux3830=%t openings=%s", class, linux3830, openings)
				for opening, kinds := range openings {
					shape := &counts.Openings[opening]
					shape.Plain += transitionCount(kinds[transitionPlain])
					shape.Checked += transitionCount(kinds[transitionChecked])
					shape.Unchecked += transitionCount(kinds[transitionUnchecked])
					if kinds[transitionPlain] || kinds[transitionChecked] || kinds[transitionUnchecked] {
						shape.Approved += transitionCount(document.approved)
						shape.Deleted += transitionCount(document.deleted)
					}
				}
				if class {
					counts.Class++
					counts.ClassApproved += transitionCount(document.approved)
					counts.ClassDeleted += transitionCount(document.deleted)
				}
				if linux3830 {
					counts.Linux3830++
					counts.Linux3830Approved += transitionCount(document.approved)
					counts.Linux3830Deleted += transitionCount(document.deleted)
				}
				counts.Both += transitionCount(class && linux3830)
			}
		}
		if observe != nil {
			observe(document.id, outcome)
		}
	}
	return counts, times, nil
}

func transitionCount(holds bool) int {
	if holds {
		return 1
	}
	return 0
}

// transitionJSONNode is ProseMirror's JSON form of a node.
type transitionJSONNode struct {
	Type    string               `json:"type"`
	Attrs   map[string]any       `json:"attrs"`
	Content []transitionJSONNode `json:"content"`
	Text    string               `json:"text"`
	Marks   []struct {
		Type  string         `json:"type"`
		Attrs map[string]any `json:"attrs"`
	} `json:"marks"`
}

// transitionXML writes nodes into fragment as y-prosemirror writes a ProseMirror tree into the
// room: an element per node with each attribute that is not null, and one text node per run of
// text nodes, each run's marks as its formatting (the witness's writerTransitionXML).
func transitionXML(txn *crdt.Transaction, fragment *crdt.YXmlFragment, nodes []transitionJSONNode) {
	for index := 0; index < len(nodes); {
		if nodes[index].Type == "text" {
			var delta []crdt.Delta
			for ; index < len(nodes) && nodes[index].Type == "text"; index++ {
				var attributes crdt.Attributes
				for _, mark := range nodes[index].Marks {
					if attributes == nil {
						attributes = crdt.Attributes{}
					}
					markAttrs := mark.Attrs
					if markAttrs == nil {
						markAttrs = map[string]any{}
					}
					attributes[mark.Type] = markAttrs
				}
				delta = append(delta, crdt.Delta{Op: crdt.DeltaOpInsert, Insert: nodes[index].Text, Attributes: attributes})
			}
			text := crdt.NewYXmlText()
			text.ApplyDelta(txn, delta)
			fragment.InsertText(txn, fragment.Len(), text)
			continue
		}
		node := nodes[index]
		element := crdt.NewYXmlElement(node.Type)
		for name, value := range node.Attrs {
			if value != nil {
				element.SetAttributeValue(txn, name, value)
			}
		}
		transitionXML(txn, &element.YXmlFragment, node.Content)
		fragment.InsertElement(txn, fragment.Len(), element)
		index++
	}
}

// transitionDecode reads a ProseMirror JSON document as the room would hold it.
func transitionDecode(t *testing.T, raw json.RawMessage) *pmdoc.Node {
	t.Helper()
	var node transitionJSONNode
	if err := json.Unmarshal(raw, &node); err != nil {
		t.Fatalf("decode a seed: %v", err)
	}
	doc := crdt.New()
	fragment := doc.GetXmlFragment(fragmentName)
	doc.Transact(func(txn *crdt.Transaction) { transitionXML(txn, fragment, node.Content) }, nil)
	var tree *pmdoc.Node
	var err error
	doc.Transact(func(txn *crdt.Transaction) { tree, err = pmdoc.ReadInTransaction(txn, fragment) }, nil)
	if err != nil {
		t.Fatalf("read a seed as the room holds it: %v", err)
	}
	return tree
}

// The predicates' first case: each class row of block class-writers' step 1 (render_test.go's
// TestAnItemsEmptyFirstParagraphBeforeAParagraphIsWritten, built here as that test builds it: a
// seed read by pmdoc.Parse, then the editor's edits) is selected; each of its control rows that is
// not of the class is rejected; and the RenderExchange case, which holds a class tree, is selected,
// since it is a byte-stability control and not a negative case. LINUX-3830's shape gets rows of its
// own, written from its implementer's predicate.
func TestTransitionInventoryPredicates(t *testing.T) {
	t.Parallel()
	parse := func(t *testing.T, markdown string) *pmdoc.Node {
		t.Helper()
		doc, err := pmdoc.Parse(markdown)
		if err != nil {
			t.Fatalf("Parse(%q): %v", markdown, err)
		}
		return doc
	}
	type edit func(t *testing.T, doc *pmdoc.Node)
	// textHolding is the first text under doc holding word, in document order, and its parent.
	textHolding := func(t *testing.T, doc *pmdoc.Node, word string) (text, parent *pmdoc.Node) {
		t.Helper()
		var find func(node *pmdoc.Node) bool
		find = func(node *pmdoc.Node) bool {
			for _, child := range node.Children {
				if child.Type == "text" && strings.Contains(child.Text, word) {
					text, parent = child, node
					return true
				}
				if find(child) {
					return true
				}
			}
			return false
		}
		if !find(doc) {
			t.Fatalf("no text holds %q", word)
		}
		return text, parent
	}
	deleting := func(word string) edit {
		return func(t *testing.T, doc *pmdoc.Node) {
			text, parent := textHolding(t, doc, word)
			text.Text = strings.Replace(text.Text, word, "", 1)
			if text.Text == "" {
				kept := parent.Children[:0]
				for _, child := range parent.Children {
					if child != text {
						kept = append(kept, child)
					}
				}
				parent.Children = kept
				if len(parent.Children) == 0 {
					parent.Children = nil
				}
			}
		}
	}
	var tightening edit = func(t *testing.T, doc *pmdoc.Node) {
		var visit func(node *pmdoc.Node)
		visit = func(node *pmdoc.Node) {
			switch attrs := node.Attrs.Core.(type) {
			case pmdoc.ListItemAttrs:
				attrs.Spread = pmdoc.Some(false)
				node.Attrs.Core = attrs
			case pmdoc.BulletListAttrs:
				attrs.Spread = pmdoc.Some(false)
				node.Attrs.Core = attrs
			case pmdoc.OrderedListAttrs:
				attrs.Spread = pmdoc.Some(false)
				node.Attrs.Core = attrs
			}
			for _, child := range node.Children {
				visit(child)
			}
		}
		visit(doc)
	}
	// insertingBreaks empties word's paragraph and appends count hard breaks to it, the one at
	// soft (an index, or -1 for none) a soft line break (isInline).
	insertingBreaks := func(word string, count, soft int) edit {
		return func(t *testing.T, doc *pmdoc.Node) {
			_, paragraph := textHolding(t, doc, word)
			deleting(word)(t, doc)
			for index := range count {
				paragraph.Children = append(paragraph.Children, &pmdoc.Node{Type: "hardbreak", Attrs: pmdoc.Attrs{Core: pmdoc.HardbreakAttrs{IsInline: pmdoc.Some(index == soft)}}})
			}
		}
	}
	const calloutOpening = `:::callout{#c1 kind="note" title="T"}`
	type row struct {
		name, seed string
		edits      []edit
	}
	var classRows []row
	for _, item := range []struct{ name, box string }{{"a plain item", ""}, {"an unchecked task", "[ ] "}, {"a checked task", "[x] "}} {
		seed := "- " + item.box + "X\n\n  After\n"
		classRows = append(classRows,
			row{item.name + ", spread", seed, []edit{deleting("X")}},
			row{item.name + ", tight", seed, []edit{deleting("X"), tightening}},
			row{item.name + " in a quote", "> - " + item.box + "X\n>\n>   After\n", []edit{deleting("X")}},
			row{item.name + " under `1.`", "1. " + item.box + "X\n\n   After\n", []edit{deleting("X")}})
		for _, run := range []struct {
			name   string
			count  int
			breaks bool
		}{{"two empty paragraphs", 2, false}, {"three empty paragraphs", 3, false}, {"a paragraph of one hard break and one of two", 2, true}} {
			words := []string{"X", "Y", "Z"}[:run.count]
			var edits []edit
			for index, word := range words {
				if run.breaks {
					edits = append(edits, insertingBreaks(word, index+1, -1))
				} else {
					edits = append(edits, deleting(word))
				}
			}
			name := item.name + ", " + run.name
			top := "- " + item.box + strings.Join(words, "\n\n  ") + "\n\n  After\n"
			classRows = append(classRows,
				row{name + ", top level", top, edits},
				row{name + ", in a quote", "> " + strings.ReplaceAll(strings.TrimSuffix(top, "\n"), "\n", "\n> ") + "\n", edits},
				row{name + ", under `1.`", "1. " + item.box + strings.Join(words, "\n\n   ") + "\n\n   After\n", edits})
		}
		// The second paragraph need not hold words, nor must another block follow the run.
		classRows = append(classRows,
			row{item.name + ", only two empty paragraphs", "- " + item.box + "X\n\n  Y\n", []edit{deleting("X"), deleting("Y")}},
			row{item.name + ", two empty paragraphs then code", "- " + item.box + "X\n\n  Y\n\n  ```\n  c\n  ```\n", []edit{deleting("X"), deleting("Y")}})
	}
	headingBreak := func(t *testing.T, doc *pmdoc.Node) {
		_, heading := textHolding(t, doc, "h w")
		if heading.Type != "heading" {
			t.Fatalf("the heading seed made a %s, want a heading", heading.Type)
		}
		heading.Children = []*pmdoc.Node{
			{Type: "text", Text: "h"},
			{Type: "hardbreak", Attrs: pmdoc.Attrs{Core: pmdoc.HardbreakAttrs{IsInline: pmdoc.Some(false)}}},
			{Type: "text", Text: "w"},
		}
	}
	classRows = append(classRows, []row{
		{"under the other bullet", "- A\n* X\n\n  After\n", []edit{deleting("X")}},
		{"ordered, spread", "1. X\n\n   After\n", []edit{deleting("X")}},
		{"ordered, tight", "1. X\n\n   After\n", []edit{deleting("X"), tightening}},
		{"in a quote, spread", "> - X\n>\n>   After\n", []edit{deleting("X")}},
		{"in a quote, tight", "> - X\n>\n>   After\n", []edit{deleting("X"), tightening}},
		{"a sub-item under words", "- P\n  - X\n\n    After\n", []edit{deleting("X")}},
		{"the first item of a sublist right after a table's last row in a tight item",
			"- P\n\n  | a |\n  | - |\n  | b |\n\n  - X\n\n    After\n", []edit{deleting("X"), tightening}},
		{"the first item of a sublist under an empty item", "- X\n  - Y\n\n    After\n", []edit{deleting("X"), deleting("Y")}},
		{"a first paragraph of one hard break", "- X\n\n  After\n", []edit{insertingBreaks("X", 1, -1)}},
		{"a first paragraph of two hard breaks", "- X\n\n  After\n", []edit{insertingBreaks("X", 2, -1)}},
		{"a first paragraph of one soft break", "- X\n\n  After\n", []edit{insertingBreaks("X", 1, 0)}},
		{"a first paragraph of a hard and a soft break", "- X\n\n  After\n", []edit{insertingBreaks("X", 2, 1)}},
		{"two empty paragraphs before After", "- X\n\n  Y\n\n  After\n", []edit{deleting("X"), deleting("Y")}},
		{"a hard-break paragraph, an empty paragraph, then After",
			"- X\n\n  Y\n\n  After\n", []edit{insertingBreaks("X", 1, -1), deleting("Y")}},
		{"a tight item holding a sublist after After", "- X\n\n  After\n\n  - c\n", []edit{deleting("X"), tightening}},
		{"a tight item holding code after After", "- X\n\n  After\n\n  ```\n  x\n  ```\n", []edit{deleting("X"), tightening}},
		{"a tight item holding a typed block of a paragraph and a list after After",
			"- X\n\n  After\n\n  " + calloutOpening + "\n  x\n\n  - y\n  :::\n", []edit{deleting("X"), tightening}},
		{"two empty paragraphs then a list starting at 2, tight",
			"- X\n\n  Y\n\n  2. c\n", []edit{deleting("X"), deleting("Y"), tightening}},
		{"two empty paragraphs then a list whose first item is empty, tight",
			"- X\n\n  Y\n\n  - Z\n", []edit{deleting("X"), deleting("Y"), deleting("Z"), tightening}},
		{"two empty paragraphs then a level-1 heading holding a hard break, tight",
			"- X\n\n  Y\n\n  # h w\n", []edit{deleting("X"), deleting("Y"), headingBreak, tightening}},
		{"two empty paragraphs, a table, then a list whose first item is empty, tight",
			"- X\n\n  Y\n\n  | a |\n  | - |\n  | b |\n\n  - Z\n", []edit{deleting("X"), deleting("Y"), deleting("Z"), tightening}},
		{"words, a sublist whose last item holds only two empty paragraphs, then a paragraph, tight",
			"- P\n\n  - X\n\n    Y\n\n  After\n", []edit{deleting("X"), deleting("Y"), tightening}},
	}...)
	for _, row := range classRows {
		t.Run("class: "+row.name, func(t *testing.T) {
			doc := parse(t, row.seed)
			for _, edit := range row.edits {
				edit(t, doc)
			}
			if class, _ := transitionInventoryHolds(doc); !class {
				t.Errorf("the class predicate rejects the tree of class row %q", row.name)
			}
		})
	}

	paragraph := func(text string) *pmdoc.Node {
		if text == "" {
			return &pmdoc.Node{Type: "paragraph"}
		}
		return &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: text}}}
	}
	item := func(spread bool, children ...*pmdoc.Node) *pmdoc.Node {
		return &pmdoc.Node{Type: "list_item", Attrs: pmdoc.Attrs{Core: pmdoc.ListItemAttrs{Checked: pmdoc.Null[bool](), Label: pmdoc.Some("•"), ListType: pmdoc.Some("bullet"), Spread: pmdoc.Some(spread)}}, Children: children}
	}
	bullets := func(items ...*pmdoc.Node) *pmdoc.Node {
		return &pmdoc.Node{Type: "bullet_list", Attrs: pmdoc.Attrs{Core: pmdoc.BulletListAttrs{Spread: pmdoc.Some(false)}}, Children: items}
	}
	ordered := func(items ...*pmdoc.Node) *pmdoc.Node {
		return &pmdoc.Node{Type: "ordered_list", Attrs: pmdoc.Attrs{Core: pmdoc.OrderedListAttrs{Order: pmdoc.Some(float64(1)), Spread: pmdoc.Some(false)}}, Children: items}
	}
	docOf := func(blocks ...*pmdoc.Node) *pmdoc.Node { return &pmdoc.Node{Type: "doc", Children: blocks} }
	code := func() *pmdoc.Node {
		return &pmdoc.Node{Type: "code_block", Attrs: pmdoc.Attrs{Core: pmdoc.CodeBlockAttrs{Language: pmdoc.Null[string]()}}, Children: []*pmdoc.Node{{Type: "text", Text: "c"}}}
	}
	t.Run("emptied task controls", func(t *testing.T) {
		for _, task := range []struct {
			name, box string
			kind      transitionItemKind
		}{{"unchecked", "[ ] ", transitionUnchecked}, {"checked", "[x] ", transitionChecked}} {
			for _, block := range []struct{ name, seed, nodeType string }{
				{"code", "```\n  c\n  ```\n", "code_block"},
				{"quote", "> c\n", "blockquote"},
				{"table", "| a |\n  | - |\n  | b |\n", "table"},
				{"list", "- c\n", "bullet_list"},
			} {
				t.Run(task.name+" before "+block.name, func(t *testing.T) {
					doc := parse(t, "- "+task.box+"X\n\n  "+block.seed)
					deleting("X")(t, doc)
					item := doc.Children[0].Children[0]
					if len(item.Children) != 2 || !transitionWrittenAsNothing(item.Children[0]) || item.Children[1].Type != block.nodeType {
						t.Fatalf("the seed did not make an empty paragraph followed by %s", block.nodeType)
					}
					if kind := transitionItemKindOf(item); kind != task.kind {
						t.Fatalf("the emptied task has kind %s, want %s", transitionItemKindNames[kind], transitionItemKindNames[task.kind])
					}
					if class, _ := transitionInventoryHolds(doc); class {
						t.Error("the class predicate selects an emptied task whose next child is not a paragraph")
					}
				})
			}
		}
	})
	t.Run("the class's controls", func(t *testing.T) {
		emptyTask := parse(t, "- [x] X\n")
		deleting("X")(t, emptyTask)
		for _, row := range []struct {
			name  string
			doc   *pmdoc.Node
			class bool
		}{
			{"a typed block opening with a paragraph", docOf(&pmdoc.Node{Type: "requirement", Attrs: pmdoc.Attrs{BlockID: pmdoc.Some("r")}, Children: []*pmdoc.Node{paragraph(""), paragraph("After")}}), false},
			{"words before a paragraph", docOf(bullets(item(true, paragraph("P"), paragraph("After")))), false},
			{"only an empty paragraph", docOf(bullets(item(false, paragraph("")))), false},
			{"before code", docOf(bullets(item(false, paragraph(""), code()))), false},
			{"a task with words before a paragraph", parse(t, "- [x] P\n\n  After\n"), false},
			{"an emptied task alone", emptyTask, false},
			{"the readers' control, - After", parse(t, "- After\n"), false},
			{"the readers' control, * and After on the next line", parse(t, "*\n  After\n"), false},
			// RenderExchange's case holds a class tree: a byte-stability control, not a negative case.
			{"the exchange of the plain class item", docOf(bullets(item(true, paragraph(""), paragraph("After")))), true},
		} {
			if class, _ := transitionInventoryHolds(row.doc); class != row.class {
				t.Errorf("%s: the class predicate answers %t, want %t", row.name, class, row.class)
			}
		}
	})
	t.Run("LINUX-3830's shape", func(t *testing.T) {
		emptyLast := func() *pmdoc.Node { return bullets(item(false, paragraph(""))) }
		checkedEmpty := item(false, paragraph(""))
		checkedEmpty.Attrs.Core = pmdoc.ListItemAttrs{Checked: pmdoc.Some(true), Label: pmdoc.Some("•"), ListType: pmdoc.Some("bullet"), Spread: pmdoc.Some(false)}
		noSpread := item(true, paragraph(""), emptyLast(), paragraph("text"))
		noSpread.Attrs.Core = pmdoc.ListItemAttrs{Checked: pmdoc.Null[bool](), Label: pmdoc.Some("•"), ListType: pmdoc.Some("bullet")}
		breakParagraph := &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "hardbreak", Attrs: pmdoc.Attrs{Core: pmdoc.HardbreakAttrs{IsInline: pmdoc.Some(false)}}}}}
		for _, row := range []struct {
			name             string
			doc              *pmdoc.Node
			linux3830, class bool
		}{
			{"a spread item whose sublist ends in an empty item, then a paragraph", docOf(bullets(item(true, paragraph(""), emptyLast(), paragraph("text")))), true, false},
			{"its sublist ordered", docOf(bullets(item(true, paragraph(""), ordered(item(false, paragraph(""))), paragraph("text")))), true, false},
			{"after words, then code", docOf(bullets(item(true, paragraph("a"), bullets(item(false, paragraph("w")), item(false, paragraph(""))), code()))), true, false},
			{"its empty item a checked task", docOf(bullets(item(true, paragraph("a"), bullets(checkedEmpty), paragraph("text")))), true, false},
			{"in a quote", docOf(&pmdoc.Node{Type: "blockquote", Children: []*pmdoc.Node{bullets(item(true, paragraph(""), emptyLast(), paragraph("text")))}}), true, false},
			{"in a footnote definition", docOf(&pmdoc.Node{Type: "footnote_definition", Attrs: pmdoc.Attrs{Core: pmdoc.FootnoteAttrs{Label: pmdoc.Some("1")}}, Children: []*pmdoc.Node{paragraph("a"), bullets(item(true, paragraph(""), emptyLast(), paragraph("text")))}}), true, false},
			{"a tight item", docOf(bullets(item(false, paragraph(""), emptyLast(), paragraph("text")))), false, false},
			{"an item whose spread is absent", docOf(bullets(noSpread)), false, false},
			{"the sublist is the item's last child", docOf(bullets(item(true, paragraph("a"), emptyLast()))), false, false},
			{"the sublist's last item holds words", docOf(bullets(item(true, paragraph(""), bullets(item(false, paragraph("w"))), paragraph("text")))), false, false},
			{"the sublist's last item holds a hard break", docOf(bullets(item(true, paragraph(""), bullets(item(false, breakParagraph)), paragraph("text")))), false, false},
			{"the sublist's last item holds two paragraphs", docOf(bullets(item(true, paragraph(""), bullets(item(false, paragraph(""), paragraph("x"))), paragraph("text")))), false, true},
		} {
			class, linux3830 := transitionInventoryHolds(row.doc)
			if linux3830 != row.linux3830 || class != row.class {
				t.Errorf("%s: the predicates answer linux3830=%t class=%t, want linux3830=%t class=%t", row.name, linux3830, class, row.linux3830, row.class)
			}
		}
	})
	t.Run("the openings the root asked to count", func(t *testing.T) {
		hard := func() *pmdoc.Node {
			return &pmdoc.Node{Type: "hardbreak", Attrs: pmdoc.Attrs{Core: pmdoc.HardbreakAttrs{IsInline: pmdoc.Some(false)}}}
		}
		soft := func() *pmdoc.Node {
			return &pmdoc.Node{Type: "hardbreak", Attrs: pmdoc.Attrs{Core: pmdoc.HardbreakAttrs{IsInline: pmdoc.Some(true)}}}
		}
		breaks := func(nodes ...*pmdoc.Node) *pmdoc.Node { return &pmdoc.Node{Type: "paragraph", Children: nodes} }
		task := func(checked bool, children ...*pmdoc.Node) *pmdoc.Node {
			node := item(false, children...)
			node.Attrs.Core = pmdoc.ListItemAttrs{Checked: pmdoc.Some(checked), Label: pmdoc.Some("•"), ListType: pmdoc.Some("bullet"), Spread: pmdoc.Some(false)}
			return node
		}
		wordsAndBreak := breaks(&pmdoc.Node{Type: "text", Text: "w"}, hard())
		for _, row := range []struct {
			name     string
			doc      *pmdoc.Node
			openings string
		}{
			{"two empty paragraphs, a plain item", docOf(bullets(item(false, paragraph(""), paragraph(""), paragraph("After")))), "two-empty/plain"},
			{"two empty paragraphs, a checked task", docOf(bullets(task(true, paragraph(""), paragraph(""), paragraph("After")))), "two-empty/checked"},
			{"two empty paragraphs, an unchecked task", docOf(bullets(task(false, paragraph(""), paragraph(""), paragraph("After")))), "two-empty/unchecked"},
			{"two empty paragraphs in a quote's ordered list", docOf(&pmdoc.Node{Type: "blockquote", Children: []*pmdoc.Node{ordered(item(true, paragraph(""), paragraph(""), paragraph("After")))}}), "two-empty/plain"},
			{"three empty paragraphs", docOf(bullets(item(false, paragraph(""), paragraph(""), paragraph(""), paragraph("After")))), "three-or-more-empty/plain"},
			{"one hard break, a plain item", docOf(bullets(item(false, breaks(hard()), paragraph("After")))), "one-hard-break/plain"},
			{"one hard break, a checked task", docOf(bullets(task(true, breaks(hard()), paragraph("After")))), "one-hard-break/checked"},
			{"one hard break, an unchecked task", docOf(bullets(task(false, breaks(hard()), paragraph("After")))), "one-hard-break/unchecked"},
			{"one soft break", docOf(bullets(item(false, breaks(soft()), paragraph("After")))), "one-soft-break/plain"},
			{"a hard and a soft break", docOf(bullets(item(false, breaks(hard(), soft()), paragraph("After")))), "two-or-more-breaks/plain"},
			{"a plain item and a checked task in one document", docOf(bullets(item(false, paragraph(""), paragraph(""), paragraph("After")), task(true, breaks(hard()), paragraph("After")))), "two-empty/plain,one-hard-break/checked"},
			{"one empty paragraph, the class's base case", docOf(bullets(item(false, paragraph(""), paragraph("After")))), "none"},
			{"two empty paragraphs and nothing after", docOf(bullets(item(false, paragraph(""), paragraph("")))), "none"},
			{"two empty paragraphs, then code", docOf(bullets(item(false, paragraph(""), paragraph(""), code()))), "none"},
			{"an empty paragraph, a paragraph of a hard break, then words", docOf(bullets(item(false, paragraph(""), breaks(hard()), paragraph("After")))), "none"},
			{"one hard break and nothing after it", docOf(bullets(item(false, breaks(hard())))), "none"},
			{"one hard break, then an empty paragraph", docOf(bullets(item(false, breaks(hard()), paragraph("")))), "none"},
			{"words and a hard break, then words", docOf(bullets(item(false, wordsAndBreak, paragraph("After")))), "none"},
			{"a typed block opening with two empty paragraphs", docOf(&pmdoc.Node{Type: "requirement", Attrs: pmdoc.Attrs{BlockID: pmdoc.Some("r")}, Children: []*pmdoc.Node{paragraph(""), paragraph(""), paragraph("After")}}), "none"},
		} {
			if got := transitionOpeningsOf(row.doc).String(); got != row.openings {
				t.Errorf("%s: the openings are %s, want %s", row.name, got, row.openings)
			}
		}
	})
}

// transitionSeedRow is one distinct authored witness seed shape, ignoring block ids. LINUX-3425's
// current 44-input working-copy snapshot has 26 seeds (18 inline-only inputs have no seed):
// packages/envoy/cmd/dispatch/testdata/twobuild-writer-transition.json, SHA-256
// eb41d5ab6170dfed5674c6c091b592c70f14e3b3a5ed1cf8e58fda99f6c21868. LINUX-3830's 59-input file
// at witness-inputs/witness-inputs.json, evidence a73126ed922faf1cf17462517cd2470dd8bb77eb,
// has 35 shapes and is byte-identical to the retained 1a6d28e3 input snapshot. Names lists every
// input alias. Class and Linux3830 are independent, hand-written expectations from the approved
// tree predicates. Approve marks the inventory fixture's approvals, including its earlier
// two-empty/checked approval case, now merged into that witness seed instead of seeded twice.
type transitionSeedRow struct {
	Source    string          `json:"source"`
	Names     []string        `json:"names"`
	Approve   bool            `json:"approve"`
	Class     bool            `json:"class"`
	Linux3830 bool            `json:"linux3830"`
	Seed      json.RawMessage `json:"seed"`
}

// transitionSeedOpenings is the openings each seed row holds, by its first input's name, where it
// holds any; written by hand before the openings were first counted.
var transitionSeedOpenings = map[string]string{
	"two-empty-paragraphs":           "two-empty/plain",
	"two-empty-paragraphs-unchecked": "two-empty/unchecked",
	"two-empty-paragraphs-checked":   "two-empty/checked",
	"hard-break-first":               "one-hard-break/plain",
	"hard-break-first-unchecked":     "one-hard-break/unchecked",
	"hard-break-first-checked":       "one-hard-break/checked",
}

// The inventory's small case: its own database, seeded through the docs service's room path with
// one document of each authored seed shape of the two witness input files, class-tight and the
// two-empty/checked opening approved; one document of each opening those seeds do not hold; a
// negative control whose earlier version held the class and whose current tree does not; a
// document no room has opened; and a document whose stored history does not decode. The flags
// and counts below were written independently before this seed set first ran.
func TestTransitionInventoryCountsASmallStore(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	var rows []transitionSeedRow
	if err := json.Unmarshal([]byte(transitionInventorySeeds), &rows); err != nil {
		t.Fatalf("decode the seeds: %v", err)
	}
	if len(rows) != 61 {
		t.Fatalf("%d seed shapes, want 61", len(rows))
	}
	database := storetest.Open(t)
	deps := testServiceDeps(database)
	// No settlement runs unless the test writes a version: the room holds each seed as sent.
	deps.Settle = time.Hour
	service := New(deps)
	service.SetFormGate(formKept)
	testcleanup.Add(t, func() {
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	alice := model.Actor{Kind: "user", ID: "alice"}
	seed := func(tree *pmdoc.Node) string {
		id := createIssueDocument(t, database, 1, "Seed.\n")
		seedServiceText(t, service, id, "Seed.\n")
		editLiveTree(t, service, id, func(*pmdoc.Node) *pmdoc.Node { return tree })
		waitForLandedAppends(t, service, id)
		return id
	}
	version := func(id string) int {
		var number int
		if err := joinedWrite(service, func(ctx context.Context) error {
			result, err := service.SnapshotVersion(ctx, id, alice)
			if err == nil && !result.Wrote {
				return errors.New("the snapshot wrote no version")
			}
			number = result.Version.Number
			return err
		}); err != nil {
			t.Fatalf("write a version: %v", err)
		}
		waitForLandedAppends(t, service, id)
		return number
	}
	evict := func(id string) {
		if err := service.Evict(ctx, id); err != nil {
			t.Fatalf("evict a room: %v", err)
		}
		testwait.Until(t, "the room to close", func() (string, bool) {
			return "", !roomResident(service, id)
		})
	}
	approve := func(id string, number int) {
		artifact, _, err := reviewedArtifact(ctx, database.Pool, id)
		if err != nil {
			t.Fatalf("read the artifact to approve: %v", err)
		}
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			return QueueReview(b, events.NewBroker(), artifact, number, "approved", ReviewKindPerson, alice, nil, nil,
				func(model.ArtifactReview, model.Event) {})
		}); err != nil {
			t.Fatalf("approve: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the approval: %v", err)
		}
	}

	seeded := map[string]transitionSeedRow{}
	var classTight, classSpread json.RawMessage
	for _, row := range rows {
		id := seed(transitionDecode(t, row.Seed))
		if row.Approve {
			approve(id, version(id))
		}
		evict(id)
		seeded[id] = row
		switch row.Names[0] {
		case "class-tight":
			classTight = row.Seed
		case "class-spread":
			classSpread = row.Seed
		}
	}

	// The negative control: its earlier version and room tree held the class; words typed into the
	// empty first paragraph leave its current tree without it.
	control := seed(transitionDecode(t, classSpread))
	version(control)
	earlier, err := NewPgVersioned(database).LoadDocument(ctx, control)
	if err != nil || earlier.Doc == nil {
		t.Fatalf("load the negative control before its edit: %v", err)
	}
	earlierTree, err := pmdoc.Read(earlier.Doc.GetXmlFragment(fragmentName))
	if err != nil {
		t.Fatalf("read the negative control before its edit: %v", err)
	}
	if class, _ := transitionInventoryHolds(earlierTree); !class {
		t.Fatal("the negative control's stored tree before its edit holds no item of the class")
	}
	editLiveTree(t, service, control, func(tree *pmdoc.Node) *pmdoc.Node {
		item := tree.Children[0].Children[0]
		item.Children[0].Children = []*pmdoc.Node{{Type: "text", Text: "Before"}}
		return tree
	})
	waitForLandedAppends(t, service, control)
	version(control)
	evict(control)

	// Only openings absent from the current witness seeds get extra documents. Their checked and
	// unchecked two-empty and one-hard-break cases are already witness seeds, not duplicates here.
	after := func() *pmdoc.Node {
		return &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "After"}}}
	}
	empty := func() *pmdoc.Node { return &pmdoc.Node{Type: "paragraph"} }
	breaks := func(inline ...bool) *pmdoc.Node {
		paragraph := &pmdoc.Node{Type: "paragraph"}
		for _, soft := range inline {
			paragraph.Children = append(paragraph.Children, &pmdoc.Node{Type: "hardbreak", Attrs: pmdoc.Attrs{Core: pmdoc.HardbreakAttrs{IsInline: pmdoc.Some(soft)}}})
		}
		return paragraph
	}
	itemDoc := func(checked pmdoc.Attr[bool], children ...*pmdoc.Node) *pmdoc.Node {
		item := &pmdoc.Node{Type: "list_item", Attrs: pmdoc.Attrs{Core: pmdoc.ListItemAttrs{Checked: checked, Label: pmdoc.Some("•"), ListType: pmdoc.Some("bullet"), Spread: pmdoc.Some(false)}}, Children: children}
		list := &pmdoc.Node{Type: "bullet_list", Attrs: pmdoc.Attrs{Core: pmdoc.BulletListAttrs{Spread: pmdoc.Some(false)}}, Children: []*pmdoc.Node{item}}
		return &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{list}}
	}
	openingSeeds := map[string]string{}
	for _, opening := range []struct {
		openings string
		tree     *pmdoc.Node
	}{
		{"three-or-more-empty/plain", itemDoc(pmdoc.Null[bool](), empty(), empty(), empty(), after())},
		{"one-soft-break/plain", itemDoc(pmdoc.Null[bool](), breaks(true), after())},
		{"two-or-more-breaks/plain", itemDoc(pmdoc.Null[bool](), breaks(false, false), after())},
	} {
		id := seed(opening.tree)
		evict(id)
		openingSeeds[id] = opening.openings
	}

	// A document no room has opened, and one whose stored history does not decode.
	unopened := createIssueDocument(t, database, 1, "Seed.\n")
	unloadable := seed(transitionDecode(t, classTight))
	evict(unloadable)
	if _, err := database.Pool.Exec(ctx, `update doc_updates set update = '\xff'::bytea where artifact_id = $1`, unloadable); err != nil {
		t.Fatalf("make a stored history that does not decode: %v", err)
	}

	outcomes := map[string]string{}
	counts, times, err := countTransitionInventory(ctx, database, 0, func(id, outcome string) { outcomes[id] = outcome })
	if err != nil {
		t.Fatalf("count: %v", err)
	}
	t.Logf("transition inventory, small case: %s; %s", counts, times)
	for id, row := range seeded {
		openings := transitionSeedOpenings[row.Names[0]]
		if openings == "" {
			openings = "none"
		}
		if want := fmt.Sprintf("class=%t linux3830=%t openings=%s", row.Class, row.Linux3830, openings); outcomes[id] != want {
			t.Errorf("%s %v: %q, want %q", row.Source, row.Names, outcomes[id], want)
		}
	}
	for id, openings := range openingSeeds {
		if want := "class=true linux3830=false openings=" + openings; outcomes[id] != want {
			t.Errorf("the seed of %s: %q, want %q", openings, outcomes[id], want)
		}
	}
	for id, want := range map[string]string{control: "class=false linux3830=false openings=none", unopened: "no-stored-tree", unloadable: "unloadable"} {
		if outcomes[id] != want {
			t.Errorf("control %s: %q, want %q", id, outcomes[id], want)
		}
	}
	// The test's database carries this tree's migrations (storetest.Open), so it has
	// artifact_deletions exactly where they create that table.
	deletions, err := fs.Glob(store.Migrations(), "migrations/*_artifact_deletions.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	deleted := "not-available"
	if len(deletions) > 0 {
		deleted = "0"
	}
	want := fmt.Sprintf("documents=67 no-stored-tree=1 unloadable=1 load-failed=0 tree-unreadable=0 "+
		"class=21 class-approved=2 class-deleted=%[1]s linux3830=12 linux3830-approved=0 linux3830-deleted=%[1]s both=0 "+
		"two-empty=plain:1,checked:1,unchecked:1,approved:1,deleted:%[1]s "+
		"three-or-more-empty=plain:1,checked:0,unchecked:0,approved:0,deleted:%[1]s "+
		"one-hard-break=plain:1,checked:1,unchecked:1,approved:0,deleted:%[1]s "+
		"one-soft-break=plain:1,checked:0,unchecked:0,approved:0,deleted:%[1]s "+
		"two-or-more-breaks=plain:1,checked:0,unchecked:0,approved:0,deleted:%[1]s", deleted)
	if got := counts.String(); got != want {
		t.Errorf("counts %s, want %s", got, want)
	}
}

// The inventory of a store that DISPATCH_TRANSITION_INVENTORY_URL names, read only: the first
// DISPATCH_TRANSITION_INVENTORY_LIMIT documents by id (100 where it is unset, every document where
// it is 0). It logs counts and times only.
func TestTransitionInventoryOfAStore(t *testing.T) {
	url := os.Getenv("DISPATCH_TRANSITION_INVENTORY_URL")
	if url == "" {
		t.Skip("DISPATCH_TRANSITION_INVENTORY_URL names no store")
	}
	limit := 100
	if text := os.Getenv("DISPATCH_TRANSITION_INVENTORY_LIMIT"); text != "" {
		var err error
		if limit, err = strconv.Atoi(text); err != nil {
			t.Fatalf("DISPATCH_TRANSITION_INVENTORY_LIMIT: %v", err)
		}
	}
	ctx := testwait.Context(t)
	database, err := store.Open(ctx, url)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer database.Pool.Close()
	counts, times, err := countTransitionInventory(ctx, database, limit, nil)
	if err != nil {
		t.Fatalf("count: %v", err)
	}
	t.Logf("transition inventory, limit %d: %s; %s", limit, counts, times)
}

// transitionInventorySeeds is the seed rows (transitionSeedRow), one per line.
const transitionInventorySeeds = `[
{"source":"LINUX-3425","names":["words-then-a-paragraph"],"approve":false,"class":false,"linux3830":false,"seed":{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":true},"content":[{"type":"paragraph","content":[{"type":"text","text":"Words"}]},{"type":"paragraph","content":[{"type":"text","text":"After"}]}]}]}]}},
{"source":"LINUX-3425","names":["class-tight"],"approve":true,"class":true,"linux3830":false,"seed":{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"paragraph","content":[{"type":"text","text":"After"}]}]}]}]}},
{"source":"LINUX-3425","names":["class-spread"],"approve":false,"class":true,"linux3830":false,"seed":{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":true},"content":[{"type":"paragraph"},{"type":"paragraph","content":[{"type":"text","text":"After"}]}]}]}]}},
{"source":"LINUX-3425","names":["class-in-a-quote-tight"],"approve":false,"class":true,"linux3830":false,"seed":{"type":"doc","content":[{"type":"blockquote","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"paragraph","content":[{"type":"text","text":"After"}]}]}]}]}]}},
{"source":"LINUX-3425","names":["class-in-a-quote-spread"],"approve":false,"class":true,"linux3830":false,"seed":{"type":"doc","content":[{"type":"blockquote","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":true},"content":[{"type":"paragraph"},{"type":"paragraph","content":[{"type":"text","text":"After"}]}]}]}]}]}},
{"source":"LINUX-3425","names":["two-empty-paragraphs"],"approve":false,"class":true,"linux3830":false,"seed":{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"paragraph"},{"type":"paragraph","content":[{"type":"text","text":"After"}]}]}]}]}},
{"source":"LINUX-3425","names":["hard-break-first"],"approve":false,"class":true,"linux3830":false,"seed":{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph","content":[{"type":"hardbreak","attrs":{"isInline":false}}]},{"type":"paragraph","content":[{"type":"text","text":"After"}]}]}]}]}},
{"source":"LINUX-3425","names":["task-words-deleted"],"approve":false,"class":true,"linux3830":false,"seed":{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":false,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"paragraph","content":[{"type":"text","text":"After"}]}]}]}]}},
{"source":"LINUX-3425","names":["seam-after-words"],"approve":false,"class":false,"linux3830":false,"seed":{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph","content":[{"type":"text","text":"Words"}]},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph","content":[{"type":"text","text":"X"}]}]}]}]}]}]}},
{"source":"LINUX-3425","names":["seam-after-words-emptied-task"],"approve":false,"class":false,"linux3830":false,"seed":{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph","content":[{"type":"text","text":"Words"}]},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":false,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"}]}]}]}]}]}},
{"source":"LINUX-3425","names":["seam-after-a-table"],"approve":false,"class":false,"linux3830":false,"seed":{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph","content":[{"type":"text","text":"Words"}]},{"type":"table","content":[{"type":"table_header_row","content":[{"type":"table_header","attrs":{"colspan":1,"rowspan":1},"content":[{"type":"paragraph","content":[{"type":"text","text":"a"}]}]}]},{"type":"table_row","content":[{"type":"table_cell","attrs":{"colspan":1,"rowspan":1},"content":[{"type":"paragraph","content":[{"type":"text","text":"b"}]}]}]}]},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph","content":[{"type":"text","text":"X"}]}]}]}]}]}]}},
{"source":"LINUX-3425","names":["seam-after-a-table-emptied-task"],"approve":false,"class":false,"linux3830":false,"seed":{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph","content":[{"type":"text","text":"Words"}]},{"type":"table","content":[{"type":"table_header_row","content":[{"type":"table_header","attrs":{"colspan":1,"rowspan":1},"content":[{"type":"paragraph","content":[{"type":"text","text":"a"}]}]}]},{"type":"table_row","content":[{"type":"table_cell","attrs":{"colspan":1,"rowspan":1},"content":[{"type":"paragraph","content":[{"type":"text","text":"b"}]}]}]}]},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":false,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"}]}]}]}]}]}},
{"source":"LINUX-3425","names":["two-empty-paragraphs-unchecked"],"approve":false,"class":true,"linux3830":false,"seed":{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":false,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"paragraph"},{"type":"paragraph","content":[{"type":"text","text":"After"}]}]}]}]}},
{"source":"LINUX-3425","names":["two-empty-paragraphs-checked"],"approve":true,"class":true,"linux3830":false,"seed":{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":true,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"paragraph"},{"type":"paragraph","content":[{"type":"text","text":"After"}]}]}]}]}},
{"source":"LINUX-3425","names":["hard-break-first-unchecked"],"approve":false,"class":true,"linux3830":false,"seed":{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":false,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph","content":[{"type":"hardbreak","attrs":{"isInline":false}}]},{"type":"paragraph","content":[{"type":"text","text":"After"}]}]}]}]}},
{"source":"LINUX-3425","names":["hard-break-first-checked"],"approve":false,"class":true,"linux3830":false,"seed":{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":true,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph","content":[{"type":"hardbreak","attrs":{"isInline":false}}]},{"type":"paragraph","content":[{"type":"text","text":"After"}]}]}]}]}},
{"source":"LINUX-3425","names":["task-words-deleted-checked"],"approve":false,"class":true,"linux3830":false,"seed":{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":true,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"paragraph","content":[{"type":"text","text":"After"}]}]}]}]}},
{"source":"LINUX-3425","names":["two-empty-paragraphs-only"],"approve":false,"class":true,"linux3830":false,"seed":{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"paragraph"}]}]}]}},
{"source":"LINUX-3425","names":["two-empty-paragraphs-only-unchecked"],"approve":false,"class":true,"linux3830":false,"seed":{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":false,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"paragraph"}]}]}]}},
{"source":"LINUX-3425","names":["two-empty-paragraphs-only-checked"],"approve":false,"class":true,"linux3830":false,"seed":{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":true,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"paragraph"}]}]}]}},
{"source":"LINUX-3425","names":["two-empty-paragraphs-then-code"],"approve":false,"class":true,"linux3830":false,"seed":{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"paragraph"},{"type":"code_block","content":[{"type":"text","text":"x"}]}]}]}]}},
{"source":"LINUX-3425","names":["two-empty-paragraphs-then-code-unchecked"],"approve":false,"class":true,"linux3830":false,"seed":{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":false,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"paragraph"},{"type":"code_block","content":[{"type":"text","text":"x"}]}]}]}]}},
{"source":"LINUX-3425","names":["two-empty-paragraphs-then-code-checked"],"approve":false,"class":true,"linux3830":false,"seed":{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":true,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"paragraph"},{"type":"code_block","content":[{"type":"text","text":"x"}]}]}]}]}},
{"source":"LINUX-3425","names":["paragraph-ending-in-a-hard-break"],"approve":false,"class":false,"linux3830":false,"seed":{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"a"},{"type":"hardbreak","attrs":{"isInline":false}}]}]}},
{"source":"LINUX-3425","names":["paragraph-ending-in-two-hard-breaks"],"approve":false,"class":false,"linux3830":false,"seed":{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"a"},{"type":"hardbreak","attrs":{"isInline":false}},{"type":"hardbreak","attrs":{"isInline":false}}]}]}},
{"source":"LINUX-3425","names":["heading-ending-in-a-hard-break"],"approve":false,"class":false,"linux3830":false,"seed":{"type":"doc","content":[{"type":"heading","attrs":{"id":"","level":1},"content":[{"type":"text","text":"h"},{"type":"hardbreak","attrs":{"isInline":false}}]}]}},
{"source":"LINUX-3830","names":["top","written-with-blank-after-fence","blank-top"],"approve":false,"class":false,"linux3830":true,"seed":{"type":"doc","content":[{"type":"code_block","attrs":{"language":null},"content":[{"type":"text","text":"code"}]},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":true},"content":[{"type":"paragraph"},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"}]}]},{"type":"paragraph","content":[{"type":"text","text":"text"}]}]}]}]}},
{"source":"LINUX-3830","names":["top-ordered-inner","blank-top-ordered-inner"],"approve":false,"class":false,"linux3830":true,"seed":{"type":"doc","content":[{"type":"code_block","attrs":{"language":null},"content":[{"type":"text","text":"code"}]},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":true},"content":[{"type":"paragraph"},{"type":"ordered_list","attrs":{"order":2,"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"}]}]},{"type":"paragraph","content":[{"type":"text","text":"text"}]}]}]}]}},
{"source":"LINUX-3830","names":["quote","tight-quote","blank-quote"],"approve":false,"class":false,"linux3830":false,"seed":{"type":"doc","content":[{"type":"blockquote","content":[{"type":"code_block","attrs":{"language":null},"content":[{"type":"text","text":"code"}]},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"}]}]},{"type":"paragraph","content":[{"type":"text","text":"text"}]}]}]}]}]}},
{"source":"LINUX-3830","names":["bullet-item","blank-bullet-item"],"approve":false,"class":false,"linux3830":true,"seed":{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":true},"content":[{"type":"paragraph","content":[{"type":"text","text":"a"}]},{"type":"code_block","attrs":{"language":null},"content":[{"type":"text","text":"code"}]},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":true},"content":[{"type":"paragraph"},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"}]}]},{"type":"paragraph","content":[{"type":"text","text":"text"}]}]}]}]}]}]}},
{"source":"LINUX-3830","names":["ordered-item","blank-ordered-item"],"approve":false,"class":false,"linux3830":true,"seed":{"type":"doc","content":[{"type":"ordered_list","attrs":{"order":1,"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":true},"content":[{"type":"paragraph","content":[{"type":"text","text":"a"}]},{"type":"code_block","attrs":{"language":null},"content":[{"type":"text","text":"code"}]},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":true},"content":[{"type":"paragraph"},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"}]}]},{"type":"paragraph","content":[{"type":"text","text":"text"}]}]}]}]}]}]}},
{"source":"LINUX-3830","names":["ordered-item-quote","tight-ordered-item-quote","blank-ordered-item-quote"],"approve":false,"class":false,"linux3830":false,"seed":{"type":"doc","content":[{"type":"ordered_list","attrs":{"order":1,"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":true},"content":[{"type":"paragraph","content":[{"type":"text","text":"a"}]},{"type":"code_block","attrs":{"language":null},"content":[{"type":"text","text":"code"}]},{"type":"blockquote","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"}]}]},{"type":"paragraph","content":[{"type":"text","text":"text"}]}]}]}]}]}]}]}},
{"source":"LINUX-3830","names":["footnote","blank-footnote"],"approve":false,"class":false,"linux3830":true,"seed":{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"x"},{"type":"footnote_reference","attrs":{"label":"f"}}]},{"type":"footnote_definition","attrs":{"label":"f"},"content":[{"type":"paragraph","content":[{"type":"text","text":"a"}]},{"type":"code_block","attrs":{"language":null},"content":[{"type":"text","text":"code"}]},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":true},"content":[{"type":"paragraph"},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"}]}]},{"type":"paragraph","content":[{"type":"text","text":"text"}]}]}]}]}]}},
{"source":"LINUX-3830","names":["typed","blank-typed"],"approve":false,"class":false,"linux3830":true,"seed":{"type":"doc","content":[{"type":"callout","attrs":{"blockId":"typed-1","kind":"note","title":"T"},"content":[{"type":"code_block","attrs":{"language":null},"content":[{"type":"text","text":"code"}]},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":true},"content":[{"type":"paragraph"},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"}]}]},{"type":"paragraph","content":[{"type":"text","text":"text"}]}]}]}]}]}},
{"source":"LINUX-3830","names":["typed-in-quote","blank-typed-in-quote"],"approve":false,"class":false,"linux3830":false,"seed":{"type":"doc","content":[{"type":"blockquote","content":[{"type":"callout","attrs":{"blockId":"typed-in-quote-1","kind":"note","title":"T"},"content":[{"type":"code_block","attrs":{"language":null},"content":[{"type":"text","text":"code"}]},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"bullet_list","attrs":{"spread":true},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"}]}]},{"type":"paragraph","content":[{"type":"text","text":"text"}]}]}]}]}]}]}},
{"source":"LINUX-3830","names":["upstream-2"],"approve":false,"class":false,"linux3830":false,"seed":{"type":"doc","content":[{"type":"code_block","attrs":{"language":null},"content":[{"type":"text","text":"code"}]},{"type":"ordered_list","attrs":{"order":2,"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph","content":[{"type":"text","text":"word"}]}]}]}]}},
{"source":"LINUX-3830","names":["upstream-blank"],"approve":false,"class":false,"linux3830":false,"seed":{"type":"doc","content":[{"type":"code_block","attrs":{"language":null},"content":[{"type":"text","text":"code"}]},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph","content":[{"type":"text","text":"word"}]}]}]}]}},
{"source":"LINUX-3830","names":["top-nocode","written-with-blank","blank-nofence-top"],"approve":false,"class":false,"linux3830":true,"seed":{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":true},"content":[{"type":"paragraph"},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"}]}]},{"type":"paragraph","content":[{"type":"text","text":"text"}]}]}]}]}},
{"source":"LINUX-3830","names":["top-ordered-inner-nocode","blank-nofence-top-ordered-inner"],"approve":false,"class":false,"linux3830":true,"seed":{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":true},"content":[{"type":"paragraph"},{"type":"ordered_list","attrs":{"order":2,"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"}]}]},{"type":"paragraph","content":[{"type":"text","text":"text"}]}]}]}]}},
{"source":"LINUX-3830","names":["quote-nocode","tight-nofence-quote","blank-nofence-quote"],"approve":false,"class":false,"linux3830":false,"seed":{"type":"doc","content":[{"type":"blockquote","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"}]}]},{"type":"paragraph","content":[{"type":"text","text":"text"}]}]}]}]}]}},
{"source":"LINUX-3830","names":["bullet-item-nocode","blank-nofence-bullet-item"],"approve":false,"class":false,"linux3830":true,"seed":{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":true},"content":[{"type":"paragraph","content":[{"type":"text","text":"a"}]},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":true},"content":[{"type":"paragraph"},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"}]}]},{"type":"paragraph","content":[{"type":"text","text":"text"}]}]}]}]}]}]}},
{"source":"LINUX-3830","names":["ordered-item-nocode","blank-nofence-ordered-item"],"approve":false,"class":false,"linux3830":true,"seed":{"type":"doc","content":[{"type":"ordered_list","attrs":{"order":1,"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":true},"content":[{"type":"paragraph","content":[{"type":"text","text":"a"}]},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":true},"content":[{"type":"paragraph"},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"}]}]},{"type":"paragraph","content":[{"type":"text","text":"text"}]}]}]}]}]}]}},
{"source":"LINUX-3830","names":["footnote-nocode","blank-nofence-footnote"],"approve":false,"class":false,"linux3830":true,"seed":{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"x"},{"type":"footnote_reference","attrs":{"label":"f"}}]},{"type":"footnote_definition","attrs":{"label":"f"},"content":[{"type":"paragraph","content":[{"type":"text","text":"a"}]},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":true},"content":[{"type":"paragraph"},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"}]}]},{"type":"paragraph","content":[{"type":"text","text":"text"}]}]}]}]}]}},
{"source":"LINUX-3830","names":["typed-nocode","blank-nofence-typed"],"approve":false,"class":false,"linux3830":true,"seed":{"type":"doc","content":[{"type":"callout","attrs":{"blockId":"typed-nocode-1","kind":"note","title":"T"},"content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":true},"content":[{"type":"paragraph"},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"}]}]},{"type":"paragraph","content":[{"type":"text","text":"text"}]}]}]}]}]}},
{"source":"LINUX-3830","names":["typed-in-quote-nocode","blank-nofence-typed-in-quote"],"approve":false,"class":false,"linux3830":false,"seed":{"type":"doc","content":[{"type":"blockquote","content":[{"type":"callout","attrs":{"blockId":"typed-in-quote-nocode-1","kind":"note","title":"T"},"content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"bullet_list","attrs":{"spread":true},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"}]}]},{"type":"paragraph","content":[{"type":"text","text":"text"}]}]}]}]}]}]}},
{"source":"LINUX-3830","names":["tight-top"],"approve":false,"class":false,"linux3830":false,"seed":{"type":"doc","content":[{"type":"code_block","attrs":{"language":null},"content":[{"type":"text","text":"code"}]},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"}]}]},{"type":"paragraph","content":[{"type":"text","text":"text"}]}]}]}]}},
{"source":"LINUX-3830","names":["tight-nofence-top"],"approve":false,"class":false,"linux3830":false,"seed":{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"}]}]},{"type":"paragraph","content":[{"type":"text","text":"text"}]}]}]}]}},
{"source":"LINUX-3830","names":["tight-top-ordered-inner"],"approve":false,"class":false,"linux3830":false,"seed":{"type":"doc","content":[{"type":"code_block","attrs":{"language":null},"content":[{"type":"text","text":"code"}]},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"ordered_list","attrs":{"order":2,"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"}]}]},{"type":"paragraph","content":[{"type":"text","text":"text"}]}]}]}]}},
{"source":"LINUX-3830","names":["tight-nofence-top-ordered-inner"],"approve":false,"class":false,"linux3830":false,"seed":{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"ordered_list","attrs":{"order":2,"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"}]}]},{"type":"paragraph","content":[{"type":"text","text":"text"}]}]}]}]}},
{"source":"LINUX-3830","names":["tight-bullet-item"],"approve":false,"class":false,"linux3830":false,"seed":{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":true},"content":[{"type":"paragraph","content":[{"type":"text","text":"a"}]},{"type":"code_block","attrs":{"language":null},"content":[{"type":"text","text":"code"}]},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"}]}]},{"type":"paragraph","content":[{"type":"text","text":"text"}]}]}]}]}]}]}},
{"source":"LINUX-3830","names":["tight-nofence-bullet-item"],"approve":false,"class":false,"linux3830":false,"seed":{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":true},"content":[{"type":"paragraph","content":[{"type":"text","text":"a"}]},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"}]}]},{"type":"paragraph","content":[{"type":"text","text":"text"}]}]}]}]}]}]}},
{"source":"LINUX-3830","names":["tight-ordered-item"],"approve":false,"class":false,"linux3830":false,"seed":{"type":"doc","content":[{"type":"ordered_list","attrs":{"order":1,"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":true},"content":[{"type":"paragraph","content":[{"type":"text","text":"a"}]},{"type":"code_block","attrs":{"language":null},"content":[{"type":"text","text":"code"}]},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"}]}]},{"type":"paragraph","content":[{"type":"text","text":"text"}]}]}]}]}]}]}},
{"source":"LINUX-3830","names":["tight-nofence-ordered-item"],"approve":false,"class":false,"linux3830":false,"seed":{"type":"doc","content":[{"type":"ordered_list","attrs":{"order":1,"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":true},"content":[{"type":"paragraph","content":[{"type":"text","text":"a"}]},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"}]}]},{"type":"paragraph","content":[{"type":"text","text":"text"}]}]}]}]}]}]}},
{"source":"LINUX-3830","names":["tight-nofence-ordered-item-quote","blank-nofence-ordered-item-quote","ordered-item-quote-nocode"],"approve":false,"class":false,"linux3830":false,"seed":{"type":"doc","content":[{"type":"ordered_list","attrs":{"order":1,"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":true},"content":[{"type":"paragraph","content":[{"type":"text","text":"a"}]},{"type":"blockquote","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"}]}]},{"type":"paragraph","content":[{"type":"text","text":"text"}]}]}]}]}]}]}]}},
{"source":"LINUX-3830","names":["tight-footnote"],"approve":false,"class":false,"linux3830":false,"seed":{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"x"},{"type":"footnote_reference","attrs":{"label":"f"}}]},{"type":"footnote_definition","attrs":{"label":"f"},"content":[{"type":"paragraph","content":[{"type":"text","text":"a"}]},{"type":"code_block","attrs":{"language":null},"content":[{"type":"text","text":"code"}]},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"}]}]},{"type":"paragraph","content":[{"type":"text","text":"text"}]}]}]}]}]}},
{"source":"LINUX-3830","names":["tight-nofence-footnote"],"approve":false,"class":false,"linux3830":false,"seed":{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"x"},{"type":"footnote_reference","attrs":{"label":"f"}}]},{"type":"footnote_definition","attrs":{"label":"f"},"content":[{"type":"paragraph","content":[{"type":"text","text":"a"}]},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"}]}]},{"type":"paragraph","content":[{"type":"text","text":"text"}]}]}]}]}]}},
{"source":"LINUX-3830","names":["tight-typed"],"approve":false,"class":false,"linux3830":false,"seed":{"type":"doc","content":[{"type":"callout","attrs":{"blockId":"tight-typed-1","kind":"note","title":"T"},"content":[{"type":"code_block","attrs":{"language":null},"content":[{"type":"text","text":"code"}]},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"}]}]},{"type":"paragraph","content":[{"type":"text","text":"text"}]}]}]}]}]}},
{"source":"LINUX-3830","names":["tight-nofence-typed"],"approve":false,"class":false,"linux3830":false,"seed":{"type":"doc","content":[{"type":"callout","attrs":{"blockId":"tight-nofence-typed-1","kind":"note","title":"T"},"content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"}]}]},{"type":"paragraph","content":[{"type":"text","text":"text"}]}]}]}]}]}},
{"source":"LINUX-3830","names":["tight-typed-in-quote"],"approve":false,"class":false,"linux3830":false,"seed":{"type":"doc","content":[{"type":"blockquote","content":[{"type":"callout","attrs":{"blockId":"tight-typed-in-quote-1","kind":"note","title":"T"},"content":[{"type":"code_block","attrs":{"language":null},"content":[{"type":"text","text":"code"}]},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"}]}]},{"type":"paragraph","content":[{"type":"text","text":"text"}]}]}]}]}]}]}},
{"source":"LINUX-3830","names":["tight-nofence-typed-in-quote"],"approve":false,"class":false,"linux3830":false,"seed":{"type":"doc","content":[{"type":"blockquote","content":[{"type":"callout","attrs":{"blockId":"tight-nofence-typed-in-quote-1","kind":"note","title":"T"},"content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"}]}]},{"type":"paragraph","content":[{"type":"text","text":"text"}]}]}]}]}]}]}},
{"source":"LINUX-3830","names":["code-quote-opened-earlier"],"approve":false,"class":false,"linux3830":false,"seed":{"type":"doc","content":[{"type":"code_block","attrs":{"language":null},"content":[{"type":"text","text":"code"}]},{"type":"blockquote","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"}]}]},{"type":"paragraph","content":[{"type":"text","text":"text"}]}]}]}]}]}}
]`
