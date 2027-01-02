package pmdoc

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"math"
	"slices"
	"strconv"
	"unicode/utf8"
)

type TokenSpan struct {
	ID         string
	Start, End int
}

const tokenPiece = 16 << 10

// Token answers n's edit token, the hash of its token JSON. It hashes the JSON in pieces, so that the
// token of a large document needs no buffer of the document's size.
func (n *Node) Token() (string, error) { return writtenToken(n.writeToken) }

// Token is Node.Token for the document.
func (d ValidDocument) Token() (string, error) {
	if d.doc == nil {
		return (*Node)(nil).Token()
	}
	return writtenToken(func(out io.Writer) error { return writeToken(d.doc, out) })
}

// Tokens answers the token of the document and, by its ID, the token of each block in it. It encodes the
// document once for all of them.
func (d ValidDocument) Tokens() (document string, blocks map[string]string, err error) {
	var spans []TokenSpan
	encoded, err := d.tokenJSON(&spans)
	if err != nil {
		return "", nil, err
	}
	blocks = make(map[string]string, len(spans))
	for _, span := range spans {
		blocks[span.ID] = tokenHash(encoded[span.Start:span.End])
	}
	return tokenHash(encoded), blocks, nil
}

// BlockTokens answers, by its ID, the token of each block that ids names and the document has.
func (d ValidDocument) BlockTokens(ids ...string) (map[string]string, error) {
	tokens, named := make(map[string]string, len(ids)), make(map[string]struct{}, len(ids))
	for _, id := range ids {
		named[id] = struct{}{}
	}
	isNamed := func(id string) bool {
		_, named := named[id]
		return named && id != ""
	}
	var writer tokenWriter
	var add func(block *Node) error
	add = func(block *Node) error {
		if !isNamed(block.ID()) {
			for _, child := range block.Children {
				if err := add(child); err != nil {
					return err
				}
			}
			return nil
		}
		if !holdsBlock(block, isNamed) {
			token, err := writtenToken(func(out io.Writer) error { return writer.write(block, out) })
			tokens[block.ID()] = token
			return err
		}
		var spans []TokenSpan
		encoded, err := d.BlockTokenJSON(block, &spans)
		if err != nil {
			return err
		}
		for _, span := range spans {
			if isNamed(span.ID) {
				tokens[span.ID] = tokenHash(encoded[span.Start:span.End])
			}
		}
		return nil
	}
	if err := add(d.doc); err != nil {
		return nil, err
	}
	return tokens, nil
}

func holdsBlock(block *Node, named func(id string) bool) bool {
	holds := false
	for _, child := range block.Children {
		Walk(child, func(node *Node) bool {
			holds = holds || named(node.ID())
			return !holds
		})
	}
	return holds
}

func writtenToken(write func(io.Writer) error) (string, error) {
	hash := sha256.New()
	if err := write(hash); err != nil {
		return "", err
	}
	return tokenOf([sha256.Size]byte(hash.Sum(nil))), nil
}

func tokenHash(encoded []byte) string { return tokenOf(sha256.Sum256(encoded)) }

func tokenOf(sum [sha256.Size]byte) string {
	const prefix = "sha256:"
	var buf [len(prefix) + 2*sha256.Size]byte
	copy(buf[:], prefix)
	hex.Encode(buf[len(prefix):], sum[:])
	return string(buf[:])
}

func (d ValidDocument) tokenJSON(blocks *[]TokenSpan) ([]byte, error) {
	if d.doc == nil {
		return nil, (*Node)(nil).Validate()
	}
	return encodeTokenJSON(d.doc, blocks)
}

func encodeTokenJSON(n *Node, blocks *[]TokenSpan) ([]byte, error) {
	countToken()
	encoder := tokenEncoder{blocks: blocks}
	encoded, err := encoder.node(nil, n)
	if err != nil {
		return nil, err
	}
	return encoded, nil
}

func (n *Node) writeToken(out io.Writer) error {
	if err := n.Validate(); err != nil {
		return err
	}
	return writeToken(n, out)
}

// BlockTokenJSON answers the token JSON of block, which stands in the document, and adds to blocks where
// each block in it is written.
func (ValidDocument) BlockTokenJSON(block *Node, blocks *[]TokenSpan) ([]byte, error) {
	return encodeTokenJSON(block, blocks)
}

func writeToken(n *Node, out io.Writer) error {
	var writer tokenWriter
	if n.Type == "doc" {
		writer.buffer = make([]byte, 0, 2*tokenPiece)
	}
	return writer.write(n, out)
}

type tokenWriter struct {
	encoder tokenEncoder
	buffer  []byte
}

func (w *tokenWriter) write(n *Node, out io.Writer) error {
	countToken()
	w.encoder.out = out
	rest, err := w.encoder.node(w.buffer[:0], n)
	if err != nil {
		return err
	}
	w.buffer = rest
	_, err = out.Write(rest)
	return err
}

// SameToken reports whether left and right have one edit token. Blocks that both documents share
// cost it nothing.
func SameToken(left, right *Node) (bool, error) {
	return (&tokenComparison{}).same(left, right)
}

type tokenComparison struct {
	encoder     tokenEncoder
	left, right []byte
}

func (c *tokenComparison) same(left, right *Node) (bool, error) {
	if left == right {
		return true, nil
	}
	if left == nil || right == nil || len(left.Children) != len(right.Children) {
		return false, nil
	}
	countTreeWork(1)
	if !equalOutsideChildren(left, right, func(a, b *Node) bool { return attrsEqualButBlockID(a.Attrs, b.Attrs) }, sameMark) {
		if same, err := c.sameOutsideChildren(left, right); err != nil || !same {
			return false, err
		}
	}
	for index := range left.Children {
		if same, err := c.same(left.Children[index], right.Children[index]); err != nil || !same {
			return false, err
		}
	}
	return true, nil
}

func (c *tokenComparison) sameOutsideChildren(left, right *Node) (bool, error) {
	if left.Text != right.Text && utf8.ValidString(left.Text) && utf8.ValidString(right.Text) {
		return false, nil
	}
	var err error
	if c.left, err = c.encoder.node(c.left[:0], withoutChildren(left)); err != nil {
		return false, err
	}
	if c.right, err = c.encoder.node(c.right[:0], withoutChildren(right)); err != nil {
		return false, err
	}
	return bytes.Equal(c.left, c.right), nil
}

func withoutChildren(n *Node) *Node {
	return &Node{Type: n.Type, Attrs: n.Attrs, Text: n.Text, Marks: n.Marks}
}

type tokenEncoder struct {
	out        io.Writer
	blocks     *[]TokenSpan
	entries    []attrEntry
	marks      []byte
	markRanges []tokenRange
}

type tokenRange struct {
	start, end int
}

func (e *tokenEncoder) node(dst []byte, n *Node) ([]byte, error) {
	span := -1
	if e.blocks != nil {
		if id := n.ID(); id != "" {
			span = len(*e.blocks)
			*e.blocks = append(*e.blocks, TokenSpan{ID: id, Start: len(dst)})
		}
	}
	dst = append(dst, `{"type":`...)
	dst = appendTokenString(dst, n.Type)
	var err error
	if start := e.pushNodeEntries(n.Type, n.Attrs); len(e.entries) > start {
		dst = append(dst, `,"attrs":`...)
		if dst, err = e.object(dst, start); err != nil {
			return dst, err
		}
	}
	if len(n.Children) > 0 {
		dst = append(dst, `,"content":[`...)
		for index, child := range n.Children {
			if index > 0 {
				dst = append(dst, ',')
			}
			if dst, err = e.node(dst, child); err != nil {
				return dst, err
			}
			if dst, err = e.flush(dst); err != nil {
				return dst, err
			}
		}
		dst = append(dst, ']')
	}
	if n.Text != "" {
		dst = append(dst, `,"text":`...)
		if dst, err = e.text(dst, n.Text); err != nil {
			return dst, err
		}
	}
	if len(n.Marks) > 0 {
		if dst, err = e.nodeMarks(dst, n.Marks); err != nil {
			return dst, err
		}
	}
	dst = append(dst, '}')
	if span >= 0 {
		(*e.blocks)[span].End = len(dst)
	}
	return dst, nil
}

func (e *tokenEncoder) flush(dst []byte) ([]byte, error) {
	if e.out == nil || len(dst) < tokenPiece {
		return dst, nil
	}
	_, err := e.out.Write(dst)
	return dst[:0], err
}

func (e *tokenEncoder) text(dst []byte, s string) ([]byte, error) {
	dst = append(dst, '"')
	for e.out != nil && len(s) > tokenPiece {
		cut := runeStartBefore(s, tokenPiece)
		dst = appendTokenText(dst, s[:cut])
		s = s[cut:]
		var err error
		if dst, err = e.flush(dst); err != nil {
			return dst, err
		}
	}
	return append(appendTokenText(dst, s), '"'), nil
}

func runeStartBefore(s string, cut int) int {
	for back := range utf8.UTFMax {
		if utf8.RuneStart(s[cut-back]) {
			return cut - back
		}
	}
	return cut
}

func (e *tokenEncoder) nodeMarks(dst []byte, marks []Mark) ([]byte, error) {
	dst = append(dst, `,"marks":[`...)
	var err error
	e.marks, e.markRanges = e.marks[:0], e.markRanges[:0]
	for _, mark := range marks {
		start := len(e.marks)
		if e.marks, err = e.mark(e.marks, mark); err != nil {
			return dst, err
		}
		e.markRanges = append(e.markRanges, tokenRange{start: start, end: len(e.marks)})
	}
	slices.SortFunc(e.markRanges, func(left, right tokenRange) int {
		return bytes.Compare(e.marks[left.start:left.end], e.marks[right.start:right.end])
	})
	for index, encoded := range e.markRanges {
		if index > 0 {
			dst = append(dst, ',')
		}
		dst = append(dst, e.marks[encoded.start:encoded.end]...)
	}
	return append(dst, ']'), nil
}

func (e *tokenEncoder) mark(dst []byte, mark Mark) ([]byte, error) {
	dst = append(dst, `{"type":`...)
	dst = appendTokenString(dst, mark.Type)
	start := len(e.entries)
	e.entries = mark.Attrs.appendEntries(e.entries, mark.Type, tokenAttrsOnly)
	e.filterEntries(start, func(entry attrEntry) bool {
		return entry.kind != tokenBoxed || entry.value != nil
	})
	if len(e.entries) > start {
		dst = append(dst, `,"attrs":`...)
		var err error
		if dst, err = e.object(dst, start); err != nil {
			return dst, err
		}
	}
	return append(dst, '}'), nil
}

func (e *tokenEncoder) pushNodeEntries(nodeType string, attrs Attrs) (start int) {
	start = len(e.entries)
	server := typedAttributesOf(nodeType)
	e.entries = attrs.appendCoreEntries(e.entries, nodeType, tokenAttrsOnly, false)
	e.filterEntries(start, func(entry attrEntry) bool {
		return tokenAttrKept(server, entry.name, entry.kind != tokenBoxed || entry.value != nil)
	})
	for _, values := range [...]map[string]any{attrs.Block, attrs.carried} {
		for name, value := range values {
			if tokenAttrKept(server, name, value != nil) {
				e.entries = append(e.entries, attrEntry{name: name, value: value})
			}
		}
	}
	return start
}

func (e *tokenEncoder) filterEntries(start int, keep func(attrEntry) bool) {
	end := start
	for index := start; index < len(e.entries); index++ {
		if keep(e.entries[index]) {
			if end != index {
				e.entries[end] = e.entries[index]
			}
			end++
		}
	}
	clear(e.entries[end:])
	e.entries = e.entries[:end]
}

func (e *tokenEncoder) pushEntries(attrs map[string]any) (start int) {
	start = len(e.entries)
	for name, value := range attrs {
		if value != nil {
			e.entries = append(e.entries, attrEntry{name: name, value: value})
		}
	}
	return start
}

func (e *tokenEncoder) object(dst []byte, start int) ([]byte, error) {
	slices.SortFunc(e.entries[start:], compareAttrEntries)
	dst = append(dst, '{')
	end := len(e.entries)
	for index := start; index < end; index++ {
		if index > start {
			dst = append(dst, ',')
		}
		entry := e.entries[index]
		dst = appendTokenString(dst, entry.name)
		dst = append(dst, ':')
		var err error
		switch entry.kind {
		case tokenString:
			dst = appendTokenString(dst, entry.text)
		case tokenNumber:
			dst = appendTokenFloat(dst, entry.number)
		default:
			dst, err = e.value(dst, entry.value)
		}
		if err != nil {
			return dst, err
		}
	}
	clear(e.entries[start:end])
	e.entries = e.entries[:start]
	return append(dst, '}'), nil
}

func (e *tokenEncoder) value(dst []byte, value any) ([]byte, error) {
	switch v := value.(type) {
	case nil:
		return append(dst, "null"...), nil
	case string:
		return appendTokenString(dst, v), nil
	case bool:
		return strconv.AppendBool(dst, v), nil
	case float64:
		return appendTokenFloat(dst, v), nil
	case int:
		return appendTokenFloat(dst, float64(v)), nil
	case int64:
		return appendTokenFloat(dst, float64(v)), nil
	case float32:
		return appendTokenFloat(dst, float64(v)), nil
	case []string:
		dst = append(dst, '[')
		for index, item := range v {
			if index > 0 {
				dst = append(dst, ',')
			}
			dst = appendTokenString(dst, item)
		}
		return append(dst, ']'), nil
	case []any:
		dst = append(dst, '[')
		for index, item := range v {
			if index > 0 {
				dst = append(dst, ',')
			}
			var err error
			if dst, err = e.value(dst, item); err != nil {
				return dst, err
			}
		}
		return append(dst, ']'), nil
	case []float64:
		dst = append(dst, '[')
		for i, n := range v {
			if i > 0 {
				dst = append(dst, ',')
			}
			dst = appendTokenFloat(dst, n)
		}
		return append(dst, ']'), nil
	case BlockValues:
		return e.object(dst, e.pushEntries(v))
	case map[string]any:
		return e.object(dst, e.pushEntries(v))
	default:
		if replacement, changed := jsonAttrValue(v); changed {
			value = replacement
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			return dst, err
		}
		return append(dst, encoded...), nil
	}
}

func appendTokenString(dst []byte, s string) []byte {
	return append(appendTokenText(append(dst, '"'), s), '"')
}

func appendTokenText(dst []byte, s string) []byte {
	const hex = "0123456789abcdef"
	written := 0
	for index := 0; index < len(s); {
		if c := s[index]; c < utf8.RuneSelf {
			index++
			if c >= 0x20 && c != '"' && c != '\\' && c != '<' && c != '>' && c != '&' {
				continue
			}
			dst = append(dst, s[written:index-1]...)
			switch c {
			case '"', '\\':
				dst = append(dst, '\\', c)
			case '\b':
				dst = append(dst, `\b`...)
			case '\f':
				dst = append(dst, `\f`...)
			case '\n':
				dst = append(dst, `\n`...)
			case '\r':
				dst = append(dst, `\r`...)
			case '\t':
				dst = append(dst, `\t`...)
			default:
				dst = append(dst, '\\', 'u', '0', '0', hex[c>>4], hex[c&0xf])
			}
			written = index
			continue
		}
		r, size := utf8.DecodeRuneInString(s[index:])
		index += size
		switch {
		case r == utf8.RuneError && size == 1:
			dst = append(dst, s[written:index-1]...)
			dst = append(dst, "\ufffd"...)
			written = index
		case r == '\u2028':
			dst = append(dst, s[written:index-size]...)
			dst = append(dst, `\u2028`...)
			written = index
		case r == '\u2029':
			dst = append(dst, s[written:index-size]...)
			dst = append(dst, `\u2029`...)
			written = index
		}
	}
	return append(dst, s[written:]...)
}

func appendTokenFloat(dst []byte, f float64) []byte {
	if f == 0 {
		return append(dst, '0')
	}
	return appendJSONFloat(dst, f)
}

func appendJSONFloat(dst []byte, f float64) []byte {
	if nonfiniteAttrNumber(f) {
		return append(dst, "null"...)
	}
	format := byte('f')
	if abs := math.Abs(f); abs != 0 && (abs < 1e-6 || abs >= 1e21) {
		format = 'e'
	}
	dst = strconv.AppendFloat(dst, f, format, -1, 64)
	if format == 'e' {
		if n := len(dst); n >= 4 && dst[n-4] == 'e' && dst[n-3] == '-' && dst[n-2] == '0' {
			dst[n-2] = dst[n-1]
			dst = dst[:n-1]
		}
	}
	return dst
}

func typedAttributesOf(nodeType string) BlockAttributes {
	typ, _ := typedBlock(nodeType)
	return typ.Attributes
}

func tokenAttrKept(server BlockAttributes, name string, held bool) bool {
	return held && name != BlockIDAttr && !server.Get(name).Server
}

type tokenMark struct {
	Type  string         `json:"type"`
	Attrs map[string]any `json:"attrs,omitempty"`
}

func tokenAttrs(nodeType string, attrs Attrs) map[string]any {
	server := typedAttributesOf(nodeType)
	out := make(map[string]any)
	attrs.BlockID = Attr[string]{}
	for _, attr := range attrs.appendEntries(nil, nodeType, false) {
		if tokenAttrKept(server, attr.name, attr.value != nil) {
			out[attr.name] = canonicalTokenValue(attr.value)
		}
	}
	return out
}

func canonicalAttrs(attrs map[string]any) map[string]any {
	for name, value := range attrs {
		if value == nil {
			delete(attrs, name)
		} else {
			attrs[name] = canonicalTokenValue(value)
		}
	}
	return jsonSafeAttrs(attrs)
}

func canonicalTokenValue(value any) any {
	switch v := value.(type) {
	case int:
		return float64(v)
	case int64:
		return float64(v)
	case float32:
		return float64(v)
	case []string:
		out := make([]any, len(v))
		for index := range v {
			out[index] = v[index]
		}
		return out
	case []any:
		out := make([]any, len(v))
		for index := range v {
			out[index] = canonicalTokenValue(v[index])
		}
		return out
	case BlockValues:
		return canonicalMap(v)
	case map[string]any:
		return canonicalMap(v)
	default:
		return v
	}
}

func canonicalMap(raw map[string]any) map[string]any {
	out := make(map[string]any, len(raw))
	for name, value := range raw {
		if value != nil {
			out[name] = canonicalTokenValue(value)
		}
	}
	return out
}
