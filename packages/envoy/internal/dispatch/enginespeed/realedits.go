package main

import (
	"encoding/json"
	"maps"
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
	given   map[string]spelling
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
			if slices.Contains(s.notes, found[1]) && !slices.Contains(named, found[1]) && !defines(text, found[1]) {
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
	change, called := changedBlock{}, []string{ch.old}
	for _, one := range inline.ranges {
		with, ok := markdownOf(cutRuns(inline.next, one.nextFrom, one.nextTo))
		if !ok {
			return s.planText(ch, "new_text_not_written")
		}
		called = append(called, with)
		change.Changes = append(change.Changes, oneChange{
			inline.start + sizeBefore(inline.block, one.from), inline.start + sizeBefore(inline.block, one.to), with,
		})
	}
	change.Footnotes = s.notesOf(called...)
	return editPlan{op: "edit blocks", change: change}
}

// planText is a change that one range of one textblock does not hold, as the lines of the block that
// differ.
func (s *subject) planText(ch blockChange, why word) editPlan {
	return editPlan{op: "upload blocks", change: changedBlock{Changes: textChanges(ch.old, ch.new), Footnotes: s.notesOf(ch.new)}, why: why}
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
	var sent []int
	for _, one := range samples[arms[0]] {
		sent = append(sent, one.sent...)
	}
	if slices.Sort(sent); len(sent) > 0 {
		at := func(p int) int { return sent[max((p*len(sent)+99)/100, 1)-1] }
		above, _ := slices.BinarySearch(sent, 2<<20+1)
		tell("REQUESTS", field{"kind", word(kind)}, field{"doc", doc}, field{"start", r.start}, field{"sent", len(sent)}, field{"p50", at(50)}, field{"p95", at(95)}, field{"max", at(100)}, field{"above_2MiB", len(sent) - above})
	}
	value := p95[arms[0]]
	if strings.HasPrefix(kind, "upload") {
		value -= (p95["go 1"] + p95["go 2"]) / 2
	}
	tell("VALUE", field{"kind", word(kind)}, field{"doc", doc}, field{"start", r.start}, field{"value", value}, field{"control", p95["go 1"] - p95["go 2"]})
}

func (r *realRun) tellCall(kind string, doc, number int, arm string, ch realChange, took sample) {
	tell("TIME", field{"kind", word(kind)}, field{"doc", doc}, field{"start", r.start}, field{"change", number}, field{"arm", wordOf(arm)}, field{"bytes", len(ch.new)},
		field{"ms", ms(took.wall)}, field{"cpu", ms(took.cpu)}, field{"engine", ms(took.parts["engine"])}, field{"read", ms(took.parts["(in engine) read"])},
		field{"asked", took.notes["request bytes"]}, field{"marks", took.notes["signs of marks"]}, field{"find", ms(took.parts["find the change"] + took.parts["cut the parts"] + took.parts["put together"])}, field{"cut", ms(took.parts["(in engine) cut"])}, field{"read_stored", ms(took.parts["(in engine) read the stored text"])}, field{"write", ms(took.parts["(in engine) write"])}, field{"read_back", ms(took.parts["(in engine) read back"])},
		field{"readings", int(ms(took.parts["(in engine) the number of the writer's readings"]))}, field{"readings_ms", ms(took.parts["(in engine) the writer's readings"])},
		field{"windows", ms(took.parts["find the windows"] + took.parts["cut the cells"])}, field{"look_up", ms(took.parts["look the text up"])}, field{"request", ms(took.parts["request"] + took.parts["hand over"])}, field{"decode", ms(took.parts["decode"])}, field{"place", ms(took.parts["place"] + took.parts["splice"])}, field{"calls", took.notes["calls"]})
}

// routes counts how the changes of a document were answered.
type routes struct {
	count     map[word]int
	goSpelled map[word]int
	stretch   map[word]int
}

func newRoutes() routes { return routes{map[word]int{}, map[word]int{}, map[word]int{}} }

func (w routes) tell(kind string, doc int) {
	for _, route := range slices.Sorted(maps.Keys(w.count)) {
		tell("ROUTE", field{"kind", word(kind)}, field{"doc", doc}, field{"route", route}, field{"changes", w.count[route]}, field{"in_the_go_copys_spelling", w.goSpelled[route]})
	}
	for _, why := range slices.Sorted(maps.Keys(w.stretch)) {
		tell("NO_STRETCH", field{"kind", word(kind)}, field{"doc", doc}, field{"why", why}, field{"changes", w.stretch[why]})
	}
}

// tellBeside prints which blocks stand beside a changed one, and how often more of them had to be read.
func (r *realRun) tellBeside(number int, ch realChange, got uploaded) {
	fields := []field{{"doc", ch.doc}, {"change", number}, {"grown", got.grown}}
	for _, beside := range []struct {
		name  string
		block int
	}{{"before", ch.block - 1}, {"after", ch.block + 1}} {
		if beside.block >= 0 && beside.block < len(ch.stored.tops) {
			text := ch.stored.text(beside.block)
			fields = append(fields, field{beside.name, wordOf(ch.stored.tree.Children[beside.block].Type)}, field{beside.name + "_bytes", len(text)}, field{beside.name + "_notes", strings.Count(text, "[^")})
		}
	}
	tell("BESIDE", fields...)
}

func (r *realRun) tellChange(kind string, number int, ch realChange, route, why word, pieces int, asGiven bool, notes map[string]int, all routes) {
	all.count[route]++
	if stretch := stretchOf(notes); stretch != "" && route != "part" && route != "part_of_the_block" {
		all.stretch[stretch]++
	}
	if ch.goSpelled {
		all.goSpelled[route]++
	}
	span, changed, places := changeSize(ch.old, ch.new)
	paragraph := changedParagraph(ch)
	tell("CHANGE", field{"kind", word(kind)}, field{"doc", ch.doc}, field{"change", number}, field{"alone", ch.alone}, field{"bytes", len(ch.new)},
		field{"document", ch.size}, field{"block", wordOf(ch.was.Type)}, field{"route", route}, field{"why", why},
		field{"span", span}, field{"changed", changed}, field{"places", places}, field{"pieces", pieces}, field{"longest", notes["longest piece"]}, field{"pieces_bytes", notes["bytes of pieces"]}, field{"pieces_new", notes["new bytes of pieces"]}, field{"pieces_marks", notes["signs of pieces"]}, field{"whole", notes["whole paragraphs"]}, field{"whole_long", notes["whole long paragraphs"]}, field{"whole_long_letters", notes["letters of whole long paragraphs"]}, field{"go_wrote", ch.goWrote}, field{"go_spelled", ch.goSpelled}, field{"stretch", stretchOf(notes)},
		field{"paragraph", len(paragraph)}, field{"signs", strings.ContainsAny(paragraph, `\_*[]<>~&`)}, field{"backslash", strings.Contains(paragraph, `\`)}, field{"as_given", asGiven})
}

// changedParagraph is the new line, or the new cell of a table, with the first letter that changed.
func changedParagraph(ch realChange) string {
	at := commonPrefix(ch.old, ch.new)
	from := strings.LastIndexByte(ch.new[:at], '\n') + 1
	line := lineOf(ch.new, []int{from}, 0)
	if end := strings.IndexByte(line, '\n'); end >= 0 {
		line = line[:end]
	}
	if ch.was.Type != "table" {
		return line
	}
	for _, cell := range cellsOf(line) {
		if at-from <= cell.to+1 {
			return line[cell.from:cell.to]
		}
	}
	return line
}

// stretchOf says why a change was not made in a stretch of its block.
func stretchOf(notes map[string]int) word {
	var out []string
	for _, note := range slices.Sorted(maps.Keys(notes)) {
		if why, ok := strings.CutPrefix(note, noStretch); ok {
			out = append(out, why)
		}
	}
	return wordOf(strings.Join(out, "_and_"))
}

// passes is how often each of the changes is made, for as many calls as the run wants.
func (r *realRun) passes(changes int) int { return max((r.calls+changes-1)/max(changes, 1), 1) }

type plannedEdit struct {
	realChange
	number int
	plan   editPlan
	before realChange
	answer writtenBlock
}

// answered is what one change gives as an edit and as an upload.
type answered struct {
	edit   *plannedEdit
	upload *uploaded
}

func (p plannedEdit) run(engine *mdengine.Engine, c *clock) (writtenBlock, error) {
	c.part("find the places", func() { placesIn(p.old, p.new, near) })
	out, err := changeBlock(engine, p.plan.op, p.was, p.old, p.plan.change, c)
	if err == nil {
		c.part("splice", func() { p.stored.withText(p.block, out.text) })
	}
	return out, err
}

func (r *realRun) planned(ch, before realChange, number int) (plannedEdit, writtenBlock, map[string]int, bool) {
	p := plannedEdit{realChange: ch, number: number, plan: ch.stored.planEdit(ch.blockChange), before: before}
	c := newClock()
	got, err := p.run(r.engine, c)
	if p.plan.op == "edit blocks" && (err != nil || !got.block.Equal(ch.is)) {
		why := word("the_range_gives_another_block")
		if err != nil {
			why = "the_range_is_refused"
		}
		p.plan = ch.stored.planText(ch.blockChange, why)
		c = newClock()
		got, err = p.run(r.engine, c)
	}
	return p, got, c.notes, err == nil
}

func (r *realRun) edits(h *history, found, changes []realChange, alone bool, answers []answered) {
	if len(changes) == 0 {
		tell("NOTHING", field{"kind", word("edit")}, field{"doc", h.doc})
		return
	}
	var plans []plannedEdit
	refused, goTakes, all := 0, 0, newRoutes()
	for index, ch := range changes {
		p, got, notes, ok := r.planned(ch, found[index], index+1)
		if !ok {
			refused++
			if before := found[index]; (goReader{}).read(before.stored.withText(before.block, before.new), newClock()).err == nil {
				goTakes++
			}
			r.tellChange("edit", index+1, ch, "none", p.plan.why, 0, false, notes, all)
			continue
		}
		route := word("whole_block")
		if got.cut {
			route = "part"
		}
		r.tellChange("edit", index+1, ch, route, p.plan.why, got.pieces, got.text == ch.new, notes, all)
		p.answer = got
		answers[index].edit = &p
		plans = append(plans, p)
	}
	all.tell("edit", h.doc)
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
	tell("ANSWERS", field{"kind", word("edit")}, field{"doc", h.doc}, field{"start", r.start}, field{"alone", alone}, field{"changes", len(changes)}, field{"refused", refused}, field{"only_go_takes", goTakes})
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
		full, ok := validSubject(p.before.stored)
		if !ok {
			tell("GO_REFUSED", field{"doc", doc}, field{"change", p.number})
			continue
		}
		for turn := range r.passes(len(picked)) {
			for _, arm := range [][]string{{"go 1", "go 2"}, {"go 2", "go 1"}}[turn%2] {
				runtime.GC()
				took := timed(func(c *clock) {
					full.goChange(p.block, p.before.blockChange, p.before.stored.planEdit(p.before.blockChange), c)
				})
				samples[arm] = append(samples[arm], took)
				r.tellCall("edit", doc, p.number, arm, p.realChange, took)
			}
		}
	}
}

// The two kinds of uploads, which are shown beside all of them and decide nothing.
const (
	fewPlaces  = "upload_few_places"
	manyPlaces = "upload_many_places"
)

// manyFrom is how many changed places of its block make an upload one of many places.
const manyFrom = 25

func kindOfUpload(ch realChange) string {
	if _, _, places := changeSize(ch.old, ch.new); places >= manyFrom {
		return manyPlaces
	}
	return fewPlaces
}

// tellPlaces counts the changed places of every upload from its two texts, before anything is timed, and
// says of which kind it is.
func (r *realRun) tellPlaces(doc int, changes []realChange) {
	for index, ch := range changes {
		_, _, places := changeSize(ch.old, ch.new)
		tell("PLACES", field{"doc", doc}, field{"start", r.start}, field{"change", index + 1}, field{"places", places}, field{"shown_as", word(kindOfUpload(ch))})
	}
}

func (r *realRun) uploads(h *history, found, changes []realChange, alone bool, answers []answered) {
	if len(changes) == 0 {
		tell("NOTHING", field{"kind", word("upload")}, field{"doc", h.doc})
		return
	}
	arms := []struct {
		name string
		r    reader
	}{{"engine", engineReader{r.engine}}, {"go 1", goReader{}}, {"go 2", goReader{}}}
	samples, all := map[string][]sample{}, newRoutes()
	refused, goRefused := make([]bool, len(changes)), make([]bool, len(changes))
	kindOf, byKind, counts := make([]string, len(changes)), map[string]map[string][]sample{}, map[string]int{}
	for index, ch := range changes {
		kindOf[index] = kindOfUpload(ch)
		counts[kindOf[index]]++
		byKind[kindOf[index]] = map[string][]sample{}
	}
	passes := r.passes(len(changes))
	most := passes
	for _, count := range counts {
		most = max(most, r.passes(count))
	}
	for pass := range most {
		for index, ch := range changes {
			kind := kindOf[index]
			for turn := range arms {
				if pass >= max(passes, r.passes(counts[kind])) {
					continue
				}
				arm := arms[(turn+index+pass+r.start)%len(arms)]
				runtime.GC()
				given := found[index]
				if arm.name == "engine" {
					given = ch
				}
				text := given.stored.withText(given.block, given.new)
				var got uploaded
				took := timed(func(c *clock) { got = given.stored.uploadParts(arm.r, text, standsFrom, "", c) })
				if pass < passes {
					samples[arm.name] = append(samples[arm.name], took)
				}
				byKind[kind][arm.name] = append(byKind[kind][arm.name], took)
				r.tellCall("upload", h.doc, index+1, arm.name, ch, took)
				if arm.name != "engine" && got.err != nil {
					goRefused[index] = true
				}
				if pass > 0 || arm.name != "engine" {
					continue
				}
				route := word("parts")
				switch {
				case got.err != nil:
					route = "refused"
					refused[index] = true
				case got.whole != "":
					route = "whole_text"
				case got.cut > 0:
					route = "part_of_the_block"
				}
				r.tellChange("upload", index+1, ch, route, wordOf(got.whole), got.pieces, strings.TrimSpace(strings.Join(got.texts, "\n\n")) == strings.TrimSpace(text), took.notes, all)
				if route == "parts" {
					r.tellBeside(index+1, ch, got)
				}
				answers[index].upload = &got
			}
		}
	}
	r.value("upload", h.doc, len(changes), samples, "engine", "go 1", "go 2")
	for _, kind := range slices.Sorted(maps.Keys(byKind)) {
		r.value(kind, h.doc, counts[kind], byKind[kind], "engine", "go 1", "go 2")
	}
	all.tell("upload", h.doc)
	both, goTakes := 0, 0
	for index, one := range refused {
		if one {
			both++
			if !goRefused[index] {
				goTakes++
			}
		}
	}
	tell("ANSWERS", field{"kind", word("upload")}, field{"doc", h.doc}, field{"start", r.start}, field{"alone", alone}, field{"changes", len(changes)}, field{"refused", both}, field{"only_go_takes", goTakes})
}

// compared holds each answer against the editor's code over the whole new text, which it reads once
// for the edit and the upload.
func (r *realRun) compared(doc int, changes []realChange, answers []answered) {
	count, differ := map[string]int{}, map[string]int{}
	for index, ch := range changes {
		text := ch.stored.withText(ch.block, ch.new)
		read := func(text string) uploaded { return ch.stored.uploadWhole(engineReader{r.engine}, text, newClock()) }
		whole := read(text)
		judge := func(kind string, same word) {
			count[kind]++
			if same != "same" {
				differ[kind]++
				tell("DIFFERS", field{"kind", word(kind)}, field{"doc", doc}, field{"change", index + 1}, field{"block", wordOf(ch.was.Type)}, field{"how", same})
			}
		}
		if p := answers[index].edit; p != nil {
			edited := whole
			if p.answer.text != ch.new {
				edited = read(ch.stored.withText(ch.block, p.answer.text))
			}
			judge("edit", r.sameEdit(*p, edited))
		}
		if got := answers[index].upload; got != nil {
			judge("upload", r.sameUpload(ch, *got, whole))
		}
	}
	for _, kind := range []string{"edit", "upload"} {
		if count[kind] > 0 {
			tell("COMPARED", field{"kind", word(kind)}, field{"doc", doc}, field{"answers", count[kind]}, field{"differ", differ[kind]})
		}
	}
}

// canonical is what the engine makes of a block's text alone.
func (r *realRun) canonical(ch realChange, text string) (ownBlock, bool) {
	got := spell(r.engine, "", text, ch.stored.notesOf(text), ch.before())
	if got.Content == nil {
		return ownBlock{}, false
	}
	return ownBlock{blocksOf(got.Content)[0], got.Markdown}, true
}

// settled says whether the changed block was stored as the engine writes it. One that the Go copy
// wrote keeps its spelling outside the change, so its answer is held against the engine's by what the
// engine makes of it.
func (r *realRun) settled(ch realChange) bool {
	was := ch
	was.is, was.new = ch.was, ch.old
	own, ok := r.canonical(was, ch.old)
	return ok && own.text == ch.old && own.block.Equal(ch.was)
}

func (r *realRun) sameEdit(p plannedEdit, read uploaded) word {
	got := p.answer
	if !r.settled(p.realChange) {
		own, ok := r.canonical(p.realChange, got.text)
		if !ok {
			return "the_text_reads_otherwise"
		}
		got.block, got.text = own.block, own.text
	}
	if r.plant {
		got.text += " "
	}
	uncut := p.plan.change
	uncut.uncut = true
	whole, err := changeBlock(r.engine, p.plan.op, p.was, p.old, uncut, newClock())
	switch {
	case err != nil:
		return "the_whole_block_is_refused"
	case whole.text != got.text:
		return "another_text_than_the_whole_block"
	case !whole.block.Equal(got.block):
		return "another_tree_than_the_whole_block"
	case read.err != nil:
		return "the_whole_document_is_refused"
	case len(read.blocks) != len(p.stored.tops):
		return "another_number_of_blocks_in_the_document"
	case read.texts[p.block] != got.text:
		return "another_text_in_the_document"
	case !read.blocks[p.block].Equal(got.block):
		return "another_tree_in_the_document"
	}
	return "same"
}

func (r *realRun) sameUpload(ch realChange, got, whole uploaded) word {
	switch {
	case (whole.err == nil) != (got.err == nil):
		return "one_of_the_two_is_refused"
	case whole.err != nil:
		return "same"
	case len(whole.blocks) != len(got.blocks):
		return "another_number_of_blocks"
	}
	settled := r.settled(ch)
	for index, block := range got.blocks {
		if slices.Contains(ch.stored.tree.Children, block) {
			if block.Type != whole.blocks[index].Type {
				return "another_kind_of_block"
			}
			continue
		}
		text := got.texts[index]
		if !settled {
			own, ok := r.canonical(ch, text)
			if !ok {
				return "the_text_reads_otherwise"
			}
			block, text = own.block, own.text
		}
		if !block.Equal(whole.blocks[index]) {
			return "another_tree"
		}
		if r.plant || withoutIDs(text) != withoutIDs(whole.texts[index]) {
			return "another_text"
		}
	}
	return "same"
}

func (r *realRun) run(histories []*history, edits, uploads bool) {
	for _, h := range histories {
		tell("DOC", field{"doc", h.doc}, field{"bytes", h.bytes}, field{"versions", h.versions}, field{"same", h.same}, field{"unread", h.unread},
			field{"several_blocks", h.several}, field{"one_block", len(h.picked)}, field{"same_text", h.sameText}, field{"changed_blocks", len(h.changes)})
		own := newOwn(r.engine, r.given, h)
		found, alone := h.counted()
		changes := own.changes(found)
		if pageMarks {
			changes = withMarks(changes)
		}
		own.tell(h.doc)
		answers := make([]answered, len(changes))
		if uploads {
			r.tellPlaces(h.doc, changes)
		}
		if edits {
			r.edits(h, found, changes, alone, answers)
		}
		if uploads {
			r.uploads(h, found, changes, alone, answers)
		}
		if r.compare {
			r.compared(h.doc, changes, answers)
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
		for _, change := range plan.change.Changes {
			_, _, err := pmdoc.ParseFragmentReadingDefinitions(change.With, false, pmdoc.NewWriteBudget(), s.tree)
			check(err)
			_, err = pmdoc.ParseInlineReferring(change.With, labels, pmdoc.NewWriteBudget())
			check(err)
		}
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
	change := changedBlock{Changes: []oneChange{{5, 10, "early"}}}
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
