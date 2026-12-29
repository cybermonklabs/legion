package pmdoc

import (
	"encoding/json"
	"log/slog"
	"math"
	"strconv"
	"unicode/utf8"

	"github.com/reearth/ygo/crdt"
)

// DisplayJSONBounded returns the complete display JSON when it fits maxBytes, read and kept under
// one served schema. Empty Markdown returns nil and true for a nonnegative limit.
func DisplayJSONBounded(markdown string, mode DisplayMode, maxBytes int) (json.RawMessage, bool) {
	if maxBytes < 0 {
		return nil, false
	}
	if markdown == "" {
		return nil, true
	}
	type bounded struct {
		tree json.RawMessage
		fits bool
	}
	sum := TextSum(markdown)
	made, schema, err := UnderOneSchema(func(schema Schema) (bounded, error) {
		tree, fits := DisplayJSONBoundedUnder(schema, sum, markdown, mode, maxBytes)
		return bounded{tree: tree, fits: fits}, nil
	})
	if err != nil || !made.fits {
		return nil, false
	}
	PutStoredDisplayTreeUnder(schema, sum, mode, made.tree)
	return made.tree, true
}

// DisplayJSONBoundedUnder returns the complete display JSON of markdown, whose text sum is sum,
// when it fits maxBytes, read under the captured schema, and keeps nothing: the caller keeps a
// tree it accepts with PutStoredDisplayTreeUnder. It answers no tree once schema is no longer
// served, which only the caller's schema check, not a fit, may judge.
func DisplayJSONBoundedUnder(schema Schema, sum [32]byte, markdown string, mode DisplayMode, maxBytes int) (json.RawMessage, bool) {
	if maxBytes < 0 {
		return nil, false
	}
	if markdown == "" {
		return nil, true
	}
	if ServedSchema() != schema {
		return nil, false
	}
	if tree, held := HeldDisplayTreeUnder(schema, sum, mode); held {
		if len(tree) > maxBytes {
			return nil, false
		}
		return tree, true
	}
	displayTreeBuilds.Add(1)
	return ReadForDisplay(markdown, mode).DisplayJSONBounded(maxBytes)
}

// DisplayJSONBounded returns the node's complete display JSON when it fits maxBytes.
// It does not change the node or cache its encoding.
func (n *Node) DisplayJSONBounded(maxBytes int) (json.RawMessage, bool) {
	return n.displayJSONBounded(maxBytes, nil)
}

type displayJSONWork struct {
	nodes int
	bytes int
}

func (n *Node) displayJSONBounded(maxBytes int, work *displayJSONWork) (json.RawMessage, bool) {
	budget := displayJSONBudget{left: maxBytes}
	if maxBytes < 0 || !budget.node(n) {
		return nil, false
	}
	tree, err := json.Marshal(n.toDisplayJSONWithWork(work))
	if work != nil {
		work.bytes += len(tree)
	}
	if err != nil {
		slog.Warn("dispatch: display tree encoding failed", "error", err)
		return nil, false
	}
	if len(tree) > maxBytes {
		return nil, false
	}
	return tree, true
}

type displayJSONBudget struct {
	left int
}

func (b *displayJSONBudget) take(size int) bool {
	if size < 0 || size > b.left {
		b.left = -1
		return false
	}
	b.left -= size
	return true
}

func (b *displayJSONBudget) text(value string) bool {
	if !b.take(2) {
		return false
	}
	if len(value) > b.left {
		b.left = -1
		return false
	}
	for index := 0; index < len(value); {
		size := 1
		c := value[index]
		if c < utf8.RuneSelf {
			index++
			switch c {
			case '"', '\\', '\b', '\f', '\n', '\r', '\t':
				size = 2
			case '<', '>', '&':
				size = 6
			default:
				if c < 0x20 {
					size = 6
				}
			}
		} else {
			r, width := utf8.DecodeRuneInString(value[index:])
			index += width
			size = width
			if r == utf8.RuneError && width == 1 {
				size = len("\ufffd")
			} else if r == '\u2028' || r == '\u2029' {
				size = 6
			}
		}
		if !b.take(size) {
			return false
		}
	}
	return true
}

func (b *displayJSONBudget) node(n *Node) bool {
	if !b.take(len(`{"type":}`)) || !b.text(n.Type) || !b.nodeAttrs(n) {
		return false
	}
	if len(n.Children) > 0 {
		if !b.take(len(`,"content":[]`)) {
			return false
		}
		for index, child := range n.Children {
			if index > 0 && !b.take(1) || !b.node(child) {
				return false
			}
		}
	}
	if n.Text != "" && (!b.take(len(`,"text":`)) || !b.text(n.Text)) {
		return false
	}
	if len(n.Marks) > 0 {
		if !b.take(len(`,"marks":[]`)) {
			return false
		}
		for index, mark := range n.Marks {
			if index > 0 && !b.take(1) || !b.take(len(`{"type":}`)) || !b.text(mark.Type) || !b.markAttrs(mark) {
				return false
			}
		}
	}
	return true
}

type displayJSONAttrs struct {
	budget *displayJSONBudget
	any    bool
}

func (a *displayJSONAttrs) add(name string, value any) {
	if a.budget.left < 0 {
		return
	}
	if !a.any {
		a.any = true
		if !a.budget.take(len(`,"attrs":{}`)) {
			return
		}
	} else if !a.budget.take(1) {
		return
	}
	if a.budget.text(name) && a.budget.take(1) {
		a.budget.value(value)
	}
}

func (b *displayJSONBudget) nodeAttrs(n *Node) bool {
	if !n.Attrs.BlockID.Present() && n.Attrs.Core == nil && len(n.Attrs.Block) == 0 && len(n.Attrs.carried) == 0 {
		return true
	}
	a := displayJSONAttrs{budget: b}
	if _, carried := n.Attrs.carried[BlockIDAttr]; !carried {
		if _, overridden := n.Attrs.Block[BlockIDAttr]; !overridden {
			if id, ok := n.Attrs.BlockID.Get(); ok {
				a.add(BlockIDAttr, id)
			} else if n.Attrs.BlockID.Present() {
				a.add(BlockIDAttr, nil)
			}
		}
	}
	if c, ok := nodeAttrCodecs[n.Type]; ok && n.Attrs.Core != nil {
		c.visit(n.Attrs.Core, attrVisit{action: mapAttrs, omitDefaults: true, display: &a, block: n.Attrs.Block, carried: n.Attrs.carried})
	}
	for name, value := range n.Attrs.Block {
		if _, carried := n.Attrs.carried[name]; !carried {
			a.add(name, value)
		}
		if b.left < 0 {
			return false
		}
	}
	for name, value := range n.Attrs.carried {
		a.add(name, value)
		if b.left < 0 {
			return false
		}
	}
	return b.left >= 0
}

func (b *displayJSONBudget) markAttrs(mark Mark) bool {
	if mark.Attrs.Core == nil && len(mark.Attrs.carried) == 0 {
		return true
	}
	a := displayJSONAttrs{budget: b}
	if c, ok := markAttrCodecs[mark.Type]; ok && mark.Attrs.Core != nil {
		c.visit(mark.Attrs.Core, attrVisit{action: mapAttrs, omitDefaults: true, display: &a, carried: mark.Attrs.carried})
	}
	for name, value := range mark.Attrs.carried {
		a.add(name, value)
		if b.left < 0 {
			return false
		}
	}
	return b.left >= 0
}

func (b *displayJSONBudget) value(value any) bool {
	switch v := value.(type) {
	case nil:
		return b.take(4)
	case string:
		return b.text(v)
	case bool:
		if v {
			return b.take(4)
		}
		return b.take(5)
	case float64:
		var scratch [32]byte
		return b.take(len(appendTokenFloat(scratch[:0], v)))
	case float32:
		return b.float32(v)
	case int:
		return b.signed(int64(v))
	case int8:
		return b.signed(int64(v))
	case int16:
		return b.signed(int64(v))
	case int32:
		return b.signed(int64(v))
	case int64:
		return b.signed(v)
	case uint:
		return b.unsigned(uint64(v))
	case uint8:
		return b.unsigned(uint64(v))
	case uint16:
		return b.unsigned(uint64(v))
	case uint32:
		return b.unsigned(uint64(v))
	case uint64:
		return b.unsigned(v)
	case uintptr:
		return b.unsigned(uint64(v))
	case []byte:
		if v == nil {
			return b.take(4)
		}
		if !b.take(2) || len(v)/3 > b.left/4 {
			b.left = -1
			return false
		}
		if !b.take(len(v) / 3 * 4) {
			return false
		}
		return len(v)%3 == 0 || b.take(4)
	case []string:
		if v == nil {
			return b.take(4)
		}
		if !b.take(2) {
			return false
		}
		for index, item := range v {
			if index > 0 && !b.take(1) || !b.text(item) {
				return false
			}
		}
		return true
	case []any:
		if v == nil {
			return b.take(4)
		}
		if !b.take(2) {
			return false
		}
		for index, item := range v {
			if index > 0 && !b.take(1) || !b.value(item) {
				return false
			}
		}
		return true
	case []float64:
		if v == nil {
			return b.take(4)
		}
		if !b.take(2) {
			return false
		}
		for index, item := range v {
			if index > 0 && !b.take(1) || !b.value(item) {
				return false
			}
		}
		return true
	case map[string]any:
		return displayJSONMap(b, v)
	case crdt.Attributes:
		return displayJSONMap(b, v)
	case BlockValues:
		return displayJSONMap(b, v)
	case json.Number:
		if v == "" {
			return b.take(1)
		}
		return b.take(len(v))
	default:
		b.left = -1
		return false
	}
}

func displayJSONMap[M ~map[string]any](b *displayJSONBudget, values M) bool {
	if values == nil {
		return b.take(4)
	}
	if !b.take(2) {
		return false
	}
	first := true
	for name, value := range values {
		if !first && !b.take(1) || !b.text(name) || !b.take(1) || !b.value(value) {
			return false
		}
		first = false
	}
	return true
}

func (b *displayJSONBudget) float32(value float32) bool {
	if nonfiniteAttrNumber(float64(value)) {
		return b.take(4)
	}
	format := byte('f')
	if abs := float32(math.Abs(float64(value))); abs != 0 && (abs < 1e-6 || abs >= 1e21) {
		format = 'e'
	}
	var scratch [32]byte
	encoded := strconv.AppendFloat(scratch[:0], float64(value), format, -1, 32)
	size := len(encoded)
	if format == 'e' && size >= 4 && encoded[size-4] == 'e' && encoded[size-3] == '-' && encoded[size-2] == '0' {
		size--
	}
	return b.take(size)
}

func (b *displayJSONBudget) signed(value int64) bool {
	var scratch [20]byte
	return b.take(len(strconv.AppendInt(scratch[:0], value, 10)))
}

func (b *displayJSONBudget) unsigned(value uint64) bool {
	var scratch [20]byte
	return b.take(len(strconv.AppendUint(scratch[:0], value, 10)))
}
