package docs

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	changedAskCount    = 24
	changedAskCountEnv = "DISPATCH_CHANGED_DECIDED_ASKS"
	changedAskBatch    = 8
)

// changedAskRegressions are the seeds whose documents once lost what somebody wrote, or asked a question twice.
var changedAskRegressions = []uint64{5, 7, 13, 16, 26, 95, 153}

var (
	madeDays   = []string{"Monday", "Tuesday", "Wednesday", "Thursday", "Friday"}
	madeLabels = []string{"Red", "Blue", "Green", "Amber"}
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
	tag  string
	slot int
}

type madeChange struct {
	way, kind string
	tag       string
	slot      int
	option    int
	to        string
	toOption  int
	word      string
	block     *madeBlock
}

type madeAsk struct {
	before, after []*madeBlock
	question      []*madeBlock
	options       []*madeOption
	comments      []madeComment
	changes       []madeChange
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
	block := m.block("paragraph", "paragraph", "paragraph", "task", "task", "ask", "ask", "quote", "list")
	if block.kind == "quote" || block.kind == "list" {
		for range 1 + m.random.IntN(2) {
			inner := m.block("paragraph")
			if m.random.IntN(2) == 0 {
				inner.under = []*madeBlock{m.block("task", "ask", "paragraph")}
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

func makeChangedAsk(seed uint64) *madeAsk {
	m := &askMaker{random: rand.New(rand.NewPCG(seed, 0))}
	made := &madeAsk{before: m.several(2), after: m.several(2)}
	for range 1 + m.random.IntN(2) {
		made.question = append(made.question, m.block("paragraph"))
	}
	for index := range 1 + m.random.IntN(len(madeLabels)) {
		made.options = append(made.options, &madeOption{label: madeLabels[index], line: *m.block("paragraph"), under: m.several(2)})
	}
	var tags, movable, lines []string
	var visit func(blocks []*madeBlock, inItem bool)
	visit = func(blocks []*madeBlock, inItem bool) {
		for _, block := range blocks {
			tags = append(tags, block.tag)
			if !inItem {
				movable = append(movable, block.tag)
			}
			if block.kind == "quote" || block.kind == "list" {
				tags = tags[:len(tags)-1]
				visit(block.under, true)
			} else {
				visit(block.under, false)
			}
		}
	}
	visit(made.before, false)
	visit(made.after, false)
	for _, paragraph := range made.question {
		lines = append(lines, paragraph.tag)
	}
	for _, option := range made.options {
		lines = append(lines, option.line.tag)
		visit(option.under, false)
	}
	tags = append(tags, lines...)
	for range m.random.IntN(4) {
		comment := madeComment{tag: m.oneOf(tags...), slot: m.random.IntN(2)}
		if !slices.Contains(made.comments, comment) {
			made.comments = append(made.comments, comment)
		}
	}
	kinds := []string{"move", "move", "move", "delete", "copy", "write", "write", "write", "word", "word", "line", "line", "line", "label", "label", "swap", "drop", "drop", "reorder", "add"}
	for range 1 + m.random.IntN(3) {
		change := madeChange{
			way: m.oneOf("typing", "upload", "edit"), kind: m.oneOf(kinds...), slot: m.random.IntN(2),
			option: m.random.IntN(len(made.options)), to: m.oneOf("end", "start", "option", "option", "option"),
			toOption: m.random.IntN(len(made.options)), word: m.oneOf(madeDays...),
		}
		switch change.kind {
		case "move", "delete", "copy":
			if len(movable) == 0 {
				change.kind = "line"
				break
			}
			change.tag = m.oneOf(movable...)
		case "word":
			change.tag = m.oneOf(tags...)
		case "write":
			change.block = m.block("paragraph", "paragraph", "task", "ask")
		case "add":
			change.block = m.block("paragraph")
			if m.random.IntN(2) == 0 {
				change.block.under = []*madeBlock{m.block("paragraph", "task", "ask")}
			}
		}
		if change.kind == "line" {
			change.tag = m.oneOf(lines...)
		}
		made.changes = append(made.changes, change)
	}
	return made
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
	case "ask":
		return ":::ask{#" + b.tag + " urgency=\"med\" multiple=\"false\"}\n" + b.sentence() + "\n:::"
	case "quote":
		var parts []string
		for _, inner := range b.under {
			parts = append(parts, inner.sentence())
			parts = append(parts, markdownOf(inner.under)...)
		}
		return prefixed("> ", "> ", strings.Join(parts, "\n\n"))
	case "list":
		var items []string
		for _, inner := range b.under {
			items = append(items, prefixed("- ", "  ", strings.Join(append([]string{inner.sentence()}, markdownOf(inner.under)...), "\n\n")))
		}
		return strings.Join(items, "\n")
	}
	return b.sentence()
}

func markdownOf(blocks []*madeBlock) (parts []string) {
	for _, block := range blocks {
		parts = append(parts, block.markdown())
	}
	return parts
}

func optionMarkdown(label string, line *madeBlock, under []*madeBlock) string {
	text := fmt.Sprintf("%s: %s ships on %s and reviews on [%s](https://trains.example/%s).", label, line.tag, line.days[0], line.days[1], line.tag)
	return prefixed("- ", "  ", strings.Join(append([]string{text}, markdownOf(under)...), "\n\n"))
}

func (a *madeAsk) markdown() string {
	parts := markdownOf(a.before)
	var asked, options []string
	for _, paragraph := range a.question {
		asked = append(asked, "**Decision** "+paragraph.sentence())
	}
	for _, option := range a.options {
		options = append(options, optionMarkdown(option.label, &option.line, option.under))
	}
	asked = append(asked, strings.Join(options, "\n"))
	parts = append(parts, ":::::ask{#parcels urgency=\"med\" multiple=\"false\"}\n"+strings.Join(asked, "\n\n")+"\n:::::")
	return strings.Join(append(append(parts, "Closing words."), markdownOf(a.after)...), "\n\n") + "\n"
}

func (c madeChange) String() string {
	text := fmt.Sprintf("by %s: %s", c.way, c.kind)
	switch c.kind {
	case "move", "copy", "delete":
		text += " " + c.tag
	case "word", "line":
		text += fmt.Sprintf(" of %s, day %d becomes %s", c.tag, c.slot+1, c.word)
	case "label", "drop":
		text += fmt.Sprintf(" of option %d", c.option+1)
	case "swap", "reorder":
		text += fmt.Sprintf(" of the options %d and %d", c.option+1, c.toOption+1)
	case "write", "add":
		text += fmt.Sprintf(" %q", strings.Join(markdownOf(append([]*madeBlock{c.block}, c.block.under...)), " | "))
	}
	if c.kind == "move" || c.kind == "copy" || c.kind == "write" {
		if text += " to the " + c.to; c.to == "option" {
			text += fmt.Sprintf(" %d", c.toOption+1)
		}
	}
	return text
}

func (a *madeAsk) String() string {
	text := a.markdown()
	for _, comment := range a.comments {
		text += fmt.Sprintf("a comment on day %d of %s\n", comment.slot+1, comment.tag)
	}
	for _, change := range a.changes {
		text += change.String() + "\n"
	}
	return text
}

func tagIn(node *pmdoc.Node) string { return madeTag.FindString(pmdoc.TextContent(node)) }

func isParcels(node *pmdoc.Node) bool { return strings.HasPrefix(node.ID(), "parcels-") }

func parcelsIn(tree *pmdoc.Node) *pmdoc.Node {
	at := slices.IndexFunc(tree.Children, isParcels)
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
			case isParcels(child):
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

type standingOptions struct {
	run       int
	origins   []int
	relabeled map[int]bool
	reordered bool
}

// An ask whose block id stands in another document of the database reads as a copy of that ask, so each run has its own.
func idsOfRun(run int, markdown string) string {
	return madeID.ReplaceAllString(markdown, fmt.Sprintf("${0}-r%d", run))
}

func (c madeChange) place(tree, node *pmdoc.Node, options *standingOptions, op model.EditOp) (model.EditOp, bool) {
	holder, at := tree, len(tree.Children)
	switch c.to {
	case "start":
		at = 0
	case "option":
		index := slices.Index(options.origins, c.toOption)
		if index < 0 {
			return op, false
		}
		holder = optionsIn(parcelsIn(tree))[index]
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

func (c madeChange) on(t *testing.T, tree *pmdoc.Node, options *standingOptions) (ops []model.EditOp, done bool) {
	ask := parcelsIn(tree)
	items := optionsIn(ask)
	index, other := slices.Index(options.origins, c.option), slices.Index(options.origins, c.toOption)
	relabel := func(index int, label string) model.EditOp {
		line := items[index].Children[0]
		first := line.Children[0]
		old, rest, _ := strings.Cut(first.Text, ":")
		first.Text = label + ":" + rest
		return model.EditOp{Op: "replace", Find: old + ": " + tagIn(line), With: label + ": " + tagIn(line)}
	}
	switch c.kind {
	case "move", "delete", "copy":
		holder, at := holderOfMade(tree, c.tag)
		if holder == nil {
			return nil, false
		}
		node := holder.Children[at]
		if c.kind == "copy" {
			node = underNewIDs(node)
			markdown, err := renderBlock(node)
			if err != nil {
				t.Fatalf("render the copy of %s: %v", c.tag, err)
			}
			op, placed := c.place(tree, node, options, model.EditOp{Op: "insert", Markdown: markdown})
			return []model.EditOp{op}, placed
		}
		holder.Children = slices.Delete(holder.Children, at, at+1)
		if c.kind == "delete" {
			return []model.EditOp{{Op: "delete", Block: node.ID()}}, true
		}
		op, placed := c.place(tree, node, options, model.EditOp{Op: "move", Block: node.ID()})
		return []model.EditOp{op}, placed
	case "write":
		markdown := idsOfRun(options.run, c.block.markdown())
		op, placed := c.place(tree, parsedBlockOf(t, markdown+"\n"), options, model.EditOp{Op: "insert", Markdown: markdown})
		return []model.EditOp{op}, placed
	case "word", "line":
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
	case "label":
		if index < 0 {
			return nil, false
		}
		options.relabeled[c.option] = true
		return []model.EditOp{relabel(index, "Violet")}, true
	case "swap":
		if index < 0 || other < 0 || index == other {
			return nil, false
		}
		options.relabeled[c.option], options.relabeled[c.toOption] = true, true
		mine, _, _ := strings.Cut(items[index].Children[0].Children[0].Text, ":")
		theirs, _, _ := strings.Cut(items[other].Children[0].Children[0].Text, ":")
		return []model.EditOp{relabel(index, "Violet"), relabel(other, mine), relabel(index, theirs)}, true
	case "drop":
		if index < 0 {
			return nil, false
		}
		id := items[index].ID()
		list := optionListIn(ask)
		list.Children = slices.Delete(list.Children, index, index+1)
		if options.origins = slices.Delete(options.origins, index, index+1); len(list.Children) == 0 {
			ask.Children = ask.Children[:len(ask.Children)-1]
			id = list.ID()
		}
		return []model.EditOp{{Op: "delete", Block: id}}, true
	case "reorder":
		if index < 0 || other < 0 || index == other {
			return nil, false
		}
		op := model.EditOp{Op: "move", Block: items[index].ID(), After: "block:" + items[other].ID()}
		if other < index {
			op.After, op.Before = "", "block:"+items[other].ID()
		}
		moved, origin := items[index], options.origins[index]
		list := optionListIn(ask)
		list.Children = slices.Insert(slices.Delete(list.Children, index, index+1), other, moved)
		options.origins = slices.Insert(slices.Delete(options.origins, index, index+1), other, origin)
		options.reordered = true
		return []model.EditOp{op}, true
	case "add":
		if index < 0 {
			return nil, false
		}
		markdown := idsOfRun(options.run, optionMarkdown("White", c.block, c.block.under))
		item := parsedBlockOf(t, markdown+"\n").Children[0]
		op := model.EditOp{Op: "insert", After: "block:" + items[index].ID(), Markdown: markdown}
		list := optionListIn(ask)
		list.Children = slices.Insert(list.Children, index+1, item)
		options.origins = slices.Insert(options.origins, index+1, -1)
		options.reordered = true
		return []model.EditOp{op}, true
	}
	t.Fatalf("no change %q", c.kind)
	return nil, false
}

type changedAskRig struct {
	service, again *Service
	runs           int
	refused, done  map[string]int
	limits         map[string]string
}

func newChangedAskRig(t *testing.T) *changedAskRig {
	t.Helper()
	database := storetest.Open(t)
	rig := &changedAskRig{
		service: newTestServiceOn(t, database), again: newTestServiceOn(t, database),
		refused: map[string]int{}, done: map[string]int{}, limits: map[string]string{},
	}
	for _, service := range []*Service{rig.service, rig.again} {
		service.settle = time.Hour
		holdRoomsResident(t, service)
	}
	return rig
}

func (r *changedAskRig) change(t *testing.T, document string, peer *roomPeer, change madeChange, options *standingOptions) {
	t.Helper()
	copied := func() *standingOptions {
		relabeled := map[int]bool{}
		for option := range options.relabeled {
			relabeled[option] = true
		}
		return &standingOptions{run: options.run, origins: slices.Clone(options.origins), relabeled: relabeled, reordered: options.reordered}
	}
	tree, tried := liveTree(t, r.service, document), copied()
	ops, done := change.on(t, tree, tried)
	if !done {
		return
	}
	var err error
	switch change.way {
	case "edit":
		_, err = joinedApplyOps(r.service, document, ops, editingSession, nil)
	case "upload":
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
		tried = copied()
		peer.sync()
		peer.editTree(func(tree *pmdoc.Node) *pmdoc.Node {
			change.on(t, tree, tried)
			return tree
		})
	}
	*options = *tried
	r.done[change.way+" "+change.kind]++
	if items := optionsIn(parcelsIn(liveTree(t, r.service, document))); len(items) != len(options.origins) {
		t.Fatalf("after %s the ask has %d options, and the test counts %d", change, len(items), len(options.origins))
	}
}

func (r *changedAskRig) play(t *testing.T, made *madeAsk) (faults []string) {
	t.Helper()
	r.runs++
	parcels := fmt.Sprintf("parcels-r%d", r.runs)
	document := createDocument(t, r.service.store, "# First")
	seedServiceText(t, r.service, document, idsOfRun(r.runs, made.markdown()))
	settleCurrentGeneration(t, r.service, document)
	if open := openAsksOf(t, r.service, document); !slices.Contains(open, parcels) {
		t.Fatalf("the made document opens the asks %q and not its first:\n%s\nstored as\n%s", open, made, storedMarkdown(t, r.service.store, document))
	}
	for _, comment := range made.comments {
		tree := liveTree(t, r.service, document)
		if paragraph := paragraphTagged(tree, comment.tag); paragraph != nil {
			day, occurrence := daysBefore(tree, paragraph, comment.slot)
			anchorWithID(t, r.service, document, uuid.NewString(), MarkComment, day, occurrence)
		}
	}
	answer := &model.AskAnswer{User: "alice", Selected: []string{made.options[0].label}, At: time.Now().UTC()}
	if err := closeSource(context.Background(), r.service, document, parcels, blockAskOn(t, r.service, document, parcels), answer, nil); err != nil {
		t.Fatal(err)
	}
	settleCurrentGeneration(t, r.service, document)
	decided := liveTree(t, r.service, document)

	options := &standingOptions{run: r.runs, relabeled: map[int]bool{}}
	for index := range made.options {
		options.origins = append(options.origins, index)
	}
	peer := newRoomPeer(t, r.service, document, 1, typist, nil)
	for _, change := range made.changes {
		r.change(t, document, peer, change, options)
	}
	left := liveTree(t, r.service, document)
	judge := func(when string, service *Service) {
		judged := &judgedAsk{decided: decided, left: left, settled: persistedProofTree(t, service.store, document), options: options}
		judged.judge(openAsksOf(t, service, document))
		for _, fault := range judged.faults {
			faults = append(faults, when+": "+fault)
		}
		for limit, example := range judged.limits {
			if _, known := r.limits[limit]; !known {
				r.limits[limit] = example + "\n" + made.String()
			}
		}
	}
	settleCurrentGeneration(t, r.service, document)
	judge("after the settlement", r.service)
	typeWord(newRoomPeer(t, r.again, document, 2, typist, nil), "Closing words.", "words", "lines")
	settleCurrentGeneration(t, r.again, document)
	judge("once the room is loaded again", r.again)
	return faults
}

type standingBlock struct {
	node         *pmdoc.Node
	text, parent string
	option       int
}

type judgedAsk struct {
	decided, left, settled *pmdoc.Node
	options                *standingOptions
	faults                 []string
	limits                 map[string]string
}

func (j *judgedAsk) fault(format string, args ...any) {
	j.faults = append(j.faults, fmt.Sprintf(format, args...))
}

func strippedMarkdown(node *pmdoc.Node) string {
	markdown, err := renderBlock(pmdoc.StripAnchorMarks(node))
	if err != nil {
		return "unrendered: " + err.Error()
	}
	return strings.TrimSpace(markdown)
}

func decidedLines(tree *pmdoc.Node) (lines []string) {
	ask := parcelsIn(tree)
	if ask == nil {
		return nil
	}
	for _, block := range ask.Children {
		if block.Type == "paragraph" {
			lines = append(lines, strippedMarkdown(block))
		}
	}
	for _, item := range optionsIn(ask) {
		lines = append(lines, "- "+strippedMarkdown(item.Children[0]))
	}
	return lines
}

func blocksBesideTheLines(tree *pmdoc.Node) (blocks []standingBlock) {
	var visit func(nodes []*pmdoc.Node, parent string, option int)
	visit = func(nodes []*pmdoc.Node, parent string, option int) {
		for _, node := range nodes {
			if node.ID() == "" || node.Type == "paragraph" && strings.HasPrefix(pmdoc.TextContent(node), "Closing ") {
				continue
			}
			if isParcels(node) {
				for index, item := range optionsIn(node) {
					visit(item.Children[1:], "an option", index)
				}
				continue
			}
			block := standingBlock{node: node, parent: parent, option: option}
			if node.Type == "paragraph" {
				block.text = strippedMarkdown(node)
			}
			blocks = append(blocks, block)
			visit(node.Children, node.ID(), option)
		}
	}
	visit(tree.Children, "the document", -1)
	return blocks
}

func (b standingBlock) String() string {
	return fmt.Sprintf("the %s %s %q", b.node.Type, b.node.ID(), tagIn(b.node))
}

func commentPlaces(tree *pmdoc.Node) map[string][]string {
	places := map[string][]string{}
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type != "paragraph" {
			return true
		}
		before := ""
		for _, text := range node.Children {
			for _, mark := range text.Marks {
				if mark.Type == string(MarkComment) {
					id := mark.Attrs.ID().Value()
					places[id] = append(places[id], fmt.Sprintf("day %d of %s", 1+strings.Count(before, " and reviews on "), tagIn(node)))
				}
			}
			before += text.Text
		}
		return true
	})
	return places
}

func (j *judgedAsk) judge(open []string) {
	j.limits = map[string]string{}
	if want, got := decidedLines(j.decided), decidedLines(j.settled); !slices.Equal(got, want) {
		j.fault("decided words: the ask reads\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	seen := map[string]int{}
	pmdoc.Walk(j.settled, func(node *pmdoc.Node) bool {
		if id := node.ID(); id != "" {
			if seen[id]++; seen[id] == 2 {
				j.fault("id twice: %s", id)
			}
		}
		return true
	})
	settled, left := map[string]standingBlock{}, map[string]standingBlock{}
	settledTags, leftTags := map[string]int{}, map[string]int{}
	for _, block := range blocksBesideTheLines(j.settled) {
		settled[block.node.ID()] = block
		if block.node.Type == "paragraph" {
			settledTags[tagIn(block.node)]++
		}
	}
	for _, was := range blocksBesideTheLines(j.left) {
		left[was.node.ID()] = was
		if was.node.Type == "paragraph" {
			leftTags[tagIn(was.node)]++
		}
		now, stands := settled[was.node.ID()]
		switch {
		case !stands:
			j.fault("lost: %s", was)
		case now.node.Type != was.node.Type || now.text != was.text:
			j.fault("changed: %s read %q and reads %q", was, was.text, now.text)
		case now.parent != was.parent:
			j.fault("wrong place: %s stood in %s and stands in %s", was, was.parent, now.parent)
		case was.option >= 0:
			origin := j.options.origins[was.option]
			if origin >= 0 && now.option != origin && !(j.options.relabeled[origin] && j.options.reordered) {
				j.fault("wrong place: %s stood under option %d and stands under option %d", was, origin+1, now.option+1)
			}
		}
	}
	decided := map[string]standingBlock{}
	for _, block := range blocksBesideTheLines(j.decided) {
		decided[block.node.ID()] = block
		gone := block.option >= 0 && !slices.Contains(j.options.origins, block.option)
		if gone && block.node.Type == "paragraph" && settledTags[tagIn(block.node)] == 0 {
			j.fault("lost: %s, which went with option %d", block, block.option+1)
		}
	}
	for id, block := range settled {
		if _, stood := left[id]; stood {
			continue
		}
		was, known := decided[id]
		if !known {
			for _, candidate := range decided {
				if candidate.node.Type == block.node.Type && tagIn(candidate.node) == tagIn(block.node) {
					was = candidate
				}
			}
		}
		stands := was.node != nil && slices.Contains(j.options.origins, was.option) && !j.options.relabeled[was.option]
		switch {
		case was.node == nil:
			j.fault("new: %s", block)
		case pmdoc.IsTypedBlock(block.node.Type) && !known:
			j.fault("twice: %s is a second %s", block, was)
		case stands:
			j.fault("back: %s, which somebody took out from under an option that stands", block)
		case block.node.Type == "paragraph" && leftTags[tagIn(block.node)] > 0:
			j.limits["a plain paragraph that was moved out of an option stands twice once the option is back"] = block.String()
		}
	}
	var asks []string
	for id, block := range settled {
		if block.node.Type == "ask" {
			asks = append(asks, id)
		}
	}
	slices.Sort(asks)
	slices.Sort(open)
	if !slices.Equal(open, asks) {
		j.fault("questions: open are %q, and the text holds %q", open, asks)
	}
	allowed := commentPlaces(j.decided)
	for id, places := range commentPlaces(j.left) {
		allowed[id] = append(allowed[id], places...)
	}
	stands := commentPlaces(j.settled)
	for id, places := range stands {
		for _, place := range places {
			if !slices.Contains(allowed[id], place) {
				j.fault("comment: one stands on %s, and stood on %q", place, allowed[id])
			}
		}
	}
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

func (a *madeAsk) smaller() (asks []*madeAsk) {
	try := func(change func(made *madeAsk)) {
		made := *a
		change(&made)
		asks = append(asks, &made)
	}
	if len(a.changes) > 1 {
		for index := range a.changes {
			try(func(made *madeAsk) { made.changes = without(a.changes, index) })
		}
	}
	for index := range a.comments {
		try(func(made *madeAsk) { made.comments = without(a.comments, index) })
	}
	for index := range a.before {
		try(func(made *madeAsk) { made.before = without(a.before, index) })
	}
	for index := range a.after {
		try(func(made *madeAsk) { made.after = without(a.after, index) })
	}
	if len(a.question) > 1 {
		try(func(made *madeAsk) { made.question = a.question[:1] })
	}
	used := 0
	for _, change := range a.changes {
		used = max(used, change.option, change.toOption)
	}
	if last := len(a.options) - 1; last > used {
		try(func(made *madeAsk) { made.options = a.options[:last] })
	}
	for option, whole := range a.options {
		for index := range whole.under {
			try(func(made *madeAsk) {
				less := *whole
				less.under = without(whole.under, index)
				made.options = slices.Clone(a.options)
				made.options[option] = &less
			})
		}
	}
	for index, change := range a.changes {
		if change.way != "typing" {
			try(func(made *madeAsk) {
				made.changes = slices.Clone(a.changes)
				made.changes[index].way = "typing"
			})
		}
	}
	return asks
}

func (r *changedAskRig) shrink(t *testing.T, made *madeAsk, faults []string) (*madeAsk, []string) {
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
	seeds := slices.Clone(changedAskRegressions)
	for seed := range changedAsks(t) {
		seeds = append(seeds, uint64(seed)+1)
	}
	for batch := range slices.Chunk(seeds, changedAskBatch) {
		t.Run(fmt.Sprintf("seeds %d to %d", batch[0], batch[len(batch)-1]), func(t *testing.T) {
			t.Parallel()
			rig := newChangedAskRig(t)
			shrunk := map[string]bool{}
			for _, seed := range batch {
				made := makeChangedAsk(seed)
				faults := rig.play(t, made)
				if len(faults) == 0 {
					continue
				}
				if kind := faultKind(faults); !shrunk[kind] {
					shrunk[kind] = true
					made, faults = rig.shrink(t, made, faults)
				}
				t.Errorf("seed %d breaks a rule; add it to changedAskRegressions once it is mended:\n%s\n\n%s", seed, strings.Join(faults, "\n"), made)
			}
			for limit, example := range rig.limits {
				t.Logf("LIMIT %s, for example:\n%s", limit, example)
			}
			t.Logf("CHANGES done %v, refused and typed instead %v", rig.done, rig.refused)
		})
	}
}
