package main

import (
	"encoding/json"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// realEdits times each change of one block between two versions of a document, as the edit that
// makes it.
type realEdits struct {
	engine  *mdengine.Engine
	start   int
	repeat  int
	check   bool
	plant   bool
	goTimes int
	docs    map[int]*docEdits
}

type docEdits struct {
	number, timedByGo int
	differ, refused   int
}

type editPlan struct {
	change changedBlock
	with   []*pmdoc.Node
	whole  word
}

func markdownOf(nodes []*pmdoc.Node) (string, bool) {
	if len(nodes) == 0 {
		return "", true
	}
	letter := func(text string) []*pmdoc.Node { return []*pmdoc.Node{{Type: "text", Text: text}} }
	line := &pmdoc.Node{Type: "paragraph", Children: joined(letter("z "), nodes, letter(" z"))}
	text, _, _, err := pmdoc.RenderWithLayout(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{line}})
	if err != nil {
		return "", false
	}
	text, before := strings.CutPrefix(strings.TrimRight(text, "\n"), "z ")
	text, after := strings.CutSuffix(text, " z")
	return text, before && after
}

// notesOf names the footnotes that the texts call and the document defines.
func (s *subject) notesOf(texts ...string) []string {
	var named []string
	if len(s.notes) == 0 {
		return nil
	}
	for _, text := range texts {
		for _, found := range reference.FindAllStringSubmatch(text, -1) {
			if slices.Contains(s.notes, found[1]) && !slices.Contains(named, found[1]) && !strings.Contains(text, "[^"+found[1]+"]:") {
				named = append(named, found[1])
			}
		}
	}
	return named
}

func (s *subject) planEdit(ch blockChange) editPlan {
	inline, why := inlineChangeOf(ch.was, ch.is)
	if why != "" {
		return editPlan{whole: wordOf(why)}
	}
	nodes := cutRuns(inline.next, inline.nextFrom, inline.nextTo)
	with, ok := markdownOf(nodes)
	if !ok {
		return editPlan{whole: "new_text_not_written"}
	}
	return editPlan{with: nodes, change: changedBlock{
		From: inline.start + sizeBefore(inline.block, inline.from),
		To:   inline.start + sizeBefore(inline.block, inline.to),
		With: with, Footnotes: s.notesOf(ch.old, with),
	}}
}

func spelled(engine *mdengine.Engine, text string, notes []string) (string, bool) {
	got, err := ask(engine, request{Op: "upload", Parts: []part{{Markdown: text, Footnotes: notes}}})
	if err != nil || len(got.Parts[0].Content) != 1 || !got.Parts[0].Same {
		return "", false
	}
	return got.Parts[0].Markdown, true
}

func (r *realEdits) tell(ch blockChange, number int, arm string, took sample) {
	tell("TIME", field{"doc", ch.doc}, field{"change", number}, field{"edit", ch.edit}, field{"start", r.start},
		field{"arm", wordOf(arm)}, field{"ms", ms(took.wall)}, field{"cpu", ms(took.cpu)}, field{"bytes", len(ch.new)})
}

// wholeEdit reads, writes and reads back the whole block in its new form: as much as an edit that
// changes the blocks inside it can need.
func (s *subject) wholeEdit(engine *mdengine.Engine, block int, text string, notes []string, c *clock) (writtenBlock, error) {
	got := engineCall(engine, request{Op: "upload", Parts: []part{{Markdown: text, Opens: block == 0, Footnotes: notes}}}, c)
	if !got.Parts[0].Same || len(got.Parts[0].Content) != 1 {
		return writtenBlock{}, errReadsOtherwise
	}
	out := writtenBlock{text: got.Parts[0].Markdown}
	c.part("decode", func() { out.block = blocksOf(got.Parts[0].Content)[0] })
	c.part("splice", func() { s.withText(block, out.text) })
	return out, nil
}

func (r *realEdits) change(ch blockChange, s *subject, block int) {
	doc := r.docs[ch.doc]
	if doc == nil {
		doc = &docEdits{}
		r.docs[ch.doc] = doc
	}
	doc.number++
	number := doc.number
	plan := s.planEdit(ch)
	notes := s.notesOf(ch.old, ch.new)
	old, ok := ch.old, true
	if plan.whole == "" {
		if old, ok = spelled(r.engine, ch.old, notes); !ok {
			plan.whole = "old_block_not_read"
		}
	}
	run := func(c *clock) (writtenBlock, error) {
		if plan.whole != "" {
			return s.wholeEdit(r.engine, block, ch.new, notes, c)
		}
		out, err := changeBlock(r.engine, "edit blocks", ch.was, old, plan.change, c)
		if err == nil {
			c.part("splice", func() { s.withText(block, out.text) })
		}
		return out, err
	}
	first, err := run(newClock())
	if plan.whole == "" && (err != nil || !first.block.Equal(ch.is)) {
		plan.whole = "the_piece_gives_another_block"
		if err != nil {
			plan.whole = "the_piece_is_refused"
		}
		first, err = run(newClock())
	}
	if err != nil {
		doc.refused++
		tell("REFUSED", field{"doc", ch.doc}, field{"change", number}, field{"edit", ch.edit}, field{"bytes", len(ch.new)})
		return
	}
	route := word("whole_block")
	if plan.whole == "" && first.cut {
		route = "piece"
	}
	if r.check {
		same := r.sameAsWhole(s, block, ch, old, plan, first)
		if same != "same" {
			doc.differ++
		}
		tell("CHANGE", field{"doc", ch.doc}, field{"change", number}, field{"edit", ch.edit}, field{"bytes", len(ch.new)}, field{"document", ch.size},
			field{"route", route}, field{"why", plan.whole}, field{"answer", same}, field{"respelled", old != ch.old})
	}
	for range r.repeat {
		runtime.GC()
		r.tell(ch, number, string(route), timed(func(c *clock) {
			_, err := run(c)
			check(err)
		}))
	}
	if doc.timedByGo < r.goTimes {
		doc.timedByGo++
		r.timeGo(s, ch, block, plan, number)
	}
}

// sameAsWhole holds an edit's answer against the editor's code over the whole block, and over the
// whole document with the edited block in it.
func (r *realEdits) sameAsWhole(s *subject, block int, ch blockChange, old string, plan editPlan, got writtenBlock) word {
	if r.plant {
		got.text += " "
	}
	if plan.whole == "" {
		uncut := plan.change
		uncut.Uncut = true
		whole, err := changeBlock(r.engine, "edit blocks", ch.was, old, uncut, newClock())
		switch {
		case err != nil:
			return "the_whole_block_is_refused"
		case whole.text != got.text:
			return "another_text_than_the_whole_block"
		case !whole.block.Equal(got.block):
			return "another_tree_than_the_whole_block"
		}
	}
	read := engineReader{r.engine}.read(s.withText(block, got.text), newClock())
	switch {
	case read.err != nil:
		return "the_whole_document_is_refused"
	case len(read.blocks) != len(s.tops):
		return "another_number_of_blocks_in_the_document"
	case read.texts[block] != got.text:
		return "another_text_in_the_document"
	case !read.blocks[block].Equal(got.block):
		return "another_tree_in_the_document"
	}
	return "same"
}

func (r *realEdits) timeGo(s *subject, ch blockChange, block int, plan editPlan, number int) {
	full, ok := validSubject(s)
	if !ok {
		tell("GO_REFUSED", field{"doc", ch.doc}, field{"change", number})
		return
	}
	for turn := range 2 {
		runtime.GC()
		r.tell(ch, number, []string{"go 1", "go 2"}[turn], timed(func(c *clock) { full.goChange(block, ch, plan, c) }))
	}
}

func validSubject(s *subject) (full *subject, ok bool) {
	defer func() {
		if recover() != nil {
			full, ok = nil, false
		}
	}()
	full = newSubject(s.rendered.Markdown)
	return full, len(full.tops) == len(s.tops)
}

func (s *subject) goChange(block int, ch blockChange, plan editPlan, c *clock) {
	labels := pmdoc.FootnoteDefinitionLabels(s.tree)
	kept := pmdoc.ReadBacksOf(s.tree, s.rendered)
	c.part("parse", func() {
		if plan.whole != "" {
			_, _, err := pmdoc.ParseFragmentReadingDefinitions(ch.new, false, pmdoc.NewWriteBudget(), s.tree)
			check(err)
			return
		}
		_, _, err := pmdoc.ParseFragmentReadingDefinitions(plan.change.With, false, pmdoc.NewWriteBudget(), s.tree)
		check(err)
		_, err = pmdoc.ParseInlineReferring(plan.change.With, labels, pmdoc.NewWriteBudget())
		check(err)
	})
	next := *s.tree
	c.part("edit", func() {
		next.Children = slices.Clone(s.tree.Children)
		next.Children[block] = ch.is
	})
	s.goFinish(&next, []int{block}, kept, c)
}

// realDocuments reads versions from standard input, the newest first, and hands each change of one
// block to take.
func (r *realEdits) run(next func() (version, bool)) {
	histories := map[int]*history{}
	var order []int
	for {
		v, ok := next()
		if !ok {
			break
		}
		h := histories[v.Doc]
		if h == nil {
			h = &history{doc: v.Doc, take: r.change}
			histories[v.Doc] = h
			order = append(order, v.Doc)
		}
		h.add(v)
	}
	for _, number := range order {
		h := histories[number]
		tell("DOC", field{"doc", number}, field{"bytes", h.bytes}, field{"versions", h.versions}, field{"same", h.same}, field{"unread", h.unread},
			field{"several_blocks", h.several}, field{"one_block", h.single}, field{"one_block_edits", h.singleEdits})
		if doc := r.docs[number]; doc != nil {
			tell("ANSWERS", field{"doc", number}, field{"start", r.start}, field{"checked", r.check}, field{"differ", doc.differ}, field{"refused", doc.refused})
		}
	}
}

// firstCall is the time of the first edit after the start of the process, on a generated block.
func firstCall(engine *mdengine.Engine, start int) {
	got, err := pmdoc.Parse("The quiet river carries seven lanterns past the gate.\n")
	check(err)
	change := changedBlock{From: 5, To: 10, With: "early"}
	for _, arm := range []string{"first call", "second call"} {
		began := time.Now()
		_, err := changeBlock(engine, "edit blocks", got.Children[0], "The quiet river carries seven lanterns past the gate.", change, newClock())
		check(err)
		tell("CALL", field{"start", start}, field{"arm", wordOf(arm)}, field{"ms", ms(time.Since(began))})
	}
}

func decodeVersion(line []byte) version {
	var v version
	check(json.Unmarshal(line, &v))
	return v
}
