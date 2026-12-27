package pmdoc

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/internal/contracts"
)

var minutesAttributeRule = fmt.Sprintf("must be a whole number of minutes from 1 to %d", contracts.MinutesAttributeMax)

const heldMinutesRule = "must be a non-negative safe whole number of minutes"

func minutesRefusal(name string) error {
	return fmt.Errorf("attribute %q %s", name, minutesAttributeRule)
}

func heldMinutesRefusal(name string) error {
	return fmt.Errorf("attribute %q %s", name, heldMinutesRule)
}

func minutesAttributeValue(value any) (float64, bool) {
	n, ok := heldMinutesValue(value)
	return n, ok && n >= 1 && n <= contracts.MinutesAttributeMax
}

const maxHeldMinutes = 9_007_199_254_740_991

func heldMinutesValue(value any) (float64, bool) {
	n, ok := coreNumber(value)
	if !ok || !(n >= 0 && n <= maxHeldMinutes && math.Trunc(n) == n) {
		return 0, false
	}
	if n == 0 {
		return 0, true
	}
	return n, true
}

func minutesDigits(value any) string {
	n, ok := heldMinutesValue(value)
	if !ok {
		return ""
	}
	return strconv.FormatUint(uint64(n), 10)
}

func refuseSetMinutes(nodes []*Node, held func() *Node, document func() []*Node) error {
	return active.Load().refuseSetMinutes(nodes, held, document)
}

func (m *compiledManifest) refuseSetMinutes(nodes []*Node, held func() *Node, document func() []*Node) error {
	var kept, written map[typedBlockKey][]*Node
	var refusal error
	for _, root := range nodes {
		Walk(root, func(node *Node) bool {
			typ, typed := m.typedBlock(node.Type)
			if !typed {
				return true
			}
			for _, attribute := range typ.Attributes {
				if attribute.Kind != BlockAttributeMinutes {
					continue
				}
				value := node.Attrs.Block[attribute.Name]
				if value == nil || m.bridgesMinutes(Element{Kind: AttributeElement, Block: node.Type, Name: attribute.Name}) {
					continue
				}
				if _, ok := minutesAttributeValue(value); ok {
					continue
				}
				if kept == nil {
					kept = m.heldTypedBlocks(held)
					if document != nil {
						written = m.typedBlocksByKey(document()...)
					}
				}
				if after, ok := heldMinutesValue(value); !ok || !slices.Contains(heldMinutes(kept, written, node, attribute.Name), after) {
					refusal = fmt.Errorf("%w: typed block %q attribute %q: %w", ErrSchema, node.Type, attribute.Name, minutesRefusal(attribute.Name))
					return false
				}
			}
			return true
		})
		if refusal != nil {
			return refusal
		}
	}
	return nil
}

var uncreatedMinutesPattern = regexp.MustCompile(`^(?:(?:([0-9]+)h)?(?:([0-9]+)m)?|([0-9]+))$`)

func parseUncreatedMinutesAttribute(_, name string, _ BlockAttributeSchema, raw any) (any, error) {
	text, ok := raw.(string)
	if !ok {
		return nil, fmt.Errorf("must be encoded as a string, got %T", raw)
	}
	if minutes, ok := uncreatedMinutes(text); ok {
		return minutes, nil
	}
	return nil, fmt.Errorf("attribute %q must be a whole number of minutes, written in whole hours and minutes (45m, 2h or 1h30m) or as the number of minutes (90)", name)
}

func uncreatedMinutes(text string) (float64, bool) {
	parts := uncreatedMinutesPattern.FindStringSubmatch(text)
	if text == "" || parts == nil {
		return 0, false
	}
	var total uint64
	for index, scale := range [3]uint64{60, 1, 1} {
		digits := parts[index+1]
		if digits == "" {
			continue
		}
		part, err := strconv.ParseUint(digits, 10, 64)
		if err != nil || part > (maxHeldMinutes-total)/scale {
			return 0, false
		}
		total += part * scale
	}
	return float64(total), true
}

type typedBlockKey struct{ id, typ string }

func typedBlocksByKey(roots ...*Node) map[typedBlockKey][]*Node {
	return active.Load().typedBlocksByKey(roots...)
}

func (m *compiledManifest) typedBlocksByKey(roots ...*Node) map[typedBlockKey][]*Node {
	blocks := map[typedBlockKey][]*Node{}
	for _, root := range roots {
		Walk(root, func(node *Node) bool {
			_, typed := m.typedBlock(node.Type)
			if id, named := node.Attrs.BlockID.Get(); named && typed {
				key := typedBlockKey{id: id, typ: node.Type}
				blocks[key] = append(blocks[key], node)
			}
			return true
		})
	}
	return blocks
}

func heldTypedBlocks(held func() *Node) map[typedBlockKey][]*Node {
	return active.Load().heldTypedBlocks(held)
}

func (m *compiledManifest) heldTypedBlocks(held func() *Node) map[typedBlockKey][]*Node {
	if held == nil {
		return map[typedBlockKey][]*Node{}
	}
	return m.typedBlocksByKey(held())
}

func heldMinutes(kept, written map[typedBlockKey][]*Node, node *Node, name string) []float64 {
	id, named := node.Attrs.BlockID.Get()
	if !named {
		return nil
	}
	key := typedBlockKey{id: id, typ: node.Type}
	holders := kept[key]
	place := 0
	if written != nil {
		place = slices.Index(written[key], node)
	} else if len(holders) > 1 {
		var counts []float64
		for _, holder := range holders {
			if count, holds := heldMinutesValue(holder.Attrs.Block[name]); holds {
				counts = append(counts, count)
			}
		}
		return counts
	}
	if place < 0 || place >= len(holders) {
		return nil
	}
	if count, holds := heldMinutesValue(holders[place].Attrs.Block[name]); holds {
		return []float64{count}
	}
	return nil
}
