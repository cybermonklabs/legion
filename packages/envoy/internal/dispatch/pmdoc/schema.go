package pmdoc

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// A change to blocks.json ships with a store migration that writes the node of each type or
// attribute it adds or alters, moves every block type's supertag node to the file's new version,
// and appends each value it states as a value tuple at the source_event sentinel 0, as
// 20261123080000_graph_supertags_plan_task_steps does: the server installs the store's types and
// not this file's, so without one TestEveryBlockTypeIsASupertagNodeAndValidationReadsIt fails and a
// build made for the new version installs the old one. A new type migration runs once: written
// after the store's backfill, its seed tuples fall under no unique key, as that one's do, and
// it cannot run twice unchanged, so only the type migrations before the backfill
// (typeMigrations in cmd/dispatch/supertag_nodes_test.go) run a second time, and a new one joins no
// list there; TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema runs it over a
// store the backfill filled.
//
//go:embed schema/blocks.json
var blockSchemaJSON []byte

// The schema's shape - BlockSchema, BlockSchemaElement, BlockTypeSchema, BlockAttributeSchema,
// BlockElementVersions, BlockContentRule and the attribute kinds - is declared in
// packages/contracts/schemas/block-schema.schema.json and generated into schema_generated.go,
// which blocks.json above is read into (manifest.go, compileManifest). The manifest names the
// nodes and marks of the Proof schema beside the typed blocks Dispatch adds to it, and every
// element of it - a node, a mark, a typed block, a typed block's attribute, an enum attribute's
// choice - may say from which schema version a build reads it (since) and from which a build may
// create it (creatable_since); both are 1 when it says neither. This build reads every element
// the installed manifest declares and creates those whose creatable_since is at most Version
// (SchemaVersion). The installed manifest is the store's once the server has read it (Install):
// the typed blocks the store's supertag nodes declare, beside this build's own nodes and marks.
// blocks.json is what those nodes were seeded from, and what is installed until then.

// LinkKinds is the edge kinds the manifest's `block[]` attributes make, sorted: each such
// attribute's name, once however many types declare it. None is a structural edge kind
// (model.GraphEdgeKinds).
func LinkKinds() []string {
	return slices.Clone(active.Load().linkKinds)
}

// HasLinkKinds reports whether the manifest declares any `block[]` attribute (LinkKinds is not
// empty).
func HasLinkKinds() bool {
	return len(active.Load().linkKinds) > 0
}

func SchemaJSON() []byte {
	return append([]byte(nil), active.Load().json...)
}

func IsTypedBlock(name string) bool {
	_, ok := typedBlock(name)
	return ok
}

// BlockTypeAttributes is the attributes the installed schema declares for the typed block name,
// in declaration order, and false for a type it does not declare. The schema's `server` flag is
// what says whose a value is: the caller's or the server's. The block index reads a decision's
// from it to tell a tie its caller writes from one the server derives (refs' DecisionFacts).
func BlockTypeAttributes(name string) (BlockAttributes, bool) {
	typ, ok := typedBlock(name)
	return typ.Attributes, ok
}

// ServerAttributes is the names of the server attributes the installed schema declares for the
// typed block name, in declaration order, read off the manifest once when it was compiled; none
// for a type that declares none or that the schema does not declare. Every caller shares the
// list, which none writes: settlement reads the decision type's to hold each to the store (docs'
// decision_blocks.go).
func ServerAttributes(name string) []string {
	return active.Load().serverAttributes[name]
}

// ServerAttributesInMarkdown is the names of the server attributes the installed schema declares
// for the typed block name that its markdown carries (BlockAttributeSchema.InMarkdown), in
// declaration order, read off the manifest once when it was compiled; none for a type that
// declares none or that the schema does not declare. Every caller shares the list, which none
// writes.
func ServerAttributesInMarkdown(name string) []string {
	return active.Load().markdownServerAttributes[name]
}

func typedBlock(name string) (BlockTypeSchema, bool) {
	typ, ok := active.Load().types[name]
	return typ, ok
}

func typedBlockNames() []string {
	types := active.Load().schema.Types
	names := make([]string, 0, len(types))
	for _, typ := range types {
		names = append(names, typ.Name)
	}
	sort.Strings(names)
	return names
}

func validateBlockSchema(value BlockSchema) error {
	if value.Version <= 0 {
		return fmt.Errorf("version must be positive")
	}
	if len(value.Types) == 0 {
		return fmt.Errorf("must declare at least one type")
	}
	seenTypes := make(map[string]struct{}, len(value.Types))
	for _, typ := range value.Types {
		if !directiveName(typ.Name) {
			return fmt.Errorf("type %q is not a directive name", typ.Name)
		}
		if _, duplicate := seenTypes[typ.Name]; duplicate {
			return fmt.Errorf("type %q is declared twice", typ.Name)
		}
		seenTypes[typ.Name] = struct{}{}
		if !validBlockContentRule(typ.Content) {
			return fmt.Errorf("type %q has unsupported content %q", typ.Name, typ.Content)
		}
		if typ.Render != "host" {
			return fmt.Errorf("type %q has unsupported render %q", typ.Name, typ.Render)
		}
		seenAttributes := make(map[string]struct{}, len(typ.Attributes))
		for _, attr := range typ.Attributes {
			name := attr.Name
			if !directiveName(name) {
				return fmt.Errorf("type %q attribute %q is invalid", typ.Name, name)
			}
			if _, duplicate := seenAttributes[name]; duplicate {
				return fmt.Errorf("type %q attribute %q is declared twice", typ.Name, name)
			}
			seenAttributes[name] = struct{}{}
			// A typed block's markdown reads `id="…"` as its block id (TypedBlockIDAttribute), and
			// its tree holds that id as blockId, so neither can name an attribute.
			if name == "id" || name == BlockIDAttr {
				return fmt.Errorf("type %q attribute %q names the block id, which no attribute may", typ.Name, name)
			}
			if err := validateAttributeSchema(typ.Name, name, attr.BlockAttributeSchema); err != nil {
				return err
			}
		}
	}
	// A target names a type of the whole schema, so it is checked once every name is known, and so
	// is a parent.
	for _, typ := range value.Types {
		for _, attr := range typ.Attributes {
			for _, target := range attr.Targets {
				if _, typed := seenTypes[target]; !typed && !builtInBlockNode(value, target) {
					return fmt.Errorf("type %q attribute %q targets %q, which is neither a type the schema declares nor a built-in block the link graph holds", typ.Name, attr.Name, target)
				}
			}
		}
		if err := validateParents(typ, seenTypes); err != nil {
			return err
		}
	}
	return nil
}

// validateParents refuses a type's parents (BlockTypeSchema.Parents) that no block could stand
// in: a name the schema declares no type of, the type itself, and a name given twice.
func validateParents(typ BlockTypeSchema, declared map[string]struct{}) error {
	seen := make(map[string]struct{}, len(typ.Parents))
	for _, parent := range typ.Parents {
		if _, typed := declared[parent]; !typed {
			return fmt.Errorf("type %q names the parent %q, which is no type the schema declares", typ.Name, parent)
		}
		if parent == typ.Name {
			return fmt.Errorf("type %q names itself as its parent", typ.Name)
		}
		if _, repeated := seen[parent]; repeated {
			return fmt.Errorf("type %q names the parent %q twice", typ.Name, parent)
		}
		seen[parent] = struct{}{}
	}
	return nil
}

// builtInBlockNode reports whether name is a built-in block type of value, the manifest being
// validated, whose blocks are nodes of the link graph, which a `block[]` attribute's targets may
// name: a type the renderer records a block offset for (renderer.block: any node but the document
// and inline nodes), so one GET /api/v1/artifacts/{id}/blocks lists, less the types the renderer
// writes without recording one - a list item and a table's rows and cells - which no block list
// holds. It reads value's own nodes rather than the installed manifest's, since the manifest
// being validated is not installed yet (compileManifest).
func builtInBlockNode(value BlockSchema, name string) bool {
	switch name {
	case "doc", "list_item", "table_header_row", "table_row", "table_header", "table_cell":
		return false
	}
	if isInlineNodeType(name) {
		return false
	}
	return slices.ContainsFunc(value.Nodes, func(node BlockSchemaElement) bool { return node.Name == name })
}

func validBlockContentRule(rule BlockContentRule) bool {
	switch rule {
	case BlockContentParagraphs, BlockContentBlocks, BlockContentParagraphsOptionalBulletList:
		return true
	default:
		return false
	}
}

func normalizeSchemaDefaults(value *BlockSchema) error {
	for typeIndex := range value.Types {
		attributes := value.Types[typeIndex].Attributes
		for attrIndex := range attributes {
			attr := &attributes[attrIndex]
			if (attr.Kind != BlockAttributeStringList && attr.Kind != BlockAttributeBlockList) || attr.Default == nil {
				continue
			}
			items, ok := attr.Default.([]any)
			if !ok {
				continue
			}
			normalized := make([]string, len(items))
			for index, item := range items {
				text, ok := item.(string)
				if !ok {
					return fmt.Errorf("type %q attribute %q default contains %T", value.Types[typeIndex].Name, attr.Name, item)
				}
				normalized[index] = text
			}
			attr.Default = normalized
		}
	}
	return nil
}

// linkKindPattern is a `block[]` attribute's name, which is the kind of the edges it makes: what
// every structural edge kind matches, and nothing a `?kind=` comma list would split.
var linkKindPattern = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// ParentAttribute is the name of the attribute that places a typed block under another block of
// its plan: a `block[]` attribute holding at most one reference, because a block has one parent.
// Its twin is PARENT_ATTRIBUTE in @legion/contracts.
const ParentAttribute = "parent"

func validateAttributeSchema(typeName, name string, attr BlockAttributeSchema) error {
	switch attr.Kind {
	case BlockAttributeString, BlockAttributeBool, BlockAttributeEnum, BlockAttributeStringList,
		BlockAttributeBlockList, BlockAttributeActor, BlockAttributeTimestamp, BlockAttributeAsk, BlockAttributeMinutes, BlockAttributeIssue:
	default:
		return fmt.Errorf("type %q attribute %q has unknown kind %q", typeName, name, attr.Kind)
	}
	if attr.Kind == BlockAttributeBlockList {
		if !linkKindPattern.MatchString(name) {
			return fmt.Errorf("type %q attribute %q is a block[] attribute, whose name is the kind of the links it makes and must match %s", typeName, name, linkKindPattern)
		}
		if slices.Contains(model.GraphEdgeKinds, name) {
			return fmt.Errorf("type %q attribute %q is a block[] attribute named after a structural edge kind (%s)", typeName, name, strings.Join(model.GraphEdgeKinds, ", "))
		}
	} else if attr.Targets != nil {
		return fmt.Errorf("type %q attribute %q has targets, which only a block[] attribute may carry", typeName, name)
	}
	if name == ParentAttribute && attr.Kind != BlockAttributeBlockList {
		return fmt.Errorf("type %q attribute %q places a block in its tree, so it must be a block[] attribute", typeName, name)
	}
	if attr.Kind == BlockAttributeEnum {
		if len(attr.Choices) == 0 {
			return fmt.Errorf("type %q attribute %q enum has no choices", typeName, name)
		}
		seen := make(map[string]struct{}, len(attr.Choices))
		for _, choice := range attr.Choices {
			if choice == "" {
				return fmt.Errorf("type %q attribute %q enum has an empty choice", typeName, name)
			}
			if _, duplicate := seen[choice]; duplicate {
				return fmt.Errorf("type %q attribute %q enum repeats %q", typeName, name, choice)
			}
			seen[choice] = struct{}{}
		}
	}
	if attr.Default != nil {
		if err := validateAttributeValue(typeName, name, attr, attr.Default); err != nil {
			return fmt.Errorf("type %q attribute %q default: %w", typeName, name, err)
		}
		// A default sets the value of every block that names none, so it is held to the bound a
		// write that sets a value is held to.
		if _, ok := minutesAttributeValue(attr.Default); attr.Kind == BlockAttributeMinutes && !ok {
			return fmt.Errorf("type %q attribute %q default: %w", typeName, name, minutesRefusal(name))
		}
		if items, _ := stringSlice(attr.Default); attr.Kind == BlockAttributeBlockList && len(items) > 0 {
			return fmt.Errorf("type %q attribute %q default must be absent or [], since a block[] default would point every new block at the same blocks", typeName, name)
		}
	}
	return nil
}

// validateAttributeValue refuses values outside the schema for attribute name of typeName.
// Unknown enum values are named by their block and attribute in logs, not by their text.
// ParentAttribute holds at most one reference.
func validateAttributeValue(typeName, name string, attr BlockAttributeSchema, value any) error {
	switch attr.Kind {
	case BlockAttributeString, BlockAttributeActor:
		if _, ok := value.(string); !ok {
			return fmt.Errorf("must be a string, got %T", value)
		}
	case BlockAttributeTimestamp:
		text, ok := value.(string)
		if !ok {
			return fmt.Errorf("must be an RFC 3339 timestamp string, got %T", value)
		}
		if _, err := time.Parse(time.RFC3339, text); err != nil {
			return fmt.Errorf("must be an RFC 3339 timestamp: %w", err)
		}
	case BlockAttributeBool:
		if _, ok := value.(bool); !ok {
			return fmt.Errorf("must be a bool, got %T", value)
		}
	case BlockAttributeMinutes:
		if _, ok := heldMinutesValue(value); !ok {
			return minutesRefusal(name)
		}
	case BlockAttributeEnum:
		text, ok := value.(string)
		if !ok {
			return fmt.Errorf("must be one of %s, got %T", strings.Join(attr.Choices, ", "), value)
		}
		for _, choice := range attr.Choices {
			if text == choice {
				return nil
			}
		}
		return unknownElement(fmt.Errorf("must be one of %s, got %q", strings.Join(attr.Choices, ", "), text), Element{Kind: ChoiceElement, Block: typeName, Attribute: name}.unknownName())
	case BlockAttributeStringList:
		switch items := value.(type) {
		case []string:
			for _, item := range items {
				if item == "" {
					return fmt.Errorf("must not contain an empty string")
				}
			}
		case []any:
			for _, item := range items {
				text, ok := item.(string)
				if !ok || text == "" {
					return fmt.Errorf("must be a string array")
				}
			}
		default:
			return fmt.Errorf("must be a string array, got %T", value)
		}
	case BlockAttributeBlockList:
		items, ok := stringSlice(value)
		if !ok {
			return fmt.Errorf("must be an array of block references, got %T", value)
		}
		if err := validateBlockPointerValues(items); err != nil {
			return err
		}
		return parentCount(name, items)
	case BlockAttributeAsk:
		reference, ok := value.(string)
		if !ok {
			return fmt.Errorf("must be an ask reference, got %T", value)
		}
		return validateAskReference(reference)
	case BlockAttributeIssue:
		reference, ok := value.(string)
		if !ok {
			return fmt.Errorf("must be an issue reference, got %T", value)
		}
		return validateIssueReference(reference)
	}
	return nil
}

// validateAskReference refuses the value of an `ask` attribute unless it is one ask of an issue,
// written whole as every writer writes an ask's address (`dispatch://<ISSUE>/ask/<id>`), with
// nothing before or after it. A part of an ask (`dispatch://<ISSUE>/ask/<id>#b-<block>`) is
// refused with a reason of its own: it names a block of the ask's text, not the ask a decision
// settles. Whether the ask is one of the block's own issue only the store can say, so that is no
// rule of the schema's.
func validateAskReference(value string) error {
	ref, ok := text.ParseRef(value, text.Origins{})
	if ok && ref.Kind == "block" && ref.Item == "ask" {
		return fmt.Errorf("%q is a part of an ask: an ask attribute names the ask itself, dispatch://<ISSUE>/ask/<id>", value)
	}
	if !ok || ref.Kind != "ask" || ref.IssueKey == "" || "dispatch://"+ref.IssueKey+"/ask/"+ref.ID != value {
		return fmt.Errorf("%q is not an ask of an issue as Dispatch writes one: dispatch://<ISSUE>/ask/<id>", value)
	}
	return nil
}

// validateIssueReference accepts only an issue's canonical address, not a tab, document or
// block of it. Unlike ask and block pointers, an issue scalar may name another issue.
// A document declaration grants no execution assignment.
func validateIssueReference(value string) error {
	ref, ok := text.ParseRef(value, text.Origins{})
	if !ok || ref.Kind != "issue" || ref.IssueKey == "" || "dispatch://"+ref.IssueKey != value {
		return fmt.Errorf("%q is not an issue as Dispatch writes one: dispatch://<KEY>", value)
	}
	return nil
}

// ParseBlockPointerValue reads a `block[]` attribute as markdown writes it: the empty string for
// no pointers, else canonical block references (text.CanonicalBlockRef) joined by exactly one
// space, with none leading or trailing and none repeated. Anything else is refused, never
// normalised, so the server and the editor never disagree on a value. Its twin is
// parseBlockPointerValue in @legion/contracts, whose blockPointerValueProblem gives its refusal's
// reason in this function's wording, quoting a value as JSON.stringify does where this uses %q;
// both are tested against `testdata/block-pointer-values.json`.
func ParseBlockPointerValue(raw string) ([]string, error) {
	if raw == "" {
		return []string{}, nil
	}
	if strings.HasPrefix(raw, " ") || strings.HasSuffix(raw, " ") || strings.Contains(raw, "  ") {
		return nil, fmt.Errorf("%q must be block references separated by exactly one space, with none leading or trailing", raw)
	}
	values := strings.Split(raw, " ")
	if err := validateBlockPointerValues(values); err != nil {
		return nil, err
	}
	return values, nil
}

// validateBlockPointerValues refuses a list of block pointers holding a part of an ask or a block
// of a comment or a message (text.Ref.Item), which a pointer never names: a `block[]` attribute
// points at blocks of documents, whose types its targets limit, and an item's block has no type.
// It refuses one that is otherwise not a canonical block reference (text.CanonicalBlockRef), and
// one named twice. Its twin is blockPointersProblem in @legion/contracts, which follows its
// wording, quoting a value as JSON.stringify does.
func validateBlockPointerValues(values []string) error {
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		if ref, ok := text.ParseRef(value, text.Origins{}); ok && ref.Kind == "block" && ref.Item != "" {
			// The kind takes the article its noun does: an ask, a comment, a message.
			article := "a"
			if ref.Item == "ask" {
				article = "an"
			}
			return fmt.Errorf("%q is a block of %s %s: a block[] attribute points only at a block of a document", value, article, ref.Item)
		}
		if _, ok := text.CanonicalBlockRef(value); !ok {
			return fmt.Errorf("%q is not a block reference as Dispatch writes one: dispatch://<ISSUE>/spec#b-<id>, or dispatch://<ISSUE or PROJECT>/artifact/<slug>#b-<id>, the id percent-encoded in upper-case hex except ASCII letters, digits and -, optionally pinned @v<N>", value)
		}
		if _, repeated := seen[value]; repeated {
			return fmt.Errorf("names %q twice", value)
		}
		seen[value] = struct{}{}
	}
	return nil
}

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

// refuseSetMinutes is the step of refuseUncreatable that judges each `minutes` value nodes hold on
// the block it stands on, naming the first it refuses in document order, or nil. A count the block
// may keep (heldMinutes), in either spelling, is kept. Where this build cannot create the attribute
// yet, every other value is refused: one on a block paired with a block of held that holds another
// count, naming that count, which the write may give again or remove (heldMinutesRefusal), and any
// other (uncreatableRefusal), whose words name no count and so hold for a fragment's block whose
// place does not settle which count is its own. So until the raise that creates plan_task's size,
// no API or markdown write sets or changes one, even in a document that holds sizes. The room
// takes a browser's Yjs update unchecked, though, so a page of the version-16 build that stored
// the form sets and changes sizes until it reloads. That build, which reads no size written in the
// plain form, meets none all the same: every rendering writes a value of an attribute this build
// cannot create as its count followed by one `m` (encodeTypedAttribute). Where this build creates
// the attribute, a value set or changed outside 1..contracts.MinutesAttributeMax is refused as the
// parse of a write refuses any other value (parseTypedAttributeValue). whole is whether nodes are
// the whole document the write stores over held, rather than a fragment it puts into held's
// document (heldMinutes). held answers nil for a write that starts from nothing, and is called
// only where nodes hold a value to compare.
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

func parseTypedAttributeValue(typeName, name string, attr BlockAttributeSchema, raw any) (any, error) {
	text, ok := raw.(string)
	if !ok {
		return nil, fmt.Errorf("must be encoded as a string, got %T", raw)
	}
	switch attr.Kind {
	case BlockAttributeString, BlockAttributeEnum, BlockAttributeActor, BlockAttributeTimestamp, BlockAttributeAsk, BlockAttributeIssue:
		if err := validateAttributeValue(typeName, name, attr, text); err != nil {
			return nil, err
		}
		return text, nil
	case BlockAttributeBool:
		value, err := strconv.ParseBool(text)
		if err != nil {
			return nil, fmt.Errorf("must be true or false")
		}
		return value, nil
	case BlockAttributeMinutes:
		// A base-10 integer with no sign: strconv.ParseUint refuses a sign, a fraction, a unit and a
		// space, and heldMinutesValue a count no document holds. A write's parse then refuses a
		// count outside 1..contracts.MinutesAttributeMax the write does not keep (refuseSetMinutes).
		parsed, err := strconv.ParseUint(text, 10, 64)
		minutes, ok := heldMinutesValue(float64(parsed))
		if err != nil || !ok {
			return nil, minutesRefusal(name)
		}
		return minutes, nil
	case BlockAttributeStringList:
		var value []string
		if err := json.Unmarshal([]byte(text), &value); err != nil {
			legacy, ok := stringListWrittenWithGoEscapes(text)
			if !ok {
				return nil, fmt.Errorf("must be a JSON string array: %w", err)
			}
			value = legacy
		}
		if err := validateAttributeValue(typeName, name, attr, value); err != nil {
			return nil, err
		}
		return value, nil
	case BlockAttributeBlockList:
		pointers, err := ParseBlockPointerValue(text)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrBlockPointer, err)
		}
		if err := parentCount(name, pointers); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrBlockPointer, err)
		}
		return pointers, nil
	default:
		return nil, fmt.Errorf("has unknown kind %q", attr.Kind)
	}
}

// parseStoredTypedAttributeValue is parseTypedAttributeValue for the parse of a document already
// stored, which is every parse but a write's (writtenReader): it also reads a `minutes` value
// written as a base-10 integer followed by one `m` as that many minutes, any count a document holds
// (heldMinutesValue), `0m` and `12000m` among them, and refuses every other value as
// parseTypedAttributeValue does, in its words, `90mm`, `90 m` and `1h30m` among them. The
// version-16 build that stored the form wrote a size as its total minutes followed by one `m`,
// any whole count from 0, and the documents it stored still exist: the read of `<n>m`, and of a
// count outside 1..contracts.MinutesAttributeMax, is theirs. A write reads the form only for an
// attribute this build cannot create yet, as a value it may keep but never set
// (typedDirectiveRefusal, refuseSetMinutes), and writes a value back in it only there
// (encodeTypedAttribute).
func parseStoredTypedAttributeValue(typeName, name string, attr BlockAttributeSchema, raw any) (any, error) {
	if text, ok := raw.(string); ok && attr.Kind == BlockAttributeMinutes {
		raw = strings.TrimSuffix(text, "m")
	}
	return parseTypedAttributeValue(typeName, name, attr, raw)
}

// parentCount refuses values, the references the attribute name holds, when name is
// ParentAttribute and they are more than one: a block has one parent. Its twin is parentProblem in
// @legion/contracts, which the proof editor calls; both are held to the rows of
// testdata/block-pointer-values.json that name an attribute (DISPATCH_BLOCK_POINTER_VALUES).
func parentCount(name string, values []string) error {
	if name == ParentAttribute && len(values) > 1 {
		return fmt.Errorf("holds %d references; a block has one parent, so it holds at most one", len(values))
	}
	return nil
}

// stringListWrittenWithGoEscapes reads a `string[]` attribute a version stored before this reader
// read an attribute as the browser editor reads one: the writer quoted the value with Go's own
// quoting then, so a list holding a quote was written with a backslash before the quote's
// character reference, and the backslash is the value's own text to both parsers now, which no
// JSON array holds. Such a value is read by taking Go's escapes out once, as that writer put them
// in, so the document still opens and its next write stores the list as the browser editor reads
// it. Nothing else is read this way: a value that is no JSON array after that is refused.
func stringListWrittenWithGoEscapes(text string) ([]string, bool) {
	if !strings.Contains(text, `\`) {
		return nil, false
	}
	unquoted, err := strconv.Unquote(`"` + strings.ReplaceAll(text, `"`, `\"`) + `"`)
	if err != nil {
		return nil, false
	}
	var value []string
	if err := json.Unmarshal([]byte(unquoted), &value); err != nil {
		return nil, false
	}
	return value, true
}

func defaultAttributes(typ BlockTypeSchema) BlockValues {
	attrs := make(BlockValues, len(typ.Attributes))
	for _, attr := range typ.Attributes {
		if value, ok := writtenDefault(typ, attr); ok {
			attrs[attr.Name] = value
		}
	}
	return attrs
}

// writtenDefault is the value of typ's attribute attr, for a block that does not hold it: its
// default, and false when it has none or when this build may not create the attribute yet. A
// block an earlier build wrote, before the attribute existed, reads with that default (readElement,
// renderTypedAttributes), as the browser editor reads it. An attribute this build cannot create is
// left out, so that no write of this build adds it. A server attribute has no written default
// either: the server writes it into a block or nobody does, and a block it is not written into -
// an open ask's, whose `state` no write keeps once the fleet is one build (docs' keptAskState) -
// is read, taken at an agent's boundary (StripServerOwnedAttrs) and rendered without it. That is
// why an open ask keeps no `state`: an ask an agent's upload or `doc-edit` adds is stored in the
// route's version before settlement opens it, so a `state="open"` written then would cost a
// version of its own, whose only change is that attribute; an ask a browser adds has no version
// until settlement, whose one version would carry both the block and its state.
func writtenDefault(typ BlockTypeSchema, attr BlockAttribute) (any, bool) {
	if !hasWrittenDefault(typ, attr) {
		return nil, false
	}
	return cloneSchemaValue(attr.Default), true
}

// hasWrittenDefault reports whether typ's attribute attr has a written default (writtenDefault).
func hasWrittenDefault(typ BlockTypeSchema, attr BlockAttribute) bool {
	return attr.Default != nil && !attr.Server && creatable(Element{Kind: AttributeElement, Block: typ.Name, Name: attr.Name})
}

// nullReadsAbsent reports whether value, what a block of typ holds for its attribute attr, is a
// null that reads as the block not holding attr: a null where attr has no written default
// (writtenDefault). What a node the browser editor makes holds for such an attribute is the
// editor's writtenDefault (packages/proof-editor/src/block-schema.ts): an ask block a browser
// pasted reads here with `state` null, although the attribute's default is `open`. A null where
// attr has a written default is no value of it, and is refused.
func nullReadsAbsent(typ BlockTypeSchema, attr BlockAttribute, value any) bool {
	return value == nil && !hasWrittenDefault(typ, attr)
}

func withWrittenDefaults(typ BlockTypeSchema, attrs BlockValues) BlockValues {
	for _, attr := range typ.Attributes {
		if _, present := attrs[attr.Name]; present {
			continue
		}
		if value, ok := writtenDefault(typ, attr); ok {
			if attrs == nil {
				attrs = make(BlockValues, len(typ.Attributes))
			}
			attrs[attr.Name] = value
		}
	}
	return attrs
}

func TypedBlockAttributes(node *Node) []model.BlockAttributeValue {
	typ, ok := typedBlock(node.Type)
	if !ok {
		return nil
	}
	values, err := typedAttributeValues(node, typ)
	if err != nil {
		return nil
	}
	return values
}

// InMarkdown reports whether a typed block's markdown carries the attribute: its `markdown` field,
// true where the manifest names none. One it is false for is never rendered (typedAttributeValues),
// and markdown that names it is read as if it did not (typedDirectiveRefusal), since its value
// lives on the block's node, where the server writes it.
func (a BlockAttributeSchema) InMarkdown() bool {
	return a.Markdown == nil || *a.Markdown
}

// typedAttributeValues is a typed block's declared attributes, their written values and the kind
// its type declares each under, in declaration order, leaving out one the block does not hold and
// one the markdown never carries (InMarkdown). A `minutes` value carries its count as digits too
// (minutesDigits), which the JSON gives as a number.
func typedAttributeValues(n *Node, typ BlockTypeSchema) ([]model.BlockAttributeValue, error) {
	values := make([]model.BlockAttributeValue, 0, len(typ.Attributes))
	for _, attribute := range typ.Attributes {
		name, definition := attribute.Name, attribute.BlockAttributeSchema
		if !definition.InMarkdown() {
			continue
		}
		value, present := n.Attrs.Block[name]
		if !present {
			value, present = writtenDefault(typ, attribute)
		}
		if !present || nullReadsAbsent(typ, attribute, value) {
			continue
		}
		encoded, err := encodeTypedAttribute(n.Type, name, definition, value)
		if err != nil {
			return nil, err
		}
		listed := model.BlockAttributeValue{Name: name, Value: encoded, Kind: string(definition.Kind)}
		if definition.Kind == BlockAttributeMinutes {
			listed.Minutes = minutesDigits(value)
		}
		values = append(values, listed)
	}
	if len(values) == 0 {
		return nil, nil
	}
	return values, nil
}

// renderTypedAttributes writes a typed block's directive attributes in the order its type
// declares them (schema/blocks.json), which is the order every reader of the markdown sees. It
// answers the values it wrote beside the line, so the one caller that wants them both - a
// version write, which lists every typed block's attributes beside the markdown it renders -
// encodes each value once rather than walking the tree again for them.
func renderTypedAttributes(n *Node, typ BlockTypeSchema) (string, []model.BlockAttributeValue, error) {
	id := n.ID()
	if id == "" {
		return "", nil, fmt.Errorf("%w: typed block %q is missing blockId", ErrSchema, n.Type)
	}
	values, err := typedAttributeValues(n, typ)
	if err != nil {
		return "", nil, err
	}
	parts := make([]string, 0, len(values)+1)
	parts = append(parts, TypedBlockIDAttribute(id))
	for _, value := range values {
		parts = append(parts, formatDirectiveAttribute(value.Name, value.Value))
	}
	return strings.Join(parts, " "), values, nil
}

// RenderTypedDirectiveAttributes writes an opener's raw attributes (ParseTypedDirectiveOpen)
// without supplying defaults. Known names are written in manifest order and other names follow
// in sorted order. The result goes between the opener's braces.
func RenderTypedDirectiveAttributes(blockType string, attrs BlockValues) string {
	parts := make([]string, 0, len(attrs))
	if id, _ := attrs[BlockIDAttr].(string); id != "" {
		parts = append(parts, TypedBlockIDAttribute(id))
	}
	typ, _ := typedBlock(blockType)
	for _, attribute := range typ.Attributes {
		if value, ok := attrs[attribute.Name].(string); ok {
			parts = append(parts, formatDirectiveAttribute(attribute.Name, value))
		}
	}
	if len(parts) != len(attrs) {
		for _, name := range slices.Sorted(maps.Keys(attrs)) {
			if name != BlockIDAttr && !typ.Attributes.Has(name) {
				if value, ok := attrs[name].(string); ok {
					parts = append(parts, formatDirectiveAttribute(name, value))
				}
			}
		}
	}
	return strings.Join(parts, " ")
}

func formatDirectiveAttribute(name, value string) string {
	return name + `="` + escapeDirectiveAttribute(value) + `"`
}

// encodeTypedAttribute is the text one attribute value is written as, before escaping and
// quoting; it refuses a value whose kind is not the one the type declares.
func encodeTypedAttribute(blockType, name string, definition BlockAttributeSchema, value any) (string, error) {
	switch definition.Kind {
	case BlockAttributeString, BlockAttributeEnum, BlockAttributeActor, BlockAttributeTimestamp, BlockAttributeAsk, BlockAttributeIssue:
		text, ok := value.(string)
		if !ok {
			return "", fmt.Errorf("%w: typed block %q attribute %q must be a string", ErrSchema, blockType, name)
		}
		return text, nil
	case BlockAttributeBool:
		flag, ok := value.(bool)
		if !ok {
			return "", fmt.Errorf("%w: typed block %q attribute %q must be a bool", ErrSchema, blockType, name)
		}
		return strconv.FormatBool(flag), nil
	case BlockAttributeMinutes:
		minutes, ok := heldMinutesValue(value)
		if !ok {
			return "", fmt.Errorf("%w: typed block %q attribute %q %s", ErrSchema, blockType, name, minutesAttributeRule)
		}
		// Every rendering of a document re-encodes each value a typed block holds here, a value an
		// edit leaves unchanged among them. Where this build creates the attribute, it writes the
		// plain decimal integer, as the parse reads it back. Where it cannot create it yet, no API
		// or markdown write of this build sets or changes a value (refuseSetMinutes), but the room
		// takes a browser's Yjs update unchecked, and a page of the version-16 build that stored
		// the form sets and changes values until it reloads. So every value a document holds is
		// one that build stored or one such a page sent, and it is written in the stored form, its
		// count followed by one `m`, the one that build reads (parseStoredTypedAttributeValue).
		var buffer [17]byte // 16 safe-integer digits and the minute suffix.
		encoded := strconv.AppendUint(buffer[:0], uint64(minutes), 10)
		if !createsElement(Element{Kind: AttributeElement, Block: blockType, Name: name}) {
			encoded = append(encoded, 'm')
		}
		return string(encoded), nil
	case BlockAttributeStringList:
		items, ok := stringSlice(value)
		if !ok {
			return "", fmt.Errorf("%w: typed block %q attribute %q must be a string array", ErrSchema, blockType, name)
		}
		jsonValue, err := json.Marshal(items)
		if err != nil {
			return "", fmt.Errorf("%w: encode typed block %q attribute %q: %v", ErrSchema, blockType, name, err)
		}
		return string(jsonValue), nil
	case BlockAttributeBlockList:
		// Joined by one space, as ParseBlockPointerValue reads them. The joined value still
		// passes through escapeDirectiveAttribute and strconv.Quote in the renderer, which leave
		// a canonical reference unchanged: it holds none of the characters they escape.
		items, ok := stringSlice(value)
		if !ok {
			return "", fmt.Errorf("%w: typed block %q attribute %q must be an array of block references", ErrSchema, blockType, name)
		}
		return strings.Join(items, " "), nil
	default:
		return "", fmt.Errorf("%w: typed block %q attribute %q has unknown kind %q", ErrSchema, blockType, name, definition.Kind)
	}
}

// escapeDirectiveAttribute writes a value's characters as the browser editor's parser reads them
// back: that parser ends a quoted value at the first quote and decodes character references alone
// (micromark-extension-directive), so the characters that would end the value or decode are
// written as references and every other character, a backslash among them, is written as it is. A
// line ending is written as a reference too, since the attributes stand on the block's one
// opening line.
func escapeDirectiveAttribute(value string) string {
	value = strings.ReplaceAll(value, "&", "&amp;")
	value = strings.ReplaceAll(value, "\"", "&#x22;")
	value = strings.ReplaceAll(value, "<", "&lt;")
	value = strings.ReplaceAll(value, ">", "&gt;")
	value = strings.ReplaceAll(value, "\n", "&#xA;")
	return strings.ReplaceAll(value, "\r", "&#xD;")
}

func stringSlice(value any) ([]string, bool) {
	switch items := value.(type) {
	case []string:
		return items, true
	case []any:
		out := make([]string, len(items))
		for index, item := range items {
			var ok bool
			out[index], ok = item.(string)
			if !ok {
				return nil, false
			}
		}
		return out, true
	default:
		return nil, false
	}
}

func cloneSchemaValue(value any) any {
	switch current := value.(type) {
	case []string:
		return append([]string(nil), current...)
	default:
		return current
	}
}
