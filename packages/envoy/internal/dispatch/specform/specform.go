package specform

import (
	"context"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/specform/ste"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type Kind string

const (
	KindStatement      Kind = "statement"
	KindClaim          Kind = "claim"
	KindProcedure      Kind = "procedure"
	KindFailingExample Kind = "failing_example"
	KindName           Kind = "name"
	KindPurpose        Kind = "purpose"
	KindDefinition     Kind = "definition"
	KindTerm           Kind = "term"
	KindLine           Kind = "line"
	KindHeading        Kind = "heading"
	KindTermLine       Kind = "term_line"
	KindDocument       Kind = "document"
)

var kinds = []Kind{KindStatement, KindClaim, KindProcedure, KindFailingExample, KindName, KindPurpose, KindDefinition}

type Rule string

type Text struct {
	Node  string
	Kind  Kind
	Body  string
	Where string
	Held  Held
	Notes []*Footnote
}

type Footnote struct {
	Label string
	Body  string
	Held  Held
	Notes []*Footnote
	words bool
}

type Held struct {
	Addresses, Titles []string
	Shown             string
}

func (held Held) with(more Held) Held {
	held.Addresses = append(held.Addresses, more.Addresses...)
	held.Titles = append(held.Titles, more.Titles...)
	return held
}

func (held Held) withAddress(address string) Held {
	if address != "" {
		held.Addresses = append(held.Addresses, address)
	}
	return held
}

func (held Held) withTitle(title string) Held {
	if title != "" {
		held.Titles = append(held.Titles, title)
	}
	return held
}

func (held Held) unique() Held {
	held.Addresses, held.Titles = firstOfEach(held.Addresses), firstOfEach(held.Titles)
	return held
}

func firstOfEach(values []string) []string {
	var kept []string
	seen := make(map[string]bool, len(values))
	for _, value := range values {
		if !seen[value] {
			seen[value] = true
			kept = append(kept, value)
		}
	}
	return kept
}

type Term struct {
	Name, Definition, Where  string
	NameHeld, DefinitionHeld Held
	DefinitionNotes          []*Footnote
	Issue                    string `json:"-"`
	Source                   string `json:"-"`
}

type Context struct {
	IsProjectKey func(key string) bool
	PersonNames  []string
	SystemNames  []string
	Origins      text.Origins
	Pages        []string
}

type Input struct {
	Texts    []Text
	Proposed []Term
	List     []Term
	Defined  []Term
}

// Finding is one break of a rule. Issue is the issue of another document that the finding names, and
// Source is the id of another document whose definition Detail quotes.
type Finding struct {
	Node    string `json:"node"`
	Kind    Kind   `json:"kind"`
	Where   string `json:"where"`
	Rule    Rule   `json:"rule"`
	Detail  string `json:"detail"`
	Excerpt string `json:"excerpt"`
	Issue   string `json:"-"`
	Source  string `json:"-"`
}

const excerptRunes = 160

func Check(ctx context.Context, c Context, in Input) ([]Finding, error) {
	texts := make([]Text, 0, len(in.Texts)+2*len(in.Proposed))
	for _, text := range in.Texts {
		if text.Kind != KindTermLine {
			texts = append(texts, text)
		}
	}
	for _, term := range in.Proposed {
		name, definition := termTexts(term)
		texts = append(texts, name, definition)
	}
	people := peopleNames(c, in)
	notes := newFootnoteJudge(c, people, texts)
	terms := indexTerms(in)
	var findings []Finding
	keep := func(text Text, found []broken) {
		for _, broken := range found {
			findings = append(findings, Finding{
				Node: text.Node, Kind: text.Kind, Where: text.Where,
				Rule: broken.rule, Detail: broken.detail, Excerpt: excerpt(text.Body), Issue: broken.issue, Source: broken.source,
			})
		}
	}
	for _, text := range in.Texts {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if text.Kind == KindTermLine {
			keep(text, terms.lineBreaks(text))
			continue
		}
		keep(text, breaks(c, people, text, notes))
	}
	for at, term := range in.Proposed {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		name, definition := termTexts(term)
		keep(name, breaks(c, people, name, notes))
		keep(definition, append(terms.breaks(at, term, notes.sentences(definition.Notes)), breaks(c, people, definition, notes)...))
	}
	return findings, nil
}

func termTexts(term Term) (name, definition Text) {
	return Text{Node: term.Name, Kind: KindTerm, Body: term.Name, Where: term.Where, Held: term.NameHeld},
		Text{Node: term.Name, Kind: KindDefinition, Body: term.Definition, Where: term.Where, Held: term.DefinitionHeld, Notes: term.DefinitionNotes}
}

func oneLine(body string) string {
	return joinedLines(body, func(line string) string { return line })
}

func proseLine(body string) string {
	return joinedLines(body, ste.NoFences)
}

func joinedLines(body string, write func(string) string) string {
	var lines []string
	for line := range strings.SplitSeq(body, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, write(line))
		}
	}
	return strings.Join(lines, " ")
}

func excerpt(body string) string {
	count := 0
	for index := range body {
		if count == excerptRunes {
			return body[:index]
		}
		count++
	}
	return body
}
