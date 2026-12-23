package pmdoc

import (
	"bytes"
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
	return keyFootnoteLabels(labels, true)
}

// keyFootnoteSources is KeyFootnoteLabels of labels as a parse's source bytes spell them
// (sourceFootnoteLabels): each is keyed as it stands, since those bytes are the call's own
// spelling, where a decoded label is keyed as the renderer escapes it.
func keyFootnoteSources(labels []string) FootnoteLabelKeys {
	return keyFootnoteLabels(labels, false)
}

func keyFootnoteLabels(labels []string, escape bool) FootnoteLabelKeys {
	keys := FootnoteLabelKeys{
		labels: labels,
		keys:   make([]footnoteKey, 0, len(labels)),
		byHash: make(map[footnoteKeyHash]int, len(labels)),
	}
	var keyer footnoteKeyer
	for index, label := range labels {
		if escape {
			label = escapeFootnoteLabel(label)
		}
		key := keyer.key(label)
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

func allASCII[T string | []byte](value T) bool {
	for index := range len(value) {
		if value[index] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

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
	written := block.Value(gmtext.NewSegment(segment.Start+start+1, segment.Start+start+1+closure))
	definition, exact := footnoteParseOf(pc).definition(written, label)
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

type footnoteParse struct {
	slots       []*footnoteSlot
	definitions footnoteDefinitions
}

var footnoteParseKey = parser.NewContextKey()

func footnoteParseOf(pc parser.Context) *footnoteParse {
	if parse, ok := pc.Get(footnoteParseKey).(*footnoteParse); ok {
		return parse
	}
	parse := &footnoteParse{}
	pc.Set(footnoteParseKey, parse)
	return parse
}

type footnoteDefinitions struct {
	scanned        int
	byLabel, byKey map[string]*extensionast.Footnote
}

const footnoteScannedReferences = 4

func (p *footnoteParse) definition(written, label []byte) (*extensionast.Footnote, bool) {
	definitions := &p.definitions
	if definitions.byLabel == nil && definitions.scanned < footnoteScannedReferences && allASCII(label) {
		definitions.scanned++
		return p.scan(written, label)
	}
	if definitions.byLabel == nil {
		p.keyDefinitions()
	}
	if definition := definitions.byLabel[string(written)]; definition != nil {
		return definition, true
	}
	return definitions.byKey[FootnoteLabelKey(string(label))], false
}

func (p *footnoteParse) scan(written, label []byte) (*extensionast.Footnote, bool) {
	for _, slot := range p.slots {
		if definition := listedDefinition(slot); definition != nil && string(definition.Ref) == string(written) {
			return definition, true
		}
	}
	for _, slot := range p.slots {
		definition := listedDefinition(slot)
		if definition == nil {
			continue
		}
		if allASCII(definition.Ref) {
			if bytes.EqualFold(definition.Ref, label) {
				return definition, false
			}
		} else if FootnoteLabelKey(string(definition.Ref)) == FootnoteLabelKey(string(label)) {
			return definition, false
		}
	}
	return nil, false
}

// keyDefinitions builds the parse's maps of its definitions (footnoteDefinitions).
func (p *footnoteParse) keyDefinitions() {
	definitions := &p.definitions
	definitions.byLabel = make(map[string]*extensionast.Footnote, len(p.slots))
	definitions.byKey = make(map[string]*extensionast.Footnote, len(p.slots))
	for _, slot := range p.slots {
		definition := listedDefinition(slot)
		if definition == nil {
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
}

// listedDefinition is the definition slot stands for where goldmark listed it, and nil otherwise.
func listedDefinition(slot *footnoteSlot) *extensionast.Footnote {
	definition, ok := slot.definition.(*extensionast.Footnote)
	if !ok {
		return nil
	}
	if _, listed := definition.Parent().(*extensionast.FootnoteList); !listed {
		return nil
	}
	return definition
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

var kindFootnoteSlot = ast.NewNodeKind("FootnoteSlot")

func (s *footnoteSlot) Kind() ast.NodeKind { return kindFootnoteSlot }

func (s *footnoteSlot) Dump(source []byte, level int) { ast.DumpHelper(s, source, level, nil, nil) }

func (p footnoteDefinitionParser) Close(node ast.Node, reader gmtext.Reader, pc parser.Context) {
	slot := &footnoteSlot{definition: node}
	node.Parent().InsertBefore(node.Parent(), node, slot)
	parse := footnoteParseOf(pc)
	parse.slots = append(parse.slots, slot)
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
	var slots []*footnoteSlot
	if parse, ok := context.Get(footnoteParseKey).(*footnoteParse); ok {
		slots = parse.slots
	}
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
