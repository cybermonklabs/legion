package heavybodies

import (
	"fmt"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

const BlockCap = contracts.DispatchBlockUnits

const MaxNesting = 100

type Shape struct {
	ID      string
	Name    string
	Body    func(size int) string
	Grown   int
	Refusal string
}

func (s Shape) Grow() string { return s.Body(s.Grown) }

func nestedItems(depth int) string {
	var body strings.Builder
	for level := range depth {
		body.WriteString(strings.Repeat("  ", level))
		body.WriteString("- a\n")
	}
	return body.String()
}

func nestedRefusal(line int) string {
	return fmt.Sprintf("line %d opens a block inside %d blocks", line, MaxNesting)
}

func Shapes() []Shape {
	nest49, nest100 := nestedItems(49), nestedItems(100)
	markers49 := strings.Repeat("- ", 49) + "x\n"
	const typedFence = ":::callout["
	const footnotePair = len("[^a0000] ") + len("[^a0000]: x\n")
	const bangDefinition = "\n\n[^a]: d\n"
	return []Shape{
		{
			ID:    "plain-list",
			Name:  "a plain list of 8,000 items",
			Body:  func(size int) string { return strings.Repeat("- x\n", size/4) },
			Grown: BlockCap,
		},
		{
			ID:    "lazy-quote",
			Name:  "a quote then lines carrying no marker",
			Body:  func(size int) string { return "> x\n" + strings.Repeat("x\n", size/2) },
			Grown: BlockCap - len("> x\n"),
		},
		{
			ID:    "lazy-list-item",
			Name:  "a list item then lines carrying no marker",
			Body:  func(size int) string { return "- x\n" + strings.Repeat("x\n", size/2) },
			Grown: BlockCap - len("- x\n"),
		},
		{
			ID:   "bracket-run",
			Name: "a run of 15,000 brackets and as many closers",
			Body: func(size int) string {
				return strings.Repeat("[", size/2) + strings.Repeat("]", size-size/2)
			},
			Grown: 30_000,
		},
		{
			ID:    "nested-49-items-then-blank-lines",
			Name:  "49 items nested by indentation then blank lines",
			Body:  func(size int) string { return nest49 + strings.Repeat("\n", size) },
			Grown: BlockCap - len(nest49),
		},
		{
			ID:    "markers-49-then-blank-lines",
			Name:  "49 list markers on one line then blank lines",
			Body:  func(size int) string { return markers49 + strings.Repeat("\n", size) },
			Grown: BlockCap - len(markers49),
		},
		{
			ID:      "nested-100-items-then-blank-lines",
			Name:    "100 items nested by indentation then blank lines",
			Body:    func(size int) string { return nest100 + strings.Repeat("\n", size) },
			Grown:   BlockCap - len(nest100),
			Refusal: nestedRefusal(51),
		},
		{
			ID:      "marker-chain",
			Name:    "a chain of 15,999 list markers on one line",
			Body:    func(size int) string { return strings.Repeat("- ", size/2) + "x" },
			Grown:   BlockCap - len("x"),
			Refusal: nestedRefusal(1),
		},
		{
			ID:   "callout-bracket-run",
			Name: "a typed fence whose label opens a run of brackets",
			Body: func(size int) string {
				openers := (size + len(typedFence)) / 2
				return typedFence + strings.Repeat("[", openers) + strings.Repeat("]", size-openers)
			},
			Grown:   30_000 - len(typedFence),
			Refusal: "typed block directives use :::name{...}",
		},
		{
			ID:   "footnote-references-then-definitions",
			Name: "1,523 footnote references, equal, equal up to case and equal to none in turn, and 1,523 definitions",
			Body: func(size int) string {
				var references, definitions strings.Builder
				for pair := range size / footnotePair {
					fmt.Fprintf(&references, "[^%c%04d] ", "aAq"[pair%3], pair)
					fmt.Fprintf(&definitions, "[^a%04d]: x\n", pair)
				}
				return references.String() + "\n\n" + definitions.String()
			},
			Grown: BlockCap - len("\n\n"),
		},
		{
			ID:   "bangs-before-carets",
			Name: "10,663 bangs each before a letter and a caret, beside a footnote definition",
			Body: func(size int) string {
				return strings.Repeat("!x^", (size-len(bangDefinition))/3) + bangDefinition
			},
			Grown: BlockCap,
		},
	}
}

type NestedDirective struct {
	ID       string
	Name     string
	Markdown string
	Body     func(openers int) string

	Openers int
}

func NestedDirectives() []NestedDirective {
	directives := []NestedDirective{
		{
			ID:      "directive-openers-then-long-line",
			Name:    "2,000 unclosed openers then a long line",
			Openers: 2000,
			Body: func(openers int) string {
				return strings.Repeat(":::a\n", openers) + strings.Repeat("x", openers*21/2)
			},
		},
		{
			ID:      "directive-openers-then-closers",
			Name:    "1,000 openers then 1,000 closing lines",
			Openers: 1000,
			Body: func(openers int) string {
				return strings.Repeat(":::a\n", openers) + strings.Repeat(":::\n", openers)
			},
		},
	}
	for i := range directives {
		directives[i].Markdown = directives[i].Body(directives[i].Openers)
	}
	return directives
}
