package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// A payload is held as a JSON value that keeps each object's keys in the order its file gives
// them, so the body the corpus writes is the payload's own, compacted: an *object, a []any, a
// string, a json.Number, a bool or nil.
type object struct {
	members []member
}

type member struct {
	key   string
	value any
}

func (o *object) index(key string) int {
	for i, m := range o.members {
		if m.key == key {
			return i
		}
	}
	return -1
}

// decodeJSON reads exactly one JSON value.
func decodeJSON(b []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	v, err := decodeValue(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("more than one JSON value")
	}
	return v, nil
}

func decodeValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return tok, nil
	}
	switch delim {
	case '{':
		o := &object{}
		for dec.More() {
			key, err := dec.Token()
			if err != nil {
				return nil, err
			}
			v, err := decodeValue(dec)
			if err != nil {
				return nil, err
			}
			o.members = append(o.members, member{key: key.(string), value: v})
		}
		_, err := dec.Token()
		return o, err
	case '[':
		list := []any{}
		for dec.More() {
			v, err := decodeValue(dec)
			if err != nil {
				return nil, err
			}
			list = append(list, v)
		}
		_, err := dec.Token()
		return list, err
	}
	return nil, fmt.Errorf("unexpected %v", delim)
}

// compact writes v as compact JSON, strings escaped as encoding/json does but for <, > and &,
// which it leaves as they are.
func compact(v any) []byte {
	var buf bytes.Buffer
	writeValue(&buf, v)
	return buf.Bytes()
}

func writeValue(buf *bytes.Buffer, v any) {
	switch t := v.(type) {
	case *object:
		buf.WriteByte('{')
		for i, m := range t.members {
			if i > 0 {
				buf.WriteByte(',')
			}
			writeString(buf, m.key)
			buf.WriteByte(':')
			writeValue(buf, m.value)
		}
		buf.WriteByte('}')
	case []any:
		buf.WriteByte('[')
		for i, e := range t {
			if i > 0 {
				buf.WriteByte(',')
			}
			writeValue(buf, e)
		}
		buf.WriteByte(']')
	case string:
		writeString(buf, t)
	case json.Number:
		buf.WriteString(string(t))
	case bool:
		buf.WriteString(strconv.FormatBool(t))
	case nil:
		buf.WriteString("null")
	default:
		panic(fmt.Sprintf("a JSON value of type %T", v))
	}
}

func writeString(buf *bytes.Buffer, s string) {
	enc := json.NewEncoder(buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)           // a bytes.Buffer takes every write
	buf.Truncate(buf.Len() - 1) // Encode's newline
}

// parent finds the object that holds the last key of a dotted path, and that key.
func parent(root any, path string) (*object, string, error) {
	keys := strings.Split(path, ".")
	cur := root
	for _, key := range keys[:len(keys)-1] {
		o, ok := cur.(*object)
		if !ok {
			return nil, "", fmt.Errorf("%s: no object holds %s", path, key)
		}
		i := o.index(key)
		if i < 0 {
			return nil, "", fmt.Errorf("%s: no %s", path, key)
		}
		cur = o.members[i].value
	}
	o, ok := cur.(*object)
	if !ok {
		return nil, "", fmt.Errorf("%s: its parent is no object", path)
	}
	return o, keys[len(keys)-1], nil
}

// lookup answers the value at a dotted path, and whether the path holds one.
func lookup(root any, path string) (any, bool) {
	o, key, err := parent(root, path)
	if err != nil {
		return nil, false
	}
	i := o.index(key)
	if i < 0 {
		return nil, false
	}
	return o.members[i].value, true
}

// addField adds a key the path's object does not hold yet, last.
func addField(root any, path string, v any) error {
	o, key, err := parent(root, path)
	if err != nil {
		return err
	}
	if o.index(key) >= 0 {
		return fmt.Errorf("%s: the payload holds it already", path)
	}
	o.members = append(o.members, member{key: key, value: v})
	return nil
}

// setField gives a key the path's object holds another value, in its place.
func setField(root any, path string, v any) error {
	o, key, err := parent(root, path)
	if err != nil {
		return err
	}
	i := o.index(key)
	if i < 0 {
		return fmt.Errorf("%s: the payload does not hold it", path)
	}
	o.members[i].value = v
	return nil
}

// removeField takes a key the path's object holds out of it.
func removeField(root any, path string) error {
	o, key, err := parent(root, path)
	if err != nil {
		return err
	}
	i := o.index(key)
	if i < 0 {
		return fmt.Errorf("%s: the payload does not hold it", path)
	}
	o.members = append(o.members[:i], o.members[i+1:]...)
	return nil
}

// walkStrings calls each with the jq path of every string value under v, and with the key that
// holds it ("" in a list).
func walkStrings(v any, path string, each func(path, key, s string)) {
	switch t := v.(type) {
	case *object:
		for _, m := range t.members {
			at := path + "." + m.key
			if s, ok := m.value.(string); ok {
				each(at, m.key, s)
				continue
			}
			walkStrings(m.value, at, each)
		}
	case []any:
		for i, e := range t {
			at := path + "[" + strconv.Itoa(i) + "]"
			if s, ok := e.(string); ok {
				each(at, "", s)
				continue
			}
			walkStrings(e, at, each)
		}
	}
}
