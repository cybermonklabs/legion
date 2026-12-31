package pmdoc

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/reearth/ygo/crdt"
)

// StreamDocumentToken hashes exactly the TokenJSON bytes of fragment, replacing
// touched top-level elements with blocks. The caller holds txn and supplies
// ascending touched indexes, with one block per index.
func StreamDocumentToken(txn *crdt.Transaction, fragment *crdt.YXmlFragment, touched []int, blocks []*Node) (string, error) {
	stream := newTokenStream()
	if err := streamDocument(txn, fragment, touched, blocks, stream, nil, nil, nil); err != nil {
		return "", err
	}
	return stream.token(), nil
}

// MarkVisitor reads a mark's borrowed attributes during a streamed pass.
// The visitor must copy any value it retains.
type MarkVisitor func(markType string, attrs MarkAttrs)

// AnchorMark reports whether the mark anchors a comment, suggestion or ask.
func AnchorMark(markType string) bool { return anchorMarkTypes[markType] }

// StreamDocumentTokenAndMarks hashes the document and visits accepted marks in
// read order during the same pass. Nil wants accepts every mark.
func StreamDocumentTokenAndMarks(txn *crdt.Transaction, fragment *crdt.YXmlFragment, touched []int, blocks []*Node, wants func(string) bool, visit MarkVisitor) (string, error) {
	stream := newTokenStream()
	if err := streamDocument(txn, fragment, touched, blocks, stream, nil, wants, visit); err != nil {
		return "", err
	}
	return stream.token(), nil
}

// StreamAnchorQuotes reads only the text carrying a requested mark identity.
func StreamAnchorQuotes(txn *crdt.Transaction, fragment *crdt.YXmlFragment, keys []MarkRef) (map[MarkRef]MarkFound, error) {
	anchors := newAnchorQuotes(keys)
	if err := streamDocument(txn, fragment, nil, nil, nil, anchors, nil, nil); err != nil {
		return nil, err
	}
	return anchors.found(), nil
}

// StreamBlockToken hashes the TokenJSON span of the last pre-order holder of id.
// Empty and absent ids return found=false.
func StreamBlockToken(txn *crdt.Transaction, fragment *crdt.YXmlFragment, id string) (string, bool, error) {
	if txn == nil || fragment == nil {
		return "", false, fmt.Errorf("%w: a streamed token requires a transaction and fragment", ErrSchema)
	}
	if id == "" {
		return "", false, nil
	}
	var holder *crdt.YXmlElement
	walk := &liveWalk{intoLeaves: true}
	walk.enterElement = func(e *crdt.YXmlElement, _ int) error {
		if value, ok := e.GetAttributeValue(BlockIDAttr); ok {
			if held, _ := value.(string); held == id {
				holder = e
			}
		}
		return nil
	}
	if err := walk.fragment(fragment); err != nil {
		return "", false, err
	}
	if holder == nil {
		return "", false, nil
	}
	stream := newTokenStream()
	span := &liveWalk{intoLeaves: true}
	span.enterElement = func(e *crdt.YXmlElement, _ int) error { return stream.element(txn, e) }
	span.leaveElement = func(*crdt.YXmlElement, int, int) error { stream.closeElement(); return nil }
	span.openTextNode = func(_ int, attrs crdt.Attributes) error { stream.openText(attrs); return nil }
	span.textChunk = func(chunk string) error { stream.textChunk(chunk); return nil }
	span.closeTextNode = func(int, int) error { return stream.closeText() }
	span.prepare()
	if err := span.element(holder); err != nil {
		return "", false, err
	}
	return stream.token(), true, nil
}

func streamDocument(txn *crdt.Transaction, fragment *crdt.YXmlFragment, touched []int, blocks []*Node, stream *tokenStream, anchors *anchorQuotes, wants func(string) bool, visit MarkVisitor) error {
	if txn == nil || fragment == nil {
		return fmt.Errorf("%w: a streamed token requires a transaction and fragment", ErrSchema)
	}
	if len(touched) != len(blocks) {
		return fmt.Errorf("%w: %d touched indexes, %d blocks", ErrSchema, len(touched), len(blocks))
	}
	for index, block := range blocks {
		if block == nil {
			return fmt.Errorf("%w: touched block %d is missing", ErrSchema, index)
		}
		if block.unfilled() {
			return fmt.Errorf("%w: the streamed token hashes block %d, which this edit did not read", ErrStandIn, block.standInIndex())
		}
		if touched[index] < 0 || index > 0 && touched[index] <= touched[index-1] {
			return fmt.Errorf("%w: touched indexes are not ascending", ErrSchema)
		}
	}
	walk := &liveWalk{intoLeaves: true}
	inText := false
	var runText strings.Builder
	var marks []Mark
	buffering := false
	top, next := 0, 0
	if stream != nil {
		walk.enterElement = func(e *crdt.YXmlElement, _ int) error { return stream.element(txn, e) }
		walk.leaveElement = func(*crdt.YXmlElement, int, int) error { stream.closeElement(); return nil }
	} else if anchors != nil {
		walk.enterElement = func(e *crdt.YXmlElement, _ int) error { anchors.element(e.NodeName); return nil }
	}
	walk.openTextNode = func(_ int, attrs crdt.Attributes) error {
		if inText && next < len(touched) && touched[next] == top {
			return fmt.Errorf("%w: touched block %d is not a top-level element", ErrSchema, top)
		}
		if stream != nil {
			stream.openText(attrs)
		}
		buffering = false
		if visit == nil && (anchors == nil || walk.inLeaf > 0) {
			return nil
		}
		var err error
		if visit != nil {
			marks, err = marksOfYAttributes(marks[:0], attrs, wants)
			if err != nil {
				return err
			}
			for _, mark := range marks {
				visit(mark.Type, mark.Attrs)
			}
		}
		if anchors == nil || walk.inLeaf > 0 {
			return nil
		}
		carries, err := anchors.carriesWantedType(attrs)
		if err != nil {
			return err
		}
		runText.Reset()
		if !carries {
			marks = marks[:0]
			return nil
		}
		marks, err = marksOfYAttributes(marks[:0], attrs, nil)
		if err != nil {
			return err
		}
		buffering = anchors.wants(marks)
		return nil
	}
	walk.textChunk = func(chunk string) error {
		if stream != nil {
			stream.textChunk(chunk)
		}
		if buffering {
			runText.WriteString(chunk)
		}
		return nil
	}
	walk.closeTextNode = func(pos, end int) error {
		if stream != nil {
			if err := stream.closeText(); err != nil {
				return err
			}
		}
		if inText {
			top++
		}
		if anchors == nil || walk.inLeaf > 0 {
			return nil
		}
		anchors.node(runText.String(), pos, end, marks)
		if stream == nil && anchors.finished() {
			walk.stop = true
		}
		return nil
	}
	walk.prepare()
	if stream != nil {
		stream.writeString(`{"type":"doc"`)
		stream.content = append(stream.content, false)
	}
	var err error
	fragment.EachChild(func(_ int, child crdt.XMLNode) bool {
		switch child := child.(type) {
		case *crdt.YXmlElement:
			if next < len(touched) && touched[next] == top {
				block := blocks[next]
				next, top = next+1, top+1
				if stream != nil {
					if err = stream.node(block); err != nil {
						return false
					}
				}
				if anchors != nil {
					anchors.fromNode(block, walk.pos)
				}
				if visit != nil {
					visitBlockMarks(block, wants, visit)
				}
				walk.pos += nodeSize(block)
				return true
			}
			err = walk.element(child)
			top++
		case *crdt.YXmlText:
			inText = true
			err = walk.text(child)
			inText = false
		default:
			err = fmt.Errorf("%w: unexpected yjs child %T", ErrSchema, child)
		}
		return err == nil && !walk.stop
	})
	if err != nil {
		return err
	}
	if next < len(touched) {
		return fmt.Errorf("%w: touched index %d of %d blocks", ErrSchema, touched[next], top)
	}
	if stream != nil {
		stream.closeElement()
	}
	return nil
}

func visitBlockMarks(block *Node, wants func(string) bool, visit MarkVisitor) {
	Walk(block, func(node *Node) bool {
		for _, mark := range node.Marks {
			if wants == nil || wants(mark.Type) {
				visit(mark.Type, mark.Attrs)
			}
		}
		return true
	})
}

const (
	tokenStreamBuffer = 4 << 10
	tokenEscapeChunk  = 1 << 10
)

type tokenStream struct {
	digest    hash.Hash
	buf       []byte
	escaped   []byte
	carry     [4]byte
	carried   int
	enc       tokenEncoder
	entries   []attrEntry
	collect   func(string, any) bool
	content   []bool
	textOpen  bool
	nodeAttrs crdt.Attributes
}

func newTokenStream() *tokenStream {
	stream := &tokenStream{digest: sha256.New(), buf: make([]byte, 0, tokenStreamBuffer+6*tokenEscapeChunk)}
	stream.collect = func(key string, value any) bool {
		stream.entries = append(stream.entries, attrEntry{name: key, value: value})
		return true
	}
	return stream
}
func (s *tokenStream) token() string {
	if len(s.buf) > 0 {
		s.digest.Write(s.buf)
		s.buf = s.buf[:0]
	}
	var sum [sha256.Size]byte
	return "sha256:" + hex.EncodeToString(s.digest.Sum(sum[:0]))
}
func (s *tokenStream) writeString(value string) { s.buf = append(s.buf, value...); s.hashFull() }
func (s *tokenStream) writeByte(value byte)     { s.buf = append(s.buf, value); s.hashFull() }
func (s *tokenStream) write(value []byte)       { s.buf = append(s.buf, value...); s.hashFull() }
func (s *tokenStream) hashFull() {
	if len(s.buf) >= tokenStreamBuffer {
		s.digest.Write(s.buf)
		s.buf = s.buf[:0]
	}
}
func (s *tokenStream) quoted(value string) {
	s.writeByte('"')
	s.escape(value)
	s.endEscape()
	s.writeByte('"')
}
func (s *tokenStream) escape(chunk string) {
	for s.carried > 0 {
		for s.carried < len(s.carry) && len(chunk) > 0 && !utf8.FullRune(s.carry[:s.carried]) {
			s.carry[s.carried] = chunk[0]
			s.carried++
			chunk = chunk[1:]
		}
		if !utf8.FullRune(s.carry[:s.carried]) {
			return
		}
		_, size := utf8.DecodeRune(s.carry[:s.carried])
		s.escapePiece(string(s.carry[:size]))
		copy(s.carry[:], s.carry[size:s.carried])
		s.carried -= size
	}
	for len(chunk) > 0 {
		cut, rest := len(chunk), ""
		if cut > tokenEscapeChunk {
			cut = tokenEscapeChunk
			for cut > 0 && !utf8.RuneStart(chunk[cut]) {
				cut--
			}
			if cut == 0 {
				cut = tokenEscapeChunk
			}
			rest = chunk[cut:]
		} else if tail := incompleteTail(chunk); tail > 0 {
			copy(s.carry[:], chunk[len(chunk)-tail:])
			s.carried = tail
			cut -= tail
		}
		if cut > 0 {
			s.escapePiece(chunk[:cut])
		}
		chunk = rest
	}
}
func (s *tokenStream) endEscape() {
	for s.carried > 0 {
		_, size := utf8.DecodeRune(s.carry[:s.carried])
		s.escapePiece(string(s.carry[:size]))
		copy(s.carry[:], s.carry[size:s.carried])
		s.carried -= size
	}
}
func (s *tokenStream) escapePiece(piece string) {
	s.escaped = appendTokenString(s.escaped[:0], piece)
	s.write(s.escaped[1 : len(s.escaped)-1])
}
func incompleteTail(value string) int {
	for back := 1; back <= 3 && back <= len(value); back++ {
		lead := value[len(value)-back]
		if lead < utf8.RuneSelf {
			return 0
		}
		if lead < 0xC0 {
			continue
		}
		size := 2
		switch {
		case lead >= 0xF0:
			size = 4
		case lead >= 0xE0:
			size = 3
		case lead < 0xC2:
			return 0
		}
		if size > back {
			return back
		}
		return 0
	}
	return 0
}
func (s *tokenStream) element(txn *crdt.Transaction, element *crdt.YXmlElement) error {
	s.openChild()
	s.writeString(`{"type":`)
	s.quoted(element.NodeName)
	if err := s.attributes(txn, element); err != nil {
		return err
	}
	s.content = append(s.content, false)
	return nil
}
func (s *tokenStream) closeElement() {
	last := len(s.content) - 1
	if s.content[last] {
		s.writeByte(']')
	}
	s.content = s.content[:last]
	s.writeByte('}')
}
func (s *tokenStream) openChild() {
	if len(s.content) == 0 {
		return
	}
	last := len(s.content) - 1
	if s.content[last] {
		s.writeByte(',')
		return
	}
	s.content[last] = true
	s.writeString(`,"content":[`)
}
func (s *tokenStream) attributes(txn *crdt.Transaction, element *crdt.YXmlElement) error {
	s.entries = s.entries[:0]
	txn.EachXMLAttribute(element, s.collect)
	liveNone := nodeAttrCodecs[element.NodeName].liveNone
	for index := range s.entries {
		if none, declared := liveNone[s.entries[index].name]; declared && s.entries[index].value == none {
			s.entries[index].value = nil
		}
	}
	typ, typed := typedBlock(element.NodeName)
	if typed {
		for _, attr := range typ.Attributes {
			present := false
			for index := range s.entries {
				present = present || s.entries[index].name == attr.Name
			}
			if !present {
				if value, ok := writtenDefault(typ, attr); ok {
					s.entries = append(s.entries, attrEntry{name: attr.Name, value: value})
				}
			}
		}
	}
	kept := s.entries[:0]
	for _, entry := range s.entries {
		if tokenAttrKept(typ.Attributes, entry.name, entry.value != nil) {
			kept = append(kept, entry)
		}
	}
	s.entries = kept
	if len(s.entries) == 0 {
		return nil
	}
	slices.SortFunc(s.entries, compareAttrEntries)
	s.writeString(`,"attrs":{`)
	for index, entry := range s.entries {
		if index > 0 {
			s.writeByte(',')
		}
		s.quoted(entry.name)
		s.writeByte(':')
		if err := s.value(entry.value); err != nil {
			return err
		}
	}
	s.writeByte('}')
	return nil
}
func (s *tokenStream) value(value any) error {
	if value, ok := value.(string); ok {
		s.quoted(value)
		return nil
	}
	var err error
	s.buf, err = s.enc.value(s.buf, value)
	if err != nil {
		return err
	}
	s.hashFull()
	return nil
}
func (s *tokenStream) openText(attrs crdt.Attributes) {
	s.openChild()
	s.writeString(`{"type":"text"`)
	s.textOpen = false
	s.nodeAttrs = attrs
}
func (e *tokenEncoder) rawMarks(dst []byte, attrs crdt.Attributes) ([]byte, error) {
	e.marks, e.markRanges = e.marks[:0], e.markRanges[:0]
	for name, value := range attrs {
		raw, ok := rawMarkAttrs(value)
		if !ok {
			return dst, markAttrsRefusal(name, value)
		}
		typ := yattrToMarkName(name)
		start := len(e.entries)
		if codec, ok := markAttrCodecs[typ]; ok {
			var none CoreMarkAttrs
			_, visit := codec.visit(none, attrVisit{action: rawTokenEntries, raw: raw, entries: e.entries})
			e.entries = visit.entries
			for key, item := range raw {
				if _, declared := codec.byName[key]; !declared {
					e.entries = append(e.entries, attrEntry{name: key, value: item})
				}
			}
		} else {
			e.entries = appendMapEntries(e.entries, raw)
		}
		if err := e.encodeMark(typ, start); err != nil {
			return dst, err
		}
	}
	return e.writeMarks(dst), nil
}
func (s *tokenStream) textChunk(chunk string) {
	if !s.textOpen {
		s.textOpen = true
		s.writeString(`,"text":"`)
	}
	s.escape(chunk)
}
func (s *tokenStream) closeText() error {
	if s.textOpen {
		s.endEscape()
		s.writeByte('"')
		s.textOpen = false
	}
	if len(s.nodeAttrs) > 0 {
		var err error
		s.buf, err = s.enc.rawMarks(s.buf, s.nodeAttrs)
		if err != nil {
			return err
		}
		s.hashFull()
	}
	s.nodeAttrs = nil
	s.writeByte('}')
	return nil
}
func (s *tokenStream) node(block *Node) error {
	s.openChild()
	var err error
	s.buf, err = s.enc.node(s.buf, block)
	if err != nil {
		return err
	}
	s.hashFull()
	return nil
}
