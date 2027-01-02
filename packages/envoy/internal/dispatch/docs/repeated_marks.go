package docs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func (s messageSize) overflows() bool {
	return s.hidden > maxHiddenInsertBytes || s.repeated > maxRepeatedInsertBytes
}

func (s messageSize) with(landed insertedShare) messageSize {
	s.visible += int64(landed.visible)
	s.hidden += int64(landed.hidden())
	s.repeated += int64(landed.repeating)
	return s
}

func (s *messageSize) awaitMarks(different int) {
	s.hidden += int64(different)
	s.repeated -= int64(different)
}

func repeatedMark(item crdt.InsertedItem) *crdt.ContentFormat {
	mark, format := item.Content.(*crdt.ContentFormat)
	if !format || !repeats(mark.Key, mark.Val) {
		return nil
	}
	return mark
}

const maxRepeatedMarkBytes = 1 << 10

func repeats(mark string, value any) bool {
	switch pmdoc.MarkTypeOf(mark) {
	case "proofAuthored", string(MarkComment):
	default:
		return false
	}
	fields, object := value.(map[string]any)
	if !object {
		return value == nil
	}
	for _, field := range fields {
		switch field.(type) {
		case map[string]any, []any:
			return false
		}
	}
	return jsonBytes(value) <= maxRepeatedMarkBytes
}

const maxBlockIDBytes = 64

func isBlockID(item crdt.InsertedItem, size int) bool {
	return item.Key == pmdoc.BlockIDAttr && size <= len(pmdoc.BlockIDAttr)+maxBlockIDBytes
}

type differentMarks struct {
	seen  map[string]struct{}
	text  bytes.Buffer
	bytes int
}

func (d *differentMarks) add(key string, value any) {
	d.text.Reset()
	d.text.WriteString(key)
	d.text.WriteByte(0)
	if err := json.NewEncoder(&d.text).Encode(value); err != nil {
		fmt.Fprint(&d.text, value)
	}
	if _, seen := d.seen[string(d.text.Bytes())]; seen {
		return
	}
	if d.seen == nil {
		d.seen = make(map[string]struct{})
	}
	d.seen[d.text.String()] = struct{}{}
	d.bytes += len(key) + jsonBytes(value)
}

func committedMarks(view *crdt.ApplyView) *differentMarks {
	marks := &differentMarks{}
	view.EachCommittedInsert(func(item crdt.CommittedInsert) bool {
		if mark := repeatedMark(item.InsertedItem); mark != nil {
			marks.add(mark.Key, mark.Val)
		}
		return true
	})
	return marks
}

func newMarksIn(update []byte, ranges []guardedRange, known *differentMarks) int {
	before := known.bytes
	read := make(map[[2]string]struct{})
	err := eachFormat(update, func(client crdt.ClientID, clock uint64, key, value string) error {
		if waits, _ := rangesIn(ranges, []guardedRange{{client: client, clock: clock, length: 1}}); !waits {
			return nil
		}
		if _, again := read[[2]string{key, value}]; again {
			return nil
		}
		read[[2]string{key, value}] = struct{}{}
		var decoded any
		if err := json.Unmarshal([]byte(value), &decoded); err != nil && value != "undefined" {
			return err
		}
		if repeats(key, decoded) {
			known.add(key, decoded)
		}
		return nil
	})
	if err != nil {
		return len(update)
	}
	return known.bytes - before
}

const (
	structGC = iota
	structDeleted
	structJSON
	structBinary
	structString
	structEmbed
	structFormat
	structType
	structAny
	structDoc
	structSkip
)

const (
	structKind     = 0x1f
	structHasKey   = 0x20
	structHasRight = 0x40
	structHasLeft  = 0x80
)

const (
	typeElement = 3
	typeHook    = 5
)

var errUnreadStruct = errors.New("a struct of a kind that no page writes")

func eachFormat(update []byte, visit func(client crdt.ClientID, clock uint64, key, value string) error) error {
	r := structReader{Decoder: encoding.NewDecoder(update)}
	for range r.number() {
		structs := r.number()
		client, clock := crdt.ClientID(r.number()), r.number()
		for ; structs > 0 && r.err == nil; structs-- {
			length, key, value, format := r.next()
			if format && r.err == nil {
				r.err = visit(client, clock, key, value)
			}
			clock += length
		}
		if r.err != nil {
			break
		}
	}
	return r.err
}

type structReader struct {
	*encoding.Decoder
	err error
}

func (r *structReader) number() (value uint64) {
	if r.err == nil {
		value, r.err = r.ReadVarUint()
	}
	return value
}

func (r *structReader) byte() (value uint8) {
	if r.err == nil {
		value, r.err = r.ReadUint8()
	}
	return value
}

func (r *structReader) text() (value string) {
	if r.err == nil {
		value, r.err = r.ReadVarString()
	}
	return value
}

func (r *structReader) values(count uint64) uint64 {
	for left := count; left > 0 && r.err == nil; left-- {
		_, r.err = r.ReadAny()
	}
	return count
}

func (r *structReader) id() {
	r.number()
	r.number()
}

func (r *structReader) next() (length uint64, key, value string, format bool) {
	info := r.byte()
	kind := info & structKind
	if kind == structGC || kind == structSkip {
		return r.number(), "", "", false
	}
	left, right := info&structHasLeft != 0, info&structHasRight != 0
	if left {
		r.id()
	}
	if right {
		r.id()
	}
	if !left && !right {
		if r.byte() == 1 {
			r.text()
		} else {
			r.id()
		}
		if info&structHasKey != 0 {
			r.text()
		}
	}
	switch kind {
	case structFormat:
		return 1, r.text(), r.text(), true
	case structDeleted:
		return r.number(), "", "", false
	case structString:
		return crdt.NewContentString(r.text()).Len(), "", "", false
	case structAny:
		return r.values(r.number()), "", "", false
	case structBinary:
		if r.err == nil {
			_, r.err = r.ReadVarBytes()
		}
	case structEmbed:
		r.text()
	case structType:
		if class := r.byte(); class == typeElement || class == typeHook {
			r.text()
		}
	case structDoc:
		r.text()
		r.values(1)
	default:
		r.err = errors.Join(r.err, errUnreadStruct)
	}
	return 1, "", "", false
}
