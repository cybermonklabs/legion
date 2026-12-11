package pmdoc

import (
	"crypto/sha256"
	"encoding/binary"
	"hash"
	"math"
	"reflect"
	"slices"

	"github.com/reearth/ygo/crdt"
)

// storedFingerprint compares exactly the projection readDifference reads. hs leaves block
// spreads aside; hv contains their values in traversal order. Inline attributes, including an
// inline attribute named spread, belong to hs: inlineEqual never leaves those aside.
type storedFingerprint struct {
	hs, hv [16]byte
}

func (h storedFingerprint) equal(other storedFingerprint, aside bool) bool {
	return h.hs == other.hs && (aside || h.hv == other.hv)
}

func fingerprint(node *Node, written bool) storedFingerprint {
	h := fingerprintWriter{shape: sha256.New(), spread: sha256.New()}
	h.node(node, written)
	var shape, spread [sha256.Size]byte
	h.shape.Sum(shape[:0])
	h.spread.Sum(spread[:0])
	return storedFingerprint{hs: [16]byte(shape[:16]), hv: [16]byte(spread[:16])}
}

type fingerprintWriter struct {
	shape, spread hash.Hash
	buf           [128]byte
}

func (h *fingerprintWriter) number(dst hash.Hash, value uint64) {
	binary.LittleEndian.PutUint64(h.buf[:8], value)
	_, _ = dst.Write(h.buf[:8])
}

func (h *fingerprintWriter) text(dst hash.Hash, value string) {
	h.number(dst, uint64(len(value)))
	for len(value) > 0 {
		n := copy(h.buf[:], value)
		_, _ = dst.Write(h.buf[:n])
		value = value[n:]
	}
}

func (h *fingerprintWriter) node(node *Node, written bool) {
	h.text(h.shape, node.Type)
	var attrs map[string]any
	if written {
		attrs = writtenAttrs(node)
	} else {
		attrs = tokenAttrs(node.Type, node.Attrs)
	}
	h.raw(h.spread, attrs["spread"])
	delete(attrs, "spread")
	h.raw(h.shape, attrs)
	if isTextblock(node.Type) {
		h.inline(node.Children)
		return
	}
	children := node.Children
	if written {
		children = writtenChildren(node)
	}
	h.number(h.shape, uint64(len(children)))
	for _, child := range children {
		h.node(child, written)
	}
}

func (h *fingerprintWriter) inline(nodes []*Node) {
	h.number(h.shape, uint64(len(nodes)))
	for _, node := range nodes {
		h.text(h.shape, node.Type)
		h.text(h.shape, node.Text)
		h.raw(h.shape, tokenAttrs(node.Type, node.Attrs))
		marks := sortedMarks(node.Marks)
		h.number(h.shape, uint64(len(marks)))
		for _, mark := range marks {
			h.text(h.shape, mark.Type)
			if mark.Type == "strong" || mark.Type == "emphasis" {
				h.carriedMap(mark.Attrs.carried, "marker")
				continue
			}
			// Core fields and carried fields are compared separately by markAttrsEqual.
			var core map[string]any
			if codec, ok := markAttrCodecs[mark.Type]; ok && mark.Attrs.Core != nil {
				_, visit := codec.visit(mark.Attrs.Core, attrVisit{action: mapAttrs})
				core = visit.object
			}
			h.carriedMap(core, "")
			h.carriedMap(mark.Attrs.carried, "")
		}
		h.inline(node.Children)
	}
}

// carriedMap follows sameAttrMap/sameCarriedValue, not JSON encoding: missing and null values
// agree, numeric representations agree, and []string agrees with []any. Inside an object the
// raw types, keys and nil containers remain significant (sameRawAttrValue).
func (h *fingerprintWriter) carriedMap(values map[string]any, omitted string) {
	keys := make([]string, 0, len(values))
	for name, value := range values {
		if name != omitted && value != nil {
			keys = append(keys, name)
		}
	}
	slices.Sort(keys)
	h.number(h.shape, uint64(len(keys)))
	for _, name := range keys {
		h.text(h.shape, name)
		h.carried(values[name])
	}
}

func (h *fingerprintWriter) carried(value any) {
	if number, ok := coreNumber(value); ok {
		h.text(h.shape, "number")
		h.float(h.shape, number)
		return
	}
	switch value := value.(type) {
	case []any:
		h.text(h.shape, "list")
		h.number(h.shape, uint64(len(value)))
		for _, item := range value {
			h.carried(item)
		}
	case []string:
		h.text(h.shape, "list")
		h.number(h.shape, uint64(len(value)))
		for _, item := range value {
			h.carried(item)
		}
	default:
		h.raw(h.shape, value)
	}
}

func (h *fingerprintWriter) float(dst hash.Hash, value float64) {
	if value == 0 {
		value = 0 // Positive and negative zero compare equal.
	}
	if math.IsNaN(value) {
		h.number(dst, 0x7ff8000000000000)
		return
	}
	h.number(dst, math.Float64bits(value))
}

func (h *fingerprintWriter) raw(dst hash.Hash, value any) {
	if value == nil {
		h.text(dst, "nil")
		return
	}
	h.text(dst, reflect.TypeOf(value).String())
	switch value := value.(type) {
	case float64:
		h.float(dst, value)
	case float32:
		h.float(dst, float64(value))
	case []any:
		h.number(dst, uint64(boolInt(value == nil)))
		h.number(dst, uint64(len(value)))
		for _, item := range value {
			h.raw(dst, item)
		}
	case []float64:
		h.number(dst, uint64(boolInt(value == nil)))
		h.number(dst, uint64(len(value)))
		for _, item := range value {
			h.float(dst, item)
		}
	case map[string]any:
		h.rawMap(dst, value)
	case crdt.Attributes:
		h.rawMap(dst, value)
	default:
		h.reflectValue(dst, reflect.ValueOf(value))
	}
}

func (h *fingerprintWriter) rawMap(dst hash.Hash, value map[string]any) {
	h.number(dst, uint64(boolInt(value == nil)))
	keys := make([]string, 0, len(value))
	for key := range value {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	h.number(dst, uint64(len(keys)))
	for _, key := range keys {
		h.text(dst, key)
		h.raw(dst, value[key])
	}
}

// Remaining raw values use reflect.DeepEqual's type-sensitive scalar/container projection.
// Attribute validation limits these to scalar values and lists of scalars.
func (h *fingerprintWriter) reflectValue(dst hash.Hash, value reflect.Value) {
	switch value.Kind() {
	case reflect.Bool:
		h.number(dst, uint64(boolInt(value.Bool())))
	case reflect.String:
		h.text(dst, value.String())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		h.number(dst, uint64(value.Int()))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		h.number(dst, value.Uint())
	case reflect.Slice, reflect.Array:
		if value.Kind() == reflect.Slice {
			h.number(dst, uint64(boolInt(value.IsNil())))
		}
		h.number(dst, uint64(value.Len()))
		for index := range value.Len() {
			h.raw(dst, value.Index(index).Interface())
		}
	default:
		// Other kinds cannot occur in a schema-valid attribute.
		panic("unsupported stored fingerprint attribute: " + value.Type().String())
	}
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

// fingerprintAlignment is alignChildren's index computation, including its resync order and
// attribution to the preceding written block. Reasons are not retained: only a whole judgment
// builds a refusal that quotes document text.
func fingerprintAlignment(written, back []storedFingerprint, aside bool) (pairs [][2]int, unpaired []int) {
	bad := make([]bool, len(written))
	i, j := 0, 0
	for i < len(written) && j < len(back) {
		if written[i].equal(back[j], aside) {
			pairs = append(pairs, [2]int{i, j})
			i, j = i+1, j+1
			continue
		}
		di, dj, found := fingerprintResync(written, back, i, j, aside)
		if !found {
			break
		}
		if di == 0 {
			bad[max(i-1, 0)] = true
		}
		for k := i; k < i+di; k++ {
			bad[k] = true
		}
		i, j = i+di, j+dj
	}
	for k := i; k < len(written); k++ {
		bad[k] = true
	}
	if i == len(written) && j < len(back) && len(written) > 0 {
		bad[len(written)-1] = true
	}
	for index, differs := range bad {
		if differs {
			unpaired = append(unpaired, index)
		}
	}
	return pairs, unpaired
}

func fingerprintResync(written, back []storedFingerprint, i, j int, aside bool) (int, int, bool) {
	for distance := 1; distance <= 2*resyncWindow; distance++ {
		for di := range distance + 1 {
			dj := distance - di
			if di > resyncWindow || dj > resyncWindow || i+di >= len(written) || j+dj >= len(back) {
				continue
			}
			if written[i+di].equal(back[j+dj], aside) {
				return di, dj, true
			}
		}
	}
	return 0, 0, false
}
