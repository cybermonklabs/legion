package pmdoc

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
)

// An API or markdown write sets or changes a `minutes` attribute only where this build creates the
// attribute, and then only to a whole number of minutes from 1 to contracts.MinutesAttributeMax
// (minutesAttributeValue), the one bound the editor's minutes-attribute.ts holds too: a schema's
// default (validateAttributeSchema), and a value a write sets or changes (refuseSetMinutes), are
// refused otherwise. A write keeps a value it leaves unchanged, and may remove one. A document may
// hold a count outside the bound (heldMinutesValue), which every read, the check of a tree
// (validateAttributeValue) and the writer (encodeTypedAttribute) take.
//
// minutesAttributeRule is what a refusal of a `minutes` value says the value must be, in the words
// the editor's minutes-attribute.ts refuses one with.
var minutesAttributeRule = fmt.Sprintf("must be a whole number of minutes from 1 to %d", contracts.MinutesAttributeMax)

// minutesRefusal is the refusal of a `minutes` value of attribute name that the read or the write
// cannot take.
func minutesRefusal(name string) error {
	return fmt.Errorf("attribute %q %s", name, minutesAttributeRule)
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

// minutesUnitsPattern is the grammar of a `minutes` value written with units that
// legion-envoy-v37.0.0 takes in a write: whole hours, whole minutes or both, in that order (45m,
// 2h, 1h30m). That release stores every value as its total minutes followed by one `m`.
var minutesUnitsPattern = regexp.MustCompile(`^(?:([0-9]+)h)?(?:([0-9]+)m)?$`)

// parseWrittenMinutesAttribute is how a write's parse reads a `minutes` value of an attribute this
// build creates (typedDirectiveRefusal): the plain count (90), which every rendering of this build
// writes, or the grammar legion-envoy-v37.0.0 takes in a write (minutesUnitsPattern: 45m, 2h,
// 1h30m, 90m), which writers and pages of that release, and the build that bridges to it, send and
// store. It takes any whole count from 0 to maxHeldMinutes, so a write keeps a count a document
// holds outside the bound in any of those spellings; which counts it may set or change is
// refuseSetMinutes's to judge. It refuses every other spelling, a sign, a fraction, a space,
// another unit, an empty value and a count past maxHeldMinutes among them, in the words of
// minutesRefusal. A stored document's parse reads only the plain count and its total minutes
// followed by one `m` (parseStoredTypedAttributeValue).
func parseWrittenMinutesAttribute(_, name string, _ BlockAttributeSchema, raw any) (any, error) {
	text, ok := raw.(string)
	if !ok {
		return nil, fmt.Errorf("must be encoded as a string, got %T", raw)
	}
	if count, err := strconv.ParseUint(text, 10, 64); err == nil {
		minutes, ok := heldMinutesValue(float64(count))
		if !ok {
			return nil, minutesRefusal(name)
		}
		return minutes, nil
	}
	if text == "" || !minutesUnitsPattern.MatchString(text) {
		return nil, minutesRefusal(name)
	}
	hours, minutes, hasHours := strings.Cut(text, "h")
	if !hasHours {
		hours, minutes = "", hours
	}
	var total uint64
	for index, digits := range [2]string{hours, strings.TrimSuffix(minutes, "m")} {
		if digits == "" {
			continue
		}
		scale := uint64(1)
		if index == 0 {
			scale = 60
		}
		part, err := strconv.ParseUint(digits, 10, 64)
		if err != nil || part > (maxHeldMinutes-total)/scale {
			return nil, minutesRefusal(name)
		}
		total += part * scale
	}
	return float64(total), nil
}

// refuseSetMinutes is the step of refuseUncreatable that judges each `minutes` value nodes hold on
// the block it stands on, naming the first it refuses in document order, or nil. A count the block
// may keep (heldMinutes), in any spelling a write reads, is kept. Where this build cannot create
// the attribute yet, every other value is refused: one on a block paired with a block of held that
// holds another count, naming that count, which the write may give again or remove
// (heldMinutesRefusal), and any other (uncreatableRefusal), whose words name no count and so hold
// for a fragment's block whose place does not settle which count is its own. So until the raise
// that creates plan_task's size, no API or markdown write sets or changes one, even in a document
// that holds sizes. The room takes a browser's Yjs update unchecked, though, so a page of the
// version-16 build that stored the form sets and changes sizes until it reloads. That build, which
// reads no size written in the plain form, meets none all the same: every rendering writes a value
// of an attribute this build cannot create as its count followed by one `m`
// (encodeTypedAttribute). Where this build creates the attribute, a value set or changed outside
// 1..contracts.MinutesAttributeMax is refused in the words the parse of a write refuses a spelling
// it does not read with (parseWrittenMinutesAttribute, minutesRefusal), whichever spelling gave
// the count. whole is whether nodes are the whole document the write stores over held, rather than
// a fragment it puts into held's document (heldMinutes). held answers nil for a write that starts
// from nothing, and is called only where nodes hold a value to compare.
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
				if value == nil {
					continue
				}
				element := Element{Kind: AttributeElement, Block: node.Type, Name: attribute.Name}
				creates := createsElement(element)
				if _, ok := minutesAttributeValue(value); ok && creates {
					continue
				}
				if kept == nil {
					kept = heldTypedBlocks(held)
					if whole {
						written = typedBlocksByKey(nodes...)
					}
				}
				counts, placed := heldMinutes(kept, written, node, attribute.Name)
				after, ok := heldMinutesValue(value)
				switch {
				case ok && slices.Contains(counts, after):
				case !creates && placed && len(counts) > 0:
					refusal = heldMinutesRefusal(node, attribute.Name, counts[0])
				case !creates:
					refusal = uncreatableRefusal(element)
				default:
					refusal = fmt.Errorf("%w: typed block %q attribute %q: %w", ErrSchema, node.Type, attribute.Name, minutesRefusal(attribute.Name))
				}
				if refusal != nil {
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
// blocks of the document the write starts from (heldTypedBlocks), holds, and whether node's place
// settles which block of kept is its own. A write's block is paired with a block of kept by its id
// and type. Where written holds the whole document the write stores (typedBlocksByKey), node, the
// i-th block of its id and type there in document order, is paired with the i-th such block of
// kept: a block whose id is its own is paired with the block of that id, and the copies a browser's
// paste leaves under one id until a settlement stamps them are paired in their order. A fragment a
// write puts into the document (written nil) has no place in that order: its block is paired with
// the block of its id and type where kept holds one, and where kept holds more its place is not
// settled, and any count they hold may be kept. A write that puts a fragment into a document
// writes that document whole after it (Update, UpdateDocument), which pairs by place, so no count
// a block's place refuses is stored. A node with no id, or with no block to pair with, may keep
// none.
func heldMinutes(kept, written map[typedBlockKey][]*Node, node *Node, name string) (counts []float64, placed bool) {
	id, named := node.Attrs.BlockID.Get()
	if !named {
		return nil, true
	}
	key := typedBlockKey{id: id, typ: node.Type}
	holders := kept[key]
	place := 0
	if written != nil {
		place = slices.Index(written[key], node)
	} else if len(holders) > 1 {
		for _, holder := range holders {
			if count, holds := heldMinutesValue(holder.Attrs.Block[name]); holds {
				counts = append(counts, count)
			}
		}
		return counts, false
	}
	if place < 0 || place >= len(holders) {
		return nil, true
	}
	if count, holds := heldMinutesValue(holders[place].Attrs.Block[name]); holds {
		return []float64{count}, true
	}
	return nil, true
}

// heldMinutesRefusal is the refusal of a write that changes count, the `minutes` value attribute
// name of the block of held paired with node holds already (heldMinutes), where this build cannot
// create the attribute yet. It names the block and the count, which the write may give again or
// remove: an attribute edit gives the count as the number, and markdown in either spelling.
func heldMinutesRefusal(node *Node, name string, count float64) error {
	digits := strconv.FormatUint(uint64(count), 10)
	return fmt.Errorf("%w: typed block %q of type %q holds attribute %q as %s, and this Dispatch build cannot change it yet: give it %s (in markdown, %s or %sm), or remove it",
		ErrSchema, node.ID(), node.Type, name, digits, digits, digits, digits)
}
