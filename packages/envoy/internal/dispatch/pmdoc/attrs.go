package pmdoc

import (
	"iter"
	"maps"
	"math"
	"reflect"
	"slices"
	"strings"
	"unsafe"

	"github.com/reearth/ygo/crdt"
)

type attrState uint8

const (
	attrAbsent attrState = iota
	attrNull
	attrHeld
)

// Attr distinguishes an absent attribute, an explicit null and a held value.
// Its zero value is absent.
type Attr[T any] struct {
	value T
	state attrState
}

func Null[T any]() Attr[T]       { return Attr[T]{state: attrNull} }
func Some[T any](v T) Attr[T]    { return Attr[T]{value: v, state: attrHeld} }
func (a Attr[T]) Get() (T, bool) { return a.value, a.state == attrHeld }
func (a Attr[T]) Value() T       { return a.value }
func (a Attr[T]) Present() bool  { return a.state != attrAbsent }
func (a Attr[T]) Or(def T) T {
	if a.state == attrHeld {
		return a.value
	}
	return def
}

// IntOr truncates fractions and saturates finite values at the int bounds.
// An absent, null or non-finite value reads as the default.
func IntOr(a Attr[float64], def int) int {
	v, ok := a.Get()
	switch {
	case !ok || math.IsNaN(v) || math.IsInf(v, 0):
		return def
	case v >= float64(math.MaxInt):
		return math.MaxInt
	case v <= float64(math.MinInt):
		return math.MinInt
	default:
		return int(v)
	}
}

// BlockValues holds a typed block's values as declared by the installed manifest.
// Lists of strings or block references have type []string.
type BlockValues map[string]any

type carriedAttrs map[string]any

// Attrs holds a node's identity, its core fields or typed block values, and any
// unrecognized core attributes or malformed known values it must write back unchanged.
type Attrs struct {
	BlockID Attr[string] `attr:"blockId"`
	Core    CoreAttrs
	Block   BlockValues
	carried carriedAttrs
}

func (n *Node) ID() string { return n.Attrs.BlockID.Value() }

// CoreAttrs is the closed set of attribute structs of core nodes.
type CoreAttrs interface{ equal(CoreAttrs) bool }

type HeadingAttrs struct {
	ID    Attr[string]  `attr:"id"`
	Level Attr[float64] `attr:"level"`
}
type CodeBlockAttrs struct {
	Language Attr[string] `attr:"language"`
}
type ImageAttrs struct {
	Src   Attr[string] `attr:"src"`
	Alt   Attr[string] `attr:"alt"`
	Title Attr[string] `attr:"title"`
}
type HardbreakAttrs struct {
	IsInline Attr[bool] `attr:"isInline"`
}
type HTMLAttrs struct {
	Value Attr[string] `attr:"value"`
}
type BulletListAttrs struct {
	Spread Attr[bool] `attr:"spread"`
}
type OrderedListAttrs struct {
	Order  Attr[float64] `attr:"order"`
	Spread Attr[bool]    `attr:"spread"`
}
type ListItemAttrs struct {
	Label    Attr[string] `attr:"label"`
	ListType Attr[string] `attr:"listType"`
	Checked  Attr[bool]   `attr:"checked"`
	Spread   Attr[bool]   `attr:"spread"`
}
type TableCellAttrs struct {
	Colspan   Attr[float64]   `attr:"colspan"`
	Rowspan   Attr[float64]   `attr:"rowspan"`
	Colwidth  Attr[[]float64] `attr:"colwidth"`
	Alignment Attr[string]    `attr:"alignment"`
}
type FootnoteAttrs struct {
	Label Attr[string] `attr:"label"`
}

// MarkAttrs is a mark's typed fields and its unrecognized values.
type MarkAttrs struct {
	Core    CoreMarkAttrs
	carried carriedAttrs
}

// CoreMarkAttrs is the closed set of attribute structs of marks.
type CoreMarkAttrs interface{ equalMark(CoreMarkAttrs) bool }

type LinkAttrs struct {
	Href  Attr[string] `attr:"href"`
	Title Attr[string] `attr:"title"`
}
type StrongAttrs struct {
	Marker Attr[string] `attr:"marker"`
}
type EmphasisAttrs struct {
	Marker Attr[string] `attr:"marker"`
}
type RecordMarkAttrs struct {
	ID Attr[string] `attr:"id"`
	By Attr[string] `attr:"by"`
}
type SuggestionMarkAttrs struct {
	ID                         Attr[string] `attr:"id"`
	Kind                       Attr[string] `attr:"kind"`
	By                         Attr[string] `attr:"by"`
	Content                    Attr[string] `attr:"content"`
	Status                     Attr[string] `attr:"status"`
	CreatedAt                  Attr[string] `attr:"createdAt"`
	RunID                      Attr[string] `attr:"runId"`
	FocusAreaID                Attr[string] `attr:"focusAreaId"`
	FocusAreaName              Attr[string] `attr:"focusAreaName"`
	AgentID                    Attr[string] `attr:"agentId"`
	ProposalID                 Attr[string] `attr:"proposalId"`
	Provisional                Attr[bool]   `attr:"provisional"`
	Orchestrator               Attr[bool]   `attr:"orchestrator"`
	DebugAutoFixedQuotes       Attr[bool]   `attr:"debugAutoFixedQuotes"`
	DebugAutoFixedQuotesReason Attr[string] `attr:"debugAutoFixedQuotesReason"`
}

// MalformedSuggestionKind reports a proofSuggestion's non-string kind carried
// for writeback. The document service refuses it rather than applying a default.
func (a MarkAttrs) MalformedSuggestionKind() (any, bool) {
	if _, suggestion := a.Core.(SuggestionMarkAttrs); !suggestion {
		return nil, false
	}
	value, found := a.carried["kind"]
	return value, found
}

func (a MarkAttrs) ID() Attr[string] {
	switch core := a.Core.(type) {
	case RecordMarkAttrs:
		return core.ID
	case SuggestionMarkAttrs:
		return core.ID
	}
	return Attr[string]{}
}

func (a MarkAttrs) By() Attr[string] {
	switch core := a.Core.(type) {
	case RecordMarkAttrs:
		return core.By
	case SuggestionMarkAttrs:
		return core.By
	}
	return Attr[string]{}
}

// HeapBytes estimates the heap held by the node's attributes, not including
// the Attrs struct embedded in the node.
func (a Attrs) HeapBytes() int64 {
	return int64(len(a.BlockID.Value())) + coreAttrsWeight(a.Core) + attrsWeight(a.Block) + attrsWeight(a.carried)
}

// HeapBytes estimates the heap held by the mark's attributes, not including
// the MarkAttrs struct embedded in the mark.
func (a MarkAttrs) HeapBytes() int64 {
	return coreAttrsWeight(a.Core) + attrsWeight(a.carried)
}

// coreAttrsWeight counts the attribute struct boxed by the Core interface and
// the backing storage for its strings and slices.
func coreAttrsWeight(value any) int64 {
	switch core := value.(type) {
	case HeadingAttrs:
		return int64(unsafe.Sizeof(core)) + int64(len(core.ID.Value()))
	case CodeBlockAttrs:
		return int64(unsafe.Sizeof(core)) + int64(len(core.Language.Value()))
	case ImageAttrs:
		return int64(unsafe.Sizeof(core)) + int64(len(core.Src.Value())+len(core.Alt.Value())+len(core.Title.Value()))
	case HardbreakAttrs:
		return int64(unsafe.Sizeof(core))
	case HTMLAttrs:
		return int64(unsafe.Sizeof(core)) + int64(len(core.Value.Value()))
	case BulletListAttrs:
		return int64(unsafe.Sizeof(core))
	case OrderedListAttrs:
		return int64(unsafe.Sizeof(core))
	case ListItemAttrs:
		return int64(unsafe.Sizeof(core)) + int64(len(core.Label.Value())+len(core.ListType.Value()))
	case TableCellAttrs:
		return int64(unsafe.Sizeof(core)) + int64(len(core.Alignment.Value())) +
			int64(cap(core.Colwidth.Value()))*int64(unsafe.Sizeof(float64(0)))
	case FootnoteAttrs:
		return int64(unsafe.Sizeof(core)) + int64(len(core.Label.Value()))
	case LinkAttrs:
		return int64(unsafe.Sizeof(core)) + int64(len(core.Href.Value())+len(core.Title.Value()))
	case StrongAttrs:
		return int64(unsafe.Sizeof(core)) + int64(len(core.Marker.Value()))
	case EmphasisAttrs:
		return int64(unsafe.Sizeof(core)) + int64(len(core.Marker.Value()))
	case RecordMarkAttrs:
		return int64(unsafe.Sizeof(core)) + int64(len(core.ID.Value())+len(core.By.Value()))
	case SuggestionMarkAttrs:
		return int64(unsafe.Sizeof(core)) + int64(len(core.ID.Value())+len(core.Kind.Value())+len(core.By.Value())+
			len(core.Content.Value())+len(core.Status.Value())+len(core.CreatedAt.Value())+len(core.RunID.Value())+
			len(core.FocusAreaID.Value())+len(core.FocusAreaName.Value())+len(core.AgentID.Value())+
			len(core.ProposalID.Value())+len(core.DebugAutoFixedQuotesReason.Value()))
	}
	return 0
}

// An attribute map's header and each group of eight slots in its table, each
// slot a string key and an interface value beside the group's control word;
// and the header of a string or a list boxed by an interface value.
const (
	treeMapOverhead   = 48
	treeGroupOverhead = 8 + 8*int64(unsafe.Sizeof("")+unsafe.Sizeof(any(nil)))
	treeStringBoxed   = int64(unsafe.Sizeof(""))
	treeListBoxed     = int64(unsafe.Sizeof([]any(nil)))
)

// attrsWeight is the heap an attribute map holds: its header and groups - one for up to eight
// attributes, and past that a table of a power of two slots at most 7/8 full - each key's bytes,
// and what each value boxes (boxedWeight).
func attrsWeight[M ~map[string]any](attrs M) int64 {
	if attrs == nil {
		return 0
	}
	slots, count := int64(8), int64(len(attrs))
	for count > 8 && slots*7 < count*8 {
		slots *= 2
	}
	weight := treeMapOverhead + slots/8*treeGroupOverhead
	for name, value := range attrs {
		weight += int64(len(name)) + boxedWeight(value)
	}
	return weight
}

// boxedWeight is what an attribute value holds beside its interface slot: a string's header
// and bytes, a list's header, slots and what each holds, or a nested attribute map. The estimate
// does not charge scalar boxes.
func boxedWeight(value any) int64 {
	switch value := value.(type) {
	case string:
		return treeStringBoxed + int64(len(value))
	case []string:
		weight := treeListBoxed + int64(cap(value))*treeStringBoxed
		for _, item := range value {
			weight += int64(len(item))
		}
		return weight
	case []any:
		weight := treeListBoxed + int64(cap(value))*int64(unsafe.Sizeof(any(nil)))
		for _, item := range value {
			weight += boxedWeight(item)
		}
		return weight
	case []byte:
		return treeListBoxed + int64(cap(value))
	case map[string]any:
		return attrsWeight(value)
	case crdt.Attributes:
		return attrsWeight(value)
	}
	return 0
}

func attrsOf[T any](core any) T {
	v, _ := core.(T)
	return v
}

// A struct with no held fields compares equal to a missing Core, as a map
// holding nulls compared equal to a map with no corresponding keys.
func comparableCore[T any](core any) (T, bool) {
	if core == nil {
		var zero T
		return zero, true
	}
	v, ok := core.(T)
	return v, ok
}

func equalAttr[T comparable](a, b Attr[T]) bool {
	return (a.state == attrHeld) == (b.state == attrHeld) && a.value == b.value
}

func equalNumberAttr(a, b Attr[float64]) bool {
	return (a.state == attrHeld) == (b.state == attrHeld) && sameAttrNumber(a.value, b.value)
}

func sameAttrNumber(a, b float64) bool {
	return a == b || (math.IsNaN(a) && math.IsNaN(b))
}

func (a HeadingAttrs) equal(other CoreAttrs) bool {
	b, ok := comparableCore[HeadingAttrs](other)
	return ok && equalAttr(a.ID, b.ID) && equalNumberAttr(a.Level, b.Level)
}
func (a CodeBlockAttrs) equal(other CoreAttrs) bool {
	b, ok := comparableCore[CodeBlockAttrs](other)
	return ok && equalAttr(a.Language, b.Language)
}
func (a ImageAttrs) equal(other CoreAttrs) bool {
	b, ok := comparableCore[ImageAttrs](other)
	return ok && equalAttr(a.Src, b.Src) && equalAttr(a.Alt, b.Alt) && equalAttr(a.Title, b.Title)
}
func (a HardbreakAttrs) equal(other CoreAttrs) bool {
	b, ok := comparableCore[HardbreakAttrs](other)
	return ok && equalAttr(a.IsInline, b.IsInline)
}
func (a HTMLAttrs) equal(other CoreAttrs) bool {
	b, ok := comparableCore[HTMLAttrs](other)
	return ok && equalAttr(a.Value, b.Value)
}
func (a BulletListAttrs) equal(other CoreAttrs) bool {
	b, ok := comparableCore[BulletListAttrs](other)
	return ok && equalAttr(a.Spread, b.Spread)
}
func (a OrderedListAttrs) equal(other CoreAttrs) bool {
	b, ok := comparableCore[OrderedListAttrs](other)
	return ok && equalNumberAttr(a.Order, b.Order) && equalAttr(a.Spread, b.Spread)
}
func (a ListItemAttrs) equal(other CoreAttrs) bool {
	b, ok := comparableCore[ListItemAttrs](other)
	return ok && equalAttr(a.Label, b.Label) && equalAttr(a.ListType, b.ListType) && equalAttr(a.Checked, b.Checked) && equalAttr(a.Spread, b.Spread)
}
func (a TableCellAttrs) equal(other CoreAttrs) bool {
	b, ok := comparableCore[TableCellAttrs](other)
	return ok && equalNumberAttr(a.Colspan, b.Colspan) && equalNumberAttr(a.Rowspan, b.Rowspan) && equalAttr(a.Alignment, b.Alignment) &&
		(a.Colwidth.state == attrHeld) == (b.Colwidth.state == attrHeld) && slices.EqualFunc(a.Colwidth.value, b.Colwidth.value, sameAttrNumber)
}
func (a FootnoteAttrs) equal(other CoreAttrs) bool {
	b, ok := comparableCore[FootnoteAttrs](other)
	return ok && equalAttr(a.Label, b.Label)
}
func (a LinkAttrs) equalMark(other CoreMarkAttrs) bool {
	b, ok := comparableCore[LinkAttrs](other)
	return ok && equalAttr(a.Href, b.Href) && equalAttr(a.Title, b.Title)
}
func (a StrongAttrs) equalMark(other CoreMarkAttrs) bool {
	b, ok := comparableCore[StrongAttrs](other)
	return ok && equalAttr(a.Marker, b.Marker)
}
func (a EmphasisAttrs) equalMark(other CoreMarkAttrs) bool {
	b, ok := comparableCore[EmphasisAttrs](other)
	return ok && equalAttr(a.Marker, b.Marker)
}
func (a RecordMarkAttrs) equalMark(other CoreMarkAttrs) bool {
	b, ok := comparableCore[RecordMarkAttrs](other)
	return ok && equalAttr(a.ID, b.ID) && equalAttr(a.By, b.By)
}
func (a SuggestionMarkAttrs) equalMark(other CoreMarkAttrs) bool {
	b, ok := comparableCore[SuggestionMarkAttrs](other)
	return ok && equalAttr(a.ID, b.ID) && equalAttr(a.Kind, b.Kind) && equalAttr(a.By, b.By) &&
		equalAttr(a.Content, b.Content) && equalAttr(a.Status, b.Status) && equalAttr(a.CreatedAt, b.CreatedAt) &&
		equalAttr(a.RunID, b.RunID) && equalAttr(a.FocusAreaID, b.FocusAreaID) && equalAttr(a.FocusAreaName, b.FocusAreaName) &&
		equalAttr(a.AgentID, b.AgentID) && equalAttr(a.ProposalID, b.ProposalID) && equalAttr(a.Provisional, b.Provisional) &&
		equalAttr(a.Orchestrator, b.Orchestrator) && equalAttr(a.DebugAutoFixedQuotes, b.DebugAutoFixedQuotes) &&
		equalAttr(a.DebugAutoFixedQuotesReason, b.DebugAutoFixedQuotesReason)
}

type attrDecl struct {
	name          string
	editorDefault any
	hasDefault    bool
	omit          bool
	liveNone      any // non-nil only where the browser writes a sentinel instead of a null
}

type tokenScalar uint8

const (
	tokenBoxed tokenScalar = iota
	tokenString
	tokenNumber
)

type attrEntry struct {
	name   string
	value  any
	core   bool // declared core field, not a block value, block id or carried value
	kind   tokenScalar
	text   string  // unboxed token string
	number float64 // unboxed token number
}

func valueAs[T any](v any) (T, bool) { out, ok := v.(T); return out, ok }

func coreNumber(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	}
	return 0, false
}

func coreHeadingLevel(v any) (float64, bool) {
	n, ok := coreNumber(v)
	return n, ok && n >= 1 && n <= 6 && math.Trunc(n) == n
}

const maxOrderedListNumber = 999_999_999

func coreListOrder(v any) (float64, bool) {
	n, ok := coreNumber(v)
	return n, ok && n >= 0 && n <= maxOrderedListNumber && math.Trunc(n) == n
}

func coreWidths(v any) ([]float64, bool) {
	switch widths := v.(type) {
	case []float64:
		return slices.Clone(widths), true
	case []any:
		out := make([]float64, len(widths))
		for i, width := range widths {
			n, ok := coreNumber(width)
			if !ok {
				return nil, false
			}
			out[i] = n
		}
		return out, true
	}
	return nil, false
}

func def(name string, value any, omit bool) attrDecl {
	return attrDecl{name: name, editorDefault: value, hasDefault: true, omit: omit}
}

func (d attrDecl) live(none string) attrDecl {
	d.liveNone = none
	return d
}

type attrAction uint8

const (
	registerAttrs attrAction = iota
	decodeAttrs
	appendAttrs
	tokenAttrsOnly
	mapAttrs
	fillAttrs
	rewriteAttrs
	checkNul
	matchAttrs
	matchUpdateAttrs
	// displayAttrEntries appends what mapAttrs puts with its defaults left out, as entries
	// (Attrs.appendDisplayEntries), so the display tree writes a node's attributes with no map
	// built for them.
	displayAttrEntries
)

// A codec walks its concrete fields directly. Only the result that belongs to
// the tree is boxed; field access never sends the address of a core struct
// through a function value.
type attrVisit struct {
	action       attrAction
	live         bool
	omitDefaults bool
	own          bool
	found        bool
	matched      int
	raw          map[string]any
	updating     *crdt.YXmlElement
	carried      carriedAttrs
	entries      []attrEntry
	object       map[string]any
	decls        []attrDecl
	change       func(string) string
}

func visitAttr[T any](v *attrVisit, decl attrDecl, attr *Attr[T], decode func(any) (T, bool)) {
	switch v.action {
	case registerAttrs:
		v.decls = append(v.decls, decl)
	case decodeAttrs:
		raw, ok := v.raw[decl.name]
		if !ok {
			return
		}
		if v.live && decl.liveNone != nil && raw == decl.liveNone {
			raw = nil
		}
		if !setDecodedAttr(attr, raw, decode) {
			carry(&v.carried, decl.name, raw, v.own)
		}
	case matchAttrs:
		if v.found {
			return
		}
		raw := v.raw[decl.name]
		if v.live && decl.liveNone != nil && raw == decl.liveNone {
			raw = nil
		}
		if raw != nil {
			if widths, ok := any(attr.value).([]float64); ok {
				if equal, decoded := matchCoreWidths(widths, raw); decoded {
					v.found = attr.state != attrHeld || !equal
					return
				}
			} else if decoded, ok := decode(raw); ok {
				v.found = attr.state != attrHeld || !sameCoreAttrValue(attr.value, decoded)
				return
			}
			v.found = !sameCarriedValue(raw, v.carried[decl.name])
			v.matched++
		}
		v.found = v.found || attr.state == attrHeld
	case appendAttrs, matchUpdateAttrs:
		entry := attrEntry{name: decl.name, core: true}
		if v.live && decl.liveNone != nil && attr.state != attrHeld {
			if _, carried := v.carried[decl.name]; !carried {
				entry.value = decl.liveNone
				v.emitEntry(entry)
				return
			}
		}
		switch attr.state {
		case attrHeld:
			entry.value = attr.value
			v.emitEntry(entry)
		case attrNull:
			v.emitEntry(entry)
		}
	case tokenAttrsOnly:
		if attr.state == attrHeld {
			e := attrEntry{name: decl.name}
			switch value := any(attr.value).(type) {
			case string:
				e.kind, e.text = tokenString, value
			case float64:
				e.kind, e.number = tokenNumber, value
			default:
				e.value = attr.value
			}
			v.entries = append(v.entries, e)
		}
	case mapAttrs:
		if attr.state == attrHeld {
			if !v.omitDefaults || !decl.omit || any(attr.value) != decl.editorDefault {
				putAttr(&v.object, decl.name, attr.value)
			}
		} else if attr.state == attrNull && (!v.omitDefaults || !decl.omit || decl.editorDefault != nil) {
			putAttr(&v.object, decl.name, nil)
		}
	case displayAttrEntries:
		// mapAttrs' rule with omitDefaults, as the display tree takes it (asMap's display).
		if attr.state == attrHeld {
			if !decl.omit || any(attr.value) != decl.editorDefault {
				v.entries = append(v.entries, displayEntry(decl.name, attr.value))
			}
		} else if attr.state == attrNull && (!decl.omit || decl.editorDefault != nil) {
			v.entries = append(v.entries, attrEntry{name: decl.name})
		}
	case fillAttrs:
		if _, carried := v.carried[decl.name]; !carried && decl.omit && attr.state == attrAbsent {
			setDecodedAttr(attr, decl.editorDefault, decode)
		}
	case rewriteAttrs, checkNul:
		if text, ok := any(attr.value).(string); ok && attr.state == attrHeld {
			if v.action == checkNul {
				v.found = v.found || strings.IndexByte(text, 0) >= 0
			} else if rewritten := v.change(text); rewritten != text {
				attr.value = any(rewritten).(T)
				v.found = true
			}
		}
	}
}

func (v *attrVisit) emitEntry(entry attrEntry) {
	if v.action != matchUpdateAttrs {
		v.entries = append(v.entries, entry)
		return
	}
	current, held := v.updating.GetAttributeValue(entry.name)
	if entry.value == nil {
		v.found = v.found || held
		return
	}
	v.matched++
	v.found = v.found || !held || !sameYjsAttribute(entry.value, current)
}

// The codec has already decoded both sides to the same core type.
func sameCoreAttrValue[T any](a, b T) bool {
	if number, ok := any(a).(float64); ok {
		return sameAttrNumber(number, any(b).(float64))
	}
	return any(a) == any(b)
}

// matchCoreWidths compares a raw list without constructing its []float64 form.
// A list with a nonnumeric member is not a core value; it belongs to carried.
func matchCoreWidths(want []float64, raw any) (equal, decoded bool) {
	switch values := raw.(type) {
	case []float64:
		return slices.EqualFunc(want, values, sameAttrNumber), true
	case []any:
		equal = len(want) == len(values)
		for i, value := range values {
			number, ok := coreNumber(value)
			if !ok {
				return false, false
			}
			equal = equal && sameAttrNumber(want[i], number)
		}
		return equal, true
	default:
		return false, false
	}
}

func setDecodedAttr[T any](attr *Attr[T], raw any, decode func(any) (T, bool)) bool {
	if raw == nil {
		*attr = Null[T]()
		return true
	}
	value, ok := decode(raw)
	if ok {
		*attr = Some(value)
	}
	return ok
}

func putAttr(out *map[string]any, name string, value any) {
	if *out == nil {
		*out = make(map[string]any)
	}
	(*out)[name] = value
}

func headingFields(a HeadingAttrs, v attrVisit) (HeadingAttrs, attrVisit) {
	visitAttr(&v, def("id", "", true), &a.ID, valueAs[string])
	visitAttr(&v, def("level", 1.0, true), &a.Level, coreHeadingLevel)
	return a, v
}

func codeBlockFields(a CodeBlockAttrs, v attrVisit) (CodeBlockAttrs, attrVisit) {
	visitAttr(&v, def("language", "", true).live(""), &a.Language, valueAs[string])
	return a, v
}

func imageFields(a ImageAttrs, v attrVisit) (ImageAttrs, attrVisit) {
	visitAttr(&v, def("src", "", true), &a.Src, valueAs[string])
	visitAttr(&v, def("alt", "", true), &a.Alt, valueAs[string])
	visitAttr(&v, def("title", "", true).live(""), &a.Title, valueAs[string])
	return a, v
}

func hardbreakFields(a HardbreakAttrs, v attrVisit) (HardbreakAttrs, attrVisit) {
	visitAttr(&v, def("isInline", false, true), &a.IsInline, valueAs[bool])
	return a, v
}

func htmlFields(a HTMLAttrs, v attrVisit) (HTMLAttrs, attrVisit) {
	visitAttr(&v, def("value", "", true), &a.Value, valueAs[string])
	return a, v
}

func bulletListFields(a BulletListAttrs, v attrVisit) (BulletListAttrs, attrVisit) {
	visitAttr(&v, def("spread", false, true), &a.Spread, valueAs[bool])
	return a, v
}

func orderedListFields(a OrderedListAttrs, v attrVisit) (OrderedListAttrs, attrVisit) {
	visitAttr(&v, def("order", 1.0, true), &a.Order, coreListOrder)
	visitAttr(&v, def("spread", false, true), &a.Spread, valueAs[bool])
	return a, v
}

func listItemFields(a ListItemAttrs, v attrVisit) (ListItemAttrs, attrVisit) {
	visitAttr(&v, def("label", "•", true), &a.Label, valueAs[string])
	visitAttr(&v, def("listType", "bullet", true), &a.ListType, valueAs[string])
	visitAttr(&v, def("checked", nil, true), &a.Checked, valueAs[bool])
	visitAttr(&v, def("spread", true, false), &a.Spread, valueAs[bool])
	return a, v
}

func tableCellFields(a TableCellAttrs, v attrVisit) (TableCellAttrs, attrVisit) {
	visitAttr(&v, def("colspan", 1.0, true), &a.Colspan, coreNumber)
	visitAttr(&v, def("rowspan", 1.0, true), &a.Rowspan, coreNumber)
	visitAttr(&v, def("colwidth", nil, true), &a.Colwidth, coreWidths)
	visitAttr(&v, def("alignment", "none", false).live("none"), &a.Alignment, valueAs[string])
	return a, v
}

func footnoteFields(a FootnoteAttrs, v attrVisit) (FootnoteAttrs, attrVisit) {
	visitAttr(&v, def("label", "", true), &a.Label, valueAs[string])
	return a, v
}

func linkFields(a LinkAttrs, v attrVisit) (LinkAttrs, attrVisit) {
	visitAttr(&v, attrDecl{name: "href"}, &a.Href, valueAs[string])
	visitAttr(&v, def("title", nil, true), &a.Title, valueAs[string])
	return a, v
}

func strongFields(a StrongAttrs, v attrVisit) (StrongAttrs, attrVisit) {
	visitAttr(&v, def("marker", "*", false), &a.Marker, valueAs[string])
	return a, v
}

func emphasisFields(a EmphasisAttrs, v attrVisit) (EmphasisAttrs, attrVisit) {
	visitAttr(&v, def("marker", "*", false), &a.Marker, valueAs[string])
	return a, v
}

func suggestionFields(a SuggestionMarkAttrs, v attrVisit) (SuggestionMarkAttrs, attrVisit) {
	visitAttr(&v, def("id", nil, false), &a.ID, valueAs[string])
	visitAttr(&v, def("kind", "replace", false), &a.Kind, valueAs[string])
	visitAttr(&v, def("by", "unknown", false), &a.By, valueAs[string])
	visitAttr(&v, def("content", nil, false), &a.Content, valueAs[string])
	visitAttr(&v, def("status", nil, false), &a.Status, valueAs[string])
	visitAttr(&v, def("createdAt", nil, false), &a.CreatedAt, valueAs[string])
	visitAttr(&v, def("runId", nil, false), &a.RunID, valueAs[string])
	visitAttr(&v, def("focusAreaId", nil, false), &a.FocusAreaID, valueAs[string])
	visitAttr(&v, def("focusAreaName", nil, false), &a.FocusAreaName, valueAs[string])
	visitAttr(&v, def("agentId", nil, false), &a.AgentID, valueAs[string])
	visitAttr(&v, def("proposalId", nil, false), &a.ProposalID, valueAs[string])
	visitAttr(&v, def("provisional", nil, false), &a.Provisional, valueAs[bool])
	visitAttr(&v, def("orchestrator", nil, false), &a.Orchestrator, valueAs[bool])
	visitAttr(&v, def("debugAutoFixedQuotes", nil, false), &a.DebugAutoFixedQuotes, valueAs[bool])
	visitAttr(&v, def("debugAutoFixedQuotesReason", nil, false), &a.DebugAutoFixedQuotesReason, valueAs[string])
	return a, v
}

func recordMarkFields(by string) func(RecordMarkAttrs, attrVisit) (RecordMarkAttrs, attrVisit) {
	byDecl := def("by", by, false)
	return func(a RecordMarkAttrs, v attrVisit) (RecordMarkAttrs, attrVisit) {
		visitAttr(&v, def("id", nil, false), &a.ID, valueAs[string])
		visitAttr(&v, byDecl, &a.By, valueAs[string])
		return a, v
	}
}

type attrCodec[I any] struct {
	decls     []attrDecl
	byName    map[string]struct{}
	zeroBoxed I
	visit     func(I, attrVisit) (I, attrVisit)
	accepts   func(I) bool
}

func codec[I, C any](fields func(C, attrVisit) (C, attrVisit), wrap func(C) I) attrCodec[I] {
	var zero C
	zeroBoxed := wrap(zero)
	_, registered := fields(zero, attrVisit{action: registerAttrs})
	byName := make(map[string]struct{}, len(registered.decls))
	for _, d := range registered.decls {
		byName[d.name] = struct{}{}
	}
	return attrCodec[I]{
		decls: registered.decls, byName: byName, zeroBoxed: zeroBoxed,
		visit: func(value I, v attrVisit) (I, attrVisit) {
			out, v := fields(attrsOf[C](value), v)
			if v.action == decodeAttrs || v.action == fillAttrs || v.action == rewriteAttrs && v.found {
				value = wrap(out)
			}
			return value, v
		},
		accepts: func(value I) bool { _, ok := any(value).(C); return ok },
	}
}

func (c attrCodec[I]) decode(raw map[string]any, live, own, node bool) (I, carriedAttrs) {
	if len(raw) == 0 {
		return c.zeroBoxed, nil
	}
	var zero I
	core, v := c.visit(zero, attrVisit{action: decodeAttrs, raw: raw, live: live, own: own})
	for name, value := range raw {
		if _, known := c.byName[name]; !known && (!node || name != BlockIDAttr) {
			carry(&v.carried, name, value, own)
		}
	}
	return core, v.carried
}

func (c attrCodec[I]) matches(raw map[string]any, core I, carried carriedAttrs, live, skipID bool) bool {
	if any(core) != nil && !c.accepts(core) {
		return false
	}
	_, v := c.visit(core, attrVisit{action: matchAttrs, raw: raw, carried: carried, live: live})
	return !v.found && matchCarried(raw, carried, c.byName, skipID, v.matched)
}

// matchCarried matches raw attributes outside the codec. matched accounts for
// malformed declared attributes the codec compared already.
func matchCarried(raw map[string]any, carried carriedAttrs, declared map[string]struct{}, skipID bool, matched int) bool {
	for name, value := range raw {
		if _, known := declared[name]; known || skipID && name == BlockIDAttr {
			continue
		}
		if !sameCarriedValue(value, carried[name]) {
			return false
		}
		if value != nil {
			matched++
		}
	}
	for _, value := range carried {
		if value != nil {
			matched--
		}
	}
	return matched == 0
}

func (c attrCodec[I]) fill(core I, carried carriedAttrs) I {
	core, _ = c.visit(core, attrVisit{action: fillAttrs, carried: carried})
	return core
}

func (c attrCodec[I]) mapStrings(core I, change func(string) string) (I, bool) {
	core, v := c.visit(core, attrVisit{action: rewriteAttrs, change: change})
	return core, v.found
}

func (c attrCodec[I]) holdsNul(core I) bool {
	_, v := c.visit(core, attrVisit{action: checkNul})
	return v.found
}

func nodeCodec[C CoreAttrs](fields func(C, attrVisit) (C, attrVisit)) attrCodec[CoreAttrs] {
	return codec(fields, func(a C) CoreAttrs { return a })
}

func markCodec[C CoreMarkAttrs](fields func(C, attrVisit) (C, attrVisit)) attrCodec[CoreMarkAttrs] {
	return codec(fields, func(a C) CoreMarkAttrs { return a })
}

var (
	tableCellCodec = nodeCodec(tableCellFields)
	footnoteCodec  = nodeCodec(footnoteFields)
	recordCodec    = markCodec(recordMarkFields("unknown"))
)

var nodeAttrCodecs = map[string]attrCodec[CoreAttrs]{
	"heading": nodeCodec(headingFields), "code_block": nodeCodec(codeBlockFields),
	"image": nodeCodec(imageFields), "hardbreak": nodeCodec(hardbreakFields), "html": nodeCodec(htmlFields),
	"bullet_list": nodeCodec(bulletListFields), "ordered_list": nodeCodec(orderedListFields), "list_item": nodeCodec(listItemFields),
	"table_cell": tableCellCodec, "table_header": tableCellCodec,
	"footnote_definition": footnoteCodec, "footnote_reference": footnoteCodec,
}

var (
	strongZero       CoreMarkAttrs = StrongAttrs{}
	strongAsterisks  CoreMarkAttrs = StrongAttrs{Marker: Some("**")}
	strongUnderscore CoreMarkAttrs = StrongAttrs{Marker: Some("__")}
	emphasisZero     CoreMarkAttrs = EmphasisAttrs{}
	emphasisAsterisk CoreMarkAttrs = EmphasisAttrs{Marker: Some("*")}
	emphasisUnder    CoreMarkAttrs = EmphasisAttrs{Marker: Some("_")}
)

func wrapStrongAttrs(a StrongAttrs) CoreMarkAttrs {
	switch a {
	case StrongAttrs{}:
		return strongZero
	case StrongAttrs{Marker: Some("**")}:
		return strongAsterisks
	case StrongAttrs{Marker: Some("__")}:
		return strongUnderscore
	default:
		return a
	}
}

func wrapEmphasisAttrs(a EmphasisAttrs) CoreMarkAttrs {
	switch a {
	case EmphasisAttrs{}:
		return emphasisZero
	case EmphasisAttrs{Marker: Some("*")}:
		return emphasisAsterisk
	case EmphasisAttrs{Marker: Some("_")}:
		return emphasisUnder
	default:
		return a
	}
}

var markAttrCodecs = map[string]attrCodec[CoreMarkAttrs]{
	"link": markCodec(linkFields), "strong": codec(strongFields, wrapStrongAttrs), "emphasis": codec(emphasisFields, wrapEmphasisAttrs),
	"proofComment": recordCodec, "proofFlagged": recordCodec, "proofApproved": recordCodec, "dispatchAsk": recordCodec,
	"proofAuthored": markCodec(recordMarkFields("human:unknown")), "proofSuggestion": markCodec(suggestionFields),
}

func carry(dst *carriedAttrs, name string, value any, own bool) {
	if *dst == nil {
		*dst = make(carriedAttrs)
	}
	if own {
		value = ownedValue(value)
	}
	(*dst)[name] = value
}

func carryAll(raw map[string]any, own, node bool) carriedAttrs {
	var carried carriedAttrs
	for name, value := range raw {
		if node && name == BlockIDAttr {
			continue
		}
		carry(&carried, name, value, own)
	}
	return carried
}

// A live read supplies the map returned by GetAttributeValues, which it owns;
// the values must still be copied when the caller is not exclusive.
func decodeNodeAttrs(nodeType string, raw map[string]any, live, own bool) Attrs {
	v, present := raw[BlockIDAttr]
	if live {
		delete(raw, BlockIDAttr)
	}
	var out Attrs
	typ, typed := typedBlock(nodeType)
	if typed {
		out.Block = decodeBlockValues(typ, raw, own, live)
	} else if c, ok := nodeAttrCodecs[nodeType]; ok {
		out.Core, out.carried = c.decode(raw, live, own, true)
	} else if live && len(raw) != 0 {
		if own {
			for name, value := range raw {
				raw[name] = ownedValue(value)
			}
		}
		out.carried = raw
	} else {
		out.carried = carryAll(raw, own, true)
	}
	if present {
		switch id := v.(type) {
		case string:
			out.BlockID = Some(id)
		case nil:
			out.BlockID = Null[string]()
		default:
			carry(&out.carried, BlockIDAttr, v, own)
		}
	}
	return out
}

func decodeMarkAttrs(typ string, raw map[string]any, own bool) MarkAttrs {
	if c, ok := markAttrCodecs[typ]; ok {
		core, carried := c.decode(raw, false, own, false)
		return MarkAttrs{Core: core, carried: carried}
	}
	return MarkAttrs{carried: carryAll(raw, own, false)}
}

func decodeBlockValues(typ BlockTypeSchema, raw map[string]any, own, reuse bool) BlockValues {
	var out BlockValues
	if reuse && len(raw) != 0 {
		out = raw
	}
	for name, value := range raw {
		if name == BlockIDAttr {
			continue
		}
		if out == nil {
			out = make(BlockValues, len(raw))
		}
		out[name] = decodeBlockValue(typ.Attributes.Get(name), value, own)
	}
	return out
}

func decodeBlockValue(definition BlockAttributeSchema, value any, own bool) any {
	switch definition.Kind {
	case BlockAttributeStringList, BlockAttributeBlockList:
		if items, ok := value.([]any); ok {
			if list, ok := stringSlice(items); ok {
				return list
			}
		}
	}
	if own {
		return ownedValue(value)
	}
	return value
}

func (a Attrs) withID(id string) Attrs {
	a.BlockID = Some(id)
	return a.withoutCarried(BlockIDAttr)
}

// SetID replaces the block's id, including any malformed value read from Yjs.
func (n *Node) SetID(id string) { n.Attrs = n.Attrs.withID(id) }

// WithoutTaskChecked returns the attributes with the list item's task state removed.
func (a Attrs) WithoutTaskChecked() Attrs {
	if core, ok := a.Core.(ListItemAttrs); ok {
		core.Checked = Attr[bool]{}
		a.Core = core
	}
	return a.withoutCarried("checked")
}

func (a Attrs) withoutID() Attrs {
	a.BlockID = Attr[string]{}
	return a.withoutCarried(BlockIDAttr)
}

func (a Attrs) withoutCarried(name string) Attrs {
	if _, malformed := a.carried[name]; malformed {
		a.carried = maps.Clone(a.carried)
		delete(a.carried, name)
	}
	return a
}

// matchesUpdate compares the attributes Update writes, not their readback: a null is deleted,
// and a missing browser sentinel must still be written even when both read as an absent value.
func (a Attrs) matchesUpdate(txn *crdt.Transaction, element *crdt.YXmlElement, typ string) bool {
	v := attrVisit{action: matchUpdateAttrs, updating: element, live: true, carried: a.carried}
	if id, held := a.BlockID.Get(); held {
		v.emitEntry(attrEntry{name: BlockIDAttr, value: id})
	} else if a.BlockID.Present() {
		v.emitEntry(attrEntry{name: BlockIDAttr})
	}
	if c, held := nodeAttrCodecs[typ]; held {
		_, v = c.visit(a.Core, v)
	}
	for name, value := range a.Block {
		v.emitEntry(attrEntry{name: name, value: value})
	}
	for name, value := range a.carried {
		v.emitEntry(attrEntry{name: name, value: value})
	}
	if v.found {
		return false
	}
	held := 0
	txn.EachXMLAttribute(element, func(string, any) bool {
		held++
		return true
	})
	return v.matched == held
}

func (a Attrs) entries(typ string, live bool) []attrEntry {
	dst := a.appendEntries(nil, typ, live)
	slices.SortFunc(dst, compareAttrEntries)
	return dst
}

func (a Attrs) appendEntries(dst []attrEntry, typ string, live bool) []attrEntry {
	if id, ok := a.BlockID.Get(); ok {
		dst = append(dst, attrEntry{name: BlockIDAttr, value: id})
	} else if a.BlockID.Present() {
		dst = append(dst, attrEntry{name: BlockIDAttr})
	}
	dst = a.appendCoreEntries(dst, typ, appendAttrs, live)
	return appendMapEntries(appendMapEntries(dst, a.Block), a.carried)
}

func (a Attrs) appendCoreEntries(dst []attrEntry, typ string, action attrAction, live bool) []attrEntry {
	if c, ok := nodeAttrCodecs[typ]; ok && (a.Core != nil || live) {
		_, v := c.visit(a.Core, attrVisit{action: action, entries: dst, live: live, carried: a.carried})
		dst = v.entries
	}
	return dst
}

func (a MarkAttrs) entries(typ string) []attrEntry {
	dst := a.appendEntries(nil, typ, appendAttrs)
	slices.SortFunc(dst, compareAttrEntries)
	return dst
}

func (a MarkAttrs) appendEntries(dst []attrEntry, typ string, action attrAction) []attrEntry {
	if c, ok := markAttrCodecs[typ]; ok && a.Core != nil {
		_, v := c.visit(a.Core, attrVisit{action: action, entries: dst})
		dst = v.entries
	}
	return appendMapEntries(dst, a.carried)
}

func appendMapEntries(dst []attrEntry, values map[string]any) []attrEntry {
	for name, value := range values {
		dst = append(dst, attrEntry{name: name, value: value})
	}
	return dst
}

func compareAttrEntries(a, b attrEntry) int { return strings.Compare(a.name, b.name) }

func (a Attrs) asMap(typ string, display bool) map[string]any {
	var out map[string]any
	if id, ok := a.BlockID.Get(); ok {
		putAttr(&out, BlockIDAttr, id)
	} else if a.BlockID.Present() {
		putAttr(&out, BlockIDAttr, nil)
	}
	if c, ok := nodeAttrCodecs[typ]; ok && a.Core != nil {
		_, v := c.visit(a.Core, attrVisit{action: mapAttrs, object: out, omitDefaults: display})
		out = v.object
	}
	for name, value := range a.Block {
		putAttr(&out, name, value)
	}
	for name, value := range a.carried {
		putAttr(&out, name, value)
	}
	return out
}

// appendDisplayEntries appends to dst, as entries, what asMap(typ, true) puts in the map it
// builds, in the order it puts them: the block id, the core attributes with their omittable
// defaults left out, the block values and the carried ones. A later entry of a name stands for an
// earlier one, as a later put of it overwrites the map's (displayAttrs.entries). The display tree
// writes these (displayAttrs), so no map is built for a node's attributes to be encoded.
func (a Attrs) appendDisplayEntries(dst []attrEntry, typ string) []attrEntry {
	if id, ok := a.BlockID.Get(); ok {
		dst = append(dst, attrEntry{name: BlockIDAttr, kind: tokenString, text: id})
	} else if a.BlockID.Present() {
		dst = append(dst, attrEntry{name: BlockIDAttr})
	}
	if c, ok := nodeAttrCodecs[typ]; ok && a.Core != nil {
		_, v := c.visit(a.Core, attrVisit{action: displayAttrEntries, entries: dst})
		dst = v.entries
	}
	return appendMapEntries(appendMapEntries(dst, a.Block), a.carried)
}

// displayEntry is a core attribute's entry as the display tree writes it: a string or a number
// unboxed, as tokenAttrsOnly keeps them, and any other value as it stands.
func displayEntry[T any](name string, value T) attrEntry {
	entry := attrEntry{name: name, core: true}
	switch typed := any(value).(type) {
	case string:
		entry.kind, entry.text = tokenString, typed
	case float64:
		entry.kind, entry.number = tokenNumber, typed
	default:
		entry.value = value
	}
	return entry
}

func (a MarkAttrs) asMap(typ string, display bool) map[string]any {
	var out map[string]any
	if c, ok := markAttrCodecs[typ]; ok && a.Core != nil {
		_, v := c.visit(a.Core, attrVisit{action: mapAttrs, omitDefaults: display})
		out = v.object
	}
	for name, value := range a.carried {
		putAttr(&out, name, value)
	}
	return out
}

func cloneAttrs(a Attrs) Attrs {
	a.Block = cloneAttrMap(a.Block)
	a.carried = cloneAttrMap(a.carried)
	if cell, ok := a.Core.(TableCellAttrs); ok && cell.Colwidth.state == attrHeld {
		cell.Colwidth.value = slices.Clone(cell.Colwidth.value)
		a.Core = cell
	}
	return a
}

func cloneMarkAttrs(a MarkAttrs) MarkAttrs {
	a.carried = cloneAttrMap(a.carried)
	return a
}

func cloneAttrMap[M ~map[string]any](m M) M {
	if len(m) == 0 {
		return nil
	}
	return maps.Clone(m)
}

func sameCarriedValue(a, b any) bool {
	if av, ok := coreNumber(a); ok {
		bv, numeric := coreNumber(b)
		return numeric && sameAttrNumber(av, bv)
	}
	switch av := a.(type) {
	case []any:
		switch bv := b.(type) {
		case []any:
			return slices.EqualFunc(av, bv, sameCarriedValue)
		case []string:
			return slices.EqualFunc(av, bv, func(a any, b string) bool { return a == b })
		}
		return false
	case []string:
		switch bv := b.(type) {
		case []any:
			return slices.EqualFunc(av, bv, func(a string, b any) bool { return a == b })
		case []string:
			return slices.Equal(av, bv)
		}
		return false
	default:
		return sameRawAttrValue(a, b)
	}
}

// Inside a carried object, types, keys and nil containers remain significant.
// Only float equality changes there: a NaN equals another NaN of the same type.
func sameRawAttrValue(a, b any) bool {
	switch av := a.(type) {
	case float64:
		bv, ok := b.(float64)
		return ok && sameAttrNumber(av, bv)
	case float32:
		bv, ok := b.(float32)
		return ok && sameAttrNumber(float64(av), float64(bv))
	case []any:
		bv, ok := b.([]any)
		return ok && (av == nil) == (bv == nil) && slices.EqualFunc(av, bv, sameRawAttrValue)
	case []float64:
		bv, ok := b.([]float64)
		return ok && (av == nil) == (bv == nil) && slices.EqualFunc(av, bv, sameAttrNumber)
	case map[string]any:
		bv, ok := b.(map[string]any)
		return ok && sameRawAttrMap(av, bv)
	case crdt.Attributes:
		bv, ok := b.(crdt.Attributes)
		return ok && sameRawAttrMap(av, bv)
	default:
		return reflect.DeepEqual(a, b)
	}
}

func sameRawAttrMap(a, b map[string]any) bool {
	return (a == nil) == (b == nil) && maps.EqualFunc(a, b, sameRawAttrValue)
}

func sameAttrMap[M ~map[string]any](a, b M, ignored func(string) bool, same func(any, any) bool) bool {
	for name, value := range a {
		if (ignored == nil || !ignored(name)) && !same(value, b[name]) {
			return false
		}
	}
	for name, value := range b {
		if _, ok := a[name]; !ok && value != nil && (ignored == nil || !ignored(name)) {
			return false
		}
	}
	return true
}

func sameBlockValue(a, b any) bool {
	switch av := a.(type) {
	case nil:
		return b == nil
	case string:
		return b == av
	case bool:
		return b == av
	case []string:
		bv, ok := b.([]string)
		return ok && slices.Equal(av, bv)
	default:
		// A value of another kind is kept until validation can refuse it.
		return sameCarriedValue(a, b)
	}
}

func markAttrsEqual(a, b MarkAttrs) bool {
	if a.Core == nil {
		a, b = b, a
	}
	return (a.Core == nil || a.Core.equalMark(b.Core)) && sameAttrMap(a.carried, b.carried, nil, sameCarriedValue)
}

func rewriteAttrMap[M ~map[string]any](values M, lists bool, change func(string) string) (M, bool) {
	var out M
	for name, value := range values {
		var changed any
		switch v := value.(type) {
		case string:
			if text := change(v); text != v {
				changed = text
			}
		case []string:
			if !lists {
				continue
			}
			var items []string
			for i, item := range v {
				if text := change(item); text != item {
					if items == nil {
						items = slices.Clone(v)
					}
					items[i] = text
				}
			}
			if items != nil {
				changed = items
			}
		}
		if changed != nil {
			if out == nil {
				out = maps.Clone(values)
			}
			out[name] = changed
		}
	}
	if out == nil {
		return values, false
	}
	return out, true
}

func (a Attrs) mapStrings(typ string, lists bool, change func(string) string) (Attrs, bool) {
	id, changed := a.BlockID.Get()
	if changed {
		if text := change(id); text != id {
			a.BlockID = Some(text)
		} else {
			changed = false
		}
	}
	var core, block, carried bool
	if c, ok := nodeAttrCodecs[typ]; ok && a.Core != nil {
		a.Core, core = c.mapStrings(a.Core, change)
	}
	a.Block, block = rewriteAttrMap(a.Block, lists, change)
	a.carried, carried = rewriteAttrMap(a.carried, lists, change)
	return a, changed || core || block || carried
}

func (a MarkAttrs) mapStrings(typ string, lists bool, change func(string) string) (MarkAttrs, bool) {
	var core, carried bool
	if c, ok := markAttrCodecs[typ]; ok && a.Core != nil {
		a.Core, core = c.mapStrings(a.Core, change)
	}
	a.carried, carried = rewriteAttrMap(a.carried, lists, change)
	return a, core || carried
}

// Strings visits the strings held by a mark's attributes.
func (m Mark) Strings() iter.Seq[string] {
	return attrStrings(m.Attrs.appendEntries(nil, m.Type, appendAttrs))
}

func attrStrings(entries []attrEntry) iter.Seq[string] {
	return func(yield func(string) bool) {
		for _, entry := range entries {
			if !valueStrings(entry.value, yield) {
				return
			}
		}
	}
}

func valueStrings(value any, yield func(string) bool) bool {
	switch v := value.(type) {
	case string:
		return yield(v)
	case []string:
		for _, item := range v {
			if !yield(item) {
				return false
			}
		}
	case []any:
		for _, item := range v {
			if !valueStrings(item, yield) {
				return false
			}
		}
	case map[string]any:
		for _, item := range v {
			if !valueStrings(item, yield) {
				return false
			}
		}
	}
	return true
}

var tightListItemCore = attrsOf[ListItemAttrs](nodeAttrCodecs["list_item"].fill(ListItemAttrs{Spread: Some(false)}, nil))
var defaultTableCellCore = attrsOf[TableCellAttrs](nodeAttrCodecs["table_cell"].fill(nil, nil))

func tableCellAttrs(alignment Attr[string]) Attrs {
	cell := defaultTableCellCore
	cell.Alignment = alignment
	return Attrs{Core: cell}
}

func paddedCellAttrs(like *Node) Attrs {
	if like != nil {
		if value, carried := like.Attrs.carried["alignment"]; carried {
			return Attrs{Core: defaultTableCellCore, carried: carriedAttrs{"alignment": value}}
		}
		if alignment := attrsOf[TableCellAttrs](like.Attrs.Core).Alignment; alignment.Present() {
			return tableCellAttrs(alignment)
		}
	}
	return tableCellAttrs(Null[string]())
}

func listSpread(n *Node) Attr[bool] {
	switch a := n.Attrs.Core.(type) {
	case BulletListAttrs:
		return a.Spread
	case OrderedListAttrs:
		return a.Spread
	case ListItemAttrs:
		return a.Spread
	}
	return Attr[bool]{}
}

// ClearListSpread removes the spread attribute of a list or list item,
// including a malformed value read from Yjs.
func (n *Node) ClearListSpread() { setListSpread(n, Attr[bool]{}) }

func setListSpread(n *Node, spread Attr[bool]) {
	switch n.Type {
	case "bullet_list":
		n.Attrs.Core = BulletListAttrs{Spread: spread}
	case "ordered_list":
		a := attrsOf[OrderedListAttrs](n.Attrs.Core)
		a.Spread = spread
		n.Attrs.Core = a
	case "list_item":
		a := attrsOf[ListItemAttrs](n.Attrs.Core)
		a.Spread = spread
		n.Attrs.Core = a
	default:
		return
	}
	n.Attrs = n.Attrs.withoutCarried("spread")
}
