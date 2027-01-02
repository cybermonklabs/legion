package reviewer

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	dispatchtext "github.com/sjawhar/envoy/internal/dispatch/text"
)

type Keep string

const (
	KeepMostWords        Keep = "most_words"
	KeepNoRecordTags     Keep = "no_record_tags"
	KeepNoRecordRun      Keep = "no_record_run"
	KeepFenceLines       Keep = "fence_lines"
	KeepOptionCount      Keep = "option_count"
	KeepOptionOrder      Keep = "option_order"
	KeepOptionLabels     Keep = "option_labels"
	KeepChoice           Keep = "choice"
	KeepFirstLine        Keep = "first_line"
	KeepRefLine          Keep = "ref_line"
	KeepPictureLines     Keep = "picture_lines"
	KeepLinks            Keep = "links"
	KeepOptionLines      Keep = "option_lines"
	KeepCommentFirstLine Keep = "comment_first_line"
	// KeepRecordFacts: no fact that the record does not hold, for every kind. Preserve cannot
	// weigh it, and the prompt holds the model to it; a reply to the reader's instructions names
	// it where an instruction asked for such a fact and the rewrite kept to the record (keptRules).
	KeepRecordFacts Keep = "record_facts"
)

func (k Keep) Sentence() string {
	switch k {
	case KeepMostWords:
		return "A rewrite keeps a third of the words or more."
	case KeepNoRecordTags:
		return "A rewrite copies no markup of the record it reads."
	case KeepNoRecordRun:
		return "A rewrite copies no long passage of the record it reads."
	case KeepFenceLines:
		return "A rewrite keeps each fence line of a typed block."
	case KeepOptionCount:
		return "A rewrite keeps the number of options."
	case KeepOptionOrder:
		return "A rewrite keeps the order of the options."
	case KeepOptionLabels:
		return "A rewrite keeps each option's label."
	case KeepChoice:
		return "A rewrite keeps the single or multiple choice."
	case KeepFirstLine:
		return fmt.Sprintf("A rewrite keeps a first line of %d words or fewer.", firstLineWords)
	case KeepRefLine:
		return "A rewrite keeps each Ref: line."
	case KeepPictureLines:
		return "A rewrite keeps each picture."
	case KeepLinks:
		return "A rewrite keeps each link."
	case KeepOptionLines:
		return "A rewrite keeps each option line of a decision block that holds more than plain text."
	case KeepCommentFirstLine:
		return fmt.Sprintf("A rewrite keeps a comment's first line of %d words or fewer.", firstLineWords)
	case KeepRecordFacts:
		return "A rewrite adds no fact that the record does not hold."
	}
	return ""
}

func KeepsOf(kind Kind) []Keep {
	keeps := []Keep{KeepMostWords, KeepNoRecordTags, KeepNoRecordRun, KeepFenceLines}
	switch {
	case kind.asks():
		keeps = append(keeps, KeepOptionCount, KeepOptionOrder, KeepOptionLabels, KeepChoice, KeepFirstLine,
			KeepRefLine, KeepPictureLines, KeepLinks)
		if kind == KindDecisionBlock {
			keeps = append(keeps, KeepOptionLines)
		}
	case kind == KindComment:
		keeps = append(keeps, KeepCommentFirstLine)
	}
	return keeps
}

func keptRules(kind Kind) []Keep {
	return append(KeepsOf(kind), KeepRecordFacts)
}

func keptOf(kind Kind, names []string) []Keep {
	var kept []Keep
	for _, keep := range keptRules(kind) {
		if slices.Contains(names, string(keep)) {
			kept = append(kept, keep)
		}
	}
	return kept
}

// KeptOf is keptOf for a reply that reached Dispatch another way than Rewrite's own model call, as
// a harness run's tool submits it: the rules of what a rewrite of kind keeps that names holds, in
// their order, and none of any other name.
func KeptOf(kind Kind, names []string) []Keep { return keptOf(kind, names) }

const firstLineWords = 12

const recordRunWords = 100

type NotApplied struct {
	Rule   Keep
	Reason string
}

func (n *NotApplied) Told() string {
	reason := []rune(n.Reason)
	if len(reason) > 0 {
		reason[0] = unicode.ToUpper(reason[0])
	}
	return n.Rule.Sentence() + " " + string(reason) + "."
}

func Preserve(record Record, answer string, rewrite Text) *NotApplied {
	original := record.Text
	if broken := keepMostWords(original, rewrite); broken != nil {
		return broken
	}
	if broken := keepNoRecordTags(original, rewrite); broken != nil {
		return broken
	}
	if broken := keepNoRecordRun(record, answer, rewrite); broken != nil {
		return broken
	}
	if broken := keepFenceLines(original.Body, rewrite.Body); broken != nil {
		return broken
	}
	switch {
	case original.Kind.asks():
		if broken := keepOptions(original, rewrite); broken != nil {
			return broken
		}
		if broken := keepLines(original.Body, rewrite.Body, KeepFirstLine); broken != nil {
			return broken
		}
		if broken := keepOptionLinks(original.Options, rewrite.Options); broken != nil {
			return broken
		}
		if original.Kind == KindDecisionBlock {
			return keepOptionLines(record, rewrite)
		}
	case original.Kind == KindComment:
		return keepFirstLine(original.Body, rewrite.Body, KeepCommentFirstLine)
	}
	return nil
}

func keepMostWords(original, rewrite Text) *NotApplied {
	was, now := wordCount(original), wordCount(rewrite)
	if 3*now >= was {
		return nil
	}
	words := fmt.Sprintf("%d words", now)
	if now == 1 {
		words = "1 word"
	}
	return &NotApplied{KeepMostWords, fmt.Sprintf("the rewrite has %s, fewer than a third of the text's %d", words, was)}
}

func wordCount(text Text) int {
	n := len(strings.Fields(text.Title)) + len(strings.Fields(text.Body))
	for _, option := range text.Options {
		n += len(strings.Fields(option.Label)) + len(strings.Fields(option.Description))
	}
	return n
}

func readerFields(text Text) string {
	var b strings.Builder
	b.WriteString(text.Title + "\n" + text.Body)
	for _, option := range text.Options {
		b.WriteString("\n" + option.Label + "\n" + option.Description)
	}
	return b.String()
}

func keepNoRecordTags(original, rewrite Text) *NotApplied {
	held := messageTags.Found(readerFields(original))
	for _, tag := range messageTags.Found(readerFields(rewrite)) {
		if !slices.ContainsFunc(held, func(own string) bool { return strings.EqualFold(own, tag) }) {
			return &NotApplied{KeepNoRecordTags, fmt.Sprintf("the rewrite holds %s, a tag of the record, which the text does not hold", strconv.Quote(tag+">"))}
		}
	}
	return nil
}

func keepNoRecordRun(record Record, answer string, rewrite Text) *NotApplied {
	n := recordRunWords + 1
	words := runWords(readerFields(rewrite))
	if len(words) < n {
		return nil
	}
	held := newRunIndex(n)
	for _, part := range record.parts() {
		held.add(runWords(part))
	}
	if len(held.at) == 0 {
		return nil
	}
	own := newRunIndex(n)
	own.add(runWords(readerFields(record.Text)))
	own.add(runWords(answer))
	first, last := -1, -1
	runHashes(words, n, func(i int, h uint64) {
		run := words[i : i+n]
		pasted := held.holds(run, h) && !own.holds(run, h)
		switch {
		case pasted && first < 0:
			first, last = i, i
		case pasted && last == i-1:
			last = i
		}
	})
	if first < 0 {
		return nil
	}
	whose := "the text does not hold"
	if answer != "" {
		whose = "neither the text nor the writer's answer holds"
	}
	length := last - first + n
	return &NotApplied{KeepNoRecordRun, fmt.Sprintf("the rewrite holds %d words in a row of the record that %s, from %s",
		length, whose, strconv.Quote(strings.Join(words[first:first+runShownWords], " ")+" …"))}
}

const runShownWords = 12

func (r Record) parts() []string {
	parts := []string{r.IssueTitle, r.Project, r.Decisions}
	if d := r.Document; d != nil && !(d.Holds && r.Text.Kind == KindDocument) {
		parts = append(parts, d.Markdown)
	}
	for _, entry := range slices.Concat(r.Thread, r.WriterTexts) {
		parts = append(parts, entry.Text)
	}
	return parts
}

func runWords(text string) []string {
	words := strings.Fields(text)
	kept := words[:0]
	for _, word := range words {
		word = strings.TrimFunc(word, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
		if word != "" {
			kept = append(kept, strings.ToLower(word))
		}
	}
	return kept
}

type runIndex struct {
	n  int
	at map[uint64][]string
}

func newRunIndex(n int) *runIndex { return &runIndex{n: n, at: map[uint64][]string{}} }

func (x *runIndex) add(words []string) {
	runHashes(words, x.n, func(i int, h uint64) {
		if _, ok := x.at[h]; !ok {
			x.at[h] = words[i : i+x.n]
		}
	})
}

func (x *runIndex) holds(run []string, h uint64) bool {
	held, ok := x.at[h]
	return ok && slices.Equal(held, run)
}

const (
	fnvBasis = 14695981039346656037
	fnvPrime = 1099511628211
)

func runHashes(words []string, n int, each func(i int, h uint64)) {
	if len(words) < n {
		return
	}
	hashes := make([]uint64, len(words))
	for i, word := range words {
		h := uint64(fnvBasis)
		for j := range len(word) {
			h = (h ^ uint64(word[j])) * fnvPrime
		}
		hashes[i] = h
	}
	var h, top uint64 = 0, 1
	for i := range n {
		h = h*fnvPrime + hashes[i]
		if i > 0 {
			top *= fnvPrime
		}
	}
	each(0, h)
	for i := n; i < len(words); i++ {
		h = (h-hashes[i-n]*top)*fnvPrime + hashes[i]
		each(i-n+1, h)
	}
}

const fence = ":::"

func keepFenceLines(was, now string) *NotApplied {
	held := map[string]int{}
	for index, line := range lines(now) {
		if strings.HasPrefix(readLine(line, index == 0), fence) {
			held[line]++
		}
	}
	for index, line := range lines(was) {
		if !strings.HasPrefix(readLine(line, index == 0), fence) {
			continue
		}
		if held[line] == 0 {
			return &NotApplied{KeepFenceLines, "the rewrite drops or changes the line " + strconv.Quote(line)}
		}
		held[line]--
	}
	return nil
}

func readLine(line string, first bool) string {
	if first {
		line, _ = dispatchtext.WithoutLeadingMark(line)
	}
	return line
}

func keepOptions(original, rewrite Text) *NotApplied {
	was, now := original.Options, rewrite.Options
	if len(now) != len(was) {
		return &NotApplied{KeepOptionCount, fmt.Sprintf("the rewrite has %s, and the ask has %d", optionCount(len(now)), len(was))}
	}
	if !slices.EqualFunc(was, now, sameLabel) && sameLabels(was, now) {
		return &NotApplied{KeepOptionOrder, fmt.Sprintf("the rewrite puts the options in the order %s, and the ask has them in the order %s", labels(now), labels(was))}
	}
	for i := range was {
		if now[i].Label != was[i].Label {
			return &NotApplied{KeepOptionLabels, fmt.Sprintf("option %d has the label %s in the rewrite, and %s in the ask", i+1, strconv.Quote(now[i].Label), strconv.Quote(was[i].Label))}
		}
	}
	if rewrite.Multiple != original.Multiple {
		choice := map[bool]string{false: "single-choice", true: "multiple-choice"}
		return &NotApplied{KeepChoice, fmt.Sprintf("the rewrite makes the %s ask a %s ask", choice[original.Multiple], choice[rewrite.Multiple])}
	}
	return nil
}

func sameLabel(a, b model.AskOption) bool { return a.Label == b.Label }

func sameLabels(a, b []model.AskOption) bool {
	left, right := make([]string, len(a)), make([]string, len(b))
	for i := range a {
		left[i] = a[i].Label
	}
	for i := range b {
		right[i] = b[i].Label
	}
	slices.Sort(left)
	slices.Sort(right)
	return slices.Equal(left, right)
}

func labels(options []model.AskOption) string {
	quoted := make([]string, len(options))
	for i, option := range options {
		quoted[i] = strconv.Quote(option.Label)
	}
	return strings.Join(quoted, ", ")
}

func optionCount(n int) string {
	if n == 1 {
		return "1 option"
	}
	return fmt.Sprintf("%d options", n)
}

func keepLines(was, now string, first Keep) *NotApplied {
	if broken := keepFirstLine(was, now, first); broken != nil {
		return broken
	}
	held := lines(now)
	for index, line := range lines(was) {
		if strings.HasPrefix(readLine(line, index == 0), "Ref: ") && !slices.Contains(held, line) {
			return &NotApplied{KeepRefLine, "the rewrite drops or changes the line " + strconv.Quote(line)}
		}
	}
	for index, line := range lines(was) {
		if pictureLine.MatchString(readLine(line, index == 0)) && !slices.Contains(held, line) {
			return &NotApplied{KeepPictureLines, "the rewrite drops or changes the picture line " + strconv.Quote(line)}
		}
	}
	if link, dropped := droppedLink(was, now); dropped {
		return &NotApplied{KeepLinks, "the rewrite drops the link " + strconv.Quote(link)}
	}
	return nil
}

func keepOptionLinks(was, now []model.AskOption) *NotApplied {
	for i, option := range was {
		if link, dropped := droppedLink(option.Description, now[i].Description); dropped {
			return &NotApplied{KeepLinks, fmt.Sprintf("the rewrite drops the link %s of option %d's description", strconv.Quote(link), i+1)}
		}
	}
	return nil
}

func keepFirstLine(was, now string, rule Keep) *NotApplied {
	original := lines(was)
	if len(original) < 2 || len(strings.Fields(original[0])) > firstLineWords {
		return nil
	}
	if rewritten := lines(now); len(rewritten) == 0 || rewritten[0] != original[0] {
		return &NotApplied{rule, fmt.Sprintf("the rewrite changes the first line %s, which has %d words or fewer", strconv.Quote(original[0]), firstLineWords)}
	}
	return nil
}

func keepOptionLines(record Record, rewrite Text) *NotApplied {
	document := record.Document
	if document == nil || !document.Holds || document.BlockID == "" {
		return nil
	}
	err := document.admit()
	if err == nil {
		err = docs.LostOptionWords(document.Markdown, document.BlockID, rewrite.Options)
	}
	if err == nil {
		return nil
	}
	var refused *docs.ErrAskBlockUnrepresentable
	if errors.As(err, &refused) && refused.Field == "options" {
		return &NotApplied{KeepOptionLines, refused.Reason}
	}
	return &NotApplied{KeepOptionLines, "the decision block cannot be read in its document: " + err.Error()}
}

func lines(text string) []string {
	text = strings.TrimSuffix(text, "\n")
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

var recordTags = []string{
	"text", "question", "options", "title", "spec", "thread", "entry", "issue", "project", "document",
	"decisions", "writer_texts", "reader_words", "reader_instructions", "question_to_writer", "writer_answer", "words",
}

var (
	pictureLine = regexp.MustCompile(`^\s*(?:!\[[^\]]*\]\([^)]*\)\s*)+$`)
	linkTarget  = regexp.MustCompile(`\]\(\s*<?([^)\s>]+)`)
	bareLink    = regexp.MustCompile(`(?:https?|dispatch)://[^\s<>()\[\]"'` + "`" + `]+`)
)

const sentenceEnds = ".,;:!?"

func links(text string) []string {
	var found []string
	add := func(link string) {
		if link != "" && !slices.Contains(found, link) {
			found = append(found, link)
		}
	}
	for _, match := range linkTarget.FindAllStringSubmatch(text, -1) {
		add(strings.TrimRight(match[1], sentenceEnds))
	}
	for _, match := range bareLink.FindAllString(text, -1) {
		add(strings.TrimRight(match, sentenceEnds+"*"))
	}
	return found
}

func droppedLink(was, now string) (link string, dropped bool) {
	for _, held := range links(was) {
		if !holdsWholeAddress(now, held) {
			return held, true
		}
	}
	return "", false
}

func holdsWholeAddress(text, address string) bool {
	for {
		_, rest, found := strings.Cut(text, address)
		if !found {
			return false
		}
		if !addressGoesOn(rest) {
			return true
		}
		text = rest
	}
}

func addressGoesOn(rest string) bool {
	next, _ := utf8.DecodeRuneInString(strings.TrimLeft(rest, sentenceEnds+"_~*/"))
	return unicode.IsLetter(next) || unicode.IsDigit(next) || strings.ContainsRune("-#&=%+@", next)
}
