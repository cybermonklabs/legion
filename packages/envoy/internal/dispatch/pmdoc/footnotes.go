package pmdoc

import (
	"fmt"
	"math/bits"
	"math/rand/v2"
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

// FootnoteLabelKeys is the labels a document defines, as FootnoteDefinitionLabels gives them, in
// document order, each kept under the key of its spelling, and each key under its byte length
// and hash (footnoteKeyHash), made once for the document (KeyFootnoteLabels), so that the reading
// of each block of that document (Written) folds only the calls the block writes and finds the key
// a call folds to by the length and hash of its fold, at a cost the number of keys does not change.
type FootnoteLabelKeys struct {
	labels []FootnoteLabel
	// keys is each key once, with the labels under it, in the order of the first label under each.
	keys []footnoteKey
	// byHash is, for the byte length and hash of each key, the index in keys of the last key with
	// them, from which sameHash reaches the others.
	byHash map[footnoteKeyHash]int
	// longest is the byte length of the longest key.
	longest int
}

// footnoteKey is a key of a document's labels with the index in those labels of each label under
// it: first, that of the first of them, and later, in order, those of the others, which equal it
// only up to case, since FootnoteDefinitionLabels keeps apart labels that are not equal byte for
// byte. sameHash is the index in the document's keys of the key before it with its byte length and
// hash, or -1 where none has them: two keys share both only by chance (footnoteHashBase).
type footnoteKey struct {
	key      string
	first    int
	later    []int
	sameHash int
}

// footnoteKeyHash is the byte length of a folded string and its hash: the polynomial whose
// coefficients are the string's bytes, the first byte the constant, taken at footnoteHashBase
// modulo footnoteHashModulus. The hash of a string with a byte before it is the string's hash
// times the base, plus the byte (footnoteHashStep), so a reading that walks a fold backwards has
// the hash of each suffix it has read with one step for each byte. Two strings of one length n
// that differ are two polynomials that differ, so they share a hash at n−1 of the bases at most.
type footnoteKeyHash struct {
	length int
	hash   uint64
}

// footnoteHashModulus is the Mersenne prime 2^61 − 1, modulo which footnoteKeyHash takes hashes.
const footnoteHashModulus = 1<<61 - 1

// footnoteHashBase is the base of footnoteKeyHash, drawn once for the process at random from 2 to
// footnoteHashModulus − 1, so that no document can be written whose calls fold to strings sharing
// a key's hash and not its bytes but by chance: a string of n bytes shares the hash of a key of
// its length at n−1 of the bases at most, a chance below n in 2^61.
var footnoteHashBase = 2 + rand.Uint64N(footnoteHashModulus-2)

// footnoteHashStep is the hash (footnoteKeyHash) of a string with b before it, where hash is the
// string's: hash times footnoteHashBase, plus b, modulo footnoteHashModulus. The product of two
// numbers under 2^61 is under 2^122, and 2^61 is 1 modulo the modulus, so the product's bits from
// the 61st up, added to the 61 bits under them, are the product modulo the modulus but for at most
// twice the modulus more.
func footnoteHashStep(hash uint64, b byte) uint64 {
	hi, lo := bits.Mul64(hash, footnoteHashBase)
	hash = (hi<<3 | lo>>61) + lo&footnoteHashModulus + uint64(b)
	for hash >= footnoteHashModulus {
		hash -= footnoteHashModulus
	}
	return hash
}

// footnoteHash is the hash of key (footnoteKeyHash), read from its end, as a reading of a block's
// calls reads their folds (footnoteCalls).
func footnoteHash(key string) uint64 {
	var hash uint64
	for index := len(key) - 1; index >= 0; index-- {
		hash = footnoteHashStep(hash, key[index])
	}
	return hash
}

func KeyFootnoteLabels(labels []FootnoteLabel) FootnoteLabelKeys {
	keys := FootnoteLabelKeys{
		labels: labels,
		keys:   make([]footnoteKey, 0, len(labels)),
		byHash: make(map[footnoteKeyHash]int, len(labels)),
	}
	// A label read from no markdown is keyed as the serializer spells it, which writes its calls.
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
		key := keyer.key(spelling)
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
// label spelled as the markdown its document was read from writes it (FootnoteLabel.Spelling),
// or, for a label with no spelling, as the editor's serializer writes one (writtenFootnoteLabels),
// and compared up to case (FootnoteLabelKey), as the parser resolves a reference to the definition
// whose label is spelled the same up to case: each label once, in the order of the labels, which is
// the order the document defines them in, and nil where markdown writes none. It reads markdown's
// characters, not its parse, so it also answers a label markdown writes in a call that is escaped
// or in code, which reads as text, and one markdown defines itself, whose calls resolve to that
// definition. A stand-in definition of either after markdown (WithStandInDefinitions) is one
// nothing in markdown refers to.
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
// That answers as a search of markdown folded for each label's call folded does: a spelling the
// parser read holds a `]` only after a backslash that no backslash before it takes, and the
// serializer's spelling holds no `]` and no backslash, so a label's call runs from its `[^` to the
// first `]` no backslash takes; and folding maps markdown character by character and makes or
// removes no `[`, `^`, `]` or backslash, so the fold of a call's label is the same span of markdown
// folded.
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
func (keys FootnoteLabelKeys) Written(markdown string) []FootnoteLabel {
	first := strings.Index(markdown, "[^")
	if len(keys.labels) == 0 || first < 0 {
		return nil
	}
	bound := 4 * keys.longest
	// No label within the bound runs longer than the buffer, nor than markdown after its first
	// `[^`, and a label all ASCII folds to as many bytes as it holds.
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
			// The calls opened last have the shortest labels, so those within the bound are the
			// last ones opened.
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
	// Each key is taken once, and each label is under one key, so no label repeats.
	slices.Sort(calls.called)
	labels := make([]FootnoteLabel, len(calls.called))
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

// close takes the keys that the labels a `]` at end closes fold to, of the labels markdown opens
// at starts, in order, each the end of the first one's. It folds the first label once into the
// buffer, a piece from the start of each label to that of the next and the last to end, which
// folds each label whole, since folding maps a label character by character and each piece but the
// last ends with a caret, and keeps in starts where the fold of each label starts in the buffer. It
// then walks the fold backwards from its end once, hashing each byte (footnoteHashStep), so that at
// the start of each label the hash is that of the label's fold, and looks up the fold's byte length
// and hash among the keys, up to the first label whose fold is longer than the longest key, which
// folds to no key, as do the longer ones before it. A key found so is taken where it equals the
// fold byte for byte, and not compared where the reading has taken it already.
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
