package pmdoc

import (
	"math/bits"
	"math/rand/v2"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	extensionast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
	gmtext "github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

// CalledFootnoteLabels is the label of every footnote reference inside block, each once, in
// document order and as the reference holds it, but for a label a footnote definition inside
// block defines, by the label or up to case (FootnoteLabelKey): block's own markdown holds that
// definition, and its reading resolves the reference to it as the document's does. Each label
// left is one the document defines outside block, so block's markdown read apart from the
// document reads a call of it as text unless a definition of it stands beside that markdown
// (WithStandInDefinitions).
//
// It walks block once, so its time grows with the calls block holds, not with their square: a
// set of the labels called so far leaves out a repeat, byte for byte, as the walk meets it, and a
// set of the keys of block's own definitions leaves out after the walk each label called whose key
// is among them, every label folded by the one keyer the reading makes (footnoteKeyer).
func CalledFootnoteLabels(block *Node) []string {
	var (
		called        []string
		seen, defined map[string]struct{}
		keyer         footnoteKeyer
	)
	Walk(block, func(node *Node) bool {
		if node.Type != "footnote_reference" && node.Type != "footnote_definition" {
			return true
		}
		label, ok := attrsOf[FootnoteAttrs](node.Attrs.Core).Label.Get()
		switch {
		case !ok:
		case node.Type == "footnote_definition":
			if defined == nil {
				defined = map[string]struct{}{}
			}
			defined[keyer.key(label)] = struct{}{}
		default:
			if _, repeated := seen[label]; !repeated {
				if seen == nil {
					seen = map[string]struct{}{}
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
	return slices.DeleteFunc(called, func(label string) bool {
		_, own := defined[keyer.key(label)]
		return own
	})
}

func FootnoteDefinitionLabels(doc *Node) []string {
	var defined []string
	seen := map[string]struct{}{}
	Walk(doc, func(node *Node) bool {
		if node.Type != "footnote_definition" {
			return true
		}
		label, ok := attrsOf[FootnoteAttrs](node.Attrs.Core).Label.Get()
		if _, repeated := seen[label]; ok && !repeated {
			seen[label] = struct{}{}
			defined = append(defined, label)
		}
		return true
	})
	return defined
}

// FootnoteLabelKeys is the labels a document defines, as FootnoteDefinitionLabels gives them, in
// document order, each kept under its key as a call writes it, and each key under its byte length
// and hash (footnoteKeyHash), made once for the document (KeyFootnoteLabels), so that the reading
// of each block of that document (Written) folds only the calls the block writes and finds the key
// a call folds to by the length and hash of its fold, at a cost the number of keys does not change.
type FootnoteLabelKeys struct {
	labels  []string
	keys    []footnoteKey
	byHash  map[footnoteKeyHash]int
	longest int
}

type footnoteKey struct {
	key      string
	first    int
	later    []int
	sameHash int
}

type footnoteKeyHash struct {
	length int
	hash   uint64
}

const footnoteHashModulus = 1<<61 - 1

var footnoteHashBase = 2 + rand.Uint64N(footnoteHashModulus-2)

func footnoteHashStep(hash uint64, b byte) uint64 {
	hi, lo := bits.Mul64(hash, footnoteHashBase)
	hash = (hi<<3 | lo>>61) + lo&footnoteHashModulus + uint64(b)
	for hash >= footnoteHashModulus {
		hash -= footnoteHashModulus
	}
	return hash
}

func footnoteHash(key string) uint64 {
	var hash uint64
	for index := len(key) - 1; index >= 0; index-- {
		hash = footnoteHashStep(hash, key[index])
	}
	return hash
}

func KeyFootnoteLabels(labels []string) FootnoteLabelKeys {
	keys := FootnoteLabelKeys{
		labels: labels,
		keys:   make([]footnoteKey, 0, len(labels)),
		byHash: make(map[footnoteKeyHash]int, len(labels)),
	}
	var keyer footnoteKeyer
	for index, label := range labels {
		key := keyer.key(escapeFootnoteLabel(label))
		keys.longest = max(keys.longest, len(key))
		at := footnoteKeyHash{length: len(key), hash: footnoteHash(key)}
		last, ok := keys.byHash[at]
		if !ok {
			last = -1
		}
		held := last
		for held >= 0 && keys.keys[held].key != key {
			held = keys.keys[held].sameHash
		}
		if held >= 0 {
			keys.keys[held].later = append(keys.keys[held].later, index)
			continue
		}
		keys.byHash[at] = len(keys.keys)
		keys.keys = append(keys.keys, footnoteKey{key: key, first: index, sameHash: last})
	}
	return keys
}

// Written is each of the labels of keys that markdown writes as a footnote call, `[^label]`, the
// label written as the renderer writes one (escapeFootnoteLabel) and compared up to case
// (FootnoteLabelKey), as a reference resolves to a definition whose label matches it only up to
// case: each label once, in the order of the labels, which is the order the document defines them
// in, and nil where markdown writes none. It reads markdown's characters, not its parse, so it also
// answers a label markdown writes in a call that is escaped or in code, which reads as text, and
// one markdown defines itself, whose calls resolve to that definition. A stand-in definition of
// either after markdown (WithStandInDefinitions) is one nothing in markdown refers to.
//
// It reads markdown in one pass. Each `[^` opens a call whose label starts after the caret,
// wherever the `[^` stands, after a backslash or inside the label of another call too. A backslash
// takes the byte after it, so a `]` it takes closes nothing, and the first `]` no backslash takes
// closes every call open, each label running up to that `]`. A label of more than four bytes for
// each byte of the longest key folds to no key, since a character is at most four bytes and folds
// to one byte at least, so the labels a `]` closes that can fold to a key are the last ones opened
// within that bound, each the end of the label of the oldest of them. The reading folds that oldest
// label once, which folds each of the others with it, and walks the fold backwards from the `]`
// once, hashing each byte, so that at the start of each label it holds the hash of the label's fold
// and looks the fold up among the keys by its byte length and hash, until the fold grows longer
// than the longest key (footnoteCalls). It takes a key found so only where the fold equals it byte
// for byte, so the answer is exact, and compares no key it has taken already, since that adds
// nothing.
//
// That answers as a search of markdown folded for each label's call folded does: the renderer
// writes each `]` of a label after an odd run of backslashes and doubles each backslash that ends
// the label, so a label's call runs from its `[^` to the first `]` no backslash takes; and folding
// maps markdown character by character and makes or removes no `[`, `^`, `]` or backslash, so the
// fold of a call's label is the same span of markdown folded.
//
// Its time grows with markdown's length, whatever labels the document defines, and with one
// comparison for each key it answers. A `]` closes every call open, so the spans two of them fold
// do not overlap: each byte of markdown is folded once at most, each byte of a fold is hashed once
// at most, and each label is looked up once at most, at a cost the number of keys does not change.
// The comparisons cost the bytes of each key the reading takes, once, and those of a fold that
// shares a key's length and hash and not its bytes, which the base drawn at random for the process
// leaves to chance (footnoteHashBase). Every fold goes into one buffer the reading keeps, which a
// fold all ASCII never outgrows and fills with nothing allocated, so the reading of a block all
// ASCII makes no more allocations against the keys of the labels it calls among thousands of
// others than against those keys alone.
func (keys FootnoteLabelKeys) Written(markdown string) []string {
	first := strings.Index(markdown, "[^")
	if len(keys.labels) == 0 || first < 0 {
		return nil
	}
	bound := 4 * keys.longest
	calls := footnoteCalls{keys: &keys, folded: make([]byte, 0, min(bound, len(markdown)-first))}
	var open []int
	for index := first; index < len(markdown); index++ {
		if markdown[index] == '\\' {
			index++
			if !strings.HasPrefix(markdown[index:], "[^") {
				continue
			}
		}
		switch {
		case strings.HasPrefix(markdown[index:], "[^"):
			open = append(open, index+2)
			index++
		case markdown[index] == ']':
			oldest := len(open)
			for oldest > 0 && index-open[oldest-1] <= bound {
				oldest--
			}
			if oldest < len(open) {
				calls.close(markdown, open[oldest:], index)
			}
			open = open[:0]
		}
	}
	if len(calls.called) == 0 {
		return nil
	}
	slices.Sort(calls.called)
	labels := make([]string, len(calls.called))
	for each, index := range calls.called {
		labels[each] = keys.labels[index]
	}
	return labels
}

type footnoteCalls struct {
	keys   *FootnoteLabelKeys
	keyer  footnoteKeyer
	folded []byte
	taken  map[int]struct{}
	called []int
}

func (calls *footnoteCalls) close(markdown string, starts []int, end int) {
	keys := calls.keys
	calls.folded = calls.folded[:0]
	for each, start := range starts {
		stop := end
		if each+1 < len(starts) {
			stop = starts[each+1]
		}
		starts[each] = len(calls.folded)
		calls.folded = calls.keyer.appendKey(calls.folded, markdown[start:stop])
	}
	folded := calls.folded
	var hash uint64
	read := len(folded)
	for each := len(starts) - 1; each >= 0 && len(folded)-starts[each] <= keys.longest; each-- {
		start := starts[each]
		for ; read > start; read-- {
			hash = footnoteHashStep(hash, folded[read-1])
		}
		held, ok := keys.byHash[footnoteKeyHash{length: len(folded) - start, hash: hash}]
		for ; ok && held >= 0; held = keys.keys[held].sameHash {
			key := &keys.keys[held]
			if _, done := calls.taken[held]; done || string(folded[start:]) != key.key {
				continue
			}
			if calls.taken == nil {
				calls.taken = map[int]struct{}{}
			}
			calls.taken[held] = struct{}{}
			calls.called = append(append(calls.called, key.first), key.later...)
			break
		}
	}
}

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

func (keyer *footnoteKeyer) appendKey(dst []byte, label string) []byte {
	if !allASCII(label) {
		return append(dst, keyer.caseKey(label)...)
	}
	for index := range len(label) {
		char := label[index]
		if 'a' <= char && char <= 'z' {
			char -= 'a' - 'A'
		}
		dst = append(dst, char)
	}
	return dst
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

// WithStandInDefinitions is markdown with a stand-in definition of each of labels after it: for
// each label, a blank line and the stand-in (writeStandInDefinition). A reading of it reads each
// call of those labels in markdown as a reference, where markdown read alone reads it as text:
// the read-back of a run the renderer wrote (parseInlineWithDefinitions) and the display tree of
// a block's markdown cut out of the document that defines the labels both read markdown so. The
// stand-ins are the last blocks of that reading, one footnote definition each, unless markdown
// ends in a block a definition's line continues. With no labels it is markdown.
func WithStandInDefinitions(markdown string, labels []string) string {
	if len(labels) == 0 {
		return markdown
	}
	size := len(markdown)
	for _, label := range labels {
		size += len("\n\n[^]: ") + len(standInDefinitionText) + len(label)
	}
	var full strings.Builder
	full.Grow(size)
	full.WriteString(markdown)
	for _, label := range labels {
		full.WriteString("\n\n")
		writeStandInDefinition(&full, label)
	}
	return full.String()
}

const standInDefinitionText = "x"

func writeStandInDefinition(out *strings.Builder, label string) {
	out.WriteString("[^")
	out.WriteString(escapeFootnoteLabel(label))
	out.WriteString("]: " + standInDefinitionText)
}

type footnoteReferenceParser struct{}

func (footnoteReferenceParser) Trigger() []byte { return []byte{'!', '['} }

// FootnoteLabelKey is a footnote label as the browser editor's parser compares it: with full case
// mapping, lowered and then uppercased, so `ß` matches `SS` and `İ` matches `i̇`, which simple case
// folding keeps apart. It folds label through a keyer of its own (footnoteKeyer), so the fold is
// written once; a reading that keys many labels keeps one keyer for all of them.
func FootnoteLabelKey(label string) string {
	var keyer footnoteKeyer
	return keyer.key(label)
}

var referenceLabelAttr = []byte("pmdoc-reference-label")

func (footnoteReferenceParser) Parse(parent ast.Node, block gmtext.Reader, pc parser.Context) ast.Node {
	line, segment := block.PeekLine()
	opener := 0
	if len(line) > 0 && line[0] == '!' {
		opener++
	}
	start := opener + 1
	if start+1 >= len(line) || line[opener] != '[' || line[start] != '^' {
		return nil
	}
	closure := util.FindClosure(line[start+1:], '[', ']', false, false) //nolint:staticcheck
	if closure < 0 {
		return nil
	}
	label := line[start+1 : start+1+closure]
	definitions := footnoteDefinitionsOf(pc)
	written := block.Value(gmtext.NewSegment(segment.Start+start+1, segment.Start+start+1+closure))
	definition, exact := definitions.byLabel[string(written)], true
	if definition == nil {
		definition, exact = definitions.byKey[FootnoteLabelKey(string(label))], false
	}
	if definition == nil {
		return nil
	}
	if definition.Index < 0 {
		list := definition.Parent().(*extensionast.FootnoteList)
		list.Count++
		definition.Index = list.Count
	}
	block.Advance(start + 1 + closure + 1)
	link := extensionast.NewFootnoteLink(definition.Index)
	if !exact {
		link.SetAttribute(referenceLabelAttr, string(label))
	}
	if line[0] == '!' {
		parent.AppendChild(parent, ast.NewTextSegment(gmtext.NewSegment(segment.Start, segment.Start+1)))
	}
	return link
}

type footnoteDefinitions struct {
	byLabel, byKey map[string]*extensionast.Footnote
}

var footnoteKeysKey = parser.NewContextKey()

func footnoteDefinitionsOf(pc parser.Context) footnoteDefinitions {
	if definitions, ok := pc.Get(footnoteKeysKey).(footnoteDefinitions); ok {
		return definitions
	}
	slots, _ := pc.Get(footnoteSlotsKey).([]*footnoteSlot)
	definitions := footnoteDefinitions{
		byLabel: make(map[string]*extensionast.Footnote, len(slots)),
		byKey:   make(map[string]*extensionast.Footnote, len(slots)),
	}
	for _, slot := range slots {
		definition, ok := slot.definition.(*extensionast.Footnote)
		if !ok {
			continue
		}
		if _, listed := definition.Parent().(*extensionast.FootnoteList); !listed {
			continue
		}
		if _, seen := definitions.byLabel[string(definition.Ref)]; !seen {
			definitions.byLabel[string(definition.Ref)] = definition
		}
		key := FootnoteLabelKey(string(definition.Ref))
		if _, seen := definitions.byKey[key]; !seen {
			definitions.byKey[key] = definition
		}
	}
	pc.Set(footnoteKeysKey, definitions)
	return definitions
}

type footnotes struct{}

func (footnotes) Extend(m goldmark.Markdown) {
	m.Parser().AddOptions(footnoteParserOptions()...)
}

func footnoteParserOptions() []parser.Option {
	return []parser.Option{
		parser.WithBlockParsers(util.Prioritized(frontmatterAttempt{endsContainers{footnoteDefinitionParser{nestingGuard{BlockParser: extension.NewFootnoteBlockParser()}}}}, 999)),
		parser.WithInlineParsers(util.Prioritized(footnoteReferenceParser{}, 101)),
	}
}

type footnoteDefinitionParser struct{ parser.BlockParser }

type footnoteSlot struct {
	ast.BaseBlock
	definition ast.Node
}

var (
	kindFootnoteSlot = ast.NewNodeKind("FootnoteSlot")
	footnoteSlotsKey = parser.NewContextKey()
)

func (s *footnoteSlot) Kind() ast.NodeKind { return kindFootnoteSlot }

func (s *footnoteSlot) Dump(source []byte, level int) { ast.DumpHelper(s, source, level, nil, nil) }

// Close leaves a slot where the definition is written and hands goldmark the definition from the
// document's level, where goldmark puts the list it gathers definitions in when it closes the first
// one: a list put inside a definition would leave the document with the definition that holds it,
// and goldmark reads no text in blocks outside the document. That list goes ahead of the blocks
// written, where no check of the block before another (interruptsOpenBlock) meets it while the
// document parses: goldmark put it at the document's end, between the blocks written before and
// after the definition closed.
func (p footnoteDefinitionParser) Close(node ast.Node, reader gmtext.Reader, pc parser.Context) {
	slot := &footnoteSlot{definition: node}
	node.Parent().InsertBefore(node.Parent(), node, slot)
	slots, _ := pc.Get(footnoteSlotsKey).([]*footnoteSlot)
	pc.Set(footnoteSlotsKey, append(slots, slot))
	root := node.Parent()
	for root.Parent() != nil {
		root = root.Parent()
	}
	root.AppendChild(root, node)
	p.BlockParser.Close(node, reader, pc)
	if list := node.Parent(); list != root.FirstChild() {
		root.InsertBefore(root, root.FirstChild(), list)
	}
}

func definitionsInPlace(root ast.Node, context parser.Context) {
	slots, _ := context.Get(footnoteSlotsKey).([]*footnoteSlot)
	for _, slot := range slots {
		if parent := slot.definition.Parent(); parent != nil {
			parent.RemoveChild(parent, slot.definition)
		}
		slot.Parent().ReplaceChild(slot.Parent(), slot, slot.definition)
	}
	if list, ok := root.FirstChild().(*extensionast.FootnoteList); ok {
		root.RemoveChild(root, list)
	}
}

// Open reads the definition's opener without the padding a tab split by the containers' prefix
// leaves ahead of it: goldmark's parser measures where the definition's text starts from the line
// without that padding, so it would take the label's first characters as the text (`]: def`).
func (p footnoteDefinitionParser) Open(parent ast.Node, reader gmtext.Reader, pc parser.Context) (ast.Node, parser.State) {
	_, segment := reader.PeekLine()
	offset := pc.BlockOffset()
	padded := segment.Padding > 0 && offset >= segment.Padding
	if padded {
		setPadding(reader, 0)
		pc.SetBlockOffset(offset - segment.Padding)
	}
	node, state := p.BlockParser.Open(parent, reader, pc)
	if node == nil {
		if padded {
			setPadding(reader, segment.Padding)
			pc.SetBlockOffset(offset)
		}
		return node, state
	}
	if state&parser.HasChildren != 0 {
		line, _ := reader.PeekLine()
		skip := 0
		for skip < len(line) && (line[skip] == ' ' || line[skip] == '\t') {
			skip++
		}
		if skip < len(line) && !util.IsBlank(line[skip:]) {
			reader.Advance(skip)
		}
	}
	return node, state
}
