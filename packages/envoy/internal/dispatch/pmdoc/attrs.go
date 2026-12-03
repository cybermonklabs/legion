package pmdoc

import (
	"iter"
	"maps"
	"reflect"
	"slices"
	"strings"
	"unsafe"

	"github.com/reearth/ygo/crdt"
)

type attrState uint8

const (
	absent attrState = iota
	null
	held
)

// Attr distinguishes an absent attribute, an explicit null and a held value.
// Its zero value is absent.
type Attr[T any] struct {
	value T
	state attrState
}

func Null[T any]() Attr[T]       { return Attr[T]{state: null} }
func Some[T any](v T) Attr[T]    { return Attr[T]{value: v, state: held} }
func (a Attr[T]) Get() (T, bool) { return a.value, a.state == held }
func (a Attr[T]) Value() T       { return a.value }
func (a Attr[T]) Present() bool  { return a.state != absent }
func (a Attr[T]) Or(def T) T {
	if a.state == held {
		return a.value
	}
	return def
}

// IntOr reads a numeric attribute as the integer a renderer uses, truncating fractions.
func (a Attr[T]) IntOr(def int) int {
	if v, ok := any(a.value).(float64); ok && a.state == held {
		return int(v)
	}
	return def
}

// BlockValues holds a typed block's values as declared by the installed manifest.
// Lists of strings or block references have type []string.
type BlockValues map[string]any

type carriedAttrs map[string]any

// Attrs holds a node's identity, its core fields or typed block values, and any
// core values this build does not understand but must write back unchanged.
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

// A struct with no held fields compares equal to a missing Core, as a map
// holding nulls compared equal to a map with no corresponding keys.
func attrsOf[T any](core any) T {
	v, _ := core.(T)
	return v
}

func comparableCore[T any](core any) (T, bool) {
	if core == nil {
		var zero T
		return zero, true
	}
	v, ok := core.(T)
	return v, ok
}

func equalAttr[T comparable](a, b Attr[T]) bool {
	return (a.state == held) == (b.state == held) && a.value == b.value
}

func (a HeadingAttrs) equal(other CoreAttrs) bool {
	b, ok := comparableCore[HeadingAttrs](other)
	return ok && equalAttr(a.ID, b.ID) && equalAttr(a.Level, b.Level)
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
	return ok && equalAttr(a.Order, b.Order) && equalAttr(a.Spread, b.Spread)
}
func (a ListItemAttrs) equal(other CoreAttrs) bool {
	b, ok := comparableCore[ListItemAttrs](other)
	return ok && equalAttr(a.Label, b.Label) && equalAttr(a.ListType, b.ListType) && equalAttr(a.Checked, b.Checked) && equalAttr(a.Spread, b.Spread)
}
func (a TableCellAttrs) equal(other CoreAttrs) bool {
	b, ok := comparableCore[TableCellAttrs](other)
	return ok && equalAttr(a.Colspan, b.Colspan) && equalAttr(a.Rowspan, b.Rowspan) && equalAttr(a.Alignment, b.Alignment) &&
		(a.Colwidth.state == held) == (b.Colwidth.state == held) && slices.Equal(a.Colwidth.value, b.Colwidth.value)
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

type attrEntry struct {
	name  string
	value any
	decl  *attrDecl // nil for a block value, block id or carried value
}

type attrField[C any] struct {
	decl attrDecl
	get  func(*C) (any, attrState)
	set  func(*C, any) bool
}

func field[C, T any](decl attrDecl, ptr func(*C) *Attr[T], decode func(any) (T, bool)) attrField[C] {
	return attrField[C]{decl: decl,
		get: func(c *C) (any, attrState) {
			a := ptr(c)
			if a.state != held {
				return nil, a.state
			}
			return a.value, held
		},
		set: func(c *C, raw any) bool {
			if raw == nil {
				*ptr(c) = Null[T]()
				return true
			}
			v, ok := decode(raw)
			if ok {
				*ptr(c) = Some(v)
			}
			return ok
		},
	}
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

var (
	headingFields = []attrField[HeadingAttrs]{
		field(def("id", "", true), func(a *HeadingAttrs) *Attr[string] { return &a.ID }, valueAs[string]),
		field(def("level", 1.0, true), func(a *HeadingAttrs) *Attr[float64] { return &a.Level }, coreNumber),
	}
	codeBlockFields = []attrField[CodeBlockAttrs]{
		field(attrDecl{name: "language", editorDefault: "", hasDefault: true, omit: true, liveNone: ""}, func(a *CodeBlockAttrs) *Attr[string] { return &a.Language }, valueAs[string]),
	}
	imageFields = []attrField[ImageAttrs]{
		field(def("src", "", true), func(a *ImageAttrs) *Attr[string] { return &a.Src }, valueAs[string]),
		field(def("alt", "", true), func(a *ImageAttrs) *Attr[string] { return &a.Alt }, valueAs[string]),
		field(attrDecl{name: "title", editorDefault: "", hasDefault: true, omit: true, liveNone: ""}, func(a *ImageAttrs) *Attr[string] { return &a.Title }, valueAs[string]),
	}
	hardbreakFields = []attrField[HardbreakAttrs]{
		field(def("isInline", false, true), func(a *HardbreakAttrs) *Attr[bool] { return &a.IsInline }, valueAs[bool]),
	}
	htmlFields = []attrField[HTMLAttrs]{
		field(def("value", "", true), func(a *HTMLAttrs) *Attr[string] { return &a.Value }, valueAs[string]),
	}
	bulletListFields = []attrField[BulletListAttrs]{
		field(def("spread", false, true), func(a *BulletListAttrs) *Attr[bool] { return &a.Spread }, valueAs[bool]),
	}
	orderedListFields = []attrField[OrderedListAttrs]{
		field(def("order", 1.0, true), func(a *OrderedListAttrs) *Attr[float64] { return &a.Order }, coreNumber),
		field(def("spread", false, true), func(a *OrderedListAttrs) *Attr[bool] { return &a.Spread }, valueAs[bool]),
	}
	listItemFields = []attrField[ListItemAttrs]{
		field(def("label", "•", true), func(a *ListItemAttrs) *Attr[string] { return &a.Label }, valueAs[string]),
		field(def("listType", "bullet", true), func(a *ListItemAttrs) *Attr[string] { return &a.ListType }, valueAs[string]),
		field(def("checked", nil, true), func(a *ListItemAttrs) *Attr[bool] { return &a.Checked }, valueAs[bool]),
		field(def("spread", true, false), func(a *ListItemAttrs) *Attr[bool] { return &a.Spread }, valueAs[bool]),
	}
	tableCellFields = []attrField[TableCellAttrs]{
		field(def("colspan", 1.0, true), func(a *TableCellAttrs) *Attr[float64] { return &a.Colspan }, coreNumber),
		field(def("rowspan", 1.0, true), func(a *TableCellAttrs) *Attr[float64] { return &a.Rowspan }, coreNumber),
		field(def("colwidth", nil, true), func(a *TableCellAttrs) *Attr[[]float64] { return &a.Colwidth }, coreWidths),
		field(attrDecl{name: "alignment", editorDefault: "left", hasDefault: true, liveNone: "none"}, func(a *TableCellAttrs) *Attr[string] { return &a.Alignment }, valueAs[string]),
	}
	footnoteFields = []attrField[FootnoteAttrs]{
		field(def("label", "", true), func(a *FootnoteAttrs) *Attr[string] { return &a.Label }, valueAs[string]),
	}
	linkFields = []attrField[LinkAttrs]{
		field(attrDecl{name: "href"}, func(a *LinkAttrs) *Attr[string] { return &a.Href }, valueAs[string]),
		field(def("title", nil, true), func(a *LinkAttrs) *Attr[string] { return &a.Title }, valueAs[string]),
	}
	strongFields = []attrField[StrongAttrs]{
		field(def("marker", "*", false), func(a *StrongAttrs) *Attr[string] { return &a.Marker }, valueAs[string]),
	}
	emphasisFields = []attrField[EmphasisAttrs]{
		field(def("marker", "*", false), func(a *EmphasisAttrs) *Attr[string] { return &a.Marker }, valueAs[string]),
	}
	suggestionFields = []attrField[SuggestionMarkAttrs]{
		field(def("id", nil, false), func(a *SuggestionMarkAttrs) *Attr[string] { return &a.ID }, valueAs[string]),
		field(def("kind", "replace", false), func(a *SuggestionMarkAttrs) *Attr[string] { return &a.Kind }, valueAs[string]),
		field(def("by", "unknown", false), func(a *SuggestionMarkAttrs) *Attr[string] { return &a.By }, valueAs[string]),
		field(def("content", nil, false), func(a *SuggestionMarkAttrs) *Attr[string] { return &a.Content }, valueAs[string]),
		field(def("status", nil, false), func(a *SuggestionMarkAttrs) *Attr[string] { return &a.Status }, valueAs[string]),
		field(def("createdAt", nil, false), func(a *SuggestionMarkAttrs) *Attr[string] { return &a.CreatedAt }, valueAs[string]),
		field(def("runId", nil, false), func(a *SuggestionMarkAttrs) *Attr[string] { return &a.RunID }, valueAs[string]),
		field(def("focusAreaId", nil, false), func(a *SuggestionMarkAttrs) *Attr[string] { return &a.FocusAreaID }, valueAs[string]),
		field(def("focusAreaName", nil, false), func(a *SuggestionMarkAttrs) *Attr[string] { return &a.FocusAreaName }, valueAs[string]),
		field(def("agentId", nil, false), func(a *SuggestionMarkAttrs) *Attr[string] { return &a.AgentID }, valueAs[string]),
		field(def("proposalId", nil, false), func(a *SuggestionMarkAttrs) *Attr[string] { return &a.ProposalID }, valueAs[string]),
		field(def("provisional", nil, false), func(a *SuggestionMarkAttrs) *Attr[bool] { return &a.Provisional }, valueAs[bool]),
		field(def("orchestrator", nil, false), func(a *SuggestionMarkAttrs) *Attr[bool] { return &a.Orchestrator }, valueAs[bool]),
		field(def("debugAutoFixedQuotes", nil, false), func(a *SuggestionMarkAttrs) *Attr[bool] { return &a.DebugAutoFixedQuotes }, valueAs[bool]),
		field(def("debugAutoFixedQuotesReason", nil, false), func(a *SuggestionMarkAttrs) *Attr[string] { return &a.DebugAutoFixedQuotesReason }, valueAs[string]),
	}
)

func recordMarkFields(by string) []attrField[RecordMarkAttrs] {
	return []attrField[RecordMarkAttrs]{
		field(def("id", nil, false), func(a *RecordMarkAttrs) *Attr[string] { return &a.ID }, valueAs[string]),
		field(def("by", by, false), func(a *RecordMarkAttrs) *Attr[string] { return &a.By }, valueAs[string]),
	}
}

// The same declaration drives decode, default filling, and encode. The generic
// adapters are built once per type; a tree read never inspects struct tags.
type attrCodec[I any] struct {
	decls      []attrDecl
	decode     func(map[string]any, bool, bool) (I, carriedAttrs)
	append     func([]attrEntry, I, bool, carriedAttrs) []attrEntry
	fill       func(I, carriedAttrs) I
	mapStrings func(I, func(string) string) (I, bool)
	accepts    func(I) bool
}

func codec[I, C any](fields []attrField[C], wrap func(C) I, node bool) attrCodec[I] {
	byName := make(map[string]int, len(fields))
	decls := make([]attrDecl, len(fields))
	for i, field := range fields {
		byName[field.decl.name] = i
		decls[i] = field.decl
	}
	return attrCodec[I]{
		decls: decls,
		decode: func(raw map[string]any, live, own bool) (I, carriedAttrs) {
			var out C
			var carried carriedAttrs
			for name, value := range raw {
				if node && name == BlockIDAttr {
					continue
				}
				if i, ok := byName[name]; ok {
					f := fields[i]
					if live && f.decl.liveNone != nil && value == f.decl.liveNone {
						value = nil
					}
					if f.set(&out, value) {
						continue
					}
				}
				carry(&carried, name, value, own)
			}
			return wrap(out), carried
		},
		append: func(dst []attrEntry, value I, live bool, carried carriedAttrs) []attrEntry {
			out := attrsOf[C](value)
			for i := range fields {
				f := &fields[i]
				v, state := f.get(&out)
				if live && f.decl.liveNone != nil && state != held {
					if _, ok := carried[f.decl.name]; !ok {
						v, state = f.decl.liveNone, held
					}
				}
				if state != absent {
					dst = append(dst, attrEntry{f.decl.name, v, &f.decl})
				}
			}
			return dst
		},
		fill: func(value I, carried carriedAttrs) I {
			out := attrsOf[C](value)
			for _, f := range fields {
				if _, ok := carried[f.decl.name]; ok || !f.decl.omit {
					continue
				}
				if _, state := f.get(&out); state == absent {
					f.set(&out, f.decl.editorDefault)
				}
			}
			return wrap(out)
		},
		mapStrings: func(value I, change func(string) string) (I, bool) {
			out := attrsOf[C](value)
			changed := false
			for _, f := range fields {
				if v, state := f.get(&out); state == held {
					if text, ok := v.(string); ok {
						if rewritten := change(text); rewritten != text {
							f.set(&out, rewritten)
							changed = true
						}
					}
				}
			}
			if !changed {
				return value, false
			}
			return wrap(out), true
		},
		accepts: func(value I) bool { _, ok := any(value).(C); return ok },
	}
}

func nodeCodec[C CoreAttrs](fields []attrField[C]) attrCodec[CoreAttrs] {
	return codec(fields, func(a C) CoreAttrs { return a }, true)
}

func markCodec[C CoreMarkAttrs](fields []attrField[C]) attrCodec[CoreMarkAttrs] {
	return codec(fields, func(a C) CoreMarkAttrs { return a }, false)
}

var nodeAttrCodecs = map[string]attrCodec[CoreAttrs]{
	"heading": nodeCodec(headingFields), "code_block": nodeCodec(codeBlockFields),
	"image": nodeCodec(imageFields), "hardbreak": nodeCodec(hardbreakFields), "html": nodeCodec(htmlFields),
	"bullet_list": nodeCodec(bulletListFields), "ordered_list": nodeCodec(orderedListFields), "list_item": nodeCodec(listItemFields),
	"table_cell": nodeCodec(tableCellFields), "table_header": nodeCodec(tableCellFields),
	"footnote_definition": nodeCodec(footnoteFields), "footnote_reference": nodeCodec(footnoteFields),
}

var recordCodec = markCodec(recordMarkFields("unknown"))
var markAttrCodecs = map[string]attrCodec[CoreMarkAttrs]{
	"link": markCodec(linkFields), "strong": markCodec(strongFields), "emphasis": markCodec(emphasisFields),
	"proofComment": recordCodec, "proofFlagged": recordCodec, "proofApproved": recordCodec, "dispatchAsk": recordCodec,
	"proofAuthored": markCodec(recordMarkFields("human:unknown")), "proofSuggestion": markCodec(suggestionFields),
}

func nodeAttrDecls(typ string) []attrDecl { return nodeAttrCodecs[typ].decls }
func markAttrDecls(typ string) []attrDecl { return markAttrCodecs[typ].decls }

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

func decodeNodeAttrs(nodeType string, raw map[string]any, live, own bool) Attrs {
	var out Attrs
	typ, typed := typedBlock(nodeType)
	if typed {
		out.Block = decodeBlockValues(typ, raw, own)
	} else if c, ok := nodeAttrCodecs[nodeType]; ok {
		out.Core, out.carried = c.decode(raw, live, own)
	} else {
		out.carried = carryAll(raw, own, true)
	}
	if v, present := raw[BlockIDAttr]; present {
		switch id := v.(type) {
		case string:
			out.BlockID = Some(id)
		case nil:
			out.BlockID = Null[string]()
		default:
			if typed {
				if out.Block == nil {
					out.Block = make(BlockValues, 1)
				}
				if own {
					v = ownedValue(v)
				}
				out.Block[BlockIDAttr] = v // validation refuses a non-string id
			} else {
				carry(&out.carried, BlockIDAttr, v, own)
			}
		}
	}
	return out
}

func decodeMarkAttrs(typ string, raw map[string]any, own bool) MarkAttrs {
	if c, ok := markAttrCodecs[typ]; ok {
		core, carried := c.decode(raw, false, own)
		return MarkAttrs{Core: core, carried: carried}
	}
	return MarkAttrs{carried: carryAll(raw, own, false)}
}

func decodeBlockValues(typ BlockTypeSchema, raw map[string]any, own bool) BlockValues {
	var out BlockValues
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
		if list, ok := stringSlice(value); ok {
			if _, same := value.([]string); own && same {
				return slices.Clone(list)
			}
			return list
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

func (a Attrs) entries(typ string, live bool) []attrEntry {
	var dst []attrEntry
	if id, ok := a.BlockID.Get(); ok {
		dst = append(dst, attrEntry{name: BlockIDAttr, value: id})
	} else if a.BlockID.Present() {
		dst = append(dst, attrEntry{name: BlockIDAttr})
	}
	if c, ok := nodeAttrCodecs[typ]; ok && (a.Core != nil || live) {
		dst = c.append(dst, a.Core, live, a.carried)
	}
	for name, value := range a.Block {
		dst = append(dst, attrEntry{name: name, value: value})
	}
	return orderedEntries(dst, a.carried)
}

func (a MarkAttrs) entries(typ string) []attrEntry {
	var dst []attrEntry
	if c, ok := markAttrCodecs[typ]; ok && a.Core != nil {
		dst = c.append(dst, a.Core, false, a.carried)
	}
	return orderedEntries(dst, a.carried)
}

func orderedEntries(dst []attrEntry, carried carriedAttrs) []attrEntry {
	for name, value := range carried {
		dst = append(dst, attrEntry{name: name, value: value})
	}
	slices.SortFunc(dst, func(a, b attrEntry) int { return strings.Compare(a.name, b.name) })
	return dst
}

func entryMap(entries []attrEntry, display bool) map[string]any {
	var out map[string]any
	for _, entry := range entries {
		if display && entry.decl != nil && entry.decl.omit && entry.value == entry.decl.editorDefault {
			continue
		}
		if out == nil {
			out = make(map[string]any, len(entries))
		}
		out[entry.name] = entry.value
	}
	return out
}

func cloneAttrs(a Attrs) Attrs {
	a.Block = cloneAttrMap(a.Block)
	a.carried = cloneAttrMap(a.carried)
	if cell, ok := a.Core.(TableCellAttrs); ok && cell.Colwidth.state == held {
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
		return numeric && av == bv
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
		return reflect.DeepEqual(a, b)
	}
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

// Strings visits the strings held by a node's attributes.
func (n *Node) Strings() iter.Seq[string] {
	return attrStrings(n.Attrs.entries(n.Type, false))
}

// Strings visits the strings held by a mark's attributes.
func (m Mark) Strings() iter.Seq[string] {
	return attrStrings(m.Attrs.entries(m.Type))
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
	}
}
