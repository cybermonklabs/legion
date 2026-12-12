package pmdoc

import (
	"bytes"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"io"
	"strconv"
	"unicode/utf8"
)

// These wire types carry a node's and a mark's attributes as the display tree writes them: the
// map decodeNodeAttrs and decodeMarkAttrs read, and asMap writes back with each attribute held,
// null or left out as it was read. Streaming conversion keeps the display shape (including
// omitted defaults) without copying each node into a second tree or applying live-document
// validation to a display fallback. Only the stamped answer uses this codec.
type servedTreeNode struct {
	Type     string         `json:"type"`
	Attrs    map[string]any `json:"attrs,omitempty"`
	Text     string         `json:"text,omitempty"`
	Marks    []Mark         `json:"marks,omitempty"`
	Children []*Node        `json:"content,omitempty"`
}

type servedTreeMark struct {
	Type  string         `json:"type"`
	Attrs map[string]any `json:"attrs,omitempty"`
}

var servedTreeMarshalers = jsonv2.WithMarshalers(jsonv2.JoinMarshalers(
	jsonv2.MarshalToFunc(func(out *jsontext.Encoder, node *Node) error {
		return jsonv2.MarshalEncode(out, &servedTreeNode{
			Type: node.Type, Attrs: node.Attrs.asMap(node.Type, false), Text: node.Text, Marks: node.Marks, Children: node.Children,
		})
	}),
	jsonv2.MarshalToFunc(func(out *jsontext.Encoder, mark *Mark) error {
		return jsonv2.MarshalEncode(out, &servedTreeMark{Type: mark.Type, Attrs: mark.Attrs.asMap(mark.Type, false)})
	}),
))

var servedTreeUnmarshalers = jsonv2.WithUnmarshalers(jsonv2.JoinUnmarshalers(
	jsonv2.UnmarshalFromFunc(func(in *jsontext.Decoder, node *Node) error {
		var wire servedTreeNode
		if err := jsonv2.UnmarshalDecode(in, &wire); err != nil {
			return err
		}
		*node = Node{Type: wire.Type, Attrs: decodeNodeAttrs(wire.Type, wire.Attrs, false, false), Text: wire.Text, Marks: wire.Marks, Children: wire.Children}
		return nil
	}),
	jsonv2.UnmarshalFromFunc(func(in *jsontext.Decoder, mark *Mark) error {
		var wire servedTreeMark
		if err := jsonv2.UnmarshalDecode(in, &wire); err != nil {
			return err
		}
		*mark = Mark{Type: wire.Type, Attrs: decodeMarkAttrs(wire.Type, wire.Attrs, false)}
		return nil
	}),
))

// UnmarshalServedTree decodes a display tree into served for stamping.
func UnmarshalServedTree(tree []byte, served *Node) error {
	return jsonv2.Unmarshal(tree, served, servedTreeUnmarshalers)
}

// MarshalServedTree encodes a stamped tree as the answer carries it, with each object's keys
// in a fixed order.
func MarshalServedTree(served *Node) ([]byte, error) {
	return jsonv2.Marshal(served, servedTreeMarshalers, jsonv2.Deterministic(true))
}

// StampTopLevelBlockIDsJSON is StampTopLevelBlockIDs on an encoded tree, without decoding it into
// nodes: it answers the bytes MarshalServedTree writes for the nodes UnmarshalServedTree reads
// from tree once StampTopLevelBlockIDs has stamped them, with the same warnings in the same order.
// It copies the tree token by token in MarshalServedTree's form and rewrites only the attrs of a
// top-level child whose blockId changes.
//
// A stored tree is encoding/json's encoding of jsonNode (marshalDisplayTree): no whitespace, each
// object's names sorted byte by byte as Deterministic sorts them, empty members left out as
// omitempty leaves them out, and members in jsonNode's order - type, attrs, content, text, marks -
// which is MarshalServedTree's type, attrs, text, marks, content for every node that does not
// hold content beside text or marks. Its strings differ: encoding/json escapes <, >, &, U+2028
// and U+2029 and writes invalid UTF-8 as \ufffd, where MarshalServedTree writes each character
// as it stands. So the copy quotes every string again as jsontext.AppendQuote quotes it and
// writes every number as the float64 UnmarshalServedTree decodes it to. A tree that differs
// otherwise - a member out of that order, unknown or empty, attribute names out of order, a null
// node, input UnmarshalServedTree refuses - answers false before any warning, and the caller
// stamps the decoded tree instead.
func StampTopLevelBlockIDsJSON(tree []byte, sources DisplaySources, blocks []BlockOffset, warn func(string, ...any)) ([]byte, bool) {
	for _, block := range blocks {
		// MarshalServedTree refuses to write invalid UTF-8, a failure the caller answers itself.
		if !utf8.ValidString(block.ID) {
			return nil, false
		}
	}
	c := servedTreeCopy{dec: jsontext.NewDecoder(bytes.NewBuffer(tree)), out: make([]byte, 0, len(tree))}
	if !c.node(false, true) {
		return nil, false
	}
	if _, err := c.dec.ReadToken(); err != io.EOF {
		return nil, false
	}
	return spliceBlockIDs(c.out, c.spans, stampTopLevelBlockIDs(c.children, sources, blocks, warn)), true
}

// servedTreeCopy copies an encoded tree in MarshalServedTree's form into out. For each top-level
// child it records what deciding its ID reads (children) and where its blockId stands in out
// (spans).
type servedTreeCopy struct {
	dec      *jsontext.Decoder
	out      []byte
	unquoted []byte
	children []servedBlock
	spans    []blockIDSpan
}

// blockIDSpan holds the offsets in the copy that rewriting a top-level child's blockId needs.
type blockIDSpan struct {
	afterType    int // the end of the type member, where attrs starts or would start
	attrsEnd     int // the end of the attrs member, or 0 where the child has none
	idFrom, idTo int // the blockId member, from its name to the end of its value, or 0 and 0
	idAt         int // in attrs with no blockId, where one goes: the next name or the closing brace
}

// A node's members, numbered in the order MarshalServedTree writes them.
const (
	servedType = iota + 1
	servedAttrs
	servedText
	servedMarks
	servedContent
)

func servedMember(quoted []byte) int {
	switch string(quoted) {
	case `"type"`:
		return servedType
	case `"attrs"`:
		return servedAttrs
	case `"text"`:
		return servedText
	case `"marks"`:
		return servedMarks
	case `"content"`:
		return servedContent
	}
	return 0
}

// node copies a node object. A top-level child (top) records its type and blockId; the root's
// content holds the top-level children.
func (c *servedTreeCopy) node(top, root bool) bool {
	if !c.delim('{') {
		return false
	}
	var block servedBlock
	var span blockIDSpan
	last := 0
	for c.dec.PeekKind() == '"' {
		if last != 0 {
			c.out = append(c.out, ',')
		}
		from := len(c.out)
		if !c.str() {
			return false
		}
		// Type first, then each member at most once, in order: MarshalServedTree writes a type
		// even where it is empty and reorders or drops any other member.
		member := servedMember(c.out[from:])
		if member <= last || (last == 0) != (member == servedType) {
			return false
		}
		last = member
		c.out = append(c.out, ':')
		from = len(c.out)
		switch member {
		case servedType:
			if !c.str() {
				return false
			}
			if top {
				block.typ = c.stringFrom(from)
			}
			span.afterType = len(c.out)
		case servedAttrs:
			var ok bool
			if top {
				ok = c.object(true, &block, &span)
			} else {
				ok = c.object(true, nil, nil)
			}
			if !ok {
				return false
			}
			span.attrsEnd = len(c.out)
		case servedText:
			// MarshalServedTree leaves out empty text, marks and content.
			if !c.str() || len(c.out)-from == len(`""`) {
				return false
			}
		case servedMarks:
			if !c.array(c.mark) || len(c.out)-from == len(`[]`) {
				return false
			}
		case servedContent:
			if !c.array(func() bool { return c.node(root, false) }) || len(c.out)-from == len(`[]`) {
				return false
			}
		}
	}
	if last == 0 || !c.delim('}') {
		return false
	}
	if top {
		c.children = append(c.children, block)
		c.spans = append(c.spans, span)
	}
	return true
}

// mark copies a mark object: its type, then its attrs where it has any.
func (c *servedTreeCopy) mark() bool {
	if !c.delim('{') || !c.member(`"type"`) || !c.str() {
		return false
	}
	if c.dec.PeekKind() == '"' {
		c.out = append(c.out, ',')
		if !c.member(`"attrs"`) || !c.object(true, nil, nil) {
			return false
		}
	}
	return c.delim('}')
}

// member copies the next name, which must be quoted, and its colon.
func (c *servedTreeCopy) member(quoted string) bool {
	from := len(c.out)
	if !c.str() || string(c.out[from:]) != quoted {
		return false
	}
	c.out = append(c.out, ':')
	return true
}

// object copies an object of attribute values. MarshalServedTree sorts its names and leaves out
// attrs that hold none. A top-level child's attrs (block and span non-nil) record its blockId.
func (c *servedTreeCopy) object(attrs bool, block *servedBlock, span *blockIDSpan) bool {
	if !c.delim('{') {
		return false
	}
	previousFrom, previousTo := 0, 0
	n := 0
	for c.dec.PeekKind() == '"' {
		if n > 0 {
			c.out = append(c.out, ',')
		}
		from := len(c.out)
		if !c.str() {
			return false
		}
		// A name with no escape sorts as its quoted bytes do.
		name := c.out[from+1 : len(c.out)-1]
		if bytes.IndexByte(name, '\\') >= 0 || n > 0 && bytes.Compare(c.out[previousFrom:previousTo], name) >= 0 {
			return false
		}
		previousFrom, previousTo = from+1, len(c.out)-1
		n++
		isID := false
		if span != nil {
			switch order := bytes.Compare(name, []byte(BlockIDAttr)); {
			case order == 0:
				isID = true
				span.idFrom = from
			case order > 0 && span.idAt == 0 && !block.hasID:
				span.idAt = from
			}
		}
		c.out = append(c.out, ':')
		valueFrom := len(c.out)
		if !c.value() {
			return false
		}
		if isID {
			block.hasID = true
			span.idTo = len(c.out)
			if c.out[valueFrom] == '"' {
				block.blockID = c.stringFrom(valueFrom)
			}
		}
	}
	if attrs && n == 0 {
		return false
	}
	if span != nil && !block.hasID && span.idAt == 0 {
		span.idAt = len(c.out)
	}
	return c.delim('}')
}

// value copies an attribute value as MarshalServedTree writes what UnmarshalServedTree decodes it
// to: an object as a map, an array as a slice, a number as a float64.
func (c *servedTreeCopy) value() bool {
	switch c.dec.PeekKind() {
	case '{':
		return c.object(false, nil, nil)
	case '[':
		return c.array(c.value)
	case '"':
		return c.str()
	case '0':
		raw, err := c.dec.ReadValue()
		if err != nil {
			return false
		}
		number, err := strconv.ParseFloat(string(raw), 64)
		if err != nil {
			return false
		}
		c.out = jsontext.AppendFloat(c.out, number, 64)
		return true
	case 'n', 't', 'f':
		raw, err := c.dec.ReadValue()
		if err != nil {
			return false
		}
		c.out = append(c.out, raw...)
		return true
	}
	return false
}

// array copies an array of elements.
func (c *servedTreeCopy) array(element func() bool) bool {
	if !c.delim('[') {
		return false
	}
	n := 0
	for c.dec.PeekKind() != ']' {
		if n > 0 {
			c.out = append(c.out, ',')
		}
		if !element() {
			return false
		}
		n++
	}
	return c.delim(']')
}

// str copies the next value or name, which must be a string, quoted as jsontext.AppendQuote
// quotes it.
func (c *servedTreeCopy) str() bool {
	if c.dec.PeekKind() != '"' {
		return false
	}
	raw, err := c.dec.ReadValue()
	if err != nil {
		return false
	}
	// The decoder checked the string: valid UTF-8 with no control character, so only an escape
	// can stand where AppendQuote would write something else.
	if bytes.IndexByte(raw, '\\') < 0 {
		c.out = append(c.out, raw...)
		return true
	}
	c.unquoted, _ = jsontext.AppendUnquote(c.unquoted[:0], raw)
	c.out, _ = jsontext.AppendQuote(c.out, c.unquoted)
	return true
}

// stringFrom is the value of the string the copy holds from offset from to its end.
func (c *servedTreeCopy) stringFrom(from int) string {
	c.unquoted, _ = jsontext.AppendUnquote(c.unquoted[:0], c.out[from:])
	return string(c.unquoted)
}

// delim copies the next token, which must be the delimiter want.
func (c *servedTreeCopy) delim(want jsontext.Kind) bool {
	token, err := c.dec.ReadToken()
	if err != nil || token.Kind() != want {
		return false
	}
	c.out = append(c.out, byte(want))
	return true
}

// spliceBlockIDs writes each changed blockId into the copy: it replaces the member, writes it at
// its sorted place in attrs (writing attrs where the child has none), or removes it (removing
// attrs where it was their only member, since MarshalServedTree leaves empty attrs out).
func spliceBlockIDs(copied []byte, spans []blockIDSpan, stamps []blockIDStamp) []byte {
	grow := 0
	for _, stamp := range stamps {
		if stamp.change {
			grow += len(`,"attrs":{"":""}`) + len(BlockIDAttr) + len(stamp.id)
		}
	}
	if grow == 0 {
		return copied
	}
	out := make([]byte, 0, len(copied)+grow)
	next := 0
	for i, stamp := range stamps {
		if !stamp.change {
			continue
		}
		span := spans[i]
		switch {
		case stamp.id == "":
			from, to := span.idFrom, span.idTo
			switch {
			case copied[from-1] == '{' && copied[to] == '}':
				from, to = span.afterType, span.attrsEnd
			case copied[from-1] == ',':
				from--
			default:
				to++
			}
			out = append(out, copied[next:from]...)
			next = to
		case span.idTo != 0:
			out = appendBlockIDMember(append(out, copied[next:span.idFrom]...), stamp.id)
			next = span.idTo
		case span.attrsEnd != 0:
			out = append(out, copied[next:span.idAt]...)
			if copied[span.idAt] == '}' {
				out = appendBlockIDMember(append(out, ','), stamp.id)
			} else {
				out = append(appendBlockIDMember(out, stamp.id), ',')
			}
			next = span.idAt
		default:
			out = append(out, copied[next:span.afterType]...)
			out = append(appendBlockIDMember(append(out, `,"attrs":{`...), stamp.id), '}')
			next = span.afterType
		}
	}
	return append(out, copied[next:]...)
}

func appendBlockIDMember(out []byte, id string) []byte {
	out = append(out, `"`+BlockIDAttr+`":`...)
	// StampTopLevelBlockIDsJSON checked every ID as UTF-8, the one input AppendQuote refuses.
	out, _ = jsontext.AppendQuote(out, id)
	return out
}
