package pmdoc

import (
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"unicode/utf8"
)

// engineWriteJSON is the input the engine's writer takes for doc: the bytes Node.JSON gives, so
// the engine's answer and any key made of those bytes are the same, appended into one buffer.
// Node.JSON builds a tree of attribute maps that encoding/json then walks by reflection, which a
// render writing every cell a table's spans lay out paid some 1.4 KiB a cell for. A string or a
// number that encoding/json writes otherwise than as its plain spelling, and any attribute value
// but a string, a number, a bool, null or a list of numbers, is handed to encoding/json itself.
func engineWriteJSON(doc *Node) ([]byte, error) {
	if err := doc.Validate(); err != nil {
		return nil, err
	}
	w := jsonAppender{buf: make([]byte, 0, 4096)}
	if err := w.node(doc); err != nil {
		return nil, err
	}
	return w.buf, nil
}

// jsonAppender appends a tree's JSON to buf, with one slice of attribute entries reused for
// every node and mark.
type jsonAppender struct {
	buf     []byte
	entries []attrEntry
}

func (w *jsonAppender) node(n *Node) error {
	w.buf = append(w.buf, `{"type":`...)
	w.string(n.Type)
	w.entries = n.Attrs.appendEntries(w.entries[:0], n.Type, false)
	if err := w.attrs(); err != nil {
		return err
	}
	if len(n.Children) > 0 {
		w.buf = append(w.buf, `,"content":[`...)
		for index, child := range n.Children {
			if index > 0 {
				w.buf = append(w.buf, ',')
			}
			if err := w.node(child); err != nil {
				return err
			}
		}
		w.buf = append(w.buf, ']')
	}
	if n.Text != "" {
		w.buf = append(w.buf, `,"text":`...)
		w.string(n.Text)
	}
	if len(n.Marks) > 0 {
		w.buf = append(w.buf, `,"marks":[`...)
		for index, mark := range n.Marks {
			if index > 0 {
				w.buf = append(w.buf, ',')
			}
			w.buf = append(w.buf, `{"type":`...)
			w.string(mark.Type)
			w.entries = mark.Attrs.appendEntries(w.entries[:0], mark.Type, appendAttrs)
			if err := w.attrs(); err != nil {
				return err
			}
			w.buf = append(w.buf, '}')
		}
		w.buf = append(w.buf, ']')
	}
	w.buf = append(w.buf, '}')
	return nil
}

// attrs appends the attributes in entries as the map asMap makes of them: sorted by name, and
// where two share a name, the one put last, as asMap's puts overwrite in the order the entries
// hold. None at all is no attrs member.
func (w *jsonAppender) attrs() error {
	entries := w.entries
	if len(entries) == 0 {
		return nil
	}
	slices.SortStableFunc(entries, compareAttrEntries)
	w.buf = append(w.buf, `,"attrs":{`...)
	first := true
	for index, entry := range entries {
		if index+1 < len(entries) && entries[index+1].name == entry.name {
			continue
		}
		if !first {
			w.buf = append(w.buf, ',')
		}
		first = false
		w.string(entry.name)
		w.buf = append(w.buf, ':')
		if err := w.value(entry.value); err != nil {
			return err
		}
	}
	w.buf = append(w.buf, '}')
	return nil
}

// value appends an attribute value, each non-finite number in it null (jsonAttrValue).
func (w *jsonAppender) value(value any) error {
	if replacement, changed := jsonAttrValue(value); changed {
		value = replacement
	}
	switch v := value.(type) {
	case nil:
		w.buf = append(w.buf, "null"...)
	case string:
		w.string(v)
	case bool:
		w.buf = strconv.AppendBool(w.buf, v)
	case float64:
		return w.number(v)
	case []float64:
		if v == nil {
			w.buf = append(w.buf, "null"...)
			return nil
		}
		w.buf = append(w.buf, '[')
		for index, number := range v {
			if index > 0 {
				w.buf = append(w.buf, ',')
			}
			if err := w.number(number); err != nil {
				return err
			}
		}
		w.buf = append(w.buf, ']')
	default:
		return w.marshaled(v)
	}
	return nil
}

// number appends a finite number: a whole one below 1e21 in its decimal spelling, as
// encoding/json writes it, any other as encoding/json writes it.
func (w *jsonAppender) number(number float64) error {
	if number == math.Trunc(number) && math.Abs(number) < 1e21 {
		w.buf = strconv.AppendFloat(w.buf, number, 'f', -1, 64)
		return nil
	}
	return w.marshaled(number)
}

// string appends text quoted: as it is where encoding/json escapes none of it, else as
// encoding/json writes it, which escapes `<`, `>` and `&` for HTML, U+2028 and U+2029, controls,
// quotes and backslashes, and spells invalid UTF-8 as U+FFFD.
func (w *jsonAppender) string(text string) {
	for index := 0; index < len(text); {
		b := text[index]
		if b < utf8.RuneSelf {
			if b < 0x20 || b == '"' || b == '\\' || b == '<' || b == '>' || b == '&' {
				w.quotedByJSON(text)
				return
			}
			index++
			continue
		}
		r, size := utf8.DecodeRuneInString(text[index:])
		if (r == utf8.RuneError && size == 1) || r == '\u2028' || r == '\u2029' {
			w.quotedByJSON(text)
			return
		}
		index += size
	}
	w.buf = append(w.buf, '"')
	w.buf = append(w.buf, text...)
	w.buf = append(w.buf, '"')
}

func (w *jsonAppender) quotedByJSON(text string) {
	raw, _ := json.Marshal(text)
	w.buf = append(w.buf, raw...)
}

func (w *jsonAppender) marshaled(value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	w.buf = append(w.buf, raw...)
	return nil
}
