package pmdoc

import (
	"bytes"
	"errors"
	"slices"
	"strings"
)

// A run's respelling search (inlineWithEscapes) writes the run in many spellings and reads each
// writing back. A code span's fence is sized by the longest backtick run in every adjacent code
// node after its opener (codeSuffix), so N code spans before one of B backticks write N fences of
// B+1 backticks, and each writing is about N·B bytes though the run holds about N+B. What a writing
// reads back as depends on its backtick runs only through which of them are equal, their order,
// and whether a run at a line's start is 3 or more long: goldmark pairs a code span's opener with
// the next maximal run of exactly its length, a run of 3 or more at a line's start can open a
// fenced code block, which closes at a run at least as long, and no other construct either reader
// reads counts backticks. So a run that writes a fence longer than trialFenceFloor is searched in
// trials (runTrial): writings in which each maximal backtick run, as the bytes hold it, takes a
// short length that keeps those relations. The writing the search keeps is then written once at
// its true lengths (renderer.writeKept).
//
// Runs other than a code span's fences take the run's map: it keeps lengths 1 to 3 and takes each
// greater length a writing can hold to the next trial length, one more than the last where the two
// true lengths differ by one and two more where they differ by more. A length one more than another
// so stays one more, and one with no length one below it stays clear of every other's successor.
// That keeps an escaped backtick beside a run: goldmark reads `\` before a run of n+1 backticks as
// a literal backtick and an opener of n, while its closer search counts all n+1. A span's fences
// take the shortest length their own relations allow (runTrial.finish), so that runs of code text,
// which only the fence of their own span is read against, lengthen no other fence.
const trialFenceFloor = 16

// runTrialAttempts is how many maps a run is searched under before it is searched at its true
// lengths: a writing can join runs into a length the map was not made with (runTrial.missed), and
// the next map takes it in.
const runTrialAttempts = 3

// errWantsTrial stops a search at its first fence longer than trialFenceFloor, for the run to be
// searched in trials (inlineWithEscapes).
var errWantsTrial = errors.New("pmdoc: the run is searched in trials")

// trialMode is when a run is searched in trials: where it writes a fence longer than
// trialFenceFloor (trialsAsNeeded), always (trialsAlways), or never (trialsNever). Only tests
// change runTrials.
type trialMode int

const (
	trialsAsNeeded trialMode = iota
	trialsAlways
	trialsNever
)

var runTrials = trialsAsNeeded

// trialSearched, when set, is told of each map a run is searched under and the writing that
// search kept. Only tests set it.
var trialSearched func(trial *runTrial, kept keptWriting)

// runTrial is the map a run's trials are written under, and what the writing being made recorded
// of its fences.
type runTrial struct {
	// lengths are the true lengths above 3 that a writing of the run can hold, ascending, and trial
	// the length the map takes each to.
	lengths, trial []int
	// fences is where the writing being made wrote each code span fence, how many bytes, its true
	// length and whether it opens its span; inSpan is whether a span is open. openers is where it
	// wrote an image's alt or inline HTML (opener), and runs is finish's reading of it.
	fences  []trialFence
	inSpan  bool
	openers []trialRange
	runs    []trialRun
	// missed is each true length a writing held that lengths lacks.
	missed []int
	// escapePipes is whether the run is in a table cell, where a link whose text holds a pipe is
	// not written as an autolink (isAngleURLLink).
	escapePipes bool
	scratch     []byte
	// avoided marks each trial length the span spanLength sizes must not take: those whose entry
	// holds avoiding, which each call takes anew, so one slice serves every span uncleared.
	avoided  []int
	avoiding int
	// shortened counts the spans whose fences a writing wrote shorter than they are, for tests.
	shortened int
}

type trialFence struct {
	at, written, length int
	open                bool
}

// newRunTrial is the map of the run nodes, written in a table cell where escapePipes says so. Its
// lengths are each maximal backtick run the writer can write from the run's values as they are
// (an autolink's text, inline HTML, an image's alt, source and title, a footnote label, a link's
// destination and title), the runs of the code text of each stretch of code nodes one span writes,
// every fence the writer sizes (the suffix of each code node and the node alone), each with the
// length one more for an escaped backtick before it, and extra.
func newRunTrial(nodes []*Node, escapePipes bool, extra []int) *runTrial {
	held := map[int]bool{}
	add := func(length int) {
		if length > 3 {
			held[length] = true
		}
		if length >= 3 {
			held[length+1] = true
		}
	}
	addRuns := func(text string) {
		for at := strings.IndexByte(text, '`'); at >= 0; {
			length := len(text[at:]) - len(strings.TrimLeft(text[at:], "`"))
			add(length)
			next := strings.IndexByte(text[at+length:], '`')
			if next < 0 {
				break
			}
			at += length + next
		}
	}
	for _, node := range nodes {
		for _, mark := range node.Marks {
			if mark.Type == "link" {
				link := attrsOf[LinkAttrs](mark.Attrs.Core)
				addRuns(link.Href.Value())
				addRuns(link.Title.Value())
			}
		}
		switch node.Type {
		case "text":
			if isAngleURLLink(node, visibleMarks(node.Marks), escapePipes) {
				addRuns(node.Text)
			}
		case "html":
			addRuns(attrsOf[HTMLAttrs](node.Attrs.Core).Value.Value())
		case "image":
			image := attrsOf[ImageAttrs](node.Attrs.Core)
			addRuns(image.Alt.Value())
			addRuns(image.Src.Value())
			addRuns(image.Title.Value())
		case "footnote_reference":
			addRuns(attrsOf[FootnoteAttrs](node.Attrs.Core).Label.Value())
		}
	}
	for start := 0; start < len(nodes); start++ {
		if !isCodeText(nodes[start]) {
			continue
		}
		end := start
		for end < len(nodes) && isCodeText(nodes[end]) {
			end++
		}
		for index, suffix := range codeSuffixes(nodes[start:end]) {
			add(suffix.fenceLength())
			add(codeSuffix{}.after(nodes[start+index].Text).fenceLength())
		}
		var span strings.Builder
		for index := start; index < end; index++ {
			if index > start && !sameVisibleMarks(nodes[index-1], nodes[index]) {
				addRuns(span.String())
				span.Reset()
			}
			span.WriteString(nodes[index].Text)
		}
		addRuns(span.String())
		start = end - 1
	}
	for _, length := range extra {
		add(length)
	}
	t := &runTrial{escapePipes: escapePipes}
	last, mapped := 3, 3
	for length := range held {
		t.lengths = append(t.lengths, length)
	}
	slices.Sort(t.lengths)
	for _, length := range t.lengths {
		mapped += min(length-last, 2)
		last = length
		t.trial = append(t.trial, mapped)
	}
	return t
}

func isCodeText(node *Node) bool {
	return node.Type == "text" && HasMark(node, "inlineCode")
}

func sameVisibleMarks(left, right *Node) bool {
	leftMarks, rightMarks := visibleMarks(left.Marks), visibleMarks(right.Marks)
	return len(leftMarks) == len(rightMarks) && sharedMarks(leftMarks, rightMarks) == len(leftMarks)
}

// lengthOf is the trial length of a run of length backticks, recording a length the map lacks.
func (t *runTrial) lengthOf(length int) int {
	if length <= 3 {
		return length
	}
	if index, found := slices.BinarySearch(t.lengths, length); found {
		return t.trial[index]
	}
	t.missed = append(t.missed, length)
	return 4
}

// trueLength is the true length of a trial run of length backticks, and whether the map takes a
// length to it.
func (t *runTrial) trueLength(length int) (int, bool) {
	if length <= 3 {
		return length, true
	}
	if index, found := slices.BinarySearch(t.trial, length); found {
		return t.lengths[index], true
	}
	return 0, false
}

// relabel is text with each maximal backtick run at the length map takes it to.
func relabel(text string, length func(int) (int, bool)) (string, bool) {
	if !strings.Contains(text, "````") {
		return text, true
	}
	var out strings.Builder
	for {
		at := strings.IndexByte(text, '`')
		if at < 0 {
			out.WriteString(text)
			return out.String(), true
		}
		out.WriteString(text[:at])
		run := len(text[at:]) - len(strings.TrimLeft(text[at:], "`"))
		mapped, ok := length(run)
		if !ok {
			return "", false
		}
		out.WriteString(strings.Repeat("`", mapped))
		text = text[at+run:]
	}
}

// trialText is text as a trial writes its backtick runs.
func (t *runTrial) trialText(text string) string {
	out, _ := relabel(text, func(length int) (int, bool) { return t.lengthOf(length), true })
	return out
}

// labels is the footnote labels a trial's read-back defines (referencedLabels), at trial lengths.
func (t *runTrial) labels(nodes []*Node) []string {
	labels := referencedLabels(nodes)
	if t == nil {
		return labels
	}
	for index, label := range labels {
		labels[index] = t.trialText(label)
	}
	return labels
}

// signature is the inlineSignature a trial of nodes reads back as where its true writing reads
// back as nodes: each value the writer writes as it is (a link's destination and title, inline
// HTML, an image's source, a footnote label and an autolink's text) at trial lengths. A code
// span's text is compared at its true lengths instead (parsed), since one span can hold the text
// of several nodes whose runs join.
func (t *runTrial) signature(nodes []*Node) []string {
	if t == nil {
		return inlineSignature(nodes)
	}
	return t.signatureOf(nodes, func(node *Node) string {
		if isAngleURLLink(node, visibleMarks(node.Marks), t.escapePipes) {
			return t.trialText(node.Text)
		}
		return node.Text
	}, t.trialText)
}

// parsed is the inlineSignature of nodes a trial read back as, each code span's text at its true
// lengths: a run in it is a whole run of the trial's bytes. A text with a run no true length is
// taken to reads back as no node does.
func (t *runTrial) parsed(nodes []*Node) []string {
	if t == nil {
		return inlineSignature(nodes)
	}
	return t.signatureOf(nodes, func(node *Node) string {
		if !isCodeText(node) {
			return node.Text
		}
		text, ok := relabel(node.Text, t.trueLength)
		if !ok {
			return "\xff"
		}
		return text
	}, func(value string) string { return value })
}

// signatureOf is inlineSignature with each text node's text given by text and each other value it
// compares by value.
func (t *runTrial) signatureOf(nodes []*Node, text func(*Node) string, value func(string) string) []string {
	var signature []string
	lastMarks := ""
	for _, node := range nodes {
		if node.Type != "text" {
			html := attrsOf[HTMLAttrs](node.Attrs.Core).Value.Value()
			src := attrsOf[ImageAttrs](node.Attrs.Core).Src.Value()
			label := attrsOf[FootnoteAttrs](node.Attrs.Core).Label.Value()
			signature = append(signature, node.Type+"|"+value(html)+"|"+value(src)+"|"+value(label))
			lastMarks = "\x00"
			continue
		}
		var marks []string
		for _, mark := range visibleMarks(node.Marks) {
			link := attrsOf[LinkAttrs](mark.Attrs.Core)
			marks = append(marks, mark.Type+"|"+value(link.Href.Value())+"|"+value(link.Title.Value()))
		}
		key := strings.Join(marks, ",")
		if len(signature) > 0 && key == lastMarks {
			signature[len(signature)-1] += text(node)
			continue
		}
		signature = append(signature, key+"\x00"+text(node))
		lastMarks = key
	}
	return signature
}

// fence writes a code span fence of length backticks, recording it for finish, which writes its
// trial length: here it takes at most 4 bytes, which keeps a run of 3 or more in its class for what
// the writer reads of the markdown as it writes.
func (t *runTrial) fence(r *renderer, length int) {
	at := r.b.Len()
	written := min(length, 4)
	writeBackticks(r, written)
	t.fences = append(t.fences, trialFence{at: at, written: written, length: length, open: !t.inSpan})
	t.inSpan = !t.inSpan
}

// opener records that the writing being made wrote from from to to the bytes of an image's alt or
// of inline HTML, whose backtick runs can open a code span that closes at any later run.
func (t *runTrial) opener(from, to int) {
	t.openers = append(t.openers, trialRange{from: from, to: to})
}

// begin readies t for a writing.
func (t *runTrial) begin() {
	t.fences, t.openers, t.inSpan = t.fences[:0], t.openers[:0], false
}

// trialRun is one maximal backtick run of a writing: where it starts and ends, its true length,
// the fence it is (fences), -1 for one that holds none, whether it is an escaped backtick and an
// opening fence, whether it holds a fence and any other backtick (joined), and whether it stands in
// an alt or inline HTML (opener).
type trialRun struct {
	start, end, length, fence int
	escaped, joined, opener   bool
}

// finish rewrites the writing of the run from from to the markdown's end as a trial. Each maximal
// backtick run, measured as the parser reads it (the true lengths of the fences in it and one for
// every other backtick), takes the map's length, except the fences of a span whose fences stand
// alone (or the opening one after an escaped backtick): goldmark reads a code span's fence against
// its own text, up to its closing fence, and against every earlier run that can open a span and
// still be unpaired (one in an image's alt or in inline HTML, or a run holding a fence that does
// not stand alone), so such a span's fences take the shortest length that keeps each of those
// relations (spanLength). A run of code text is never an opener while its span holds, and where a
// span does not hold the writing reads back in neither its trial nor its true writing. The writing's
// offsets read after it (its delimiter runs beside text and its cuts) move with the bytes before
// them.
func (t *runTrial) finish(r *renderer, from int) {
	written := r.b.Bytes()[from:]
	runs := t.runs[:0]
	fence, opener := 0, 0
	for at := 0; at < len(written); {
		next := bytes.IndexByte(written[at:], '`')
		if next < 0 {
			break
		}
		at += next
		run := trialRun{start: at, fence: -1}
		fences, others, escapedAt := 0, 0, -1
		for at < len(written) && written[at] == '`' {
			for fence < len(t.fences) && t.fences[fence].at < from+at {
				fence++
			}
			if fence < len(t.fences) && t.fences[fence].at == from+at {
				run.length += t.fences[fence].length
				at += t.fences[fence].written
				run.fence = fence
				fence++
				fences++
				continue
			}
			if others == 0 && fences == 0 && escapedByBackslashes(written, at) {
				escapedAt = at
			}
			run.length++
			others++
			at++
		}
		run.end = at
		switch {
		case fences == 0:
			run.fence = -1
		case fences == 1 && others == 0:
		case fences == 1 && others == 1 && escapedAt == run.start && t.fences[run.fence].open:
			run.escaped = true
		default:
			run.fence, run.joined = -1, true
		}
		for opener < len(t.openers) && t.openers[opener].to <= from+run.start {
			opener++
		}
		run.opener = opener < len(t.openers) && t.openers[opener].from <= from+run.start
		runs = append(runs, run)
	}
	t.runs = runs
	lengths := t.spanLengths(runs)
	out := t.scratch[:0]
	// moves is, for each run whose length changed, where it ends in written and how many bytes the
	// rewriting has moved what follows it by.
	var moves []trialMove
	last, moved := 0, 0
	for index, run := range runs {
		out = append(out, written[last:run.start]...)
		out = appendBackticks(out, lengths[index])
		last = run.end
		if lengths[index] != run.end-run.start {
			moved += lengths[index] - (run.end - run.start)
			moves = append(moves, trialMove{end: from + run.end, by: moved})
		}
	}
	out = append(out, written[last:]...)
	t.scratch = out
	t.begin()
	if len(moves) == 0 {
		return
	}
	r.b.Truncate(from)
	r.b.Write(out)
	shift := func(offset int) int {
		index, _ := slices.BinarySearchFunc(moves, offset, func(move trialMove, offset int) int { return move.end - offset - 1 })
		if index == 0 {
			return offset
		}
		return offset + moves[index-1].by
	}
	for index := range r.markRuns {
		r.markRuns[index].start = shift(r.markRuns[index].start)
		r.markRuns[index].end = shift(r.markRuns[index].end)
	}
	if r.segments != nil {
		for index := range r.segments.at {
			r.segments.at[index] = shift(r.segments.at[index])
		}
	}
}

// spanLengths is the trial length of each of runs: the map's for each run but the fences of a span
// that stands alone (spanLength). earlier holds each run before the one being given its length that
// can open a code span and still be unpaired, by its true length.
func (t *runTrial) spanLengths(runs []trialRun) []int {
	lengths := make([]int, len(runs))
	fenceRun := map[int]int{}
	for index, run := range runs {
		if run.fence >= 0 {
			fenceRun[run.fence] = index
		}
	}
	// earlier is each true length among them once, with its trial length, and held which it holds.
	var earlier []earlierRun
	held := map[int]bool{}
	given := make([]bool, len(runs))
	for index, run := range runs {
		if given[index] {
			continue
		}
		if run.fence >= 0 && t.fences[run.fence].open {
			if closing, found := fenceRun[run.fence+1]; found && closing > index {
				fence := t.fences[run.fence].length
				if length, ok := t.spanLength(fence, run.escaped, runs[index+1:closing], earlier); ok {
					lengths[index], lengths[closing], given[closing] = length, length, true
					if run.escaped {
						lengths[index]++
					}
					if length < fence {
						t.shortened++
					}
					continue
				}
			}
		}
		lengths[index] = t.lengthOf(run.length)
		if run.opener || run.joined || run.fence >= 0 {
			if !held[run.length] {
				held[run.length] = true
				earlier = append(earlier, earlierRun{length: run.length, trial: lengths[index]})
			}
		}
	}
	return lengths
}

// spanLength is the trial length of the fences of a span whose fences stand alone, length long,
// the opening one after an escaped backtick where escaped says so, whose text holds text and after
// earlier: the shortest at or above 4 (or length itself, up to 3) that equals the map's length of
// each run among them as long as it, and of each earlier run one longer where escaped (which reads
// as an opener of length and a run of length+1), and no other. It reports false where no length
// keeps all of those.
func (t *runTrial) spanLength(length int, escaped bool, text []trialRun, earlier []earlierRun) (int, bool) {
	forced := 0
	force := func(trial int) bool {
		if forced != 0 && forced != trial {
			return false
		}
		forced = trial
		return true
	}
	t.avoiding++
	avoid := func(trial int) {
		if trial >= len(t.avoided) {
			t.avoided = append(t.avoided, make([]int, trial+1-len(t.avoided))...)
		}
		t.avoided[trial] = t.avoiding
	}
	avoided := func(trial int) bool {
		return trial < len(t.avoided) && t.avoided[trial] == t.avoiding
	}
	for _, run := range text {
		if trial := t.lengthOf(run.length); run.length == length {
			if !force(trial) {
				return 0, false
			}
		} else {
			avoid(trial)
		}
	}
	for _, run := range earlier {
		if run.length == length && !force(run.trial) {
			return 0, false
		}
		if run.length != length {
			avoid(run.trial)
		}
		if escaped && run.length == length+1 && !force(run.trial-1) {
			return 0, false
		}
		if escaped && run.length != length+1 {
			avoid(run.trial - 1)
		}
	}
	switch {
	case length <= 3:
		return length, (forced == 0 || forced == length) && !avoided(length)
	case forced != 0:
		return forced, forced >= 4 && !avoided(forced)
	}
	trial := 4
	for avoided(trial) {
		trial++
	}
	return trial, true
}

// earlierRun is a run before a span that can open a code span and still be unpaired, by its true
// length and its trial length (spanLengths).
type earlierRun struct {
	length, trial int
}

// trialMove is where a run a trial rewrote ends in the writing as it was written, and how far the
// rewriting moves what follows it.
type trialMove struct {
	end, by int
}

// trialRange is where a writing wrote an image's alt or inline HTML.
type trialRange struct {
	from, to int
}

// shiftFences moves the fences and the alt and inline HTML written after after by by bytes
// (renderer.shiftOffsets).
func (t *runTrial) shiftFences(after, by int) {
	for index := len(t.fences) - 1; index >= 0 && t.fences[index].at > after; index-- {
		t.fences[index].at += by
	}
	for index := len(t.openers) - 1; index >= 0 && t.openers[index].to > after; index-- {
		if t.openers[index].from > after {
			t.openers[index].from += by
		}
		t.openers[index].to += by
	}
}

// backtickRun is written in pieces for a run of backticks, so no string of a run's length is built.
const backtickRun = "````````````````````````````````````````````````````````````````"

func writeBackticks(r *renderer, count int) {
	for count > 0 {
		piece := min(count, len(backtickRun))
		r.writeSyntax(backtickRun[:piece])
		count -= piece
	}
}

func appendBackticks(out []byte, count int) []byte {
	for count > 0 {
		piece := min(count, len(backtickRun))
		out = append(out, backtickRun[:piece]...)
		count -= piece
	}
	return out
}
