package specform

import (
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/specform/ste"
)

const maxSentences = 2

// MaxSentences returns the most sentences a statement may hold, including cited footnotes.
func MaxSentences() int { return maxSentences }

func holdsWords(notes []*Footnote) {
	referrers := map[*Footnote][]*Footnote{}
	for _, note := range notes {
		for _, child := range note.Notes {
			referrers[child] = append(referrers[child], note)
		}
	}
	var marked []*Footnote
	for _, note := range notes {
		if note.Body != "" {
			marked = append(marked, note)
		}
	}
	for len(marked) > 0 {
		note := marked[len(marked)-1]
		marked = marked[:len(marked)-1]
		if note.words {
			continue
		}
		note.words = true
		marked = append(marked, referrers[note]...)
	}
}

type footnoteJudge struct {
	c                          Context
	people                     [][]string
	texts                      []Text
	judged                     map[*Footnote]*footnoteJudgment
	formGiven, referencesGiven map[*Footnote]bool
	referrers                  map[*Footnote]int
	counted                    map[*Footnote]*sentenceCount
	verbs                      map[*Footnote]ste.Verbs
	gives                      map[*Footnote]ste.Verbs
}

type footnoteJudgment struct {
	form, references []broken
	sentences        int
	verbs            ste.Verbs
}

type sentenceCount struct {
	notes []*Footnote
	sum   int
}

func (count *sentenceCount) full() bool {
	return count.sum > maxSentences
}

type footnotesHeld struct {
	adds    []sentencesAdded
	count   int
	atLeast bool
	verbs   []ste.Verbs
}

type sentencesAdded struct {
	label     string
	sentences int
}

func newFootnoteJudge(c Context, people [][]string, texts []Text) *footnoteJudge {
	judge := &footnoteJudge{
		c: c, people: people, texts: texts,
		judged:          map[*Footnote]*footnoteJudgment{},
		formGiven:       map[*Footnote]bool{},
		referencesGiven: map[*Footnote]bool{},
		referrers:       map[*Footnote]int{},
	}
	for _, text := range texts {
		for _, note := range text.Notes {
			judge.referrers[note]++
		}
	}
	return judge
}

func (j *footnoteJudge) judgment(note *Footnote) *footnoteJudgment {
	if judged, ok := j.judged[note]; ok {
		return judged
	}
	judged := &footnoteJudgment{}
	judged.form, judged.sentences, judged.verbs = formBreaks(kindFootnote, proseLine(note.Body), footnotesHeld{})
	judged.references = heldBreaks(j.c, j.people, note.Body, note.Held)
	j.judged[note] = judged
	return judged
}

func (j *footnoteJudge) owned(text Text) []broken {
	var found []broken
	if prose(text.Kind) {
		j.walk(text, j.formGiven, func(via, note *Footnote) {
			found = append(found, j.placed(via, note, j.form(note))...)
		})
	}
	j.walk(text, j.referencesGiven, func(via, note *Footnote) {
		found = append(found, j.placed(via, note, j.judgment(note).references)...)
	})
	return found
}

func (j *footnoteJudge) form(note *Footnote) []broken {
	if j.counted == nil {
		j.carry()
	}
	form := j.judgment(note).form
	if gives := j.gives[note]; gives != 0 {
		return append(slices.Clip(form), rotationBreaks(gives, "the footnotes that it refers to")...)
	}
	return form
}

func (j *footnoteJudge) walk(text Text, given map[*Footnote]bool, visit func(via, note *Footnote)) {
	type step struct{ via, note *Footnote }
	var queue []step
	for _, note := range text.Notes {
		queue = append(queue, step{note, note})
	}
	for index := 0; index < len(queue); index++ {
		each := queue[index]
		if given[each.note] {
			continue
		}
		given[each.note] = true
		visit(each.via, each.note)
		for _, child := range each.note.Notes {
			if !given[child] {
				queue = append(queue, step{each.via, child})
			}
		}
	}
}

func (j *footnoteJudge) placed(via, note *Footnote, found []broken) []broken {
	if len(found) == 0 {
		return nil
	}
	place := j.placeWords(via, note)
	placed := make([]broken, len(found))
	for index, each := range found {
		each.detail = place + ": " + each.detail
		placed[index] = each
	}
	return placed
}

func (j *footnoteJudge) placeWords(via, note *Footnote) string {
	place := fmt.Sprintf("in its footnote [^%s]%s", note.Label, others(j.referrers[note]-1, "it"))
	if via != note {
		how := fmt.Sprintf("which its footnote [^%s] refers to", via.Label)
		if pmdoc.FootnoteLabelKey(note.Label) == pmdoc.FootnoteLabelKey(via.Label) {
			how = fmt.Sprintf("which has the label of its footnote [^%s] up to case", via.Label)
		}
		place = fmt.Sprintf("in the footnote [^%s], %s%s", note.Label, how, others(j.referrers[via]-1, "[^"+via.Label+"]"))
		if direct := j.referrers[note]; direct > 0 {
			place += fmt.Sprintf(", and %s to [^%s]", textCount(direct), note.Label)
		}
	}
	return place
}

func others(count int, what string) string {
	switch {
	case count <= 0:
		return ""
	case count == 1:
		return fmt.Sprintf(" (1 other text also refers to %s)", what)
	}
	return fmt.Sprintf(" (%d other texts also refer to %s)", count, what)
}

func textCount(count int) string {
	if count == 1 {
		return "1 text refers"
	}
	return fmt.Sprintf("%d texts refer", count)
}

func (j *footnoteJudge) held(text Text) footnotesHeld {
	var noted footnotesHeld
	if !prose(text.Kind) || len(text.Notes) == 0 {
		return noted
	}
	if j.counted == nil {
		j.carry()
	}
	for _, note := range text.Notes {
		if verbs := j.verbs[note]; verbs != 0 {
			noted.verbs = append(noted.verbs, verbs)
		}
	}
	if text.Kind != KindStatement {
		return noted
	}
	counted := j.sentences(text.Notes)
	noted.adds, noted.count, noted.atLeast = counted.adds, counted.count, counted.atLeast
	return noted
}

func (j *footnoteJudge) sentences(notes []*Footnote) footnotesHeld {
	var noted footnotesHeld
	if len(notes) == 0 {
		return noted
	}
	if j.counted == nil {
		j.carry()
	}
	var held []*Footnote
	for _, note := range notes {
		count := j.counted[note]
		noted.atLeast = noted.atLeast || count.full()
		for _, each := range count.notes {
			if noted.count > maxSentences {
				noted.atLeast = true
				return noted
			}
			if !slices.Contains(held, each) {
				held = append(held, each)
				sentences := j.judgment(each).sentences
				noted.count += sentences
				noted.adds = append(noted.adds, sentencesAdded{label: each.Label, sentences: sentences})
			}
		}
	}
	return noted
}

func (j *footnoteJudge) carry() {
	j.counted, j.verbs = map[*Footnote]*sentenceCount{}, map[*Footnote]ste.Verbs{}
	var held, order []*Footnote
	for _, text := range j.texts {
		held = append(held, text.Notes...)
	}
	for index := 0; index < len(held); index++ {
		note := held[index]
		if j.counted[note] != nil {
			continue
		}
		j.counted[note] = &sentenceCount{}
		order = append(order, note)
		held = append(held, note.Notes...)
	}
	referrers := map[*Footnote][]*Footnote{}
	for _, note := range order {
		for _, child := range note.Notes {
			referrers[child] = append(referrers[child], note)
		}
	}
	for _, source := range order {
		judged := j.judgment(source)
		if verbs := judged.verbs; verbs != 0 {
			walk := []*Footnote{source}
			for len(walk) > 0 {
				note := walk[len(walk)-1]
				walk = walk[:len(walk)-1]
				if j.verbs[note]&verbs == verbs {
					continue
				}
				j.verbs[note] |= verbs
				walk = append(walk, referrers[note]...)
			}
		}
		sentences := judged.sentences
		if sentences == 0 {
			continue
		}
		walk := []*Footnote{source}
		for len(walk) > 0 {
			note := walk[len(walk)-1]
			walk = walk[:len(walk)-1]
			count := j.counted[note]
			if count.full() || slices.Contains(count.notes, source) {
				continue
			}
			count.notes, count.sum = append(count.notes, source), count.sum+sentences
			walk = append(walk, referrers[note]...)
		}
	}
	j.rotations(order)
}

func (j *footnoteJudge) rotations(order []*Footnote) {
	rings := footnoteRings(order)
	j.gives = map[*Footnote]ste.Verbs{}
	for _, ring := range rings {
		verbs := j.verbs[ring.notes[0]]
		rotated := verbs.Rotated()
		for _, note := range ring.notes {
			rotated &^= usesAll(verbs, j.judgment(note).verbs)
		}
		for _, below := range ring.below {
			rotated &^= usesAll(verbs, j.verbs[rings[below].notes[0]])
		}
		if rotated != 0 {
			j.gives[ring.notes[0]] = rotated
		}
	}
}
