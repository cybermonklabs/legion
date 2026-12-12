package pmdoc

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// This file holds the first-line population: every value of the tester's boundary population
// (testdata/html-first-line-population-values.json, which the browser test's update mode alone
// adds evidence to) at the start of the textblock of each of eight containers before each of ten
// followers, 101,280 rows, written by Go's Render, the live editor and the headless engine. A row
// is in R1 for a writer where either reader opens a block of HTML on the line that writer writes,
// the node unshielded: the writer's writing of the row's probe with the probe's text replaced by
// the value, read with Go's goldmark block parse (htmlBlockLines) and with the engine's syntax
// tree (htmlBlockStartLines in packages/proof-editor/tests/html-first-line-grid.ts), never with a
// writer's rule. Each writing of a row in R1 must read back in both readers as the row's tree but
// for its node, which a value of an accepted class reads back as text of its characters.
//
// Two goldens hold the rows, each its own reader's verdicts: testdata/html-first-line-population.json,
// which TestEachWriterKeepsTheFirstLinePopulationAsBothReadersReadIt writes with -update, and
// testdata/html-first-line-population-browser.json, which the update mode of
// packages/proof-editor/tests/html-first-line-population.test.ts writes. After any change to a
// writer, a reader or the values, regenerate them in these three steps, in this order, after the
// grid's four (html_first_line_grid_test.go), and commit the three files together:
//
//  1. testdata/html-first-line-population.json, which fails while the browser golden was written
//     from other inputs or other Go probe writings:
//
//	go test ./internal/dispatch/pmdoc/ -run '^TestEachWriterKeepsTheFirstLinePopulationAsBothReadersReadIt$' -update
//
//  2. testdata/html-first-line-population-browser.json, and the readers' evidence on each candidate
//     of the values file and the class it validates there, which fails while the Go golden holds
//     no verdict of Go's reader on the browser writers' lines of these writings: from
//     packages/proof-editor,
//
//	HTML_FIRST_LINE_POPULATION_UPDATE=1 bun test --timeout 47000 tests/html-first-line-population.test.ts
//
//  3. testdata/html-first-line-population.json again, which now writes Go's verdicts on the
//     browser writers' lines (opensInGo's live and headless) into it: step 1's command.

var (
	htmlFirstLinePopulationValuesPath  = filepath.Join("testdata", "html-first-line-population-values.json")
	htmlFirstLinePopulationPath        = filepath.Join("testdata", "html-first-line-population.json")
	htmlFirstLinePopulationBrowserPath = filepath.Join("testdata", "html-first-line-population-browser.json")
)

// htmlFirstLinePopulationSize is the tester's 1,248 values and the 18 values of its targets that
// are not among them.
const htmlFirstLinePopulationSize = 1266

const htmlFirstLinePopulationChunk = 20

var htmlFirstLinePopulationContainers = []struct{ name, markdown string }{
	{"at the top level before a paragraph", "PHX\n\nAfter\n"},
	{"in a later bullet item before its sublist and a sibling", "- Alpha\n- PHX\n  - Bravo\n- Charlie\n"},
	{"in a quote before a paragraph after the quote", "> PHX\n\nAfter\n"},
	{"in a later ordered item before its sublist and a sibling", "1. A\n2. PHX\n   1. B\n3. C\n"},
	{"in a heading of level 1 before a paragraph", "PHX\\\nnext\n===\n\nAfter\n"},
	{"in a heading of level 2 in a bullet item before a sibling", "- PHX\\\n  next\n  ---\n- Charlie\n"},
	{"in a loose bullet item's second paragraph before its sublist", "- Alpha\n\n  PHX\n\n  - Bravo\n- Charlie\n"},
	{"in a footnote definition", "x[^1]\n\n[^1]: PHX\n"},
}

// The compact witness loop's rows: each witness of the values file in a paragraph a paragraph
// follows and in an item a sublist follows, alone and before an html node, before which the live
// editor's writing of a value's trailing space or tab differs from its writing before text.
var (
	htmlFirstLinePopulationWitnessContainers = []string{"at the top level before a paragraph", "in a later bullet item before its sublist and a sibling"}
	htmlFirstLinePopulationWitnessFollowers  = []string{"alone", "before the html node <i>"}
)

// htmlFirstLinePopulationValue is a value of the values file, as far as this file reads it. family
// names the value's family in a failure's count, pending marks a family whose class waits on a
// decision, and witness a value of the compact witness loop. class is the class the value's rows
// in R1 read back by: a fixed list's, or its candidate's where both readers' evidence on the
// candidate establishes the class's shape, as the browser test's update mode judges it
// (validatesCandidate in packages/proof-editor/tests/html-first-line-population.ts), which reads
// Go's evidence (htmlFirstLinePopulationReadingOf) from this file's golden.
type htmlFirstLinePopulationValue struct {
	HTML      string             `json:"html"`
	Family    string             `json:"family"`
	Pending   bool               `json:"pending"`
	Witness   bool               `json:"witness"`
	Candidate htmlFirstLineClass `json:"candidate"`
	Class     htmlFirstLineClass `json:"class"`
}

func (v htmlFirstLinePopulationValue) family() string {
	if v.Pending {
		return v.Family + " (pending)"
	}
	return v.Family
}

// htmlFirstLinePopulationReading is a reader's evidence on a value's shape: its reading of `[]()`
// and the value, the paragraph's inline nodes, the blocks where it is not one paragraph, or its
// refusal. Whether a block of HTML opens is no part of it: each row's whole written line decides
// that, in its container.
type htmlFirstLinePopulationReading struct {
	Inline  []htmlFirstLinePopulationInline `json:"inline,omitempty"`
	Blocks  []string                        `json:"blocks,omitempty"`
	Refused string                          `json:"refused,omitempty"`
}

type htmlFirstLinePopulationInline struct {
	HTML string `json:"html,omitempty"`
	Text string `json:"text,omitempty"`
	Node string `json:"node,omitempty"`
}

func htmlFirstLinePopulationReadingOf(value string) htmlFirstLinePopulationReading {
	var reading htmlFirstLinePopulationReading
	tree, err := Parse("[]()" + value)
	if err != nil {
		reading.Refused = err.Error()
		return reading
	}
	if len(tree.Children) != 1 || tree.Children[0].Type != "paragraph" {
		for _, block := range tree.Children {
			reading.Blocks = append(reading.Blocks, block.Type)
		}
		return reading
	}
	for _, node := range tree.Children[0].Children {
		switch node.Type {
		case "html":
			html, _ := attrsOf[HTMLAttrs](node.Attrs.Core).Value.Get()
			reading.Inline = append(reading.Inline, htmlFirstLinePopulationInline{HTML: html})
		case "text":
			reading.Inline = append(reading.Inline, htmlFirstLinePopulationInline{Text: node.Text})
		default:
			reading.Inline = append(reading.Inline, htmlFirstLinePopulationInline{Node: node.Type})
		}
	}
	return reading
}

// readHTMLFirstLinePopulationValues reads the values file, and fails where it does not hold the
// tester's whole population, each value once, on one line and with no NUL, or gives a value a class
// its rows cannot read back by or a candidate no reader can establish, or gives either to a value
// whose family's class waits on a decision.
func readHTMLFirstLinePopulationValues(t testing.TB) []htmlFirstLinePopulationValue {
	t.Helper()
	raw, err := os.ReadFile(htmlFirstLinePopulationValuesPath)
	if err != nil {
		t.Fatalf("read %s: %v", htmlFirstLinePopulationValuesPath, err)
	}
	var file struct {
		Values []htmlFirstLinePopulationValue `json:"values"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("decode %s: %v", htmlFirstLinePopulationValuesPath, err)
	}
	if len(file.Values) != htmlFirstLinePopulationSize {
		t.Fatalf("%s holds %d values, want the tester's %d", htmlFirstLinePopulationValuesPath, len(file.Values), htmlFirstLinePopulationSize)
	}
	classes := []htmlFirstLineClass{keptHTML, compositeHTML, unclosedHTML, markSpanHTML}
	candidates := []htmlFirstLineClass{keptHTML, compositeHTML, unclosedHTML}
	seen := make(map[string]bool, len(file.Values))
	for _, value := range file.Values {
		switch {
		case seen[value.HTML]:
			t.Fatalf("%s holds %q twice", htmlFirstLinePopulationValuesPath, value.HTML)
		case value.HTML == "" || strings.ContainsAny(value.HTML, "\x00\r\n"):
			t.Fatalf("%s holds %q, which is empty or holds a NUL or a line ending", htmlFirstLinePopulationValuesPath, value.HTML)
		case !slices.Contains(classes, value.Class):
			t.Fatalf("%s gives %q the class %q, which is none of the accepted ones", htmlFirstLinePopulationValuesPath, value.HTML, value.Class)
		case !slices.Contains(candidates, value.Candidate):
			t.Fatalf("%s gives %q the candidate %q, whose shape no reader can establish", htmlFirstLinePopulationValuesPath, value.HTML, value.Candidate)
		case value.Pending && (value.Class != keptHTML || value.Candidate != keptHTML):
			t.Fatalf("%s gives %q, whose family %q waits on a decision, the class %q and the candidate %q", htmlFirstLinePopulationValuesPath, value.HTML, value.Family, value.Class, value.Candidate)
		}
		seen[value.HTML] = true
	}
	return file.Values
}

type firstLinePopulation struct {
	grid   *firstLineGrid
	values []htmlFirstLinePopulationValue
}

func htmlFirstLinePopulation(t testing.TB) *firstLinePopulation {
	t.Helper()
	values := readHTMLFirstLinePopulationValues(t)
	g := &firstLineGrid{}
	for _, value := range values {
		g.values = append(g.values, firstLineValue{html: value.HTML, class: value.Class, every: true})
	}
	for _, container := range htmlFirstLinePopulationContainers {
		place := htmlFirstLineContainerOf(t, container.name, container.markdown)
		if place.taskBox {
			t.Fatalf("%s: a task item's box stands before its textblock, whose line no rule judges", container.name)
		}
		g.containers = append(g.containers, place)
	}
	g.followers = htmlFirstLinePopulationFollowers(t)
	g.readFollowers()
	return &firstLinePopulation{grid: g, values: values}
}

// htmlFirstLinePopulationFollowers are the tester's ten followers, each mark as Go's reader gives
// it: nothing; the text ` t`; the text `t`; `b` under strong; the html node `<i>`; Markdown's
// punctuation as text; a hard break and `z`; `c` under inline code; `l` under a link; the text `>`.
// None is a soft break or a line feed in text, so no row reads back otherwise than its tree but by
// its node's class.
func htmlFirstLinePopulationFollowers(t testing.TB) []firstLineFollower {
	t.Helper()
	after := func(markdown string) []*Node {
		tree, err := Parse(htmlFirstLineProbeText + markdown + "\n")
		if err != nil || len(tree.Children) != 1 || tree.Children[0].Type != "paragraph" {
			t.Fatalf("%q does not read as one paragraph (%v)", htmlFirstLineProbeText+markdown, err)
		}
		nodes := tree.Children[0].Children
		if len(nodes) < 2 || nodes[0].Type != "text" || nodes[0].Text != htmlFirstLineProbeText {
			t.Fatalf("%q does not read as the probe's text and more", htmlFirstLineProbeText+markdown)
		}
		return nodes[1:]
	}
	text := func(value string) []*Node { return []*Node{{Type: "text", Text: value}} }
	return []firstLineFollower{
		{name: "alone"},
		{name: `before the text " t"`, after: text(" t")},
		{name: `before the text "t"`, after: text("t")},
		{name: "before strong text", after: after("**b**")},
		{name: "before the html node <i>", after: []*Node{htmlFirstLineNode("<i>")}},
		{name: "before Markdown punctuation as text", after: text(" *x* \\ [y] `z` # >")},
		{name: "before a hard break and z", after: after("\\\nz")},
		{name: "before inline code", after: after("`c`")},
		{name: "before linked text", after: after("[l](u)")},
		{name: `before the text ">"`, after: text(">")},
	}
}

func (p *firstLinePopulation) combinations() int {
	return len(p.grid.containers) * len(p.grid.followers)
}

func (p *firstLinePopulation) combination(at int) (container, follower int) {
	return at / len(p.grid.followers), at % len(p.grid.followers)
}

func (p *firstLinePopulation) witnessCombinations(t testing.TB) []int {
	t.Helper()
	var combinations []int
	for _, container := range htmlFirstLinePopulationWitnessContainers {
		in := slices.IndexFunc(p.grid.containers, func(c firstLineContainer) bool { return c.name == container })
		for _, follower := range htmlFirstLinePopulationWitnessFollowers {
			before := slices.IndexFunc(p.grid.followers, func(f firstLineFollower) bool { return f.name == follower })
			if in < 0 || before < 0 {
				t.Fatalf("the population holds no container %q or no follower %q", container, follower)
			}
			combinations = append(combinations, in*len(p.grid.followers)+before)
		}
	}
	return combinations
}

// htmlFirstLinePopulationGolden is testdata/html-first-line-population.json. Every tree is in
// Node.JSON's form, and a row's tree is built as the grid's is (htmlFirstLineGolden): its
// container's tree with the text PHX replaced by the html node holding its value and by its
// follower's nodes. The values file gives each value's class.
//
// A value's rows stand container by container, follower by follower. probes is Go's writing of
// the probe in each of them, editorProbes the browser writers' writings of them in the browser
// golden this golden's verdicts on their lines were taken from, set where editorVerdicts is.
// witness names the compact witness loop's containers and followers.
//
// go is Go's writing of each of a value's rows: the head that stands in the place of the probe's
// text in Go's writing of the row's probe, where the rest of the writing is the probe's; one head
// where every row's is that head; {"whole": writing} where the writing does not keep the probe's
// bytes around the head. opensInGo holds, for Go's (go), the live editor's (live) and the headless
// engine's (headless) line of each row, whether Go's block parse opens a block of HTML on that
// line: one "0" or "1" per row, left out where every one is "0". evidence is Go's evidence on a
// value with a candidate (htmlFirstLinePopulationReading).
// guarded retains Go's full reading or refusal of []()+value+"\n\nAfter\n" for every original
// value, pending ones included. Its matching engine profile is in the browser golden: a keep bit
// alone cannot show different token extents where neither reader keeps the whole value.
//
// inputs is the SHA-256, in hex, of the golden's JSON (encoding/json, compact) before any writing,
// verdict or evidence is set in it; the browser golden carries the inputs it was written from.
type htmlFirstLinePopulationGolden struct {
	Accepted       string                               `json:"accepted"`
	Inputs         string                               `json:"inputs"`
	EditorVerdicts bool                                 `json:"editorVerdicts"`
	HTML           *jsonNode                            `json:"html"`
	Probe          *jsonNode                            `json:"probe"`
	Containers     []htmlFirstLineGoldenContainer       `json:"containers"`
	Followers      []htmlFirstLineGoldenFollower        `json:"followers"`
	Witness        htmlFirstLinePopulationWitness       `json:"witness"`
	Probes         []string                             `json:"probes"`
	EditorProbes   *htmlFirstLinePopulationProbes       `json:"editorProbes,omitempty"`
	Values         []htmlFirstLinePopulationGoldenValue `json:"values"`
}

type htmlFirstLinePopulationWitness struct {
	Containers []int `json:"containers"`
	Followers  []int `json:"followers"`
}

type htmlFirstLinePopulationProbes struct {
	Live     []string `json:"live"`
	Headless []string `json:"headless"`
}

type htmlFirstLinePopulationLines struct {
	Go       string `json:"go,omitempty"`
	Live     string `json:"live,omitempty"`
	Headless string `json:"headless,omitempty"`
}

type htmlFirstLinePopulationGuarded struct {
	Tree    *jsonNode `json:"tree,omitempty"`
	Refused string    `json:"refused,omitempty"`
}

func htmlFirstLinePopulationGuardedOf(value string) htmlFirstLinePopulationGuarded {
	tree, err := ParseWithBlockIDs("[]()"+value+"\n\nAfter\n", counterBlockIDs())
	if err != nil {
		return htmlFirstLinePopulationGuarded{Refused: err.Error()}
	}
	return htmlFirstLinePopulationGuarded{Tree: tree.toJSON()}
}

type htmlFirstLinePopulationGoldenValue struct {
	HTML      string                          `json:"html"`
	Go        any                             `json:"go"`
	OpensInGo htmlFirstLinePopulationLines    `json:"opensInGo"`
	Evidence  *htmlFirstLinePopulationReading `json:"evidence,omitempty"`
	Guarded   *htmlFirstLinePopulationGuarded `json:"guarded,omitempty"`
}

// htmlFirstLinePopulationBrowserGolden is testdata/html-first-line-population-browser.json, which
// packages/proof-editor/tests/html-first-line-population.test.ts writes in its update mode: the Go
// golden's inputs and Go's probe writings it was written from (goProbes), the live editor's and
// the headless engine's writing of each probe, and of each value's rows the writings of both
// (live, headless, held as the Go golden holds Go's) and, for each writer's line of each row,
// whether the engine's syntax opens a block of HTML on it (opensInEngine).
type htmlFirstLinePopulationBrowserGolden struct {
	Inputs   string                                `json:"inputs"`
	GoProbes []string                              `json:"goProbes"`
	Probes   htmlFirstLinePopulationProbes         `json:"probes"`
	Values   []htmlFirstLinePopulationBrowserValue `json:"values"`
}

type htmlFirstLinePopulationBrowserValue struct {
	Live          json.RawMessage              `json:"live"`
	Headless      json.RawMessage              `json:"headless"`
	OpensInEngine htmlFirstLinePopulationLines `json:"opensInEngine"`
}

func (p *firstLinePopulation) golden(t testing.TB) *htmlFirstLinePopulationGolden {
	t.Helper()
	nodes := func(nodes []*Node) []*jsonNode {
		out := make([]*jsonNode, len(nodes))
		for index, node := range nodes {
			out[index] = node.toJSON()
		}
		return out
	}
	golden := &htmlFirstLinePopulationGolden{
		Accepted: htmlFirstLineAccepted,
		HTML:     htmlFirstLineNode("").toJSON(),
		Probe:    (&Node{Type: "text", Text: htmlFirstLineProbeText}).toJSON(),
	}
	for _, container := range p.grid.containers {
		golden.Containers = append(golden.Containers, htmlFirstLineGoldenContainer{Name: container.name, Tree: container.tree.toJSON()})
	}
	for _, follower := range p.grid.followers {
		golden.Followers = append(golden.Followers, htmlFirstLineGoldenFollower{
			Name:       follower.name,
			After:      nodes(follower.after),
			Read:       nodes(follower.read),
			EditorRead: nodes(follower.editorRead),
			Tail:       nodes(follower.tail),
		})
	}
	for _, at := range p.witnessCombinations(t) {
		container, follower := p.combination(at)
		if !slices.Contains(golden.Witness.Containers, container) {
			golden.Witness.Containers = append(golden.Witness.Containers, container)
		}
		if !slices.Contains(golden.Witness.Followers, follower) {
			golden.Witness.Followers = append(golden.Witness.Followers, follower)
		}
	}
	for _, value := range p.values {
		golden.Values = append(golden.Values, htmlFirstLinePopulationGoldenValue{HTML: value.HTML})
	}
	encoded, err := json.Marshal(golden)
	if err != nil {
		t.Fatalf("encode the population's inputs: %v", err)
	}
	digest := sha256.Sum256(encoded)
	golden.Inputs = hex.EncodeToString(digest[:])
	return golden
}

// htmlFirstLinePopulationSite is where a writer's writing of a probe holds the probe's text: the
// bytes before and after it, its line, from 1, and ParseForWrite's refusal of the writing, "" where
// it takes it, which every row's writing there must answer too.
type htmlFirstLinePopulationSite struct {
	before, after string
	line          int
	refusal       string
}

func htmlFirstLinePopulationSiteOf(probe string) (htmlFirstLinePopulationSite, error) {
	at := strings.Index(probe, htmlFirstLineProbeText)
	if at < 0 || strings.Contains(probe[at+len(htmlFirstLineProbeText):], htmlFirstLineProbeText) {
		return htmlFirstLinePopulationSite{}, fmt.Errorf("%q does not hold the probe's text %q once", probe, htmlFirstLineProbeText)
	}
	_, err := ParseForWrite(probe, nil)
	return htmlFirstLinePopulationSite{
		before:  probe[:at],
		after:   probe[at+len(htmlFirstLineProbeText):],
		line:    1 + strings.Count(probe[:at], "\n"),
		refusal: errorText(err),
	}, nil
}

// opens reports whether Go's block parse opens a block of HTML on the site's line with value, its
// node unshielded, in the probe's place.
func (s htmlFirstLinePopulationSite) opens(value string) bool {
	return slices.Contains(htmlBlockLines([]byte(s.before+value+s.after)), s.line)
}

func (s htmlFirstLinePopulationSite) head(writing string) (string, bool) {
	if len(writing) < len(s.before)+len(s.after) || !strings.HasPrefix(writing, s.before) || !strings.HasSuffix(writing, s.after) {
		return "", false
	}
	return writing[len(s.before) : len(writing)-len(s.after)], true
}

type htmlFirstLinePopulationWhole struct {
	Whole string `json:"whole"`
}

func encodeHTMLFirstLinePopulationWritings(sites []htmlFirstLinePopulationSite, writings []string) any {
	first, uniform := sites[0].head(writings[0])
	for at := 1; uniform && at < len(writings); at++ {
		head, fits := sites[at].head(writings[at])
		uniform = fits && head == first
	}
	if uniform {
		return first
	}
	items := make([]any, len(writings))
	for at, writing := range writings {
		if head, fits := sites[at].head(writing); fits {
			items[at] = head
		} else {
			items[at] = htmlFirstLinePopulationWhole{Whole: writing}
		}
	}
	return items
}

func decodeHTMLFirstLinePopulationWritings(raw json.RawMessage, sites []htmlFirstLinePopulationSite) ([]string, error) {
	var head string
	if err := json.Unmarshal(raw, &head); err == nil {
		writings := make([]string, len(sites))
		for at, site := range sites {
			writings[at] = site.before + head + site.after
		}
		return writings, nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, err
	}
	if len(items) != len(sites) {
		return nil, fmt.Errorf("%d writings for %d rows", len(items), len(sites))
	}
	writings := make([]string, len(items))
	for at, item := range items {
		if err := json.Unmarshal(item, &head); err == nil {
			writings[at] = sites[at].before + head + sites[at].after
			continue
		}
		var whole htmlFirstLinePopulationWhole
		if err := json.Unmarshal(item, &whole); err != nil {
			return nil, err
		}
		writings[at] = whole.Whole
	}
	return writings, nil
}

func encodeHTMLFirstLinePopulationVerdicts(verdicts []bool) string {
	if !slices.Contains(verdicts, true) {
		return ""
	}
	out := make([]byte, len(verdicts))
	for at, verdict := range verdicts {
		out[at] = '0'
		if verdict {
			out[at] = '1'
		}
	}
	return string(out)
}

func decodeHTMLFirstLinePopulationVerdicts(encoded string, rows int) ([]bool, error) {
	verdicts := make([]bool, rows)
	if encoded == "" {
		return verdicts, nil
	}
	if len(encoded) != rows || strings.Trim(encoded, "01") != "" {
		return nil, fmt.Errorf("the verdicts %q are no 0 or 1 for each of %d rows", encoded, rows)
	}
	for at := range verdicts {
		verdicts[at] = encoded[at] == '1'
	}
	return verdicts, nil
}

func (p *firstLinePopulation) writeProbesWithGo(t *testing.T, golden *htmlFirstLinePopulationGolden) []htmlFirstLinePopulationSite {
	t.Helper()
	sites := make([]htmlFirstLinePopulationSite, p.combinations())
	for at := range sites {
		container, follower := p.combination(at)
		name := p.grid.rowName(firstLineRow{value: -1, container: container}, follower)
		tree := p.grid.probeTree(container, follower)
		written, err := Render(tree)
		if err != nil {
			t.Fatalf("%s: Go's Render: %v", name, err)
		}
		golden.Probes = append(golden.Probes, written)
		if sites[at], err = htmlFirstLinePopulationSiteOf(written); err != nil {
			t.Fatalf("%s: Go writes the probe as %v", name, err)
		}
		read, err := Parse(written)
		switch {
		case err != nil:
			t.Errorf("%s: Go writes the probe as %q, which Go's reader refuses: %v", name, written, err)
		case !read.Equal(tree):
			t.Errorf("%s: Go writes the probe as %q, which Go reads back as%s", name, written, htmlFirstLineDifference(read, tree))
		default:
			if again, err := Render(read); err != nil || again != written {
				t.Errorf("%s: Go writes the probe as %q, and its reading as %q (%v)", name, written, again, err)
			}
		}
	}
	return sites
}

func readHTMLFirstLinePopulationBrowserGolden(golden *htmlFirstLinePopulationGolden) (*htmlFirstLinePopulationBrowserGolden, error) {
	raw, err := os.ReadFile(htmlFirstLinePopulationBrowserPath)
	if err != nil {
		return nil, err
	}
	var browser htmlFirstLinePopulationBrowserGolden
	if err := json.Unmarshal(raw, &browser); err != nil {
		return nil, fmt.Errorf("decode %s: %w", htmlFirstLinePopulationBrowserPath, err)
	}
	switch {
	case browser.Inputs != golden.Inputs:
		return nil, fmt.Errorf("%s was written from the inputs %s, and this population's are %s", htmlFirstLinePopulationBrowserPath, browser.Inputs, golden.Inputs)
	case !slices.Equal(browser.GoProbes, golden.Probes):
		return nil, fmt.Errorf("%s was written from other writings of Go's probes than Go's now", htmlFirstLinePopulationBrowserPath)
	case len(browser.Probes.Live) != len(golden.Probes) || len(browser.Probes.Headless) != len(golden.Probes) || len(browser.Values) != len(golden.Values):
		return nil, fmt.Errorf("%s holds %d and %d probes and %d values, want %d probes and %d values", htmlFirstLinePopulationBrowserPath, len(browser.Probes.Live), len(browser.Probes.Headless), len(browser.Values), len(golden.Probes), len(golden.Values))
	}
	return &browser, nil
}

type htmlFirstLinePopulationEditor struct {
	live, headless []htmlFirstLinePopulationSite
}

func (p *firstLinePopulation) readBrowserProbes(t *testing.T, browser *htmlFirstLinePopulationBrowserGolden) *htmlFirstLinePopulationEditor {
	t.Helper()
	editor := &htmlFirstLinePopulationEditor{
		live:     make([]htmlFirstLinePopulationSite, p.combinations()),
		headless: make([]htmlFirstLinePopulationSite, p.combinations()),
	}
	for at := range editor.live {
		container, follower := p.combination(at)
		name := p.grid.rowName(firstLineRow{value: -1, container: container}, follower)
		tree := p.grid.probeTree(container, follower)
		for _, writer := range []struct {
			name, written string
			site          *htmlFirstLinePopulationSite
		}{{"the live editor", browser.Probes.Live[at], &editor.live[at]}, {"the headless engine", browser.Probes.Headless[at], &editor.headless[at]}} {
			site, err := htmlFirstLinePopulationSiteOf(writer.written)
			if err != nil {
				t.Fatalf("%s: %s writes the probe as %v", name, writer.name, err)
			}
			*writer.site = site
			if read, err := Parse(writer.written); err != nil {
				t.Errorf("%s: %s writes the probe as %q, which Go's reader refuses: %v", name, writer.name, writer.written, err)
			} else if !read.Equal(tree) {
				t.Errorf("%s: %s writes the probe as %q, which Go reads back as%s", name, writer.name, writer.written, htmlFirstLineDifference(read, tree))
			}
		}
	}
	return editor
}

// htmlFirstLinePopulationFailures counts the failures of rows in R1 by the value's family, the
// writer and the check that failed, so that a red run names how many rows of each family fail
// beside each row's own failure.
type htmlFirstLinePopulationFailures struct {
	mu     sync.Mutex
	counts map[[3]string]int
}

func newHTMLFirstLinePopulationFailures() *htmlFirstLinePopulationFailures {
	return &htmlFirstLinePopulationFailures{counts: make(map[[3]string]int)}
}

func (f *htmlFirstLinePopulationFailures) add(t *testing.T, value htmlFirstLinePopulationValue, writer, check, format string, args ...any) {
	t.Helper()
	t.Errorf(format, args...)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.counts[[3]string{value.family(), writer, check}]++
}

func (f *htmlFirstLinePopulationFailures) report(t *testing.T) {
	t.Helper()
	keys := slices.SortedFunc(maps.Keys(f.counts), func(a, b [3]string) int {
		return cmp.Or(cmp.Compare(a[0], b[0]), cmp.Compare(a[1], b[1]), cmp.Compare(a[2], b[2]))
	})
	for start := 0; start < len(keys); {
		end := start
		var parts []string
		for ; end < len(keys) && keys[end][0] == keys[start][0]; end++ {
			parts = append(parts, fmt.Sprintf("%s, %s: %d", keys[end][1], keys[end][2], f.counts[keys[end]]))
		}
		t.Errorf("the family %s: rows in R1 that fail, by writer and check: %s", keys[start][0], strings.Join(parts, "; "))
		start = end
	}
}

type htmlFirstLinePopulationRows struct {
	writings              []string
	opens, live, headless []bool
}

// checkValue writes value index's rows at the combinations with Go, and holds each writing of a
// row in R1, Go's and the browser writers' in browser, to the row's tree with Go's reader: a row is
// in R1 for a writer where Go's block parse (sites, editor) or the engine's (browser) opens a block
// of HTML on that writer's line. Without the browser golden, only the rows Go's block parse puts
// in R1 for Go's line are judged.
func (p *firstLinePopulation) checkValue(t *testing.T, index int, combinations []int, sites []htmlFirstLinePopulationSite, browser *htmlFirstLinePopulationBrowserGolden, editor *htmlFirstLinePopulationEditor, failures *htmlFirstLinePopulationFailures) htmlFirstLinePopulationRows {
	t.Helper()
	value := p.values[index]
	count := p.combinations()
	rows := htmlFirstLinePopulationRows{writings: make([]string, count), opens: make([]bool, count)}
	var engine [3][]bool
	var live, headless []string
	if browser != nil {
		entry := browser.Values[index]
		var errs [5]error
		engine[0], errs[0] = decodeHTMLFirstLinePopulationVerdicts(entry.OpensInEngine.Go, count)
		engine[1], errs[1] = decodeHTMLFirstLinePopulationVerdicts(entry.OpensInEngine.Live, count)
		engine[2], errs[2] = decodeHTMLFirstLinePopulationVerdicts(entry.OpensInEngine.Headless, count)
		live, errs[3] = decodeHTMLFirstLinePopulationWritings(entry.Live, editor.live)
		headless, errs[4] = decodeHTMLFirstLinePopulationWritings(entry.Headless, editor.headless)
		if err := errors.Join(errs[:]...); err != nil {
			t.Errorf("%q in %s: %v", value.HTML, htmlFirstLinePopulationBrowserPath, err)
			browser = nil
		} else {
			rows.live, rows.headless = make([]bool, count), make([]bool, count)
		}
	}
	for _, at := range combinations {
		container, follower := p.combination(at)
		row := firstLineRow{value: index, container: container}
		name := p.grid.rowName(row, follower)
		written, err := Render(p.grid.rowTree(row, follower))
		rows.writings[at] = written
		rows.opens[at] = sites[at].opens(value.HTML)
		switch {
		case err != nil:
			failures.add(t, value, "Go", "Render", "%s: Go's Render: %v", name, err)
		case rows.opens[at] || (browser != nil && engine[0][at]):
			p.checkGoWriting(t, value, name, written, p.grid.want(row, follower, false), sites[at].refusal, failures)
		}
		if browser == nil {
			continue
		}
		rows.live[at], rows.headless[at] = editor.live[at].opens(value.HTML), editor.headless[at].opens(value.HTML)
		want := p.grid.want(row, follower, true)
		if rows.live[at] || engine[1][at] {
			p.checkBrowserWriting(t, value, name, "the live editor", live[at], want, editor.live[at].refusal, failures)
		}
		if rows.headless[at] || engine[2][at] {
			p.checkBrowserWriting(t, value, name, "the headless engine", headless[at], want, editor.headless[at].refusal, failures)
		}
	}
	return rows
}

func (p *firstLinePopulation) checkGoWriting(t *testing.T, value htmlFirstLinePopulationValue, name, written string, want *Node, refusal string, failures *htmlFirstLinePopulationFailures) {
	t.Helper()
	read, err := Parse(written)
	if err != nil {
		failures.add(t, value, "Go", "Go's reader", "%s: Go writes %q, which Go's reader refuses: %v", name, written, err)
		return
	}
	if !read.Equal(want) {
		failures.add(t, value, "Go", "Go's reader", "%s: Go writes %q, which Go reads back as%s", name, written, htmlFirstLineDifference(read, want))
	}
	if _, err := ParseForWrite(written, nil); errorText(err) != refusal {
		failures.add(t, value, "Go", "ParseForWrite", "%s: ParseForWrite answers Go's writing %q with the refusal %q, and its probe's with %q", name, written, errorText(err), refusal)
	}
	if second, err := Render(read); err != nil || second != written {
		failures.add(t, value, "Go", "the second writing", "%s: Go writes %q, and its reading as %q (%v)", name, written, second, err)
	}
}

func (p *firstLinePopulation) checkBrowserWriting(t *testing.T, value htmlFirstLinePopulationValue, name, writer, written string, want *Node, refusal string, failures *htmlFirstLinePopulationFailures) {
	t.Helper()
	if read, err := Parse(written); err != nil {
		failures.add(t, value, writer, "Go's reader", "%s: %s writes %q, which Go's reader refuses: %v", name, writer, written, err)
	} else if !read.Equal(want) {
		failures.add(t, value, writer, "Go's reader", "%s: %s writes %q, which Go reads back as%s", name, writer, written, htmlFirstLineDifference(read, want))
	}
	if _, err := ParseForWrite(written, nil); errorText(err) != refusal {
		failures.add(t, value, writer, "ParseForWrite", "%s: ParseForWrite answers %s's writing %q with the refusal %q, and its writing of the probe with %q", name, writer, written, errorText(err), refusal)
	}
}

// Every writer keeps every row of the population that its line puts in R1, values outside the
// grid's lists among them: Go's reader reads Go's writing, the live editor's and the headless
// engine's (the browser golden) back as the row's tree, but for a value of an accepted class,
// whose node reads back as text of its characters; ParseForWrite answers each writing as it answers
// that writer's writing of the row's probe; and Go writes its reading of its writing as it wrote
// it. A row is in R1 for a writer where Go's block parse or the engine's syntax (the browser
// golden) opens a block of HTML on that writer's line with the node unshielded, never by a writer's
// rule; a row outside R1 has no tree here, and the goldens pin its writings. Each probe's writing
// by every writer reads back as the probe. packages/proof-editor/tests/html-first-line-population.test.ts
// holds every writing of a row in R1 to its tree with the engine, and the browser writers' second
// writings. A failure names its row, and the test then counts the failures of each family.
//
// The rows are the golden htmlFirstLinePopulationPath: -update writes it, and the test fails where
// it differs from what it computes, and where the browser golden is missing or was written from
// other inputs (this file's head comment says in which order to write the two).
func TestEachWriterKeepsTheFirstLinePopulationAsBothReadersReadIt(t *testing.T) {
	t.Parallel()
	p := htmlFirstLinePopulation(t)
	golden := p.golden(t)
	sites := p.writeProbesWithGo(t, golden)
	browser, err := readHTMLFirstLinePopulationBrowserGolden(golden)
	var editor *htmlFirstLinePopulationEditor
	if err != nil {
		t.Errorf("%v: run the update mode of packages/proof-editor/tests/html-first-line-population.test.ts, which writes it from %s, then this test with -update again", err, htmlFirstLinePopulationPath)
	} else {
		golden.EditorVerdicts = true
		golden.EditorProbes = &browser.Probes
		editor = p.readBrowserProbes(t, browser)
	}
	every := make([]int, p.combinations())
	for at := range every {
		every[at] = at
	}
	failures := newHTMLFirstLinePopulationFailures()
	t.Run("rows", func(t *testing.T) {
		for start := 0; start < len(p.values); start += htmlFirstLinePopulationChunk {
			end := min(start+htmlFirstLinePopulationChunk, len(p.values))
			t.Run(fmt.Sprintf("values %d to %d", start+1, end), func(t *testing.T) {
				t.Parallel()
				for index := start; index < end; index++ {
					rows := p.checkValue(t, index, every, sites, browser, editor, failures)
					entry := &golden.Values[index]
					entry.Go = encodeHTMLFirstLinePopulationWritings(sites, rows.writings)
					entry.OpensInGo = htmlFirstLinePopulationLines{
						Go:       encodeHTMLFirstLinePopulationVerdicts(rows.opens),
						Live:     encodeHTMLFirstLinePopulationVerdicts(rows.live),
						Headless: encodeHTMLFirstLinePopulationVerdicts(rows.headless),
					}
					guarded := htmlFirstLinePopulationGuardedOf(p.values[index].HTML)
					entry.Guarded = &guarded
					if p.values[index].Candidate != "" {
						reading := htmlFirstLinePopulationReadingOf(p.values[index].HTML)
						entry.Evidence = &reading
					}
				}
			})
		}
	})
	failures.report(t)
	encoded := encodeHTMLFirstLinePopulationGolden(t, golden)
	if *updateGoldens {
		if err := os.WriteFile(htmlFirstLinePopulationPath, encoded, 0o644); err != nil {
			t.Fatalf("write %s: %v", htmlFirstLinePopulationPath, err)
		}
		return
	}
	committed, err := os.ReadFile(htmlFirstLinePopulationPath)
	if err != nil {
		t.Fatalf("read %s: %v (run `go test ./internal/dispatch/pmdoc/ -run '^%s$' -update`)", htmlFirstLinePopulationPath, err, t.Name())
	}
	if !bytes.Equal(committed, encoded) {
		t.Errorf("%s differs from the rows this build computes: run `go test ./internal/dispatch/pmdoc/ -run '^%s$' -update`", htmlFirstLinePopulationPath, t.Name())
	}
}

// The compact witness loop: each witness of the values file (the extents of processing
// instructions, a slash in an unquoted attribute value or as its first character, the controls
// other than NUL, the whitespace endings and the form feeds after a raw-text name) in a paragraph
// a paragraph follows and in an item a sublist follows, alone and before the html node `<i>`, held
// as TestEachWriterKeepsTheFirstLinePopulationAsBothReadersReadIt holds every row, in a run of
// seconds: Go's writing written now, the browser writers' from the browser golden.
func TestEachWriterKeepsTheFirstLineWitnessesBeforeAParagraphAndASublist(t *testing.T) {
	t.Parallel()
	p := htmlFirstLinePopulation(t)
	golden := p.golden(t)
	sites := p.writeProbesWithGo(t, golden)
	browser, err := readHTMLFirstLinePopulationBrowserGolden(golden)
	if err != nil {
		t.Fatalf("%v: write the population's goldens in the order html_first_line_population_test.go's head comment gives", err)
	}
	editor := p.readBrowserProbes(t, browser)
	combinations := p.witnessCombinations(t)
	failures := newHTMLFirstLinePopulationFailures()
	witnesses := 0
	for index, value := range p.values {
		if value.Witness {
			witnesses++
			p.checkValue(t, index, combinations, sites, browser, editor, failures)
		}
	}
	if witnesses == 0 {
		t.Fatalf("%s holds no witness", htmlFirstLinePopulationValuesPath)
	}
	failures.report(t)
}

// encodeHTMLFirstLinePopulationGolden is golden as the file holds it: each container, follower and
// value compact on a line of its own, its HTML written as it is rather than escaped.
func encodeHTMLFirstLinePopulationGolden(t *testing.T, golden *htmlFirstLinePopulationGolden) []byte {
	t.Helper()
	var out bytes.Buffer
	out.WriteString("{\n")
	field := func(name string, value any) {
		fmt.Fprintf(&out, "  %q: ", name)
		out.Write(encodeHardBreakGridItem(t, value))
		out.WriteString(",\n")
	}
	field("accepted", golden.Accepted)
	field("inputs", golden.Inputs)
	field("editorVerdicts", golden.EditorVerdicts)
	field("html", golden.HTML)
	field("probe", golden.Probe)
	out.WriteString("  \"containers\": [\n")
	encodeHardBreakGridLines(t, &out, golden.Containers)
	out.WriteString("  ],\n  \"followers\": [\n")
	encodeHardBreakGridLines(t, &out, golden.Followers)
	out.WriteString("  ],\n")
	field("witness", golden.Witness)
	field("probes", golden.Probes)
	if golden.EditorProbes != nil {
		field("editorProbes", golden.EditorProbes)
	}
	out.WriteString("  \"values\": [\n")
	encodeHardBreakGridLines(t, &out, golden.Values)
	out.WriteString("  ]\n}\n")
	return out.Bytes()
}
