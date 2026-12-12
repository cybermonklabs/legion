package pmdoc

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

// FootnoteLabel is the label of a footnote reference or definition: Label, as the tree holds it,
// its backslash escapes and character references decoded, and Spelling, the label as the
// markdown it was read from writes it between `[^` and `]`, or "" for a label no reading of
// markdown gave (ParseRenderingWithFootnoteSpellings). The parser resolves a reference to the
// definition whose label is spelled the same up to case, before it decodes either: `[^a\]b]` and
// `[^a&#93;b]` both read as the label `a]b`, and neither resolves to a definition written in the
// other spelling.
type FootnoteLabel struct {
	Label    string `json:"label"`
	Spelling string `json:"spelling,omitempty"`
}

// written is the label as a call of it is written: its Spelling, or for a label with none its
// Label, as a tree built without markdown holds it.
func (label FootnoteLabel) written() string {
	if label.Spelling != "" {
		return label.Spelling
	}
	return label.Label
}

// ParseRenderingWithFootnoteSpellings is ParseRendering of markdown, with the spelling of each
// footnote reference and footnote definition of the tree it answers, from the same read: the
// parser's syntax tree places each one's `[^label]`, and the tree holds them in the syntax tree's
// order (FootnoteSpellingsOf).
func ParseRenderingWithFootnoteSpellings(markdown string) (*Node, map[*Node]string, error) {
	reading, err := readMarkdown(markdown, readOptions{frontmatter: true, budget: readBackBudget(), at: fromStart, syntax: true})
	if err != nil {
		return nil, nil, err
	}
	spellings, err := FootnoteSpellingsOf(reading.doc, reading.syntax, markdown)
	if err != nil {
		return nil, nil, err
	}
	ensureBlockIDs(reading.doc, mintBlockID)
	return reading.doc, spellings, nil
}

// FootnoteSpellingsOf is the spelling of each footnote reference and definition of doc, by its
// node, as CalledFootnoteLabels and FootnoteDefinitionLabels take it: the label as markdown writes
// it between `[^` and `]`. syntax is the syntax tree of the same reading of markdown that built
// doc, as ParseRenderingWithSyntax answers both: the n-th reference of doc in document order is
// the n-th footnoteReference of syntax, and the n-th definition the n-th footnoteDefinition, each
// placed at its `[^label]`. A missing or mismatched fact is an error: guessing the spelling would
// change which definition resolves the call.
func FootnoteSpellingsOf(doc *Node, syntax *SyntaxNode, markdown string) (map[*Node]string, error) {
	var references, definitions []*SyntaxNode
	WalkSyntax(syntax, func(node *SyntaxNode) bool {
		switch node.Type {
		case "footnoteReference":
			references = append(references, node)
		case "footnoteDefinition":
			definitions = append(definitions, node)
		}
		return true
	})
	spellings := map[*Node]string{}
	var err error
	Walk(doc, func(node *Node) bool {
		var read *[]*SyntaxNode
		switch node.Type {
		case "footnote_reference":
			read = &references
		case "footnote_definition":
			read = &definitions
		default:
			return true
		}
		if len(*read) == 0 {
			err = fmt.Errorf("pmdoc: no syntax fact for %s", node.Type)
			return false
		}
		facts := (*read)[0]
		*read = (*read)[1:]
		label, ok := attrsOf[FootnoteAttrs](node.Attrs.Core).Label.Get()
		if !ok || facts.Label == nil || *facts.Label != label || facts.Data == nil || facts.Data.Label == nil {
			err = fmt.Errorf("pmdoc: mismatched syntax label for %s %q", node.Type, label)
			return false
		}
		place := facts.Data.Label
		if place.Start < 0 || place.End > len(markdown) || place.End-place.Start <= len("[^]") ||
			!strings.HasPrefix(markdown[place.Start:], "[^") || markdown[place.End-1] != ']' {
			err = fmt.Errorf("pmdoc: invalid syntax label span for %s %q", node.Type, label)
			return false
		}
		spellings[node] = markdown[place.Start+len("[^") : place.End-1]
		return true
	})
	if err == nil && len(references)+len(definitions) != 0 {
		err = fmt.Errorf("pmdoc: unmatched syntax footnotes: %d calls, %d definitions", len(references), len(definitions))
	}
	return spellings, err
}

// CalledFootnoteLabels is the label of every footnote reference inside block, with its spelling
// in spellings, each label and spelling once, in document order and as the reference holds it,
// but for a label a footnote definition inside block defines, by its spelling or up to case
// (FootnoteLabelKey), a label with no spelling by the label: block's own markdown holds that
// definition, and its reading resolves the reference to it as the document's does. Each label
// left is one the document defines outside block, so block's markdown read apart from the
// document reads a call of it as text unless a definition of it stands beside that markdown
// (WithStandInDefinitions). spellings may be nil, for a tree built without markdown.
//
// It walks block once, so its time grows with the calls block holds, not with their square: a
// set of the labels called so far leaves out a repeat, byte for byte, as the walk meets it, and a
// set of the keys of block's own definitions leaves out after the walk each label called whose key
// is among them, every label folded by the one keyer the reading makes (footnoteKeyer).
func CalledFootnoteLabels(block *Node, spellings map[*Node]string) []FootnoteLabel {
	var (
		called  []FootnoteLabel
		seen    map[FootnoteLabel]struct{}
		defined map[string]struct{}
		keyer   footnoteKeyer
	)
	Walk(block, func(node *Node) bool {
		if node.Type != "footnote_reference" && node.Type != "footnote_definition" {
			return true
		}
		value, ok := attrsOf[FootnoteAttrs](node.Attrs.Core).Label.Get()
		label := FootnoteLabel{Label: value, Spelling: spellings[node]}
		switch {
		case !ok:
		case node.Type == "footnote_definition":
			if defined == nil {
				defined = map[string]struct{}{}
			}
			defined[keyer.key(label.written())] = struct{}{}
		default:
			if _, repeated := seen[label]; !repeated {
				if seen == nil {
					seen = map[FootnoteLabel]struct{}{}
				}
				seen[label] = struct{}{}
				called = append(called, label)
			}
		}
		return true
	})
	if len(defined) == 0 {
		return called
	}
	return slices.DeleteFunc(called, func(label FootnoteLabel) bool {
		_, own := defined[keyer.key(label.written())]
		return own
	})
}

// FootnoteDefinitionLabels is the label of each footnote definition doc holds, with its spelling
// in spellings, each label and spelling once, in document order: two definitions whose labels
// differ only in spelling are two labels, which the parser resolves calls to apart. spellings may
// be nil, for a tree built without markdown.
func FootnoteDefinitionLabels(doc *Node, spellings map[*Node]string) []FootnoteLabel {
	var defined []FootnoteLabel
	seen := map[FootnoteLabel]struct{}{}
	Walk(doc, func(node *Node) bool {
		if node.Type != "footnote_definition" {
			return true
		}
		value, ok := attrsOf[FootnoteAttrs](node.Attrs.Core).Label.Get()
		label := FootnoteLabel{Label: value, Spelling: spellings[node]}
		if _, repeated := seen[label]; ok && !repeated {
			seen[label] = struct{}{}
			defined = append(defined, label)
		}
		return true
	})
	return defined
}

// FootnoteLabelKeys keeps a document's labels in definition order and matches their written
// spellings together. The shared-prefix matcher is built once per document, so reading a block
// costs its text and its matches, not one search for every label the document defines.
type FootnoteLabelKeys struct {
	labels []FootnoteLabel
	states []footnoteSpellingState
}

type footnoteSpellingState struct {
	next   map[byte]int
	fail   int
	output int
	labels []int
}

func KeyFootnoteLabels(labels []FootnoteLabel) FootnoteLabelKeys {
	keys := FootnoteLabelKeys{labels: labels, states: []footnoteSpellingState{{}}}
	var unspelled []string
	for _, label := range labels {
		if label.Spelling == "" {
			unspelled = append(unspelled, label.Label)
		}
	}
	if len(unspelled) > 0 {
		unspelled = writtenFootnoteLabels(unspelled)
	}
	var keyer footnoteKeyer
	for index, label := range labels {
		spelling := label.Spelling
		if spelling == "" {
			spelling, unspelled = unspelled[0], unspelled[1:]
		}
		pattern := keyer.key("[^" + spelling + "]")
		state := 0
		for at := range len(pattern) {
			char := pattern[at]
			next, exists := keys.states[state].next[char]
			if !exists {
				next = len(keys.states)
				if keys.states[state].next == nil {
					keys.states[state].next = make(map[byte]int)
				}
				keys.states[state].next[char] = next
				keys.states = append(keys.states, footnoteSpellingState{})
			}
			state = next
		}
		keys.states[state].labels = append(keys.states[state].labels, index)
	}
	queue := make([]int, 0, len(keys.states))
	for _, state := range keys.states[0].next {
		queue = append(queue, state)
	}
	for at := 0; at < len(queue); at++ {
		state := queue[at]
		for char, next := range keys.states[state].next {
			failure := keys.states[state].fail
			for failure != 0 && keys.states[failure].next[char] == 0 {
				failure = keys.states[failure].fail
			}
			failure = keys.states[failure].next[char]
			keys.states[next].fail = failure
			if len(keys.states[failure].labels) > 0 {
				keys.states[next].output = failure
			} else {
				keys.states[next].output = keys.states[failure].output
			}
			queue = append(queue, next)
		}
	}
	return keys
}

// Written matches the labels' exact written spellings, up to the engine's label case mapping,
// rather than parsed references. An escaped call, one inside code and one with no definition
// beside this block must all be found before stand-in definitions can be supplied for its read.
// The spellings come from the document's engine read, or its serializer for a label with none;
// no bracket, escape or code grammar is read here.
func (keys FootnoteLabelKeys) Written(markdown string) []FootnoteLabel {
	first := strings.Index(markdown, "[^")
	if len(keys.labels) == 0 || first < 0 {
		return nil
	}
	var keyer footnoteKeyer
	folded := keyer.key(markdown[first:])
	var called []int
	taken := map[int]struct{}{}
	state := 0
	for at := range len(folded) {
		char := folded[at]
		for state != 0 && keys.states[state].next[char] == 0 {
			state = keys.states[state].fail
		}
		state = keys.states[state].next[char]
		output := state
		if len(keys.states[output].labels) == 0 {
			output = keys.states[output].output
		}
		for output != 0 {
			if _, done := taken[output]; done {
				break
			}
			taken[output] = struct{}{}
			called = append(called, keys.states[output].labels...)
			output = keys.states[output].output
		}
	}
	if len(called) == 0 {
		return nil
	}
	slices.Sort(called)
	labels := make([]FootnoteLabel, len(called))
	for index, called := range called {
		labels[index] = keys.labels[called]
	}
	return labels
}

// footnoteKeyer makes the keys of footnote labels (FootnoteLabelKey) with one caser lowering and
// one uppercasing, which it makes on the first label it needs them for: a label all ASCII has its
// ASCII upper case as its key, which is what lowering and then uppercasing it under language.Und
// makes of it. A caser holds state while it maps, so a keyer is not safe for concurrent use, and
// each reading makes its own.
type footnoteKeyer struct {
	lower, upper cases.Caser
	made         bool
}

func (keyer *footnoteKeyer) key(label string) string {
	if !allASCII(label) {
		return keyer.caseKey(label)
	}
	return strings.ToUpper(label)
}

func (keyer *footnoteKeyer) caseKey(label string) string {
	if !keyer.made {
		keyer.lower, keyer.upper, keyer.made = cases.Lower(language.Und), cases.Upper(language.Und), true
	}
	return keyer.upper.String(keyer.lower.String(label))
}

func allASCII(value string) bool {
	for index := range len(value) {
		if value[index] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// WithStandInDefinitions is markdown with a stand-in definition of each of labels after it: a
// blank line, then the stand-ins as the editor's serializer writes a document holding them, each a
// footnote definition holding one paragraph whose text is standInDefinitionText, with the label of
// each written in its spelling (FootnoteLabel.Spelling) where it has one. The parser resolves a
// call to the definition whose label is spelled as the call's is, up to case, so the stand-in of a
// label read from markdown is spelled as that markdown spells it: a text the document service
// stored calls `a]b` as `[^a\]b]`, which no definition spelled `[^a&#93;b]:`, the serializer's
// spelling, resolves. A reading of it reads each call of those labels in markdown as a reference,
// where markdown read alone reads it as text: the display tree of a block's markdown cut out of the
// document that defines the labels reads markdown so. The stand-ins are the last blocks of that
// reading, one footnote definition each, unless markdown ends in a block a definition's line
// continues. With no labels it is markdown, and where the serializer refuses the stand-ins it is
// markdown too, whose reading then ends in no stand-in, which its caller reads as a block with
// none.
func WithStandInDefinitions(markdown string, labels []FootnoteLabel) string {
	if len(labels) == 0 {
		return markdown
	}
	definitions := make([]*Node, len(labels))
	for index, label := range labels {
		definitions[index] = &Node{
			Type:     "footnote_definition",
			Attrs:    Attrs{Core: FootnoteAttrs{Label: Some(label.Label)}},
			Children: []*Node{{Type: "paragraph", Children: []*Node{{Type: "text", Text: standInDefinitionText}}}},
		}
	}
	written, err := engineWrite(&Node{Type: "doc", Children: definitions})
	if err != nil {
		return markdown
	}
	stands := strings.TrimRight(written.Markdown, "\n")
	// Each stand-in is `[^`, its label, `]: ` and its paragraph: the label runs from two bytes
	// into the definition's span to three bytes before its paragraph's.
	type place struct{ from, text int }
	places := make([]place, len(labels))
	for _, span := range written.Blocks {
		switch {
		case len(span.Path) == 1 && span.Path[0] < len(places):
			places[span.Path[0]].from = span.From
		case len(span.Path) == 2 && span.Path[1] == 0 && span.Path[0] < len(places):
			places[span.Path[0]].text = span.From
		}
	}
	var full strings.Builder
	full.Grow(len(markdown) + len("\n\n") + len(stands))
	full.WriteString(markdown)
	full.WriteString("\n\n")
	at := 0
	for index, label := range labels {
		if label.Spelling == "" {
			continue
		}
		from, end := places[index].from+len("[^"), places[index].text-len("]: ")
		if places[index].from < at || end < from || places[index].text > len(stands) ||
			stands[from-len("[^"):from] != "[^" || stands[end:places[index].text] != "]: " {
			return markdown
		}
		full.WriteString(stands[at:from])
		full.WriteString(label.Spelling)
		at = end
	}
	full.WriteString(stands[at:])
	return full.String()
}

// standInDefinitionText is the text of a stand-in definition (WithStandInDefinitions).
const standInDefinitionText = "x"

// FootnoteLabelKey is a footnote label as the browser editor's parser compares it: with full case
// mapping, lowered and then uppercased, so `ß` matches `SS` and `İ` matches `i̇`, which simple case
// folding keeps apart. It folds label through a keyer of its own (footnoteKeyer), so the fold is
// written once; a reading that keys many labels keeps one keyer for all of them.
func FootnoteLabelKey(label string) string {
	var keyer footnoteKeyer
	return keyer.key(label)
}
