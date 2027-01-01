package docstest

import (
	"math/rand/v2"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// A text of RewrittenParagraphs paragraphs of RewrittenWords words, rewritten TextRewrites times with a
// compaction after each, leaves a stored history of at most RewrittenHistoryMaxBytes.
const (
	TextRewrites             = 50
	RewrittenHistoryMaxBytes = 2_000_000
	RewrittenParagraphs      = 330
	RewrittenWords           = 72
)

// RewrittenText is a text of random words, which are the same in each run.
type RewrittenText struct {
	Paragraphs [][]string
	random     *rand.Rand
}

func NewRewrittenText(paragraphs, words int) *RewrittenText {
	text := &RewrittenText{random: rand.New(rand.NewPCG(7364, 3))}
	for range paragraphs {
		text.Paragraphs = append(text.Paragraphs, text.words(words))
	}
	return text
}

func (r *RewrittenText) Markdown() string {
	lines := make([]string, len(r.Paragraphs))
	for index, words := range r.Paragraphs {
		lines[index] = "Part " + strings.Join(words, " ") + "."
	}
	return strings.Join(lines, "\n\n") + "\n"
}

// RewriteWords writes three fifths of each paragraph anew, and answers the edits that do the same to
// the stored text.
func (r *RewrittenText) RewriteWords() []model.EditOp {
	ops := make([]model.EditOp, len(r.Paragraphs))
	for index, words := range r.Paragraphs {
		length := len(words) * 3 / 5
		from := r.random.IntN(len(words) - length + 1)
		ops[index] = r.replace(words[from : from+length])
	}
	return ops
}

// RewriteParagraphs writes about three of five paragraphs anew, and answers the edits that do the same
// to the stored text.
func (r *RewrittenText) RewriteParagraphs() []model.EditOp {
	var ops []model.EditOp
	for _, words := range r.Paragraphs {
		if r.random.IntN(5) < 3 {
			ops = append(ops, r.replace(words))
		}
	}
	return ops
}

func (r *RewrittenText) replace(words []string) model.EditOp {
	find := strings.Join(words, " ")
	copy(words, r.words(len(words)))
	return model.EditOp{Op: "replace", Find: find, With: strings.Join(words, " ")}
}

func (r *RewrittenText) words(count int) []string {
	words := make([]string, count)
	for index := range words {
		words[index] = r.word()
	}
	return words
}

func (r *RewrittenText) word() string {
	letters := make([]byte, 3+r.random.IntN(7))
	for index := range letters {
		letters[index] = byte('a' + r.random.IntN(26))
	}
	word := string(letters)
	switch r.random.IntN(24) {
	case 0, 1, 2:
		return "`" + word + "`"
	case 3:
		return "[" + word + "](https://example.test/" + word + ")"
	case 4:
		return "**" + word + "**"
	default:
		return word
	}
}
