package docs

import (
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	changedAskCount    = 24
	changedAskCountEnv = "DISPATCH_CHANGED_DECIDED_ASKS"
	changedAskBatch    = 8

	limitByLabel = "what was deleted with an option stays deleted where the line of another option has its label"
	pastedAfter  = " again "

	limitByWord   = "a comment is orphaned where its word stands twice in its paragraph"
	limitByChange = "a comment whose own option was changed goes with the change, though a copy of its words stands elsewhere"
	limitBySwap   = "what stands under two options that swap their labels in an upload goes with the label"
	limitByEither = "what stands under a line with a new id, the label of one option and the description of another goes with either"
)

var (
	madeDays   = []string{"Monday", "Tuesday", "Wednesday", "Thursday", "Friday"}
	madeLabels = []string{"Red", "Blue", "Green", "Amber"}
	madeNames  = []string{"parcels", "crates"}
	madeTag    = regexp.MustCompile(`k\d+`)
	madeID     = regexp.MustCompile(`\{#\w+`)
	madeDay    = regexp.MustCompile(strings.Join(madeDays, "|"))
)

type madeBlock struct {
	kind  string
	tag   string
	days  [2]string
	under []*madeBlock
}

type madeOption struct {
	label string
	line  madeBlock
	under []*madeBlock
}

type madeComment struct {
	tag    string
	slot   int
	closed bool
}

type madeRef struct{ ask, option int }

var neverDecided = madeRef{ask: -1, option: -1}

type madeChange struct {
	way, kind string
	tag       string
	slot      int
	option    madeRef
	to        string
	toOption  madeRef
	word      string
	into      string
	block     *madeBlock
}

type madeAsk struct {
	question []*madeBlock
	options  []*madeOption
}

type madeDocument struct {
	before, after []*madeBlock
	asks          []*madeAsk
	comments      []madeComment
	changes       []madeChange
	lockBusy      bool
}

type askMaker struct {
	random *rand.Rand
	tags   int
}

func (m *askMaker) oneOf(words ...string) string { return words[m.random.IntN(len(words))] }

func (m *askMaker) block(kinds ...string) *madeBlock {
	m.tags++
	return &madeBlock{kind: m.oneOf(kinds...), tag: fmt.Sprintf("k%d", m.tags), days: [2]string{m.oneOf(madeDays...), m.oneOf(madeDays...)}}
}

func (m *askMaker) standing() *madeBlock {
	block := m.block("paragraph", "paragraph", "paragraph", "task", "task", "ask", "ask", "answered", "quote", "list")
	if block.kind == "quote" || block.kind == "list" {
		for range 1 + m.random.IntN(2) {
			inner := m.block("paragraph")
			if m.random.IntN(2) == 0 {
				inner.under = []*madeBlock{m.block("task", "ask", "answered", "paragraph")}
			}
			block.under = append(block.under, inner)
		}
		block.tag = block.under[0].tag
	}
	return block
}

func (m *askMaker) several(most int) (blocks []*madeBlock) {
	for range m.random.IntN(most + 1) {
		blocks = append(blocks, m.standing())
	}
	return blocks
}

func (m *askMaker) ask(most int) *madeAsk {
	made := &madeAsk{}
	for range 1 + m.random.IntN(2) {
		made.question = append(made.question, m.block("paragraph"))
	}
	for index := range 1 + m.random.IntN(most) {
		made.options = append(made.options, &madeOption{label: madeLabels[index], line: *m.block("paragraph", "paragraph", "label"), under: m.several(2)})
	}
	return made
}

func (d *madeDocument) blocks(visit func(block *madeBlock, inItem bool)) {
	var within func(blocks []*madeBlock, inItem bool)
	within = func(blocks []*madeBlock, inItem bool) {
		for _, block := range blocks {
			visit(block, inItem)
			within(block.under, block.kind == "quote" || block.kind == "list")
		}
	}
	within(d.before, false)
	within(d.after, false)
	for _, ask := range d.asks {
		for _, option := range ask.options {
			within(option.under, false)
		}
	}
}

func makeDocument(seed uint64) *madeDocument {
	m := &askMaker{random: rand.New(rand.NewPCG(seed, 0))}
	made := &madeDocument{before: m.several(2), after: m.several(2), asks: []*madeAsk{m.ask(len(madeLabels))}}
	if m.random.IntN(3) == 0 {
		made.asks = append(made.asks, m.ask(2))
	}
	var tags, movable, questions, lines []string
	made.blocks(func(block *madeBlock, inItem bool) {
		if block.kind != "quote" && block.kind != "list" {
			tags = append(tags, block.tag)
		}
		if !inItem {
			movable = append(movable, block.tag)
		}
		if block.kind == "ask" {
			questions = append(questions, block.tag)
		}
	})
	var options []madeRef
	for index, ask := range made.asks {
		for _, paragraph := range ask.question {
			lines = append(lines, paragraph.tag)
		}
		for option := range ask.options {
			if ask.options[option].line.kind != "label" {
				lines = append(lines, ask.options[option].line.tag)
			}
			options = append(options, madeRef{ask: index, option: option})
		}
	}
	tags = append(tags, lines...)
	for range m.random.IntN(4) {
		comment := madeComment{tag: m.oneOf(tags...), slot: m.random.IntN(2)}
		if !slices.Contains(made.comments, comment) {
			made.comments = append(made.comments, comment)
		}
	}
	kinds := []string{
		"move", "move", "move", "move", "delete", "delete", "copy", "write", "write", "write", "word", "word", "line", "line", "line",
		"label", "label", "swap", "drop", "drop", "reorder", "add", "enter", "enter", "backspace", "backspace", "tab", "tab", "become",
	}
	for range 1 + m.random.IntN(3) {
		change := madeChange{
			way: m.oneOf("typing", "upload", "edit"), kind: m.oneOf(kinds...), slot: m.random.IntN(2),
			option: options[m.random.IntN(len(options))], to: m.oneOf("end", "start", "option", "option", "option"),
			toOption: options[m.random.IntN(len(options))], word: m.oneOf(madeDays...),
		}
		switch change.kind {
		case "move", "delete", "copy":
			if len(movable) == 0 {
				change.kind = "line"
				break
			}
			change.tag = m.oneOf(movable...)
		case "become":
			if len(questions) == 0 {
				change.kind = "line"
				break
			}
			change.tag = m.oneOf(questions...)
			if change.way == "edit" {
				change.way = "upload"
			}
		case "word":
			change.tag = m.oneOf(tags...)
		case "write":
			change.block = m.block("paragraph", "paragraph", "task", "ask")
		case "add":
			change.block = m.block("paragraph", "paragraph", "label")
			if m.random.IntN(2) == 0 {
				change.block.under = []*madeBlock{m.block("paragraph", "task", "ask")}
			}
		case "enter":
			change.way, change.to, change.block = "typing", m.oneOf("start", "middle", "end"), m.block("paragraph")
		case "backspace", "tab":
			change.way = "typing"
		}
		if change.kind == "line" {
			change.tag = m.oneOf(lines...)
		}
		made.changes = append(made.changes, change)
	}
	made.lockBusy = m.random.IntN(4) == 0
	if m.random.IntN(2) == 0 {
		m.copyAsAnOldPage(made, tags, lines, options)
	}
	if made.lockBusy {
		made.changes = append(made.changes, madeChange{way: "typing", kind: "write", to: "end", block: m.block("ask")})
	}
	return made
}

func (m *askMaker) copyAsAnOldPage(made *madeDocument, tags, lines []string, options []madeRef) {
	tag, slot := m.oneOf(tags...), m.random.IntN(2)
	if m.random.IntN(2) == 0 {
		made.changes = nil
	}
	for _, closed := range []bool{false, true} {
		if comment := (madeComment{tag: tag, slot: slot, closed: closed}); !slices.Contains(made.comments, comment) {
			made.comments = append(made.comments, comment)
		}
	}
	for range 1 + m.random.IntN(2) {
		made.changes = append(made.changes, madeChange{
			way: "typing", kind: m.oneOf("twin", "paste"), tag: tag, slot: slot, into: m.oneOf(tags...),
			to: m.oneOf("end", "start", "option"), toOption: options[m.random.IntN(len(options))],
		})
	}
	if m.random.IntN(4) > 0 {
		change := madeChange{
			way: "typing", kind: m.oneOf("drop", "drop", "line"), tag: m.oneOf(lines...), slot: m.random.IntN(2),
			option: made.optionOf(tag), word: m.oneOf(madeDays...),
		}
		if change.option == neverDecided {
			change.option = options[m.random.IntN(len(options))]
		}
		made.changes = append(made.changes, change)
	}
	made.lockBusy = m.random.IntN(2) == 0
}

func (d *madeDocument) optionOf(tag string) madeRef {
	for ask := range d.asks {
		for index, option := range d.asks[ask].options {
			if option.line.tag == tag || slices.Contains(madeTag.FindAllString(strings.Join(madeMarkdown(option.under), " "), -1), tag) {
				return madeRef{ask: ask, option: index}
			}
		}
	}
	return neverDecided
}

func (b *madeBlock) sentence() string {
	return fmt.Sprintf("%s ships on %s and reviews on %s.", b.tag, b.days[0], b.days[1])
}

func prefixed(first, rest, text string) string {
	return first + strings.ReplaceAll(strings.ReplaceAll(text, "\n", "\n"+rest), "\n"+rest+"\n", "\n"+strings.TrimRight(rest, " ")+"\n")
}

func (b *madeBlock) markdown() string {
	switch b.kind {
	case "task":
		return ":::plan_task{#" + b.tag + "}\n" + b.sentence() + "\n:::"
	case "ask", "answered":
		return ":::ask{#" + b.tag + " urgency=\"med\" multiple=\"false\"}\n" + b.sentence() + "\n:::"
	case "quote":
		var parts []string
		for _, inner := range b.under {
			parts = append(parts, inner.sentence())
			parts = append(parts, madeMarkdown(inner.under)...)
		}
		return prefixed("> ", "> ", strings.Join(parts, "\n\n"))
	case "list":
		var items []string
		for _, inner := range b.under {
			items = append(items, prefixed("- ", "  ", strings.Join(append([]string{inner.sentence()}, madeMarkdown(inner.under)...), "\n\n")))
		}
		return strings.Join(items, "\n")
	}
	return b.sentence()
}

func madeMarkdown(blocks []*madeBlock) (parts []string) {
	for _, block := range blocks {
		parts = append(parts, block.markdown())
	}
	return parts
}

func optionMarkdown(label string, line *madeBlock, under []*madeBlock) string {
	if line.kind == "label" {
		return prefixed("- ", "  ", strings.Join(append([]string{label}, madeMarkdown(under)...), "\n\n"))
	}
	text := fmt.Sprintf("%s: %s ships on %s and reviews on [%s](https://trains.example/%s).", label, line.tag, line.days[0], line.days[1], line.tag)
	return prefixed("- ", "  ", strings.Join(append([]string{text}, madeMarkdown(under)...), "\n\n"))
}

func (d *madeDocument) markdown() string {
	parts := madeMarkdown(d.before)
	for index, ask := range d.asks {
		var asked, options []string
		for _, paragraph := range ask.question {
			asked = append(asked, "**Decision** "+paragraph.sentence())
		}
		for _, option := range ask.options {
			options = append(options, optionMarkdown(option.label, &option.line, option.under))
		}
		asked = append(asked, strings.Join(options, "\n"))
		parts = append(parts, ":::::ask{#"+madeNames[index]+" urgency=\"med\" multiple=\"false\"}\n"+strings.Join(asked, "\n\n")+"\n:::::")
		if index == 0 {
			parts = append(append(parts, "Closing words."), madeMarkdown(d.after)...)
		}
	}
	return strings.Join(parts, "\n\n") + "\n"
}

func (d *madeDocument) answered() (ids []string) {
	ids = slices.Clone(madeNames[:len(d.asks)])
	d.blocks(func(block *madeBlock, _ bool) {
		if block.kind == "answered" {
			ids = append(ids, block.tag)
		}
	})
	return ids
}

func (r madeRef) String() string {
	if r == neverDecided {
		return "an option that was never decided"
	}
	return fmt.Sprintf("option %d of %s", r.option+1, madeNames[r.ask])
}

func (c madeChange) String() string {
	text := fmt.Sprintf("by %s: %s", c.way, c.kind)
	switch c.kind {
	case "move", "copy", "delete", "twin":
		text += " " + c.tag
	case "paste":
		text += fmt.Sprintf(" of day %d of %s into %s", c.slot+1, c.tag, c.into)
	case "become":
		text += " a decision, " + c.tag
	case "word", "line":
		text += fmt.Sprintf(" of %s, day %d becomes %s", c.tag, c.slot+1, c.word)
	case "label", "drop", "backspace", "tab":
		text += fmt.Sprintf(" of %s", c.option)
	case "enter":
		text += fmt.Sprintf(" at the %s of %s", c.to, c.option)
		if c.to != "middle" && c.slot == 1 {
			text += ", then " + c.block.sentence()
		}
	case "swap", "reorder":
		text += fmt.Sprintf(" of %s and %s", c.option, c.toOption)
	case "write":
		text += fmt.Sprintf(" %q", c.block.markdown())
	case "add":
		text += fmt.Sprintf(" %q after %s", optionMarkdown("White", c.block, c.block.under), c.option)
	}
	if c.kind == "move" || c.kind == "copy" || c.kind == "twin" || c.kind == "write" {
		if c.to == "option" {
			return fmt.Sprintf("%s to %s", text, c.toOption)
		}
		text += " to the " + c.to
	}
	return text
}

func (d *madeDocument) String() string {
	text := "answered: " + strings.Join(d.answered(), ", ") + "\n" + d.markdown()
	for _, comment := range d.comments {
		text += fmt.Sprintf("a comment on day %d of %s, resolved %t\n", comment.slot+1, comment.tag, comment.closed)
	}
	for _, change := range d.changes {
		text += change.String() + "\n"
	}
	if d.lockBusy {
		text += "a document of the project, whose settlement finds the copy lock busy\n"
	}
	return text
}

func tagIn(node *pmdoc.Node) string { return madeTag.FindString(pmdoc.TextContent(node)) }

func madeAskOf(node *pmdoc.Node) int {
	return slices.IndexFunc(madeNames, func(name string) bool { return strings.HasPrefix(node.ID(), name+"-") })
}

func madeAskIn(tree *pmdoc.Node, ask int) *pmdoc.Node {
	at := slices.IndexFunc(tree.Children, func(node *pmdoc.Node) bool { return madeAskOf(node) == ask })
	if at < 0 {
		return nil
	}
	return tree.Children[at]
}

func optionListIn(ask *pmdoc.Node) *pmdoc.Node {
	if last := len(ask.Children) - 1; last >= 0 && ask.Children[last].Type == "bullet_list" {
		return ask.Children[last]
	}
	return nil
}

func optionsIn(ask *pmdoc.Node) []*pmdoc.Node {
	if list := optionListIn(ask); list != nil {
		return list.Children
	}
	return nil
}

func daysBefore(tree, block *pmdoc.Node, slot int) (day string, occurrence int) {
	counts := map[string]int{}
	found := false
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type != "paragraph" {
			return true
		}
		words := madeDay.FindAllString(pmdoc.TextContent(node), -1)
		for index, word := range words {
			if node == block && index == slot {
				day, occurrence, found = word, counts[word], true
				return false
			}
			counts[word]++
		}
		return true
	})
	if !found {
		return "", 0
	}
	return day, occurrence
}

func paragraphTagged(tree *pmdoc.Node, tag string) (paragraph *pmdoc.Node) {
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type == "paragraph" && tagIn(node) == tag {
			paragraph = node
		}
		return paragraph == nil
	})
	return paragraph
}

func holderOfMade(tree *pmdoc.Node, tag string) (holder *pmdoc.Node, at int) {
	var search func(node *pmdoc.Node, from int) bool
	search = func(node *pmdoc.Node, from int) bool {
		for index := from; index < len(node.Children); index++ {
			child := node.Children[index]
			switch {
			case madeAskOf(child) >= 0:
				for _, item := range optionsIn(child) {
					if search(item, 1) {
						return true
					}
				}
			case child.Type == "list_item":
				if search(child, 1) {
					return true
				}
			case child.Type != "text" && tagIn(child) == tag:
				holder, at = node, index
				return true
			case child.Type == "blockquote" || child.Type == "bullet_list":
				if search(child, 0) {
					return true
				}
			}
		}
		return false
	}
	search(tree, 0)
	return holder, at
}

func underNewIDs(node *pmdoc.Node) *pmdoc.Node {
	copied := pmdoc.StripAnchorMarks(node)
	pmdoc.Walk(copied, func(block *pmdoc.Node) bool {
		block.Attrs.BlockID = pmdoc.Attr[string]{}
		return true
	})
	pmdoc.EnsureBlockIDs(copied)
	return copied
}

type optionsLeft struct {
	run       int
	origins   [][]madeRef
	relabeled map[madeRef]bool
	deleted   map[string]bool
	dropped   map[string]madeRef
	brought   map[string]bool
	twinned   map[string]bool
	swapped   bool

	swappedByUpload map[madeRef]madeRef
}

func (o *optionsLeft) copied() *optionsLeft {
	copied := *o
	copied.origins = slices.Clone(o.origins)
	for ask := range copied.origins {
		copied.origins[ask] = slices.Clone(copied.origins[ask])
	}
	copied.relabeled, copied.deleted = maps.Clone(o.relabeled), maps.Clone(o.deleted)
	copied.dropped, copied.brought, copied.twinned = maps.Clone(o.dropped), maps.Clone(o.brought), maps.Clone(o.twinned)
	copied.swappedByUpload = maps.Clone(o.swappedByUpload)
	return &copied
}

func (o *optionsLeft) stands(option madeRef) bool {
	return option != neverDecided && option.ask < len(o.origins) && slices.Contains(o.origins[option.ask], option)
}

func (o *optionsLeft) beside(item madeRef) madeRef {
	origins := o.origins[item.ask]
	for index := item.option; index >= 0; index-- {
		if origins[index] != neverDecided {
			return origins[index]
		}
	}
	for _, origin := range origins[item.option:] {
		if origin != neverDecided {
			return origin
		}
	}
	return neverDecided
}

func (o *optionsLeft) remove(ask *pmdoc.Node, at madeRef) (item *pmdoc.Node) {
	list := optionListIn(ask)
	item = list.Children[at.option]
	list.Children = slices.Delete(list.Children, at.option, at.option+1)
	o.origins[at.ask] = slices.Delete(o.origins[at.ask], at.option, at.option+1)
	if len(list.Children) == 0 {
		ask.Children = ask.Children[:len(ask.Children)-1]
	}
	return item
}

func (o *optionsLeft) insert(ask *pmdoc.Node, at madeRef, item *pmdoc.Node, origin madeRef) {
	list := optionListIn(ask)
	list.Children = slices.Insert(list.Children, at.option, item)
	o.origins[at.ask] = slices.Insert(o.origins[at.ask], at.option, origin)
}

func idsOfRun(run int, markdown string) string {
	return madeID.ReplaceAllString(markdown, fmt.Sprintf("${0}-r%d", run))
}

func (c madeChange) place(tree, node *pmdoc.Node, options *optionsLeft, op model.EditOp) (model.EditOp, bool) {
	holder, at := tree, len(tree.Children)
	switch c.to {
	case "start":
		at = 0
	case "option":
		if !options.stands(c.toOption) {
			return op, false
		}
		holder = optionsIn(madeAskIn(tree, c.toOption.ask))[slices.Index(options.origins[c.toOption.ask], c.toOption)]
		at = len(holder.Children)
	}
	if at == 0 {
		op.Before = "block:" + holder.Children[0].ID()
	} else {
		op.After = "block:" + holder.Children[at-1].ID()
	}
	holder.Children = slices.Insert(holder.Children, at, node)
	return op, true
}

func withoutID(node *pmdoc.Node, children ...*pmdoc.Node) *pmdoc.Node {
	made := *node
	made.Attrs.BlockID, made.Children = pmdoc.Attr[string]{}, children
	return &made
}

func (c madeChange) onBlock(t *testing.T, tree *pmdoc.Node, options *optionsLeft) (ops []model.EditOp, done bool) {
	holder, at := holderOfMade(tree, c.tag)
	if holder == nil {
		return nil, false
	}
	node := holder.Children[at]
	markdown, err := renderBlock(node)
	if err != nil {
		t.Fatalf("render %s: %v", c.tag, err)
	}
	switch c.kind {
	case "become":
		if node.Type != "ask" {
			return nil, false
		}
		decision := parsedBlockOf(t, ":::decision{#"+node.ID()+"}\nWe do.\n:::\n")
		decision.Children = node.Children
		holder.Children[at] = decision
		return nil, true
	case "copy":
		if strings.Contains(markdown, `state="answered"`) {
			return nil, false
		}
		node = underNewIDs(node)
		if markdown, err = renderBlock(node); err != nil {
			t.Fatalf("render the copy of %s: %v", c.tag, err)
		}
		op, placed := c.place(tree, node, options, model.EditOp{Op: "insert", Markdown: markdown})
		return []model.EditOp{op}, placed
	}
	holder.Children = slices.Delete(holder.Children, at, at+1)
	if c.kind == "delete" {
		for _, tag := range madeTag.FindAllString(pmdoc.TextContent(node), -1) {
			options.deleted[tag] = true
		}
		return []model.EditOp{{Op: "delete", Block: node.ID()}}, true
	}
	op, placed := c.place(tree, node, options, model.EditOp{Op: "move", Block: node.ID()})
	return []model.EditOp{op}, placed
}

func (c madeChange) twin(t *testing.T, tree *pmdoc.Node, options *optionsLeft) bool {
	node := paragraphTagged(tree, c.tag)
	if holder, at := holderOfMade(tree, c.tag); holder != nil {
		node = holder.Children[at]
	}
	if node == nil {
		return false
	}
	if markdown, err := renderBlock(node); err != nil {
		t.Fatalf("render %s: %v", c.tag, err)
	} else if strings.Contains(markdown, `state="answered"`) {
		return false
	}
	copied := copyOfNode(node)
	for _, tag := range madeTag.FindAllString(pmdoc.TextContent(copied), -1) {
		options.twinned[tag] = true
	}
	_, placed := c.place(tree, copied, options, model.EditOp{})
	return placed
}

func (c madeChange) paste(tree *pmdoc.Node) bool {
	from, into := paragraphTagged(tree, c.tag), paragraphTagged(tree, c.into)
	if from == nil || into == nil {
		return false
	}
	for _, text := range from.Children {
		if slices.ContainsFunc(text.Marks, func(mark pmdoc.Mark) bool { return mark.Type == string(MarkComment) }) {
			into.Children = append(into.Children, &pmdoc.Node{Type: "text", Text: pastedAfter}, copyOfNode(text))
			return true
		}
	}
	return false
}

func (c madeChange) onWord(tree *pmdoc.Node) (ops []model.EditOp, done bool) {
	paragraph := paragraphTagged(tree, c.tag)
	if paragraph == nil {
		return nil, false
	}
	day, occurrence := daysBefore(tree, paragraph, c.slot)
	if day == "" || day == c.word {
		return nil, false
	}
	seen := 0
	for _, text := range paragraph.Children {
		for from := 0; ; {
			at := madeDay.FindStringIndex(text.Text[from:])
			if at == nil {
				break
			}
			if seen == c.slot {
				text.Text = text.Text[:from+at[0]] + c.word + text.Text[from+at[1]:]
				return []model.EditOp{{Op: "replace", Find: day, With: c.word, Occurrence: &occurrence}}, true
			}
			seen, from = seen+1, from+at[1]
		}
	}
	return nil, false
}

func (c madeChange) enter(t *testing.T, ask, item *pmdoc.Node, at madeRef, options *optionsLeft) bool {
	line := item.Children[0]
	var typed, second []*pmdoc.Node
	if c.slot == 1 {
		typed = parsedBlockOf(t, optionMarkdown("White", c.block, nil)+"\n").Children[0].Children[0].Children
	}
	switch c.to {
	case "start":
		line.Children, second = typed, line.Children
	case "end":
		second = typed
	default:
		const middle = " and reviews on "
		half := slices.IndexFunc(line.Children, func(text *pmdoc.Node) bool { return strings.Contains(text.Text, middle) })
		if half < 0 {
			return false
		}
		text := *line.Children[half]
		from := strings.Index(text.Text, middle)
		second = append([]*pmdoc.Node{&text}, line.Children[half+1:]...)
		first := text
		first.Text, text.Text = text.Text[:from], text.Text[from:]
		line.Children = append(line.Children[:half:half], &first)
	}
	entered := withoutID(item, append([]*pmdoc.Node{withoutID(line, second...)}, item.Children[1:]...)...)
	item.Children = item.Children[:1:1]
	at.option++
	options.insert(ask, at, entered, neverDecided)
	if c.to == "start" {
		origins := options.origins[at.ask]
		origins[at.option-1], origins[at.option] = neverDecided, c.option
	}
	return true
}

func (c madeChange) onOption(t *testing.T, tree *pmdoc.Node, options *optionsLeft) (ops []model.EditOp, done bool) {
	if !options.stands(c.option) {
		return nil, false
	}
	at := madeRef{ask: c.option.ask, option: slices.Index(options.origins[c.option.ask], c.option)}
	ask := madeAskIn(tree, at.ask)
	item := optionsIn(ask)[at.option]
	labelled := func(item *pmdoc.Node) bool {
		return len(item.Children[0].Children) > 0 && item.Children[0].Children[0].Text != ""
	}
	relabel := func(item *pmdoc.Node, label string) model.EditOp {
		line := item.Children[0]
		first := line.Children[0]
		old, rest, described := strings.Cut(first.Text, ":")
		if !described {
			first.Text = label
			return model.EditOp{Op: "replace", Find: old, With: label}
		}
		first.Text = label + ":" + rest
		return model.EditOp{Op: "replace", Find: old + ": " + tagIn(line), With: label + ": " + tagIn(line)}
	}
	switch c.kind {
	case "label":
		if !labelled(item) {
			return nil, false
		}
		options.relabeled[c.option] = true
		return []model.EditOp{relabel(item, "Violet")}, true
	case "drop":
		op := model.EditOp{Op: "delete", Block: item.ID()}
		if list := optionListIn(ask); len(list.Children) == 1 {
			op.Block = list.ID()
		}
		for _, tag := range madeTag.FindAllString(pmdoc.TextContent(item), -1) {
			options.dropped[tag] = c.option
		}
		options.remove(ask, at)
		return []model.EditOp{op}, true
	case "add":
		markdown := idsOfRun(options.run, optionMarkdown("White", c.block, c.block.under))
		op := model.EditOp{Op: "insert", After: "block:" + item.ID(), Markdown: markdown}
		at.option++
		options.insert(ask, at, parsedBlockOf(t, markdown+"\n").Children[0], neverDecided)
		return []model.EditOp{op}, true
	case "enter":
		return nil, c.enter(t, ask, item, at, options)
	case "backspace", "tab":
		if at.option == 0 {
			return nil, false
		}
		before := optionsIn(ask)[at.option-1]
		list := optionListIn(ask)
		options.remove(ask, at)
		if c.kind == "backspace" {
			before.Children = append(before.Children, item.Children...)
			return nil, true
		}
		if last := before.Children[len(before.Children)-1]; last.Type == "bullet_list" {
			last.Children = append(last.Children, item)
			return nil, true
		}
		before.Children = append(before.Children, withoutID(list, item))
		return nil, true
	}
	if !options.stands(c.toOption) || c.option == c.toOption {
		return nil, false
	}
	to := madeRef{ask: c.toOption.ask, option: slices.Index(options.origins[c.toOption.ask], c.toOption)}
	toAsk := madeAskIn(tree, to.ask)
	other := optionsIn(toAsk)[to.option]
	switch c.kind {
	case "swap":
		if to.ask != at.ask || !labelled(item) || !labelled(other) {
			return nil, false
		}
		options.relabeled[c.option], options.relabeled[c.toOption] = true, true
		options.swapped = options.swapped || c.way == "upload"
		mine, _, _ := strings.Cut(item.Children[0].Children[0].Text, ":")
		theirs, _, _ := strings.Cut(other.Children[0].Children[0].Text, ":")
		return []model.EditOp{relabel(item, "Violet"), relabel(other, mine), relabel(item, theirs)}, true
	case "reorder":
		op := model.EditOp{Op: "move", Block: item.ID(), After: "block:" + other.ID()}
		origin := c.option
		switch {
		case to.ask != at.ask:
			origin = neverDecided
			options.brought[madeNames[to.ask]+": "+strippedMarkdown(item.Children[0])] = true
			to.option++
		case to.option < at.option:
			op.After, op.Before = "", "block:"+other.ID()
		}
		options.remove(ask, at)
		options.insert(toAsk, to, item, origin)
		return []model.EditOp{op}, true
	}
	t.Fatalf("no change %q", c.kind)
	return nil, false
}

func (c madeChange) on(t *testing.T, tree *pmdoc.Node, options *optionsLeft) (ops []model.EditOp, done bool) {
	switch c.kind {
	case "move", "delete", "copy", "become":
		return c.onBlock(t, tree, options)
	case "twin":
		return nil, c.twin(t, tree, options)
	case "paste":
		return nil, c.paste(tree)
	case "word", "line":
		return c.onWord(tree)
	case "write":
		markdown := idsOfRun(options.run, c.block.markdown())
		op, placed := c.place(tree, parsedBlockOf(t, markdown+"\n"), options, model.EditOp{Op: "insert", Markdown: markdown})
		return []model.EditOp{op}, placed
	}
	return c.onOption(t, tree, options)
}

type changedAskRig struct {
	service, again *Service
	runs           int
	refused, done  map[string]int
	limits         map[string]string
	limited        map[string]int
	reached        map[string]int
	lockWaited     int
}

func settleUnderABusyCopyLock(t *testing.T, service *Service, document string) (waited bool) {
	t.Helper()
	ctx := testwait.Context(t)
	awaitRoomAppends(t, service, document, "reach persistence", service.waitForPendingUpdates)
	awaitRoomAppends(t, service, document, "become durable", service.waitForDurableAppends)
	holder, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the copy lock's holder: %v", err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := advisorystore.LockProjectCopies("DOC").Exec(ctx, holder); err != nil {
		t.Fatalf("take DOC's copy lock: %v", err)
	}
	settled := make(chan struct{})
	go func() {
		defer close(settled)
		settleNow(service, document)
	}()
	waited = testwait.Until(t, "the settlement to end or to wait for the copy lock", func() (waits, reached bool) {
		select {
		case <-settled:
			return false, true
		default:
		}
		waits = lockWaits(t, ctx, service.store, copyLockWait) > 0
		return waits, waits
	})
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release DOC's copy lock: %v", err)
	}
	testwait.Receive(t, "the settlement to end", settled)
	return waited
}

func newChangedAskRig(t *testing.T) *changedAskRig {
	t.Helper()
	database := storetest.Open(t)
	rig := &changedAskRig{
		service: newTestServiceOn(t, database), again: newTestServiceOn(t, database),
		refused: map[string]int{}, done: map[string]int{}, limits: map[string]string{}, limited: map[string]int{}, reached: map[string]int{},
	}
	for _, service := range []*Service{rig.service, rig.again} {
		service.settle = time.Hour
		holdRoomsResident(t, service)
	}
	createDocument(t, database, "# The issue of the comments")
	return rig
}

func (r *changedAskRig) change(t *testing.T, document string, peer *roomPeer, change madeChange, options *optionsLeft) {
	t.Helper()
	tree, tried := liveTree(t, r.service, document), options.copied()
	held := map[string]madeRef{}
	for ask, origins := range options.origins {
		for index, item := range optionsIn(madeAskIn(tree, ask)) {
			held[item.ID()] = origins[index]
		}
	}
	ops, done := change.on(t, tree, tried)
	if !done {
		return
	}
	var err error
	switch change.way {
	case "edit":
		_, err = joinedApplyOps(r.service, document, ops, editingSession, nil)
	case "upload":
		pmdoc.EnsureBlockIDs(tree)
		var markdown string
		if markdown, err = renderTree(tree); err != nil {
			t.Fatalf("render the changed document: %v", err)
		}
		precondition := liveDocumentToken(t, r.service, document)
		err = joinedWrite(r.service, func(ctx context.Context) error {
			_, err := WriteDocumentText(ctx, r.service, document, markdown, editingSession, nil, false, precondition)
			return err
		})
	}
	if err != nil {
		r.refused[change.way+" "+change.kind]++
		r.limits["refused "+change.way+" "+change.kind] = err.Error()
	}
	if change.way == "typing" || err != nil {
		tried = options.copied()
		peer.sync()
		typed := peer.editTree
		if change.kind == "twin" || len(options.twinned) > 0 {
			typed = peer.editTreeAsAnOldPage
		}
		typed(func(tree *pmdoc.Node) *pmdoc.Node {
			change.on(t, tree, tried)
			return tree
		})
	}
	*options = *tried
	if change.kind == "swap" && change.way == "upload" && err == nil {
		options.swappedByUpload[change.option], options.swappedByUpload[change.toOption] = change.toOption, change.option
	}
	r.done[change.way+" "+change.kind]++
	for ask, origins := range options.origins {
		items := optionsIn(madeAskIn(liveTree(t, r.service, document), ask))
		if change.way == "edit" && err == nil && len(items) > len(origins) {
			options.origins[ask] = nil
			for _, item := range items {
				origin, stood := held[item.ID()]
				if !stood {
					origin = neverDecided
				}
				options.origins[ask] = append(options.origins[ask], origin)
			}
			r.limits["an agent's edit puts a list behind the last block of an option, and its items become options"] = change.String()
			r.limited["an agent's edit puts a list behind the last block of an option, and its items become options"]++
			continue
		}
		if len(items) != len(origins) {
			t.Fatalf("after %s the ask %s has %d options, and the test counts %d", change, madeNames[ask], len(items), len(origins))
		}
	}
}

func (r *changedAskRig) answered(t *testing.T, document string, made *madeDocument) (answered map[string]asks.Ask) {
	t.Helper()
	open := openAsksOf(t, r.service, document)
	answered = map[string]asks.Ask{}
	for index, name := range made.answered() {
		id := fmt.Sprintf("%s-r%d", name, r.runs)
		if !slices.Contains(open, id) {
			t.Fatalf("the made document opens the asks %q and not %s:\n%s\nstored as\n%s", open, id, made, storedMarkdown(t, r.service.store, document))
		}
		words := "They do."
		answer := &model.AskAnswer{User: "alice", Selected: []string{}, Text: &words, At: time.Now().UTC()}
		if index < len(made.asks) {
			answer.Selected, answer.Text = []string{made.asks[index].options[0].label}, nil
		}
		if err := closeSource(context.Background(), r.service, document, id, blockAskOn(t, r.service, document, id), answer, nil); err != nil {
			t.Fatal(err)
		}
		answered[id] = blockAskOn(t, r.service, document, id)
	}
	settleCurrentGeneration(t, r.service, document)
	return answered
}

func (r *changedAskRig) play(t *testing.T, made *madeDocument) (faults []string) {
	t.Helper()
	r.runs++
	create := createDocument
	if made.lockBusy {
		create = createProjectDocument
	}
	document := create(t, r.service.store, "# First")
	seedServiceText(t, r.service, document, idsOfRun(r.runs, made.markdown()))
	settleCurrentGeneration(t, r.service, document)
	var comments []string
	for _, comment := range made.comments {
		tree := liveTree(t, r.service, document)
		if paragraph := paragraphTagged(tree, comment.tag); paragraph != nil {
			day, occurrence := daysBefore(tree, paragraph, comment.slot)
			id := uuid.NewString()
			anchorWithID(t, r.service, document, id, MarkComment, day, occurrence)
			comments = append(comments, id)
			if !comment.closed {
				continue
			}
			if _, err := r.service.store.Pool.Exec(context.Background(),
				`update comments set resolved = true, resolved_by = '{"kind":"user","id":"alice"}', resolved_at = now() where id = $1`, id); err != nil {
				t.Fatalf("resolve the comment on %s: %v", comment.tag, err)
			}
		}
	}
	answered := r.answered(t, document, made)
	decided := liveTree(t, r.service, document)

	options := &optionsLeft{
		run: r.runs, relabeled: map[madeRef]bool{}, deleted: map[string]bool{}, dropped: map[string]madeRef{}, brought: map[string]bool{},
		twinned: map[string]bool{}, swappedByUpload: map[madeRef]madeRef{},
	}
	for ask := range made.asks {
		options.origins = append(options.origins, nil)
		for option := range made.asks[ask].options {
			options.origins[ask] = append(options.origins[ask], madeRef{ask: ask, option: option})
		}
	}
	orphaned := map[string]bool{}
	peer := newRoomPeer(t, r.service, document, 1, typist, nil)
	states := []*changedDocument{readChanged(decided, answered, nil)}
	for _, change := range made.changes {
		r.change(t, document, peer, change, options)
		live := readChanged(liveTree(t, r.service, document), answered, options)
		states = append(states, live)
		if change.way != "typing" {
			for id := range states[0].comments {
				orphaned[id] = len(live.comments[id]) == 0 && live.readsAs(states[0])
			}
		}
	}
	before, _ := r.commentRows(t, document, 0)
	var since int64
	if err := r.service.store.Pool.QueryRow(context.Background(), "select coalesce(max(id), 0) from events").Scan(&since); err != nil {
		t.Fatalf("read the last event before the settlement: %v", err)
	}
	judge := func(when string, service *Service, again bool) {
		judged := &judgedChange{
			decided: states[0], left: states[len(states)-1], states: states,
			settled: readChanged(persistedProofTree(t, service.store, document), answered, nil),
			options: options, changes: made.changes, orphaned: orphaned, limits: map[string]string{}, reached: map[string]int{},
			commented: comments, before: before,
		}
		judged.rows, judged.published = r.commentRows(t, document, since)
		judged.judge(openAsksOf(t, service, document))
		if !again {
			for what := range judged.reached {
				r.reached[what]++
				if made.lockBusy {
					r.reached[what+", the copy lock busy"]++
				}
			}
		}
		for id, was := range answered {
			if now := blockAskOn(t, service, document, id); now.State != was.State || now.Question != was.Question || !reflect.DeepEqual(now.Options, was.Options) || !reflect.DeepEqual(now.Answer, was.Answer) {
				judged.fault("answer: the ask of %s was %s with %+v, and is %s with %+v", id, was.State, was.Answer, now.State, now.Answer)
			}
		}
		for _, fault := range judged.faults {
			faults = append(faults, when+": "+fault)
		}
		for limit, example := range judged.limits {
			if !again {
				r.limited[limit]++
			}
			if _, known := r.limits[limit]; !known {
				r.limits[limit] = example + "\n" + made.String()
			}
		}
	}
	if made.lockBusy {
		editAsPeer(t, r.service, document, appendUnidentifiedBlocks(t, "Closing note.\n"))
		if settleUnderABusyCopyLock(t, r.service, document) {
			r.lockWaited++
		}
	} else {
		settleCurrentGeneration(t, r.service, document)
	}
	judge("after the settlement", r.service, false)
	typeWord(newRoomPeer(t, r.again, document, 2, typist, nil), "Closing words.", "words", "lines")
	settleCurrentGeneration(t, r.again, document)
	judge("once the room is loaded again", r.again, true)
	return faults
}

type commentRow struct {
	block, quote       string
	orphaned, resolved bool
}

func (r *changedAskRig) commentRows(t *testing.T, document string, since int64) (rows map[string]commentRow, orphansPublished map[string]int) {
	t.Helper()
	ctx := context.Background()
	rows, orphansPublished = map[string]commentRow{}, map[string]int{}
	stored, err := r.service.store.Pool.Query(ctx, `
		select c.id::text, coalesce(anchor->>'block_id', ''), coalesce(anchor->>'quote', ''), coalesce((anchor->>'orphaned')::boolean, false), resolved,
			(select count(*) from events e where e.id > $2 and e.type = 'comment.anchor_refreshed' and e.payload->>'id' = c.id::text
				and coalesce((e.payload->'anchor'->>'orphaned')::boolean, false))
		from comments c where anchor->>'artifact_id' = $1`, document, since)
	if err != nil {
		t.Fatalf("read the rows of the comments: %v", err)
	}
	defer stored.Close()
	for stored.Next() {
		var id string
		var row commentRow
		var orphans int
		if err := stored.Scan(&id, &row.block, &row.quote, &row.orphaned, &row.resolved, &orphans); err != nil {
			t.Fatalf("read the row of a comment: %v", err)
		}
		rows[id], orphansPublished[id] = row, orphans
	}
	if err := stored.Err(); err != nil {
		t.Fatalf("read the rows of the comments: %v", err)
	}
	return rows, orphansPublished
}

type standingBlock struct {
	node         *pmdoc.Node
	text, parent string
	option       madeRef
	beside       madeRef
}

func (b standingBlock) String() string {
	return fmt.Sprintf("the %s %s %q", b.node.Type, b.node.ID(), tagIn(b.node))
}

type decidedLine struct {
	id, text string
	days     []string
}

func (l decidedLine) option() (label, description string) {
	label, description, _ = strings.Cut(l.text, ": ")
	return label, description
}

type commentSpot struct {
	ask         string
	line, block string
	tag         string
	slot        int
}

func (p commentSpot) String() string {
	return fmt.Sprintf("day %d of %s in %s%s", p.slot+1, p.tag, p.line, p.block)
}

type markedWords struct {
	place            commentSpot
	paragraph, words string
}

type changedDocument struct {
	lines    map[string]decidedLine
	order    map[string][]string
	unread   map[string]bool
	blocks   map[string]standingBlock
	copies   map[string]int
	ids      map[string]int
	named    map[string]*pmdoc.Node
	comments map[string][]commentSpot
	marked   map[string][]markedWords
}

func strippedMarkdown(node *pmdoc.Node) string {
	markdown, err := renderBlock(pmdoc.StripAnchorMarks(node))
	if err != nil {
		return "unrendered: " + err.Error()
	}
	return strings.TrimSpace(markdown)
}

func readChanged(tree *pmdoc.Node, answered map[string]asks.Ask, options *optionsLeft) *changedDocument {
	d := &changedDocument{
		lines: map[string]decidedLine{}, order: map[string][]string{}, unread: map[string]bool{}, blocks: map[string]standingBlock{},
		copies: map[string]int{}, ids: map[string]int{}, named: map[string]*pmdoc.Node{}, comments: map[string][]commentSpot{}, marked: map[string][]markedWords{},
	}
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if id := node.ID(); id != "" {
			d.ids[id]++
			d.named[id] = node
		}
		if node.Type == "paragraph" {
			d.copies[tagIn(node)]++
		}
		return true
	})
	commentsOn := func(paragraph *pmdoc.Node, ask, line string) {
		place := commentSpot{ask: ask, line: line, tag: tagIn(paragraph)}
		if line == "" {
			place.block = paragraph.ID()
		}
		for _, text := range paragraph.Children {
			for _, mark := range text.Marks {
				if mark.Type == string(MarkComment) {
					id := mark.Attrs.ID().Value()
					d.comments[id] = append(d.comments[id], place)
					d.marked[id] = append(d.marked[id], markedWords{place: place, paragraph: paragraph.ID(), words: text.Text})
				}
			}
			place.slot += strings.Count(text.Text, "and reviews on ") + strings.Count(text.Text, pastedAfter)
		}
	}
	line := func(ask string, paragraph *pmdoc.Node, name string) {
		d.lines[name] = decidedLine{id: paragraph.ID(), text: strippedMarkdown(paragraph), days: madeDay.FindAllString(pmdoc.TextContent(paragraph), -1)}
		d.order[ask] = append(d.order[ask], name)
		if d.unread[ask] {
			name = ""
		}
		commentsOn(paragraph, ask, name)
	}
	var visit func(nodes []*pmdoc.Node, parent string, option madeRef)
	beside := neverDecided
	visit = func(nodes []*pmdoc.Node, parent string, option madeRef) {
		for _, node := range nodes {
			if node.ID() == "" || node.Type == "paragraph" && strings.HasPrefix(pmdoc.TextContent(node), "Closing ") {
				continue
			}
			block := standingBlock{node: node, parent: parent, option: option, beside: beside}
			if node.Type == "paragraph" {
				block.text = strippedMarkdown(node)
				commentsOn(node, "", "")
			}
			d.blocks[node.ID()] = block
			if _, decided := answered[node.ID()]; !decided || node.Type != "ask" {
				visit(node.Children, node.ID(), option)
				continue
			}
			if _, err := parseAskBlock(node); err != nil {
				d.unread[node.ID()] = true
			}
			question := 0
			for _, child := range node.Children {
				if child.Type == "paragraph" {
					question++
					line(node.ID(), child, fmt.Sprintf("paragraph %d of %s", question, node.ID()))
				}
			}
			ask := madeAskOf(node)
			for index, item := range optionsIn(node) {
				origin := madeRef{ask: ask, option: index}
				if options != nil {
					origin = options.origins[ask][index]
					beside = options.beside(madeRef{ask: ask, option: index})
				}
				name := origin.String()
				if origin == neverDecided {
					name = fmt.Sprintf("line %d of %s, never decided", index+1, node.ID())
				}
				line(node.ID(), item.Children[0], name)
				visit(item.Children[1:], "an option of "+node.ID(), origin)
				beside = neverDecided
			}
		}
	}
	visit(tree.Children, "the document", neverDecided)
	return d
}

func (d *changedDocument) wording(ask string) (lines []string) {
	for _, name := range d.order[ask] {
		lines = append(lines, name+": "+d.lines[name].text)
	}
	return lines
}

func (d *changedDocument) readsAs(decided *changedDocument) bool {
	for ask := range decided.order {
		if !slices.Equal(d.wording(ask), decided.wording(ask)) {
			return false
		}
	}
	return true
}

type judgedChange struct {
	decided, left, settled *changedDocument
	states                 []*changedDocument
	options                *optionsLeft
	changes                []madeChange
	orphaned               map[string]bool
	commented              []string
	before, rows           map[string]commentRow
	published              map[string]int
	faults                 []string
	limits                 map[string]string
	reached                map[string]int
}

func (j *judgedChange) fault(format string, args ...any) {
	j.faults = append(j.faults, fmt.Sprintf(format, args...))
}

func (j *judgedChange) certain(option madeRef) bool {
	_, was := j.decided.lines[option.String()].option()
	_, now := j.left.lines[option.String()].option()
	return j.options.stands(option) && !(j.options.relabeled[option] && (was != now || was == "" || j.options.swapped))
}

func (j *judgedChange) allCertain(ask int) bool {
	for name := range j.decided.lines {
		for option := range madeLabels {
			if ref := (madeRef{ask: ask, option: option}); ask >= 0 && ref.String() == name && !j.certain(ref) {
				return false
			}
		}
	}
	return ask >= 0
}

func (j *judgedChange) decidedOption(ask int, is func(line decidedLine) bool) madeRef {
	for option := range madeLabels {
		ref := madeRef{ask: ask, option: option}
		if line, decided := j.decided.lines[ref.String()]; decided && is(line) {
			return ref
		}
	}
	return neverDecided
}

func (j *judgedChange) heldBy(ask int, line decidedLine) madeRef {
	return j.decidedOption(ask, func(decided decidedLine) bool { return decided.id == line.id })
}

func (j *judgedChange) labelStandsOnTheLineOfAnother(option madeRef) bool {
	label, _ := j.decided.lines[option.String()].option()
	return slices.ContainsFunc(j.left.order[j.askOf(option)], func(name string) bool {
		line := j.left.lines[name]
		labelled, now := line.option()
		holder := j.heldBy(option.ask, line)
		_, was := j.decided.lines[holder.String()].option()
		return labelled == label && holder != neverDecided && holder != option && (was == "" || now != was || j.left.ids[line.id] > 1)
	})
}

func (j *judgedChange) anUploadGaveItsLabelToAnother(option madeRef) bool {
	other, swapped := j.options.swappedByUpload[option]
	line, stands := j.left.lines[other.String()]
	label, _ := j.decided.lines[option.String()].option()
	now, _ := line.option()
	holder := j.heldBy(option.ask, line)
	return swapped && stands && now == label && (holder == option || holder == neverDecided)
}

func (j *judgedChange) wentWithLabelOrDescription(line decidedLine, ask int, to madeRef) bool {
	label, description := line.option()
	labelled := j.decidedOption(ask, func(decided decidedLine) bool { was, _ := decided.option(); return was == label })
	described := j.decidedOption(ask, func(decided decidedLine) bool { _, was := decided.option(); return was == description && was != "" })
	return j.heldBy(ask, line) == neverDecided && labelled != neverDecided && described != neverDecided && labelled != described &&
		(to == labelled || to == described)
}

func (j *judgedChange) askOf(option madeRef) string {
	return fmt.Sprintf("%s-r%d", madeNames[option.ask], j.options.run)
}

func (j *judgedChange) stoodBefore(id string, block standingBlock) (itself, wentWithAnOption bool) {
	for _, state := range j.states {
		_, stood := state.blocks[id]
		itself = itself || stood
		for _, was := range state.blocks {
			if was.option != neverDecided && !j.certain(was.option) && was.node.Type == block.node.Type && tagIn(was.node) == tagIn(block.node) {
				wentWithAnOption = true
			}
		}
	}
	return itself, wentWithAnOption
}

func (j *judgedChange) judge(open []string) {
	for id, count := range j.settled.ids {
		if count > 1 {
			j.fault("id twice: %s", id)
		}
	}
	for ask := range j.decided.order {
		want, got := j.decided.wording(ask), j.settled.wording(ask)
		if j.left.unread[ask] {
			j.limits["an ask with an option that has no words is not read, so nothing of it is put back"] = ask
			continue
		}
		if len(got) > 0 && !slices.Equal(got, want) {
			j.fault("decided words: the ask reads\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
	j.judgeWhatWasLeft()
	j.judgeWhatCameBack()
	var questions []string
	for id, block := range j.settled.blocks {
		if _, decided := j.decided.order[id]; block.node.Type == "ask" && !decided {
			questions = append(questions, id)
		}
	}
	slices.Sort(questions)
	slices.Sort(open)
	if !slices.Equal(open, questions) {
		j.fault("questions: open are %q, and the text holds %q", open, questions)
	}
	j.judgeComments()
	j.judgeRows()
}

func (j *judgedChange) twinned(node *pmdoc.Node) bool { return j.options.twinned[tagIn(node)] }

func (j *judgedChange) judgeWhatWasLeft() {
	for tag := range j.options.twinned {
		switch was, now := j.left.copies[tag], j.settled.copies[tag]; {
		case now < was:
			j.fault("lost: %s stood %d times and stands %d times", tag, was, now)
		case now > was+j.decided.copies[tag]:
			j.fault("twice: %s stood %d times and stands %d times", tag, was, now)
		}
	}
	for id, was := range j.left.blocks {
		if j.left.ids[id] > 1 {
			j.reached["a block id twice"]++
		}
		if j.twinned(was.node) {
			continue
		}
		now, stands := j.settled.blocks[id]
		switch {
		case !stands:
			j.fault("lost: %s", was)
		case now.node.Type != was.node.Type || now.text != was.text:
			j.fault("changed: %s read %q and reads %q", was, was.text, now.text)
		case now.parent != was.parent:
			j.fault("wrong place: %s stood in %s and stands in %s", was, was.parent, now.parent)
		case !strings.HasPrefix(was.parent, "an option") || was.option == now.option || j.left.unread[strings.TrimPrefix(was.parent, "an option of ")]:
		case was.option == neverDecided && (now.option == was.beside || !j.allCertain(was.beside.ask)):
		case j.options.relabeled[was.option] && j.options.swapped:
			j.limits[limitBySwap] = was.String()
		case !j.certain(was.option):
			j.limits["what stands under an option with another label and another description can go to another option"] = was.String()
		case j.wentWithLabelOrDescription(j.left.lines[was.option.String()], was.option.ask, now.option):
			j.limits[limitByEither] = was.String()
		default:
			j.fault("wrong place: %s stood under %s and stands under %s", was, was.option, now.option)
		}
	}
}

func (j *judgedChange) judgeWhatCameBack() {
	for _, was := range j.decided.blocks {
		if was.option == neverDecided || j.options.stands(was.option) || j.left.unread[j.askOf(was.option)] || was.node.Type != "paragraph" {
			continue
		}
		if tag := tagIn(was.node); j.settled.copies[tag] == 0 && !j.options.deleted[tag] {
			if j.options.brought[madeNames[was.option.ask]+": "+j.decided.lines[was.option.String()].text] {
				j.limits["an option of another ask with the same words takes the place of a deleted one, and what stood under that one is gone"] = was.String()
				continue
			}
			if with, dropped := j.options.dropped[tag]; dropped && with == was.option && j.left.copies[tag] == 0 &&
				(j.labelStandsOnTheLineOfAnother(was.option) || j.anUploadGaveItsLabelToAnother(was.option)) {
				j.limits[limitByLabel] = was.String()
				continue
			}
			_, description := j.decided.lines[was.option.String()].option()
			if j.options.swapped && j.options.relabeled[was.option] && description == "" && j.labelStandsOnTheLineOfAnother(was.option) {
				j.limits[limitBySwap] = was.String()
				continue
			}
			j.fault("lost: %s, which went with %s", was, was.option)
		}
	}
	for id, block := range j.settled.blocks {
		if _, stood := j.left.blocks[id]; stood || j.twinned(block.node) {
			continue
		}
		itself, wentWithAnOption := j.stoodBefore(id, block)
		switch {
		case !wentWithAnOption:
			j.fault("back: %s, which did not stand under an option that is gone", block)
		case pmdoc.IsTypedBlock(block.node.Type) && !itself:
			j.fault("twice: %s stands under a new id", block)
		case block.node.Type == "paragraph" && j.left.copies[tagIn(block.node)] > 0:
			j.limits["a plain paragraph that was moved out of an option stands twice once the option is back"] = block.String()
		}
	}
}

func (j *judgedChange) judgeComments() {
	at := func(place commentSpot) string { return fmt.Sprintf("day %d of %s", place.slot+1, place.tag) }
	for id, places := range j.settled.comments {
		var stood []string
		for _, place := range append(slices.Clone(j.decided.comments[id]), j.left.comments[id]...) {
			stood = append(stood, at(place))
		}
		for _, place := range places {
			if !slices.Contains(stood, at(place)) {
				j.fault("comment: one stands on %s, and stood on %v", place, stood)
			}
		}
	}
	for id, places := range j.left.comments {
		if len(places) > 1 {
			j.judgeCopiedComment(id)
			continue
		}
		for _, place := range places {
			if j.standsAt(id, place) {
				continue
			}
			was := j.left.lines[place.line]
			now, stands := j.settled.lines[place.line]
			_, decided := j.decided.lines[place.line]
			switch {
			case decided && !stands:
			case j.standsOnAMovedWord(id, j.left.marked[id][0]):
				j.reached["a comment whose changed word stands outside its decided line"]++
			case place.line == "" || was.text == now.text:
				j.fault("comment lost: one stood on %s, which did not change, and stands on %v", place, j.settled.comments[id])
			case !decided:
				j.limits["a comment on the line of an option that was never decided is orphaned"] = place.String()
			case place.slot < min(len(was.days), len(now.days)) && was.days[place.slot] == now.days[place.slot]:
				j.judgeLostComment(id, place, was, now)
			}
		}
	}
	for id, places := range j.decided.comments {
		if len(j.left.comments[id]) > 0 || j.orphaned[id] {
			continue
		}
		for _, place := range places {
			if place.line == "" {
				if block := j.decided.blocks[place.block]; block.option == neverDecided || j.options.stands(block.option) || j.left.copies[place.tag] > 0 || j.settled.copies[place.tag] != 1 {
					continue
				}
				if stands := j.settled.comments[id]; len(stands) == 0 {
					days := decidedLine{days: madeDay.FindAllString(j.decided.blocks[place.block].text, -1)}
					j.judgeLostComment(id, place, days, days)
				}
				continue
			}
			now, stands := j.settled.lines[place.line]
			if stands && !j.left.unread[place.ask] && j.left.lines[place.line].text != now.text && !slices.Contains(j.settled.comments[id], place) {
				j.judgeLostComment(id, place, j.decided.lines[place.line], now)
			}
		}
	}
}

func (j *judgedChange) standsAt(id string, place commentSpot) bool {
	return slices.ContainsFunc(j.settled.comments[id], func(stands commentSpot) bool {
		if j.options.twinned[place.tag] && place.line == "" && stands.line == "" {
			stands.block = place.block
		}
		return stands == place
	})
}

func (j *judgedChange) ownPlace(id string) (own markedWords, found bool) {
	row := j.before[id]
	if j.left.ids[row.block] != 1 {
		return markedWords{}, false
	}
	quoted, inside := 0, 0
	for _, marked := range j.left.marked[id] {
		if strings.TrimSpace(marked.words) == strings.TrimSpace(row.quote) {
			quoted++
		}
		if marked.paragraph == row.block {
			own, inside = marked, inside+1
		}
	}
	return own, inside == 1 && (quoted == 0 || strings.TrimSpace(own.words) == strings.TrimSpace(row.quote))
}

func (j *judgedChange) standsOnOtherWords(id string) bool {
	row := j.before[id]
	quote := strings.TrimSpace(row.quote)
	if j.left.ids[row.block] != 1 || slices.ContainsFunc(j.left.marked[id], func(marked markedWords) bool {
		return marked.paragraph == row.block || strings.Contains(marked.words, quote)
	}) {
		return false
	}
	return strings.Contains(j.left.textOf(row.block), quote)
}

func (d *changedDocument) textOf(block string) string {
	for _, line := range d.lines {
		if line.id == block {
			return line.text
		}
	}
	if node, stands := d.named[block]; stands {
		return pmdoc.TextContent(node)
	}
	return ""
}

func (j *judgedChange) standsOnAMovedWord(id string, marked markedWords) bool {
	row := j.before[id]
	quote := strings.TrimSpace(row.quote)
	return j.left.ids[row.block] == 1 && marked.paragraph != row.block && !strings.Contains(marked.words, quote) &&
		!strings.Contains(j.left.textOf(row.block), quote) && strings.Contains(j.settled.textOf(row.block), quote)
}

func (j *judgedChange) mayName(block string, was commentRow, stands []markedWords) bool {
	if block == was.block || block == "" {
		return block == was.block || j.left.ids[was.block] != 1 || j.settled.ids[was.block] == 0
	}
	return j.left.ids[was.block] != 1 && j.settled.ids[block] == 1 &&
		(strings.Contains(j.settled.textOf(block), strings.TrimSpace(was.quote)) || j.settled.holdsAll(block, stands))
}

func (d *changedDocument) holdsAll(block string, places []markedWords) bool {
	held := map[string]bool{}
	pmdoc.Walk(d.named[block], func(node *pmdoc.Node) bool {
		held[node.ID()] = true
		return true
	})
	return !slices.ContainsFunc(places, func(place markedWords) bool { return !held[place.paragraph] })
}

func (j *judgedChange) judgeCopiedComment(id string) {
	j.reached["a comment on several texts"]++
	if j.standsOnOtherWords(id) {
		j.reached["a comment on other words than its block holds"]++
		if len(j.settled.marked[id]) > 0 {
			j.fault("comment moved: its block holds its words, and it stands on %v", j.settled.comments[id])
		}
		return
	}
	own, decided := j.ownPlace(id)
	if !decided {
		j.reached["a comment on several texts that no block decides"]++
	}
	for _, marked := range j.left.marked[id] {
		place := marked.place
		stands := j.standsAt(id, place)
		switch {
		case decided && place != own.place && strings.TrimSpace(marked.words) == strings.TrimSpace(j.before[id].quote):
			if stands {
				j.fault("comment twice: a copy on %s keeps the mark, and its own place is %s", place, own.place)
			}
		case stands:
		case j.standsOnAMovedWord(id, marked):
		case place.line == "" || j.left.lines[place.line].text == j.settled.lines[place.line].text:
			j.fault("comment lost: one stood on %s and stands on %v", place, j.settled.comments[id])
		case !j.before[id].resolved && len(j.settled.marked[id]) == 0:
			j.limits[limitByChange] = place.String()
		}
	}
}

func wordStandsTwice(word string, texts ...decidedLine) bool {
	return slices.ContainsFunc(texts, func(text decidedLine) bool {
		first := slices.Index(text.days, word)
		return first >= 0 && slices.Contains(text.days[first+1:], word)
	})
}

func (j *judgedChange) judgeRows() {
	for _, id := range j.commented {
		row, stands, left, was := j.rows[id], j.settled.marked[id], j.left.marked[id], j.before[id]
		what := "open"
		if row.resolved {
			what = "resolved"
		}
		switch {
		case len(stands) > 1 && len(left) < 2:
			j.fault("comment twice: the %s one stands on %v", what, j.settled.comments[id])
		case len(stands) > 0 && row.orphaned:
			j.fault("row: the %s comment stands on %s, and its row is an orphan", what, stands[0].place)
		case len(stands) > 1 && !j.mayName(row.block, was, stands):
			j.fault("row: the %s comment stands on %v, and its row names %q, not the block %q that it named", what, j.settled.comments[id], row.block, was.block)
		case len(stands) > 1 && row.quote != was.quote && slices.ContainsFunc(left, func(marked markedWords) bool { return strings.Contains(marked.words, was.quote) }):
			j.fault("row: the %s comment stands on %v, and its row has the quote %q, not %q", what, j.settled.comments[id], row.quote, was.quote)
		case len(stands) == 1 && row.block != stands[0].paragraph:
			j.fault("row: the %s comment stands on %s in the block %s, and its row names %q", what, stands[0].place, stands[0].paragraph, row.block)
		case len(stands) == 0 && !row.orphaned:
			j.fault("row: the %s comment stands on no text, and its row is no orphan", what)
		case len(stands) == 1 && !row.resolved && j.published[id] > 0:
			j.fault("published: the open comment stands on %s, and was published as an orphan %d times on the way", stands[0].place, j.published[id])
		}
	}
}

func (j *judgedChange) judgeLostComment(id string, place commentSpot, was, now decidedLine) {
	replaced := slices.ContainsFunc(j.changes, func(change madeChange) bool {
		return (change.kind == "word" || change.kind == "line") && change.way == "edit" && change.tag == place.tag && change.slot == place.slot
	})
	switch {
	case j.before[id].resolved:
		j.limits["a resolved comment does not go back to its decided line"] = place.String()
	case wordStandsTwice(now.days[place.slot], was, now, j.left.lines[place.line]), wordStandsTwice(strings.TrimSpace(j.before[id].quote), j.left.lines[place.line]):
		j.limits[limitByWord] = place.String()
	case replaced:
		j.limits["a comment is orphaned where an agent changed its word and the settlement put it back"] = place.String()
	case len(j.left.marked[id]) == 0 && j.stoodInAnotherBlock(id):
		j.limits["a comment goes with its line where the line was given another block id and then deleted"] = place.String()
	default:
		j.fault("comment lost: one stood on %s, which reads %q again, and stands on %v", place, now.days[place.slot], j.settled.comments[id])
	}
}

func (j *judgedChange) stoodInAnotherBlock(id string) bool {
	return slices.ContainsFunc(j.states, func(state *changedDocument) bool {
		return slices.ContainsFunc(state.marked[id], func(marked markedWords) bool { return marked.paragraph != j.before[id].block })
	})
}

func faultKind(faults []string) string {
	if len(faults) == 0 {
		return ""
	}
	_, fault, _ := strings.Cut(faults[0], ": ")
	kind, _, _ := strings.Cut(fault, ":")
	return kind
}

func without[T any](from []T, index int) []T {
	return slices.Delete(slices.Clone(from), index, index+1)
}

func (d *madeDocument) smaller() (smaller []*madeDocument) {
	try := func(change func(made *madeDocument)) {
		made := *d
		change(&made)
		smaller = append(smaller, &made)
	}
	if len(d.changes) > 1 {
		for index := range d.changes {
			try(func(made *madeDocument) { made.changes = without(d.changes, index) })
		}
	}
	if len(d.asks) > 1 {
		try(func(made *madeDocument) { made.asks = d.asks[:1] })
	}
	for index := range d.comments {
		try(func(made *madeDocument) { made.comments = without(d.comments, index) })
	}
	for index := range d.before {
		try(func(made *madeDocument) { made.before = without(d.before, index) })
	}
	for index := range d.after {
		try(func(made *madeDocument) { made.after = without(d.after, index) })
	}
	for ask, whole := range d.asks {
		less := func(change func(made *madeAsk)) {
			try(func(made *madeDocument) {
				asked := *whole
				change(&asked)
				made.asks = slices.Clone(d.asks)
				made.asks[ask] = &asked
			})
		}
		if len(whole.question) > 1 {
			less(func(made *madeAsk) { made.question = whole.question[:1] })
		}
		if last := len(whole.options) - 1; last > 0 {
			less(func(made *madeAsk) { made.options = whole.options[:last] })
		}
		for option, held := range whole.options {
			for index := range held.under {
				less(func(made *madeAsk) {
					emptier := *held
					emptier.under = without(held.under, index)
					made.options = slices.Clone(whole.options)
					made.options[option] = &emptier
				})
			}
		}
	}
	if d.lockBusy {
		try(func(made *madeDocument) { made.lockBusy = false })
	}
	for index, change := range d.changes {
		if change.way != "typing" {
			try(func(made *madeDocument) {
				made.changes = slices.Clone(d.changes)
				made.changes[index].way = "typing"
			})
		}
	}
	return smaller
}

func (r *changedAskRig) shrink(t *testing.T, made *madeDocument, faults []string) (*madeDocument, []string) {
	t.Helper()
	for tries := 0; tries < 60; {
		shrunk := false
		for _, smaller := range made.smaller() {
			tries++
			if found := r.play(t, smaller); faultKind(found) == faultKind(faults) {
				made, faults, shrunk = smaller, found, true
				break
			}
		}
		if !shrunk {
			break
		}
	}
	return made, faults
}

func changedAsks(t *testing.T) int {
	t.Helper()
	raw := os.Getenv(changedAskCountEnv)
	if raw == "" {
		return changedAskCount
	}
	asked, err := strconv.Atoi(raw)
	if err != nil || asked < 1 {
		t.Fatalf("%s is %q, want a count of one or more", changedAskCountEnv, raw)
	}
	return asked
}

func TestGeneratedChangesOfADecidedAskLoseNothingAndAskNobodyTwice(t *testing.T) {
	t.Parallel()
	var seeds []uint64
	for seed := range changedAsks(t) {
		seeds = append(seeds, uint64(seed)+1)
	}
	var counting sync.Mutex
	broken, limited, reached, lockWaited, played := map[string]int{}, map[string]int{}, map[string]int{}, 0, 0
	letPass := map[string][]uint64{}
	t.Cleanup(func() {
		t.Logf("COUNTS %d documents, %d settled past a busy copy lock, broken by kind %v, limits %v", len(seeds), lockWaited, broken, limited)
		t.Logf("COUNTS documents with %v", reached)
		for _, limit := range []string{limitByLabel, limitByEither, limitByChange, limitBySwap} {
			slices.Sort(letPass[limit])
			t.Logf("COUNTS seeds %v: %s", letPass[limit], limit)
		}
		if played < changedAskCount {
			return
		}
		for _, what := range []string{"a block id twice", "a comment on several texts", "a comment on several texts that no block decides"} {
			if reached[what] == 0 || reached[what+", the copy lock busy"] == 0 {
				t.Errorf("no document of %d holds %s, or none with the copy lock busy", played, what)
			}
		}
	})
	for batch := range slices.Chunk(seeds, changedAskBatch) {
		t.Run(fmt.Sprintf("seeds %d to %d", batch[0], batch[len(batch)-1]), func(t *testing.T) {
			t.Parallel()
			rig := newChangedAskRig(t)
			shrunk := map[string]bool{}
			for _, seed := range batch {
				made := makeDocument(seed)
				rig.limited, rig.reached, rig.lockWaited = map[string]int{}, map[string]int{}, 0
				faults := rig.play(t, made)
				counting.Lock()
				lockWaited += rig.lockWaited
				played++
				for limit := range rig.limited {
					limited[limit]++
					letPass[limit] = append(letPass[limit], seed)
				}
				for what := range rig.reached {
					reached[what]++
				}
				if len(faults) > 0 {
					broken[faultKind(faults)]++
				}
				counting.Unlock()
				if len(faults) == 0 {
					continue
				}
				if kind := faultKind(faults); !shrunk[kind] {
					shrunk[kind] = true
					made, faults = rig.shrink(t, made, faults)
				}
				t.Errorf("seed %d breaks a rule:\n%s\n\n%s", seed, strings.Join(faults, "\n"), made)
			}
			for limit, example := range rig.limits {
				t.Logf("LIMIT %s, for example:\n%s", limit, example)
			}
			t.Logf("CHANGES done %v, refused and typed instead %v", rig.done, rig.refused)
		})
	}
}
