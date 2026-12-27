package pmdoc

import (
	"bytes"
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"unicode/utf8"
)

type TokenSpan struct {
	ID         string
	Start, End int
}

func (n *Node) TokenJSON() ([]byte, error) {
	return EncodeTokenJSON(n, nil)
}

func EncodeTokenJSON(n *Node, blocks *[]TokenSpan) ([]byte, error) {
	c := CurrentSchemaContext()
	return c.EncodeTokenJSON(n, blocks)
}

func (c SchemaContext) EncodeTokenJSON(n *Node, blocks *[]TokenSpan) ([]byte, error) {
	if err := c.manifest.validateNode(n, 0); err != nil {
		return nil, err
	}
	return c.manifest.encodeTokenJSON(n, blocks)
}

func (d ValidDocument) TokenJSON(blocks *[]TokenSpan) ([]byte, error) {
	if d.doc == nil {
		return EncodeTokenJSON(nil, blocks)
	}
	return d.SchemaContext().manifest.encodeTokenJSON(d.doc, blocks)
}

func encodeTokenJSON(n *Node, blocks *[]TokenSpan) ([]byte, error) {
	return active.Load().encodeTokenJSON(n, blocks)
}

func (m *compiledManifest) encodeTokenJSON(n *Node, blocks *[]TokenSpan) ([]byte, error) {
	if err := wholeDocumentStandIn(n, "a document token"); err != nil {
		return nil, err
	}
	encoder := tokenEncoder{manifest: m, blocks: blocks}
	encoded, err := encoder.node(nil, n)
	if err != nil {
		return nil, err
	}
	return encoded, nil
}

type tokenEncoder struct {
	manifest   *compiledManifest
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
		}
		dst = append(dst, ']')
	}
	if n.Text != "" {
		dst = append(dst, `,"text":`...)
		dst = appendTokenString(dst, n.Text)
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

func (e *tokenEncoder) nodeMarks(dst []byte, marks []Mark) ([]byte, error) {
	e.marks, e.markRanges = e.marks[:0], e.markRanges[:0]
	for _, mark := range marks {
		start := len(e.entries)
		e.entries = mark.Attrs.appendEntries(e.entries, mark.Type, tokenAttrsOnly)
		if err := e.encodeMark(mark.Type, start); err != nil {
			return dst, err
		}
	}
	return e.writeMarks(dst), nil
}

// encodeMark appends to the encoder's marks the encoding of one mark of type typ, whose attribute
// entries stand in its entries from start, and the range that encoding takes.
func (e *tokenEncoder) encodeMark(typ string, start int) error {
	from := len(e.marks)
	e.marks = append(e.marks, `{"type":`...)
	e.marks = appendTokenString(e.marks, typ)
	e.filterEntries(start, func(entry attrEntry) bool {
		return entry.kind != tokenBoxed || entry.value != nil
	})
	if len(e.entries) > start {
		e.marks = append(e.marks, `,"attrs":`...)
		var err error
		if e.marks, err = e.object(e.marks, start); err != nil {
			return err
		}
	}
	e.marks = append(e.marks, '}')
	e.markRanges = append(e.markRanges, tokenRange{start: from, end: len(e.marks)})
	return nil
}

// writeMarks writes the marks encodeMark encoded, in the order of their encodings.
func (e *tokenEncoder) writeMarks(dst []byte) []byte {
	dst = append(dst, `,"marks":[`...)
	slices.SortFunc(e.markRanges, func(left, right tokenRange) int {
		return bytes.Compare(e.marks[left.start:left.end], e.marks[right.start:right.end])
	})
	for index, encoded := range e.markRanges {
		if index > 0 {
			dst = append(dst, ',')
		}
		dst = append(dst, e.marks[encoded.start:encoded.end]...)
	}
	return append(dst, ']')
}

func (e *tokenEncoder) pushNodeEntries(nodeType string, attrs Attrs) (start int) {
	start = len(e.entries)
	server := e.manifest.typedAttributesOf(nodeType)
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
	const hex = "0123456789abcdef"
	dst = append(dst, '"')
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
	dst = append(dst, s[written:]...)
	return append(dst, '"')
}

func appendTokenFloat(dst []byte, f float64) []byte {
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
	return active.Load().typedAttributesOf(nodeType)
}

func (m *compiledManifest) typedAttributesOf(nodeType string) BlockAttributes {
	typ, _ := m.typedBlock(nodeType)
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
	return active.Load().tokenAttrs(nodeType, attrs)
}

func (m *compiledManifest) tokenAttrs(nodeType string, attrs Attrs) map[string]any {
	server := m.typedAttributesOf(nodeType)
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
