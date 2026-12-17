package pmdoc

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/internal/contracts"
)

// Where this build creates a `minutes` attribute, an API or markdown write sets or changes it only
// to a whole number of minutes from 1 to contracts.MinutesAttributeMax (minutesAttributeValue),
// the one bound the editor's minutes-attribute.ts holds too: a schema's default
// (validateAttributeSchema), and a value a write sets or changes (refuseSetMinutes), are refused
// otherwise. A write keeps a value it leaves unchanged, and may remove one. A document may hold a
// count outside the bound (heldMinutesValue), which every read, the check of a tree
// (validateAttributeValue) and the writer (encodeTypedAttribute) take. Where this build reads the
// attribute but does not create it yet (bridgesMinutes), a write sets and changes it to any count,
// and the writer writes it as its count followed by one `m`, the form the version-16 build that
// stored it reads. Either way a write reads a value in one grammar (writtenMinutes): that build's
// hours and minutes, and the plain count, which that build refuses.
//
// minutesAttributeRule is what a refusal of a `minutes` value set or changed where this build
// creates the attribute says the value must be, in the words the editor's minutes-attribute.ts
// refuses one with: a count outside the bound that a write sets or changes (refuseSetMinutes), a
// default outside it (validateAttributeSchema), and a written value the parse of a write refuses
// (parseWrittenMinutesAttribute). A value no document can hold, given as a value - a default, an
// attribute an edit sets, a value a tree holds - is refused there in heldMinutesRule's words, as
// where this build bridges the attribute: the check of each tree refuses it first
// (validateAttributeValue).
var minutesAttributeRule = fmt.Sprintf("must be a whole number of minutes from 1 to %d", contracts.MinutesAttributeMax)

// heldMinutesRule is what a refusal of a `minutes` value a document cannot hold says the value must
// be (heldMinutesValue): the words legion-envoy-v37.0.0, the version-16 build that stored the `m`
// form, refuses such a value with.
const heldMinutesRule = "must be a non-negative safe whole number of minutes"

// minutesRefusal is the refusal of a `minutes` value of attribute name that a write cannot set
// where this build creates the attribute.
func minutesRefusal(name string) error {
	return fmt.Errorf("attribute %q %s", name, minutesAttributeRule)
}

// heldMinutesRefusal is the refusal of a `minutes` value of attribute name that no document holds.
func heldMinutesRefusal(name string) error {
	return fmt.Errorf("attribute %q %s", name, heldMinutesRule)
}

// minutesAttributeValue is value as a write may set or change a `minutes` attribute: a whole
// number of minutes from 1 to contracts.MinutesAttributeMax. coreNumber also reads the numeric
// representations JSON and Yjs give back; none of them changes the count.
func minutesAttributeValue(value any) (float64, bool) {
	n, ok := heldMinutesValue(value)
	return n, ok && n >= 1 && n <= contracts.MinutesAttributeMax
}

// maxHeldMinutes is the most minutes a `minutes` attribute a document holds can count: a stored
// document may hold any whole count from 0 to JavaScript's largest safe integer
// (parseStoredTypedAttributeValue).
const maxHeldMinutes = 9_007_199_254_740_991

// heldMinutesValue is value as a document may hold a `minutes` attribute: a whole number of
// minutes from 0 to maxHeldMinutes, negative zero read as zero. A count outside
// 1..contracts.MinutesAttributeMax reads, checks and renders as that count, and a write keeps it
// where it leaves it unchanged (refuseSetMinutes); a stored document may hold one
// (parseStoredTypedAttributeValue).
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

// minutesDigits is value, a `minutes` value a document holds (heldMinutesValue), as the plain
// base-10 digits of its count, which model.BlockAttributeValue.Minutes carries to the JSON; "" for
// a value that is none.
func minutesDigits(value any) string {
	n, ok := heldMinutesValue(value)
	if !ok {
		return ""
	}
	return strconv.FormatUint(uint64(n), 10)
}

// writtenMinutesPattern is the grammar of a `minutes` value a write takes, whether or not this
// build creates the attribute: legion-envoy-v37.0.0's, the version-16 build that stored the `m`
// form, whole hours, whole minutes or both, in that order (45m, 2h, 1h30m), its submatches the
// hours and the minutes; or the plain count (90), its third submatch, which every rendering of the
// build that creates the attribute writes.
var writtenMinutesPattern = regexp.MustCompile(`^(?:(?:([0-9]+)h)?(?:([0-9]+)m)?|([0-9]+))$`)

// writtenMinutes is text, a `minutes` value in writtenMinutesPattern's grammar, as its count of
// minutes, and whether it is one: not empty, and no more than maxHeldMinutes. It refuses every
// other spelling, a sign, a fraction, a space, another unit and a count past maxHeldMinutes among
// them. Which counts a write may set or change is refuseSetMinutes's to judge.
func writtenMinutes(text string) (float64, bool) {
	parts := writtenMinutesPattern.FindStringSubmatch(text)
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

// parseWrittenMinutesAttribute is how a write's parse reads a `minutes` value of an attribute this
// build creates (typedDirectiveRefusal): in writtenMinutes's grammar, which writers and pages of
// legion-envoy-v37.0.0, and of the build that bridges to it, send and store, any whole count from
// 0 to maxHeldMinutes, so a write keeps a count a document holds outside the bound in any of its
// spellings. It refuses every other spelling in the words of minutesRefusal. A stored document's
// parse reads only the plain count and its total minutes followed by one `m`
// (parseStoredTypedAttributeValue).
func parseWrittenMinutesAttribute(_, name string, _ BlockAttributeSchema, raw any) (any, error) {
	text, ok := raw.(string)
	if !ok {
		return nil, fmt.Errorf("must be encoded as a string, got %T", raw)
	}
	if minutes, ok := writtenMinutes(text); ok {
		return minutes, nil
	}
	return nil, minutesRefusal(name)
}

// parseUncreatedMinutesAttribute is how a write's parse reads a `minutes` value of an attribute this
// build reads but cannot create yet (bridgesMinutes): in writtenMinutes's grammar, as the
// version-16 build that stored the `m` form reads one in a write, any whole count from 0 to
// maxHeldMinutes (45m, 2h, 1h30m, 0m), and as the plain count (90), which legion-envoy-v37.0.0
// refuses but the build that creates the attribute writes and reads, and which this build stores as
// `90m`, which v37.0.0 reads. Its refusal names the grammar rather than a bound, since this build
// sets no bound on the count (refuseSetMinutes). Its value is written back as its count followed by
// one `m` (encodeTypedAttribute).
func parseUncreatedMinutesAttribute(_, name string, _ BlockAttributeSchema, raw any) (any, error) {
	text, ok := raw.(string)
	if !ok {
		return nil, fmt.Errorf("must be encoded as a string, got %T", raw)
	}
	if minutes, ok := writtenMinutes(text); ok {
		return minutes, nil
	}
	return nil, fmt.Errorf("attribute %q must be a whole number of minutes, written in whole hours and minutes (45m, 2h or 1h30m) or as the number of minutes (90)", name)
}

// refuseSetMinutes is the step of refuseUncreatable that judges each `minutes` value nodes hold on
// the block it stands on, naming the first it refuses in document order, or nil. Where this build
// cannot create the attribute yet (bridgesMinutes), it refuses none: a write sets and changes a
// value as the version-16 build that stored the form does, which takes any whole count it reads,
// and every rendering writes the value as its count followed by one `m` (encodeTypedAttribute), the
// one form that build reads. So production's build and this one, serving one store during a roll
// or after a rollback, each take every write of a size the other takes but the plain count, which
// only this one takes, and each reads what the other wrote. Where this build creates the
// attribute, a count the block may keep (heldMinutes), in any spelling a write reads, is kept, and
// a value set or changed outside 1..contracts.MinutesAttributeMax is refused in the words the
// parse of a write refuses a spelling it does not read with (parseWrittenMinutesAttribute,
// minutesRefusal), whichever spelling gave the count. whole is whether nodes are the whole
// document the write stores over held, rather than a fragment it puts into held's document
// (heldMinutes). held answers nil for a write that starts from nothing, and is called only where
// nodes hold a value to compare.
func refuseSetMinutes(nodes []*Node, held func() *Node, whole bool) error {
	var kept, written map[typedBlockKey][]*Node
	var refusal error
	for _, root := range nodes {
		Walk(root, func(node *Node) bool {
			typ, typed := typedBlock(node.Type)
			if !typed {
				return true
			}
			for _, attribute := range typ.Attributes {
				if attribute.Kind != BlockAttributeMinutes {
					continue
				}
				value := node.Attrs.Block[attribute.Name]
				if value == nil || bridgesMinutes(Element{Kind: AttributeElement, Block: node.Type, Name: attribute.Name}) {
					continue
				}
				if _, ok := minutesAttributeValue(value); ok {
					continue
				}
				if kept == nil {
					kept = heldTypedBlocks(held)
					if whole {
						written = typedBlocksByKey(nodes...)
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

// typedBlockKey is a typed block's id and type, under which heldMinutes pairs a write's blocks with
// the ones the document it starts from holds.
type typedBlockKey struct{ id, typ string }

// typedBlocksByKey is each typed block of roots that has an id, by its id and type, in document
// order.
func typedBlocksByKey(roots ...*Node) map[typedBlockKey][]*Node {
	blocks := map[typedBlockKey][]*Node{}
	for _, root := range roots {
		Walk(root, func(node *Node) bool {
			if id, named := node.Attrs.BlockID.Get(); named && IsTypedBlock(node.Type) {
				key := typedBlockKey{id: id, typ: node.Type}
				blocks[key] = append(blocks[key], node)
			}
			return true
		})
	}
	return blocks
}

// heldTypedBlocks is typedBlocksByKey of the document held answers; an empty map for a nil held
// or one that answers nil.
func heldTypedBlocks(held func() *Node) map[typedBlockKey][]*Node {
	if held == nil {
		return map[typedBlockKey][]*Node{}
	}
	return typedBlocksByKey(held())
}

// heldMinutes is each count node may keep under its `minutes` attribute name, which kept, the
// blocks of the document the write starts from (heldTypedBlocks), holds. A write's block is paired
// with a block of kept by its id and type. Where written holds the whole document the write stores
// (typedBlocksByKey), node, the i-th block of its id and type there in document order, is paired
// with the i-th such block of kept: a block whose id is its own is paired with the block of that
// id, and the copies a browser's paste leaves under one id until a settlement stamps them are
// paired in their order. A fragment a write puts into the document (written nil) has no place in
// that order: its block is paired with the block of its id and type where kept holds one, and where
// kept holds more, any count they hold may be kept. A write that puts a fragment into a document
// writes that document whole after it (Update, UpdateDocument), which pairs by place, so no count
// a block's place refuses is stored. A node with no id, or with no block to pair with, may keep
// none.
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
