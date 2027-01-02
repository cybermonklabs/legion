package main

import (
	"encoding/json"
	"math/rand/v2"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// realRun times the changes that real versions of documents made, as edits and as uploads.
type realRun struct {
	engine  *mdengine.Engine
	start   int
	calls   int
	goEdits int
	compare bool
	plant   bool
}

type editPlan struct {
	op     string
	change changedBlock
	why    word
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
		return s.planText(ch, wordOf(why))
	}
	nodes := cutRuns(inline.next, inline.nextFrom, inline.nextTo)
	with, ok := markdownOf(nodes)
	if !ok {
		return s.planText(ch, "new_text_not_written")
	}
	return editPlan{op: "edit blocks", change: changedBlock{
		From: inline.start + sizeBefore(inline.block, inline.from),
		To:   inline.start + sizeBefore(inline.block, inline.to),
		With: with, Footnotes: s.notesOf(ch.old, with),
	}}
}

// planText is a change that one range of one textblock does not hold, as the lines of the block that
// differ.
func (s *subject) planText(ch blockChange, why word) editPlan {
	from, to, end := textChange(ch.old, ch.new)
	change := changedBlock{With: ch.new[from:end], Footnotes: s.notesOf(ch.new), From: from, To: to}
	if !isASCII(ch.old) {
		change.From = units(ch.old[:from])
		change.To = change.From + units(ch.old[from:to])
	}
	return editPlan{op: "upload blocks", change: change, why: why}
}

func spelled(engine *mdengine.Engine, text string, notes []string) (string, bool) {
	got, err := ask(engine, request{Op: "upload", Parts: []part{{Markdown: text, Footnotes: notes}}})
	if err != nil || len(got.Parts[0].Content) != 1 || !got.Parts[0].Same {
		return "", false
	}
	return got.Parts[0].Markdown, true
}

func (r *realRun) value(kind string, doc, changes int, samples map[string][]sample, arms ...string) {
	p95 := map[string]float64{}
	for _, arm := range arms {
		walls := make([]time.Duration, 0, len(samples[arm]))
		cpu := time.Duration(0)
		for _, one := range samples[arm] {
			walls = append(walls, one.wall)
			cpu = max(cpu, one.cpu)
		}
		slices.Sort(walls)
		p95[arm] = ms(percentile(walls, 95))
		tell("START", field{"kind", word(kind)}, field{"doc", doc}, field{"start", r.start}, field{"arm", wordOf(arm)}, field{"changes", changes}, field{"calls", len(walls)},
			field{"p50", ms(percentile(walls, 50))}, field{"p95", p95[arm]}, field{"max", ms(percentile(walls, 100))}, field{"most_cpu", ms(cpu)})
	}
	value := p95[arms[0]]
	if kind == "upload" {
		value -= (p95["go 1"] + p95["go 2"]) / 2
	}
	tell("VALUE", field{"kind", word(kind)}, field{"doc", doc}, field{"start", r.start}, field{"value", value}, field{"control", p95["go 1"] - p95["go 2"]})
}

func (r *realRun) tellCall(kind string, doc, number int, arm string, ch realChange, took sample) {
	tell("TIME", field{"kind", word(kind)}, field{"doc", doc}, field{"start", r.start}, field{"change", number}, field{"arm", wordOf(arm)}, field{"bytes", len(ch.new)},
		field{"ms", ms(took.wall)}, field{"cpu", ms(took.cpu)}, field{"engine", ms(took.parts["engine"])}, field{"read", ms(took.parts["(in engine) read"])},
		field{"cut", ms(took.parts["(in engine) cut"])}, field{"write", ms(took.parts["(in engine) write"])}, field{"read_back", ms(took.parts["(in engine) read back"])})
}

func (r *realRun) tellChange(kind string, number int, ch realChange, route, why, answer word) {
	tell("CHANGE", field{"kind", word(kind)}, field{"doc", ch.doc}, field{"change", number}, field{"edit", ch.edit}, field{"alone", ch.alone}, field{"bytes", len(ch.new)},
		field{"document", ch.size}, field{"block", wordOf(ch.was.Type)}, field{"route", route}, field{"why", why}, field{"answer", answer})
}

// passes is how often each of the changes is made, for as many calls as the run wants.
func (r *realRun) passes(changes int) int { return max((r.calls+changes-1)/max(changes, 1), 1) }

type plannedEdit struct {
	realChange
	number int
	old    string
	plan   editPlan
}

func (p plannedEdit) run(engine *mdengine.Engine, c *clock) (writtenBlock, error) {
	out, err := changeBlock(engine, p.plan.op, p.was, p.old, p.plan.change, c)
	if err == nil {
		c.part("splice", func() { p.stored.withText(p.block, out.text) })
	}
	return out, err
}

func (r *realRun) planned(ch realChange, number int) (plannedEdit, writtenBlock, bool) {
	p := plannedEdit{realChange: ch, number: number, plan: ch.stored.planEdit(ch.blockChange)}
	var ok bool
	if p.old, ok = spelled(r.engine, ch.old, ch.stored.notesOf(ch.old)); !ok || p.plan.op == "upload blocks" {
		p.old = ch.old
	}
	got, err := p.run(r.engine, newClock())
	if p.plan.op == "edit blocks" && (err != nil || !got.block.Equal(ch.is)) {
		why := word("the_range_gives_another_block")
		if err != nil {
			why = "the_range_is_refused"
		}
		p.old, p.plan = ch.old, ch.stored.planText(ch.blockChange, why)
		got, err = p.run(r.engine, newClock())
	}
	return p, got, err == nil
}

func (r *realRun) edits(h *history) {
	changes, alone := h.counted()
	if len(changes) == 0 {
		tell("NOTHING", field{"kind", word("edit")}, field{"doc", h.doc})
		return
	}
	var plans []plannedEdit
	refused, differ, respelled := 0, 0, 0
	for index, ch := range changes {
		p, got, ok := r.planned(ch, index+1)
		if !ok {
			refused++
			r.tellChange("edit", index+1, ch, "none", p.plan.why, "refused")
			continue
		}
		if p.old != ch.old {
			respelled++
		}
		route := word("whole_block")
		if got.cut {
			route = "part"
		}
		same := word("not_compared")
		if r.compare {
			if same = r.sameAsWhole(p, got); same != "same" {
				differ++
			}
		}
		r.tellChange("edit", index+1, ch, route, p.plan.why, same)
		plans = append(plans, p)
	}
	samples := map[string][]sample{}
	for range r.passes(len(plans)) {
		for _, p := range plans {
			runtime.GC()
			took := timed(func(c *clock) {
				_, err := p.run(r.engine, c)
				check(err)
			})
			samples["engine"] = append(samples["engine"], took)
			r.tellCall("edit", h.doc, p.number, "engine", p.realChange, took)
		}
	}
	r.goCopies(h.doc, plans, samples)
	arms := []string{"engine"}
	if len(samples["go 1"]) > 0 {
		arms = append(arms, "go 1", "go 2")
	}
	r.value("edit", h.doc, len(plans), samples, arms...)
	tell("ANSWERS", field{"kind", word("edit")}, field{"doc", h.doc}, field{"start", r.start}, field{"alone", alone}, field{"changes", len(changes)},
		field{"compared", r.compare}, field{"differ", differ}, field{"refused", refused}, field{"respelled", respelled})
}

// goCopies makes some of the edits with the Go copy, each time from a document that it has parsed
// and written itself, which the time leaves out.
func (r *realRun) goCopies(doc int, plans []plannedEdit, samples map[string][]sample) {
	if r.goEdits == 0 {
		return
	}
	random := rand.New(rand.NewPCG(uint64(r.start), uint64(doc)))
	picked := random.Perm(len(plans))[:min(r.goEdits, len(plans))]
	for _, index := range picked {
		p := plans[index]
		full, ok := validSubject(p.stored)
		if !ok {
			tell("GO_REFUSED", field{"doc", doc}, field{"change", p.number})
			continue
		}
		for turn := range r.passes(len(picked)) {
			for _, arm := range [][]string{{"go 1", "go 2"}, {"go 2", "go 1"}}[turn%2] {
				runtime.GC()
				took := timed(func(c *clock) { full.goChange(p.block, p.blockChange, p.plan, c) })
				samples[arm] = append(samples[arm], took)
				r.tellCall("edit", doc, p.number, arm, p.realChange, took)
			}
		}
	}
}

// sameAsWhole holds an edit's answer against the editor's code over the whole block, and over the
// whole document with the edited block in it.
func (r *realRun) sameAsWhole(p plannedEdit, got writtenBlock) word {
	if r.plant {
		got.text += " "
	}
	uncut := p.plan.change
	uncut.Uncut = true
	whole, err := changeBlock(r.engine, p.plan.op, p.was, p.old, uncut, newClock())
	switch {
	case err != nil:
		return "the_whole_block_is_refused"
	case p.old != p.realChange.old || p.plan.op == "edit blocks":
		if whole.text != got.text {
			return "another_text_than_the_whole_block"
		}
	}
	if !whole.block.Equal(got.block) {
		return "another_tree_than_the_whole_block"
	}
	read := engineReader{r.engine}.read(p.stored.withText(p.block, got.text), newClock())
	switch {
	case read.err != nil:
		return "the_whole_document_is_refused"
	case len(read.blocks) != len(p.stored.tops):
		return "another_number_of_blocks_in_the_document"
	case read.texts[p.block] != whole.text || r.plant:
		return "another_text_in_the_document"
	case !read.blocks[p.block].Equal(got.block):
		return "another_tree_in_the_document"
	}
	return "same"
}

func (r *realRun) uploads(h *history) {
	changes, alone := h.counted()
	if len(changes) == 0 {
		tell("NOTHING", field{"kind", word("upload")}, field{"doc", h.doc})
		return
	}
	arms := []struct {
		name string
		r    reader
	}{{"engine", engineReader{r.engine}}, {"go 1", goReader{}}, {"go 2", goReader{}}}
	samples := map[string][]sample{}
	differ, refused := 0, 0
	for pass := range r.passes(len(changes)) {
		for index, ch := range changes {
			text := ch.stored.withText(ch.block, ch.new)
			for turn := range arms {
				arm := arms[(turn+index+pass+r.start)%len(arms)]
				runtime.GC()
				var got uploaded
				took := timed(func(c *clock) { got = ch.stored.uploadParts(arm.r, text, largeNeighbour, "", c) })
				samples[arm.name] = append(samples[arm.name], took)
				r.tellCall("upload", h.doc, index+1, arm.name, ch, took)
				if pass > 0 || arm.name != "engine" {
					continue
				}
				route := word("parts")
				switch {
				case got.err != nil:
					route = "refused"
					refused++
				case got.whole != "":
					route = "whole_text"
				case got.cut > 0:
					route = "part_of_the_block"
				}
				same := word("not_compared")
				if r.compare {
					if same = r.sameAsWholeText(ch.stored, text, got); same != "same" {
						differ++
					}
				}
				r.tellChange("upload", index+1, ch, route, wordOf(got.whole), same)
			}
		}
	}
	r.value("upload", h.doc, len(changes), samples, "engine", "go 1", "go 2")
	tell("ANSWERS", field{"kind", word("upload")}, field{"doc", h.doc}, field{"start", r.start}, field{"alone", alone}, field{"changes", len(changes)},
		field{"compared", r.compare}, field{"differ", differ}, field{"refused", refused})
}

// sameAsWholeText holds an upload from its changed parts against the editor's code over the whole
// text. The unchanged blocks keep the spelling that they are stored in.
func (r *realRun) sameAsWholeText(stored *subject, text string, got uploaded) word {
	whole := stored.uploadWhole(engineReader{r.engine}, text, newClock())
	switch {
	case (whole.err == nil) != (got.err == nil):
		return "one_of_the_two_is_refused"
	case whole.err != nil:
		return "same"
	case len(whole.blocks) != len(got.blocks):
		return "another_number_of_blocks"
	}
	for index, block := range got.blocks {
		if !block.Equal(whole.blocks[index]) {
			return "another_tree"
		}
		kept := index < len(stored.tops) && block == stored.tree.Children[index] || len(got.blocks) != len(stored.tops)
		if r.plant || !kept && withoutIDs(got.texts[index]) != withoutIDs(whole.texts[index]) && got.cut == 0 {
			return "another_text"
		}
	}
	return "same"
}

func (r *realRun) run(histories []*history, edits, uploads bool) {
	for _, h := range histories {
		single, singleEdits := 0, 0
		for _, ch := range h.changes {
			if ch.alone {
				single++
				if ch.edit {
					singleEdits++
				}
			}
		}
		tell("DOC", field{"doc", h.doc}, field{"bytes", h.bytes}, field{"versions", h.versions}, field{"same", h.same}, field{"unread", h.unread},
			field{"several_blocks", h.several}, field{"one_block", single}, field{"one_block_edits", singleEdits}, field{"changed_blocks", len(h.changes)})
		if edits {
			r.edits(h)
		}
		if uploads {
			r.uploads(h)
		}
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
		if plan.op != "edit blocks" {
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
