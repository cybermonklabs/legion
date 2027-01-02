package compare

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// Report counts what the comparison of many texts found. It holds kinds, counts, times and sizes, and
// no word of a text, so that it can be read by who may not read the texts.
type Report struct {
	Texts            int             `json:"texts"`
	SameAsAnother    int             `json:"sameAsAnother"`
	Written          int             `json:"written"`
	Spellings        map[string]int  `json:"spellings"`
	CodeForms        map[string]int  `json:"codeForms"`
	PlaceForms       map[string]int  `json:"placeForms"`
	Faults           map[string]int  `json:"faults"`
	RefusedByBoth    map[string]int  `json:"refusedByBoth"`
	BrokenOtherwise  int             `json:"brokenBlocksReadOtherwise"`
	EmojiBesideMarks FormCount       `json:"emojiBesideMarks"`
	SlowestWrites    []BlockWrite    `json:"slowestWrites"`
	LargeParagraphs  LargeParagraphs `json:"largeParagraphs"`
	Unanswered

	documents Documents
	clock     clock.Clock
	seen      map[[sha256.Size]byte]bool
}

// Unanswered is how many calls gave no answer. PastLimit is those in which a text passed the limits of
// time and memory of the editor's code, and WithoutAnswer all others.
type Unanswered struct {
	WithoutAnswer int `json:"withoutAnswer"`
	PastLimit     int `json:"pastLimit"`
}

// Add counts one call that ended in err.
func (u *Unanswered) Add(err error) {
	if errors.Is(err, doctext.ErrLimit) {
		u.PastLimit++
		return
	}
	u.WithoutAnswer++
}

// FormCount is how many texts hold a form, and how many of these the copies write or read otherwise.
type FormCount struct {
	Texts     int `json:"texts"`
	Different int `json:"different"`
}

// BlockWrite is how long the editor's copy took to write one block, and the bytes that it wrote.
type BlockWrite struct {
	Milliseconds float64 `json:"milliseconds"`
	Bytes        int     `json:"bytes"`
}

const slowestWrites = 10

// NewReport is an empty report of what documents finds.
func NewReport(documents Documents, clock clock.Clock) *Report {
	return &Report{
		Spellings: map[string]int{}, CodeForms: map[string]int{}, PlaceForms: map[string]int{}, Faults: map[string]int{}, RefusedByBoth: map[string]int{}, LargeParagraphs: newLargeParagraphs(),
		documents: documents, clock: clock, seen: map[[sha256.Size]byte]bool{},
	}
}

// Passed says that the report is over some text, that each call had an answer and that no text had a
// fault.
func (r *Report) Passed() bool {
	return r.Texts > 0 && r.Unanswered == (Unanswered{}) && len(r.Faults) == 0
}

// Add compares markdown, unless the report has the same text already.
func (r *Report) Add(ctx context.Context, markdown string) {
	sum := sha256.Sum256([]byte(markdown))
	if r.seen[sum] {
		r.SameAsAnother++
		return
	}
	r.seen[sum] = true
	r.Texts++
	found, err := r.documents.Compare(ctx, markdown)
	if err != nil {
		r.Unanswered.Add(err)
		return
	}
	if found.Written {
		r.Written++
	}
	if found.Broken {
		r.BrokenOtherwise++
	}
	countEach(r.Spellings, found.Spellings)
	countEach(r.CodeForms, found.CodeForms)
	countEach(r.PlaceForms, found.PlaceForms)
	for _, fault := range found.Faults {
		r.Faults[string(fault.Kind)]++
	}
	for source, kind := range found.Refused {
		r.RefusedByBoth[sourceNames[source]+": "+kind]++
	}
	if slices.ContainsFunc(found.Blocks, EmojiBesideAMark) {
		r.EmojiBesideMarks.Texts++
		if len(found.Faults)+len(found.Spellings) > 0 {
			r.EmojiBesideMarks.Different++
		}
	}
	if found.Written {
		r.timeLongestParagraph(ctx, found.Blocks)
	}
}

func countEach(counts map[string]int, names []string) {
	for _, name := range names {
		counts[name]++
	}
}

// CountLargeParagraphs adds the large paragraphs of markdown, the stored text of one document.
func (r *Report) CountLargeParagraphs(ctx context.Context, markdown string) {
	if err := r.LargeParagraphs.add(ctx, r.documents.Editor, markdown); err != nil {
		r.Unanswered.Add(err)
	}
}

var sourceNames = map[doctext.Source]string{doctext.Sent: "sent", doctext.Stored: "stored"}

func (r *Report) timeLongestParagraph(ctx context.Context, blocks []*pmdoc.Node) {
	paragraph, _ := longestParagraph(blocks)
	if paragraph == nil {
		return
	}
	began := r.clock.Now()
	written, err := r.documents.Editor.Write(ctx, []doctext.Run{{Blocks: []*pmdoc.Node{paragraph}, Place: doctext.Inside}})
	took := r.clock.Now().Sub(began)
	if err != nil {
		r.Unanswered.Add(err)
		return
	}
	r.SlowestWrites = append(r.SlowestWrites, BlockWrite{Milliseconds: float64(took) / float64(time.Millisecond), Bytes: len(written[0].Markdown)})
	slices.SortStableFunc(r.SlowestWrites, func(a, b BlockWrite) int { return cmp.Compare(b.Milliseconds, a.Milliseconds) })
	r.SlowestWrites = r.SlowestWrites[:min(len(r.SlowestWrites), slowestWrites)]
}

func longestParagraph(blocks []*pmdoc.Node) (longest *pmdoc.Node, length int) {
	for _, block := range blocks {
		found, size := block, len(pmdoc.TextContent(block))
		if block.Type != "paragraph" {
			found, size = longestParagraph(block.Children)
		}
		if found != nil && size > length {
			longest, length = found, size
		}
	}
	return longest, length
}

// EmojiBesideAMark says whether block holds bold, italic or struck text with a character of two UTF-16
// units right inside or right outside an end of it.
func EmojiBesideAMark(block *pmdoc.Node) bool {
	last, marks := rune(0), [3]bool{}
	for _, child := range block.Children {
		if EmojiBesideAMark(child) {
			return true
		}
		first, next := rune(0), rune(0)
		if child.Text != "" {
			first, _ = utf8.DecodeRuneInString(child.Text)
			next, _ = utf8.DecodeLastRuneInString(child.Text)
		}
		if own := flankingMarks(child); own != marks {
			if last > maxOneUnit || first > maxOneUnit {
				return true
			}
			marks = own
		}
		last = next
	}
	return marks != [3]bool{} && last > maxOneUnit
}

const maxOneUnit = 0xffff

func flankingMarks(node *pmdoc.Node) (marks [3]bool) {
	for _, mark := range node.Marks {
		if index := slices.Index([]string{"strong", "emphasis", "strike_through"}, mark.Type); index >= 0 {
			marks[index] = true
		}
	}
	return marks
}
