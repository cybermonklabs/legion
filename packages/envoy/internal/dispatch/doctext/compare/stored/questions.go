package stored

import (
	"context"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/compare"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// QuestionForms is in how many texts the two copies find different questions. Limit says which texts
// it does not look at.
type QuestionForms struct {
	Versions  QuestionCount `json:"versions"`
	Comments  QuestionCount `json:"comments"`
	Questions QuestionCount `json:"questions"`
	Limit     string        `json:"limit"`
}

// QuestionCount is what was found in one table. Rows were searched, and both copies were asked about Read
// texts of them. In Different of these the copies found other questions. Forms says how those texts are
// written, and a text with two of the forms counts in both.
type QuestionCount struct {
	Rows      int            `json:"rows"`
	Read      int            `json:"read"`
	Different int            `json:"different"`
	Forms     map[string]int `json:"forms"`
	compare.Unanswered
}

const (
	unquotedForm = "an attribute in single quotes or in none"
	openingForm  = "another opening line that the server's Go code does not take"
	returnForm   = "a lone carriage return"
	unknownForm  = "none of these forms"
)

const questionLimit = "Each comment and each question that holds :::ask was given to both copies. " +
	"Of the versions, only those of a document were given to them of which some version opens a question with " +
	unquotedForm + ", with " + openingForm + ", or beside " + returnForm + ". " +
	"A difference from another cause counts here only where it is in such a document. " +
	"The part documents compares the latest and the approved versions whatever their form."

var (
	askOpening    = regexp.MustCompile(`^\x{FEFF}?[ \t>]*(?:(?:[-+*]|[0-9]{1,9}[.)]|\[\^[^\]]+\]:)[ \t>]*)*(?:\[[ xX]\][ \t]+)?(:{3,}ask(?:[ \t]*|[{\[].*))$`)
	quotedValue   = regexp.MustCompile(`"[^"]*"`)
	unquotedValue = regexp.MustCompile(`\{[^}]*[A-Za-z0-9_.:-]\s*=\s*[^\s"}]`)
)

type openings struct{ asks, unquoted, refused, loneReturn bool }

func openingsIn(markdown string) openings {
	found := openings{loneReturn: strings.Contains(strings.ReplaceAll(markdown, "\r\n", ""), "\r")}
	for line := range strings.FieldsFuncSeq(markdown, func(character rune) bool { return character == '\n' || character == '\r' }) {
		if !strings.Contains(line, ":::ask") {
			continue
		}
		opening := askOpening.FindStringSubmatch(line)
		if opening == nil {
			continue
		}
		found.asks = true
		_, attributes, taken := text.ParseDirectiveOpen(opening[1], nil)
		if id, _ := attributes[text.BlockIDAttr].(string); taken && id != "" {
			continue
		}
		if unquotedValue.MatchString(quotedValue.ReplaceAllString(opening[1], `""`)) {
			found.unquoted = true
		} else {
			found.refused = true
		}
	}
	return found
}

func (o openings) with(other openings) openings {
	return openings{o.asks || other.asks, o.unquoted || other.unquoted, o.refused || other.refused, o.loneReturn || other.loneReturn}
}

func (o openings) mayDiffer() bool { return o.unquoted || o.refused || o.asks && o.loneReturn }

func (o openings) forms() []string {
	var names []string
	for _, form := range []struct {
		holds bool
		name  string
	}{{o.unquoted, unquotedForm}, {o.refused, openingForm}, {o.asks && o.loneReturn, returnForm}, {!o.mayDiffer(), unknownForm}} {
		if form.holds {
			names = append(names, form.name)
		}
	}
	return names
}

func newQuestionForms() *QuestionForms {
	empty := func() QuestionCount { return QuestionCount{Forms: map[string]int{}} }
	return &QuestionForms{Versions: empty(), Comments: empty(), Questions: empty(), Limit: questionLimit}
}

func (q *QuestionForms) passed() bool {
	return !slices.ContainsFunc([]QuestionCount{q.Versions, q.Comments, q.Questions}, func(count QuestionCount) bool {
		return count.Different > 0 || count.WithoutAnswer > 0
	})
}

func (q *QuestionForms) pastLimit() int {
	return q.Versions.PastLimit + q.Comments.PastLimit + q.Questions.PastLimit
}

func (r *reading) askWhereAsked(ctx context.Context, markdown string, count *QuestionCount) {
	if strings.Contains(markdown, ":::ask") {
		r.askBoth(ctx, markdown, count)
	}
}

func (r *reading) askBoth(ctx context.Context, markdown string, count *QuestionCount) {
	count.Read++
	piece := []doctext.Piece{{Markdown: markdown, Source: doctext.Stored, Place: doctext.Whole}}
	server, err := r.Documents.Pmdoc.Places(ctx, piece)
	if err != nil {
		count.Unanswered.Add(err)
		return
	}
	editor, err := r.Documents.Editor.Places(ctx, piece)
	if err != nil {
		count.Unanswered.Add(err)
		return
	}
	if slices.Equal(server[0].Questions, editor[0].Questions) {
		return
	}
	count.Different++
	for _, form := range openingsIn(markdown).forms() {
		count.Forms[form]++
	}
}
