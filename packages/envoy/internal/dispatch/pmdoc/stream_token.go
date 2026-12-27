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

// StreamDocumentToken is the document token of the tree fragment holds, with its top-level block
// touched[i] replaced by blocks[i]: "sha256:" and the lowercase hex SHA-256 of exactly the bytes
// ValidDocument.TokenJSON writes for that document.
//
// It streams: the document's opening, each top-level block's encoding and the separators go into
// one hasher as the pass reaches them. A touched block is encoded from its node by the token
// encoder; every other one straight from its Yjs element, its attributes walked by the
// transaction's attribute walk and its text read by ReadUnshared's rules, so the pass builds no
// Node, holds no block and allocates nothing in proportion to the document: a text run of any
// length is hashed through a bounded buffer rather than copied.
//
// touched is ascending, with one node in blocks for each index in it, and names top-level blocks
// alone: a touched index inside a top-level text is refused. The error is the token encoder's for
// that document, or the refusal the read gives (an embed ReadUnshared refuses, a mark whose
// attributes are no object).
//
// The token stays "sha256:" and the hex of the hash of those bytes, and no other: deployed clients
// hold tokens across releases as edit preconditions, so a single byte of difference refuses every
// edit.
func StreamDocumentToken(txn *crdt.Transaction, fragment *crdt.YXmlFragment, touched []int, blocks []*Node) (string, error) {
	return CurrentSchemaContext().StreamDocumentToken(txn, fragment, touched, blocks)
}

func (c SchemaContext) StreamDocumentToken(txn *crdt.Transaction, fragment *crdt.YXmlFragment, touched []int, blocks []*Node) (string, error) {
	stream := c.manifest.newTokenStream()
	if err := streamDocument(txn, fragment, touched, blocks, stream, nil, nil, nil); err != nil {
		return "", err
	}
	return stream.token(), nil
}

// StreamAnchorQuotes is the quote, range and attributes of each mark identity in keys, as
// FindMarks reads them over the whole tree, taken in one streamed pass of the document at a cost in
// proportion to the anchored text alone. A key no text run carries is absent from the answer, as
// FindMarks leaves an orphan out.
func StreamAnchorQuotes(txn *crdt.Transaction, fragment *crdt.YXmlFragment, keys []MarkRef) (map[MarkRef]MarkFound, error) {
	anchors := newAnchorQuotes(keys)
	if err := streamDocument(txn, fragment, nil, nil, nil, anchors, nil, nil); err != nil {
		return nil, err
	}
	return anchors.found(), nil
}

// MarkVisitor takes one mark of a document, in document order: its type and its attributes as the
// document holds them, which the visitor reads and does not keep - the pass hands it the mark's
// own values, copying nothing, and the next mark may reuse what it holds. A node's marks arrive in
// the order a read of that node puts them in (sortMarks), so the sequence is the one a walk of the
// document's nodes over their Marks gives.
type MarkVisitor func(markType string, attrs MarkAttrs)

// AnchorMark reports whether a mark of type markType anchors a record to the text it covers: a
// comment, a suggestion or an ask.
func AnchorMark(markType string) bool {
	return anchorMarkTypes[markType]
}

// StreamDocumentTokenAndMarks is StreamDocumentToken and, in the same pass, every mark the
// document's text carries of a type wants accepts, every mark where wants is nil, handed to visit
// in document order: a write that weighs its anchor marks (docs' anchorText) takes both from one
// walk of the document, at no cost in proportion to its text. A run carrying no mark wants
// accepts is decoded for nothing, so a pass for the anchor marks (AnchorMark) costs a document of
// links nothing for them.
//
// The marks are the marks of the document the token is of: a touched block's are its node's, and
// every other block's are read from the live text's formatting, as a read of that text would
// build them.
func StreamDocumentTokenAndMarks(txn *crdt.Transaction, fragment *crdt.YXmlFragment, touched []int, blocks []*Node, wants func(markType string) bool, visit MarkVisitor) (string, error) {
	return CurrentSchemaContext().StreamDocumentTokenAndMarks(txn, fragment, touched, blocks, wants, visit)
}

func (c SchemaContext) StreamDocumentTokenAndMarks(txn *crdt.Transaction, fragment *crdt.YXmlFragment, touched []int, blocks []*Node, wants func(markType string) bool, visit MarkVisitor) (string, error) {
	stream := c.manifest.newTokenStream()
	if err := streamDocument(txn, fragment, touched, blocks, stream, nil, wants, visit); err != nil {
		return "", err
	}
	return stream.token(), nil
}

// StreamBlockToken is a block precondition's token: "sha256:" and the hex SHA-256 of the token
// span of the last node in pre-order whose block id is id, encoded from that node alone, which is
// the span a read of the whole document hashes for that block (EncodeTokenJSON's blocks). It
// answers false where no node carries the id.
func StreamBlockToken(txn *crdt.Transaction, fragment *crdt.YXmlFragment, id string) (string, bool, error) {
	return CurrentSchemaContext().StreamBlockToken(txn, fragment, id)
}

func (c SchemaContext) StreamBlockToken(txn *crdt.Transaction, fragment *crdt.YXmlFragment, id string) (string, bool, error) {
	if id == "" {
		// A node with no block id carries no span, so no span is the empty id's.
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
	stream := c.manifest.newTokenStream()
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

// streamDocument is one streaming pass over the document fragment holds, feeding the token stream,
// the anchor quotes and the mark visitor it was given, any of which may be absent; the visitor
// takes the marks of the types wants accepts, every mark where wants is nil.
func streamDocument(txn *crdt.Transaction, fragment *crdt.YXmlFragment, touched []int, blocks []*Node, stream *tokenStream, anchors *anchorQuotes, wants func(markType string) bool, visit MarkVisitor) error {
	if txn == nil {
		return fmt.Errorf("%w: a streamed token requires a transaction", ErrSchema)
	}
	if len(touched) != len(blocks) {
		return fmt.Errorf("%d touched indexes, %d blocks", len(touched), len(blocks))
	}
	// A touched block is hashed from its node, and a stand-in holds none of its block's content.
	for _, block := range blocks {
		if block.Unfilled() {
			index, _ := block.LiveIndex()
			return fmt.Errorf("%w: the streamed token hashes block %d, which this edit did not read", ErrStandIn, index)
		}
	}
	walk := &liveWalk{intoLeaves: true}
	// inText says the walk is inside a top-level text, whose runs are top-level nodes of their
	// own: a touched index names one of them, which no caller can replace.
	inText := false
	var runText strings.Builder
	var marks []Mark
	buffering := false
	top, next := 0, 0

	if stream != nil {
		walk.enterElement = func(e *crdt.YXmlElement, _ int) error { return stream.element(txn, e) }
		walk.leaveElement = func(*crdt.YXmlElement, int, int) error { stream.closeElement(); return nil }
	}
	walk.openTextNode = func(pos int, attrs crdt.Attributes) error {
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
			if marks, err = marksOfYAttributes(marks[:0], attrs, wants); err != nil {
				return err
			}
			for _, mark := range marks {
				visit(mark.Type, mark.Attrs)
			}
		}
		if anchors == nil || walk.inLeaf > 0 {
			return nil
		}
		// A pass that collects quotes reads a node's marks only where one may be wanted: decoding
		// every formatted run would cost in proportion to the document's text.
		carries, err := anchors.carriesWantedType(attrs)
		if err != nil {
			return err
		}
		runText.Reset()
		if !carries {
			marks = marks[:0]
			return nil
		}
		if marks, err = marksOfYAttributes(marks[:0], attrs, nil); err != nil {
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
			// The token needs the rest of the document; the quotes do not.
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
		switch c := child.(type) {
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
			err = walk.element(c)
			top++
		case *crdt.YXmlText:
			inText = true
			err = walk.text(c)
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
		return fmt.Errorf("touched index %d of %d blocks", touched[next], top)
	}
	if stream != nil {
		stream.closeDocument()
	}
	return nil
}

// visitBlockMarks hands visit every mark of a type wants accepts, every mark where wants is nil, of
// a block the pass holds as a node, a touched block, in document order: the marks a walk of that
// block's nodes reads, which is what the pass reports of a block it streams from the live document.
func visitBlockMarks(block *Node, wants func(markType string) bool, visit MarkVisitor) {
	Walk(block, func(node *Node) bool {
		for _, mark := range node.Marks {
			if wants == nil || wants(mark.Type) {
				visit(mark.Type, mark.Attrs)
			}
		}
		return true
	})
}

// tokenStreamBuffer is how many bytes the stream holds before it hashes them, and
// tokenEscapeChunk how much of a text run it escapes at a time: both bound what the pass holds,
// whatever the document's longest text.
const (
	tokenStreamBuffer = 4 << 10
	tokenEscapeChunk  = 1 << 10
)

// tokenStream writes a document's token representation into a hasher, byte for byte what
// EncodeTokenJSON writes into a buffer, through a bounded one. It keeps the token encoder for the
// parts a node already in hand is encoded with - a touched block, a text node's marks and an
// attribute value that is no string - and streams the rest.
type tokenStream struct {
	digest hash.Hash
	buf    []byte
	// escaped holds one chunk's escape, and carry the bytes of an incomplete UTF-8 sequence a
	// chunk ended with, which the next chunk completes.
	escaped []byte
	carry   [4]byte
	carried int
	// enc encodes the nodes and values a stream does not write itself; its own scratch is reused
	// by every node of the pass.
	enc     tokenEncoder
	entries []attrEntry
	// collect is the one closure the attribute walk is handed, made once.
	collect func(key string, value any) bool
	// content holds, for each node the stream has open, whether it has written a content item, so
	// a node's content array is opened by its first child and closed with the node.
	content []bool
	// textOpen says the text node open has written its text field, and nodeAttrs is that node's
	// live attribute set, which its marks are written from, raw, when it closes (rawMarks).
	textOpen  bool
	nodeAttrs crdt.Attributes
}

func newTokenStream() *tokenStream {
	return active.Load().newTokenStream()
}

func (m *compiledManifest) newTokenStream() *tokenStream {
	stream := &tokenStream{
		digest: sha256.New(),
		buf:    make([]byte, 0, tokenStreamBuffer+6*tokenEscapeChunk),
		enc:    tokenEncoder{manifest: m},
	}
	stream.collect = func(key string, value any) bool {
		stream.entries = append(stream.entries, attrEntry{name: key, value: value})
		return true
	}
	return stream
}

// token is the token of everything written so far: "sha256:" and the lowercase hex of the hash, as
// a document token is written.
func (s *tokenStream) token() string {
	if len(s.buf) > 0 {
		s.digest.Write(s.buf)
		s.buf = s.buf[:0]
	}
	var sum [sha256.Size]byte
	return "sha256:" + hex.EncodeToString(s.digest.Sum(sum[:0]))
}

func (s *tokenStream) writeString(value string) {
	s.buf = append(s.buf, value...)
	s.hashFull()
}

func (s *tokenStream) writeByte(value byte) {
	s.buf = append(s.buf, value)
	s.hashFull()
}

func (s *tokenStream) write(value []byte) {
	s.buf = append(s.buf, value...)
	s.hashFull()
}

func (s *tokenStream) hashFull() {
	if len(s.buf) >= tokenStreamBuffer {
		s.digest.Write(s.buf)
		s.buf = s.buf[:0]
	}
}

// quoted writes value as appendTokenString writes it, quotes and all.
func (s *tokenStream) quoted(value string) {
	s.writeByte('"')
	s.escape(value)
	s.endEscape()
	s.writeByte('"')
}

// escape writes chunk's JSON escape, byte for byte what appendTokenString writes for the whole
// string its chunks make: it escapes the chunk a bounded piece at a time, and carries an
// incomplete UTF-8 sequence at the chunk's end to the next chunk, so a sequence an item split
// reads as the rune it is and never as the stray bytes of its halves.
func (s *tokenStream) escape(chunk string) {
	for s.carried > 0 {
		for s.carried < len(s.carry) && len(chunk) > 0 && !utf8.FullRune(s.carry[:s.carried]) {
			s.carry[s.carried] = chunk[0]
			s.carried++
			chunk = chunk[1:]
		}
		if !utf8.FullRune(s.carry[:s.carried]) {
			// The chunk is spent and the sequence is still short.
			return
		}
		_, size := utf8.DecodeRune(s.carry[:s.carried])
		s.escapePiece(string(s.carry[:size]))
		copy(s.carry[:], s.carry[size:s.carried])
		s.carried -= size
	}
	for len(chunk) > 0 {
		// rest is what is left of the chunk once the piece is written: the bytes a chunk longer
		// than a piece keeps for the next pass, and none where the piece and the carry take the
		// whole of it, which ends the loop.
		cut, rest := len(chunk), ""
		if cut > tokenEscapeChunk {
			cut = tokenEscapeChunk
			// Cut no rune in half: a cut inside one would write each of its bytes as the
			// replacement character, which the whole string does not.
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

// endEscape writes what a string's last chunk carried: bytes that begin a sequence nothing
// completes, which appendTokenString writes as one replacement character each.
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

// incompleteTail is how many bytes at the end of value begin a UTF-8 sequence the bytes after
// value would complete: 0 where value ends in a whole rune or in a byte that begins no sequence,
// which reads as the replacement character wherever it stands.
func incompleteTail(value string) int {
	for back := 1; back <= 3 && back <= len(value); back++ {
		lead := value[len(value)-back]
		if lead < utf8.RuneSelf {
			return 0
		}
		if lead < 0xC0 {
			// A continuation byte: the sequence's lead is further back.
			continue
		}
		size := 2
		switch {
		case lead >= 0xF0:
			size = 4
		case lead >= 0xE0:
			size = 3
		case lead < 0xC2:
			// No rune begins with it, so it is a stray byte wherever it stands.
			return 0
		}
		if size > back {
			return back
		}
		return 0
	}
	return 0
}

// element opens an element's encoding: its type and its attributes, the content its children open
// and the brace closeElement writes.
func (s *tokenStream) element(txn *crdt.Transaction, e *crdt.YXmlElement) error {
	s.openChild()
	s.writeString(`{"type":`)
	s.quoted(e.NodeName)
	if err := s.attributes(txn, e); err != nil {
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

// closeDocument ends the document's own node, which no element opened.
func (s *tokenStream) closeDocument() {
	s.closeElement()
}

// openChild writes the separator before a node's next child, opening the content array where it is
// the first. A node encoded on its own, a block's span, has no enclosing node and so no separator.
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

// attributes writes an element's attrs field: the attributes the transaction's walk gives, each
// passed through the reader's own rules before the token's filter - a live value liveNulls names
// reads as nil and so is left out, and a typed block's written defaults the element lacks are
// added - in the order encoding/json writes a map's keys.
func (s *tokenStream) attributes(txn *crdt.Transaction, e *crdt.YXmlElement) error {
	s.entries = s.entries[:0]
	txn.EachXMLAttribute(e, s.collect)
	for _, declaration := range nodeAttrCodecs[e.NodeName].decls {
		if declaration.liveNone == nil {
			continue
		}
		for index := range s.entries {
			if s.entries[index].name == declaration.name && s.entries[index].value == declaration.liveNone {
				s.entries[index].value = nil
			}
		}
	}
	if typ, typed := s.enc.manifest.typedBlock(e.NodeName); typed {
		for _, attr := range typ.Attributes {
			present := false
			for index := range s.entries {
				present = present || s.entries[index].name == attr.Name
			}
			if present {
				continue
			}
			if value, ok := s.enc.manifest.writtenDefault(typ, attr); ok {
				s.entries = append(s.entries, attrEntry{name: attr.Name, value: value})
			}
		}
	}
	server := s.enc.manifest.typedAttributesOf(e.NodeName)
	kept := s.entries[:0]
	for _, entry := range s.entries {
		if tokenAttrKept(server, entry.name, entry.value != nil) {
			kept = append(kept, entry)
		}
	}
	s.entries = kept
	if len(s.entries) == 0 {
		return nil
	}
	slices.SortFunc(s.entries, compareAttrEntries)
	s.writeString(`,"attrs":`)
	s.writeByte('{')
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

// value writes one attribute value: a string streams, as a text run does, and every other value is
// what the token encoder writes of it, which no document holds in proportion to its size.
func (s *tokenStream) value(value any) error {
	if text, ok := value.(string); ok {
		s.quoted(text)
		return nil
	}
	var err error
	if s.buf, err = s.enc.value(s.buf, value); err != nil {
		return err
	}
	s.hashFull()
	return nil
}

// openText opens a text node's encoding, whose text field its first chunk writes: a node with no
// text, an empty string embed, writes none, as the encoder leaves an empty text out.
func (s *tokenStream) openText(attrs crdt.Attributes) {
	s.openChild()
	s.writeString(`{"type":"text"`)
	s.textOpen = false
	s.nodeAttrs = attrs
}

// rawMarks writes the marks of a live text run whose attributes are attrs, byte for byte what
// nodeMarks writes of the marks a read decodes of them (marksOfYAttributes), from the raw values
// as they stand: no mark is decoded, so a run of marked text costs the token no allocation of its
// own, whatever the document's links. A value that is no object is the refusal a read gives it.
func (e *tokenEncoder) rawMarks(dst []byte, attrs crdt.Attributes) ([]byte, error) {
	e.marks, e.markRanges = e.marks[:0], e.markRanges[:0]
	for name, value := range attrs {
		raw, ok := rawMarkAttrs(value)
		if !ok {
			return dst, markAttrsRefusal(name, value)
		}
		typ := yattrToMarkName(name)
		start := len(e.entries)
		if c, ok := markAttrCodecs[typ]; ok {
			var none CoreMarkAttrs
			_, v := c.visit(none, attrVisit{action: rawTokenEntries, raw: raw, entries: e.entries})
			e.entries = v.entries
			for key, item := range raw {
				if _, declared := c.byName[key]; !declared {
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
		if s.buf, err = s.enc.rawMarks(s.buf, s.nodeAttrs); err != nil {
			return err
		}
		s.hashFull()
	}
	s.nodeAttrs = nil
	s.writeByte('}')
	return nil
}

// node writes a block the caller holds as a node, encoded by the token encoder: a touched block,
// whose tree the edit changed, is the one block a streamed token encodes from a Node.
func (s *tokenStream) node(block *Node) error {
	s.openChild()
	var err error
	if s.buf, err = s.enc.node(s.buf, block); err != nil {
		return err
	}
	s.hashFull()
	return nil
}
