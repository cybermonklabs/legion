package pmdoc

import (
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"maps"
	"slices"
	"sync/atomic"
)

// elementVersions is what the manifest says of one element: from which schema version a build
// reads it (Since) and from which a build may create it (CreatableSince), 1 where the manifest
// says neither (BlockElementVersions, generated from the contract). Two builds serve one database
// during a release, so an element whose writer would serve beside a build that cannot read it is
// added in two steps: one release reads it and does not create it, and a later one creates it,
// once no live build lacks it.
func elementVersions(since, creatableSince int) BlockElementVersions {
	return BlockElementVersions{Since: since, CreatableSince: creatableSince}
}

type ElementKind string

const (
	NodeElement       ElementKind = "node"
	MarkElement       ElementKind = "mark"
	TypedBlockElement ElementKind = "typed block"
	AttributeElement  ElementKind = "attribute"
	ChoiceElement     ElementKind = "value"
	// ContentElement is a node whose children break its type's own content rule and keep a wider
	// one the manifest declares for that type (content_versions): a requirement holding a list
	// where requirement reads block+. A paragraph-only block of the same type is none.
	ContentElement ElementKind = "content"
)

// Element names one element of the manifest. Name is its own name. Block is the typed block of an
// attribute or of a choice, and Attribute is the enum attribute of a choice. A content element's
// Block is its node type and its Name the wider rule its children keep.
type Element struct {
	Kind      ElementKind
	Block     string
	Attribute string
	Name      string
}

// String names e as a refusal names it: `typed block "ask"`, `attribute "urgency" of typed block
// "ask"`, `value "low" of attribute "urgency" of typed block "ask"`, `content "block+" of typed
// block "requirement"`, `content "block+" of node "list_item"`.
func (e Element) String() string {
	switch e.Kind {
	case AttributeElement:
		return fmt.Sprintf("%s %q of typed block %q", e.Kind, e.Name, e.Block)
	case ChoiceElement:
		return fmt.Sprintf("%s %q of attribute %q of typed block %q", e.Kind, e.Name, e.Attribute, e.Block)
	case ContentElement:
		owner := TypedBlockElement
		if active.Load().nodes[e.Block] {
			owner = NodeElement
		}
		return fmt.Sprintf("%s %q of %s %q", e.Kind, e.Name, owner, e.Block)
	default:
		return fmt.Sprintf("%s %q", e.Kind, e.Name)
	}
}

// unknownName names an unknown enum value by its block and attribute, never by its text.
// These names reach logs, whereas a refusal returned to the writer still quotes the value.
// Other elements retain their names so an operator can identify what a newer build added.
func (e Element) unknownName() string {
	if e.Kind == ChoiceElement {
		return e.Block + " " + e.Attribute + " " + string(ChoiceElement)
	}
	return e.Name
}

// Versions is e's since and creatable_since in the installed manifest, each 1 where the manifest
// says none, and false when the manifest does not declare e. A content element has no such
// versions, and is false here: its entry is ContentVersions.
func (e Element) Versions() (BlockElementVersions, bool) {
	versions, declared := active.Load().versions[e]
	return versions, declared
}

// ContentVersions is the content_versions entry of e, a content element, in the installed
// manifest, and false when the manifest does not declare e. A nil CreatableSince is a shape no
// version creates. Callers must not modify what CreatableSince points to.
func (e Element) ContentVersions() (BlockContentVersions, bool) {
	entry, declared := active.Load().contentVersions[e]
	return entry, declared
}

// compiledManifest is a manifest decoded, checked and indexed. It is built whole, off to the
// side, and published by storing one pointer (install), so nothing in it is written after it is
// stored.
type compiledManifest struct {
	schema       BlockSchema
	types        map[string]BlockTypeSchema
	waitingTypes map[string]bool
	waitingOrder []string
	nodes        map[string]bool
	marks        map[string]bool
	versions     map[Element]BlockElementVersions
	// contentVersions is each content element's entry (ContentElement), apart from versions,
	// whose CreatableSince is an int that cannot say null, and contentRules maps each node type
	// that declares wider rules to them, narrowest first (blockContentRules).
	contentVersions map[Element]BlockContentVersions
	contentRules    map[string][]BlockContentRule
	uncreatable     map[Element]bool
	creatable       int
	// linkKinds is the edge kinds the manifest's `block[]` attributes make, sorted (LinkKinds),
	// and pointerAttributes maps each typed block declaring such an attribute to those
	// attributes' names, sorted.
	linkKinds         []string
	pointerAttributes map[string][]string
	// serverAttributes maps each typed block declaring a server attribute to those attributes'
	// names, in declaration order (ServerAttributes), and markdownServerAttributes maps it to the
	// ones among them its markdown carries (BlockAttributeSchema.InMarkdown,
	// ServerAttributesInMarkdown).
	serverAttributes         map[string][]string
	markdownServerAttributes map[string][]string
	// admitted maps each typed block a type's parents name to the types it admits after its own
	// content (BlockTypeSchema.Parents), and placed holds each type that names parents: such a
	// type is in no node group (isBlockNodeType), so it stands only where a parent admits it.
	admitted map[string]map[string]bool
	placed   map[string]bool
	maxSince int
	// json is the manifest as GET /api/v1/schema/blocks serves it (SchemaJSON), held as compiled
	// so a reader takes the whole manifest in one load rather than encoding it again per request.
	json []byte
}

// active holds the installed manifest, the one this process reads and writes by: the embedded
// one, the store's once the server has read it (Install), or another one a test installs
// (UseManifestForTest). A reinstall stores one pointer, so it never writes a map another
// goroutine is reading (the store-driven reinstall, pmdoc/schemanodes). Every reader loads it
// once and takes no lock.
var active atomic.Pointer[compiledManifest]

var embedded *compiledManifest

func init() {
	compiled, err := compileManifest(blockSchemaJSON)
	if err != nil {
		panic(fmt.Sprintf("pmdoc: embedded block schema: %v", err))
	}
	if len(compiled.waitingOrder) != 1 {
		panic("pmdoc: embedded block schema must declare exactly one waiting type")
	}
	embedded = compiled
	compiled.install()
}

func (m *compiledManifest) install() {
	active.Store(m)
}

// Install makes value, read from the node store, the installed manifest. The store holds the
// typed blocks alone: the nodes and marks of the Proof schema are this build's own, the ones its
// parser and renderer know, so value is installed with the embedded manifest's. A value whose
// version is above the embedded one is a store a newer build migrated: it is installed at this
// build's own version, with the elements whose since is at or below that version and nothing
// else (asOfVersion), and the process keeps serving, as every build does while two builds serve
// one database: a document holding an element it does not know answers DOC_NEWER_CONTENT, and a
// write never adds an element it may not create. A value compileManifest refuses installs
// nothing, and the process keeps the manifest it has.
func Install(value BlockSchema) error {
	if built := embedded.schema.Version; value.Version > built {
		value = asOfVersion(value, built)
	}
	value.Nodes, value.Marks = embeddedElements()
	// The value is compiled from its encoding, which is also what SchemaJSON serves, so the
	// manifest compileManifest normalizes in place shares no slice with value's caller.
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("encode block schema: %w", err)
	}
	compiled, err := compileManifest(encoded)
	if err != nil {
		return fmt.Errorf("block schema: %w", err)
	}
	compiled.install()
	return nil
}

// asOfVersion is value as a build of version reads it: at that version, holding each typed
// block, attribute, enum choice and content_versions entry whose since is at or below it, and no
// target of a `block[]` attribute that names a typed block it leaves out. A since the store leaves
// out is 1, as normalizeVersions reads it. An element it keeps keeps its creatable_since, so one
// this build reads but may not create yet stays one it does not create (contentVersionsAsOf). It
// writes nothing of value's own: every slice and map it changes is a new one.
//
// Two of the store's own values cannot stand once the elements they name are gone, and each is
// answered here rather than left to the validation that would refuse the whole manifest and
// fail the boot with it (Install, cmd/dispatch's main). An enum default the store moved to a
// choice added later reads as this build's own default for that attribute
// (enumDefaultThisBuildReads). A `block[]` attribute every target of which names a typed block
// this build leaves out goes altogether: an empty target set means "any block"
// (CheckBlockPointers), so keeping it would let an older build accept at any block the pointers
// a newer one holds to a type it does not know. An enum attribute every choice of which is newer
// than this build goes the same way: an enum with no choice is one validateAttributeSchema
// refuses, which would fail the boot, and no value of it is one this build could read. So does a
// type every parent of which this build leaves out (BlockTypeSchema.Parents): a type naming no
// parent stands wherever a block does, which a newer build never let it.
func asOfVersion(value BlockSchema, version int) BlockSchema {
	reads := func(since int) bool { return max(since, 1) <= version }
	dropped := make(map[string]bool)
	types := make([]BlockTypeSchema, 0, len(value.Types))
	for _, typ := range value.Types {
		if !reads(typ.Since) {
			dropped[typ.Name] = true
			continue
		}
		types = append(types, typ)
	}
	// A type left with no parent drops out, which may leave another type naming it with none.
	isDropped := func(name string) bool { return dropped[name] }
	for changed := true; changed; {
		changed = false
		for index := range types {
			typ := &types[index]
			if !slices.ContainsFunc(typ.Parents, isDropped) {
				continue
			}
			typ.Parents = slices.DeleteFunc(slices.Clone(typ.Parents), isDropped)
			if len(typ.Parents) == 0 {
				dropped[typ.Name], changed = true, true
			}
		}
		types = slices.DeleteFunc(types, func(typ BlockTypeSchema) bool { return dropped[typ.Name] })
	}
	for index := range types {
		typ := &types[index]
		attributes := make(BlockAttributes, 0, len(typ.Attributes))
		for _, attribute := range typ.Attributes {
			attr := attribute.BlockAttributeSchema
			if !reads(attr.Since) {
				continue
			}
			if len(attr.Choices) > 0 {
				choices := make([]string, 0, len(attr.Choices))
				var versions map[string]BlockElementVersions
				for _, choice := range attr.Choices {
					held, given := attr.ChoiceVersions[choice]
					if !reads(held.Since) {
						continue
					}
					choices = append(choices, choice)
					if given {
						if versions == nil {
							versions = make(map[string]BlockElementVersions, len(attr.ChoiceVersions))
						}
						versions[choice] = held
					}
				}
				attr.Choices, attr.ChoiceVersions = choices, versions
				if len(choices) == 0 {
					continue
				}
			}
			if attr.Kind == BlockAttributeEnum {
				attr.Default = enumDefaultThisBuildReads(typ.Name, attribute.Name, attr)
			}
			if len(attr.Targets) > 0 {
				attr.Targets = slices.DeleteFunc(slices.Clone(attr.Targets), func(target string) bool { return dropped[target] })
				if len(attr.Targets) == 0 {
					continue
				}
			}
			attributes = append(attributes, BlockAttribute{Name: attribute.Name, BlockAttributeSchema: attr})
		}
		typ.Attributes = attributes
		typ.ContentVersions = contentVersionsAsOf(typ.ContentVersions, version)
	}
	value.Types = types
	value.Version = version
	return value
}

// contentVersionsAsOf is entries, a node type's content_versions, as a build of version reads them:
// each entry whose since is at or below version, with its creatable_since as stored, so a shape a
// later release creates, above version, stays one that build reads and does not create; nil where
// none is left. It writes nothing of entries' own.
func contentVersionsAsOf(entries map[string]BlockContentVersions, version int) map[string]BlockContentVersions {
	var kept map[string]BlockContentVersions
	for rule, entry := range entries {
		if entry.Since > version {
			continue
		}
		if kept == nil {
			kept = make(map[string]BlockContentVersions, len(entries))
		}
		kept[rule] = entry
	}
	return kept
}

// enumDefaultThisBuildReads is the default of the enum attribute named attribute of typed block
// typeName, as a build reading only the choices attr still holds takes it: the store's own
// default while that is one of them, and this build's own default for that attribute otherwise,
// which is a choice this build was compiled against. An attribute this build does not declare,
// and one whose own default is no choice the store still holds, keeps none: an attribute with
// no default is left out of a block that does not hold it (writtenDefault), which is what a
// build that cannot name a value has to do.
func enumDefaultThisBuildReads(typeName, attribute string, attr BlockAttributeSchema) any {
	held, named := attr.Default.(string)
	if !named || slices.Contains(attr.Choices, held) {
		return attr.Default
	}
	own, declared := embedded.types[typeName].Attributes.Lookup(attribute)
	if !declared {
		return nil
	}
	if text, names := own.Default.(string); names && slices.Contains(attr.Choices, text) {
		return own.Default
	}
	return nil
}

// embeddedElements is the nodes and marks the embedded manifest declares, as blocks.json writes
// them: compileManifest writes 1 for every version an element leaves out, which the served
// manifest leaves out as the file does.
func embeddedElements() (nodes []BlockSchemaNode, marks []BlockSchemaElement) {
	var declared BlockSchema
	if err := json.Unmarshal(embedded.json, &declared); err != nil {
		panic(fmt.Sprintf("pmdoc: decode embedded block schema: %v", err))
	}
	return declared.Nodes, declared.Marks
}

func BuiltSchemaVersion() int {
	return embedded.schema.Version
}

// TypeWaitsOnPerson reports whether the installed manifest treats this type as an ask.
func TypeWaitsOnPerson(typeName string) bool {
	return active.Load().waitingTypes[typeName]
}

// WaitingTypes returns the types that wait on a person's answer, in manifest order.
// Callers must not modify the returned slice.
func WaitingTypes() []string {
	return active.Load().waitingOrder
}

// EmbeddedWaitingTypes returns the waiting types this build's migrations will flag on
// a store that has not yet recorded which types wait on a person's answer.
// Callers must not modify the returned slice.
func EmbeddedWaitingTypes() []string {
	return embedded.waitingOrder
}

func compileManifest(raw []byte) (*compiledManifest, error) {
	var value BlockSchema
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	if err := normalizeSchemaDefaults(&value); err != nil {
		return nil, fmt.Errorf("normalize: %w", err)
	}
	normalizeVersions(&value)
	if err := validateBlockSchema(value); err != nil {
		return nil, fmt.Errorf("invalid: %w", err)
	}
	compiled := &compiledManifest{
		schema:                   value,
		types:                    make(map[string]BlockTypeSchema, len(value.Types)),
		waitingTypes:             make(map[string]bool),
		nodes:                    make(map[string]bool, len(value.Nodes)),
		marks:                    make(map[string]bool, len(value.Marks)),
		versions:                 make(map[Element]BlockElementVersions),
		contentVersions:          make(map[Element]BlockContentVersions),
		contentRules:             map[string][]BlockContentRule{},
		uncreatable:              make(map[Element]bool),
		pointerAttributes:        map[string][]string{},
		serverAttributes:         map[string][]string{},
		markdownServerAttributes: map[string][]string{},
		admitted:                 map[string]map[string]bool{},
		placed:                   map[string]bool{},
		json:                     raw,
	}
	linkKinds := map[string]struct{}{}
	declare := func(element Element, versions BlockElementVersions) error {
		if _, duplicate := compiled.versions[element]; duplicate {
			return fmt.Errorf("invalid: %s is declared twice", element)
		}
		if err := validateElementVersions(element, versions, value.Version); err != nil {
			return fmt.Errorf("invalid: %w", err)
		}
		compiled.versions[element] = versions
		compiled.maxSince = max(compiled.maxSince, versions.Since)
		if versions.CreatableSince > value.Version {
			compiled.uncreatable[element] = true
		} else {
			compiled.creatable = max(compiled.creatable, versions.Since)
		}
		return nil
	}
	// An entry's creatable_since is nil where no version creates the shape, so it never enters
	// creatable; a number is compared as any element's creatable_since is.
	declareContent := func(element Element, since int, creatableSince *int) {
		compiled.contentVersions[element] = BlockContentVersions{Since: since, CreatableSince: creatableSince}
		compiled.maxSince = max(compiled.maxSince, since)
		if creatableSince == nil || *creatableSince > value.Version {
			compiled.uncreatable[element] = true
		} else {
			compiled.creatable = max(compiled.creatable, since)
		}
	}
	declareContents := func(owner ElementKind, name string, base BlockContentRule, entries map[string]BlockContentVersions) error {
		rules, err := contentRules(owner, name, base, entries, value.Version)
		if err != nil {
			return fmt.Errorf("invalid: %w", err)
		}
		for _, rule := range rules {
			entry := entries[string(rule)]
			declareContent(Element{Kind: ContentElement, Block: name, Name: string(rule)}, entry.Since, entry.CreatableSince)
		}
		if len(rules) > 0 {
			compiled.contentRules[name] = rules
		}
		return nil
	}
	for _, node := range value.Nodes {
		if node.Name == "" {
			return nil, fmt.Errorf("invalid: a node has no name")
		}
		if err := declare(Element{Kind: NodeElement, Name: node.Name}, elementVersions(node.Since, node.CreatableSince)); err != nil {
			return nil, err
		}
		compiled.nodes[node.Name] = true
		// No other core node's entry would be read: doc, blockquote and footnote_definition read
		// block+ already, the widest rule, and the rest hold no blocks of their own.
		if len(node.ContentVersions) > 0 && node.Name != "list_item" {
			return nil, fmt.Errorf("invalid: node %q declares content_versions, which of the core nodes only list_item may", node.Name)
		}
		if err := declareContents(NodeElement, node.Name, listItemContentRule, node.ContentVersions); err != nil {
			return nil, err
		}
	}
	for _, mark := range value.Marks {
		if mark.Name == "" {
			return nil, fmt.Errorf("invalid: a mark has no name")
		}
		if err := declare(Element{Kind: MarkElement, Name: mark.Name}, elementVersions(mark.Since, mark.CreatableSince)); err != nil {
			return nil, err
		}
		compiled.marks[mark.Name] = true
	}
	// During initialization the embedded manifest is itself the source of these attributes.
	var waitingAttributes BlockAttributes
	buildVersion := value.Version
	if embedded != nil {
		waitingAttributes = embedded.types[embedded.waitingOrder[0]].Attributes
		buildVersion = embedded.schema.Version
	}
	for _, typ := range value.Types {
		if compiled.nodes[typ.Name] {
			return nil, fmt.Errorf("invalid: type %q is also a node", typ.Name)
		}
		if err := declare(Element{Kind: TypedBlockElement, Name: typ.Name}, elementVersions(typ.Since, typ.CreatableSince)); err != nil {
			return nil, err
		}
		compiled.types[typ.Name] = typ
		if err := declareContents(TypedBlockElement, typ.Name, typ.Content, typ.ContentVersions); err != nil {
			return nil, err
		}
		if typ.WaitsOnPerson {
			if err := validateWaitingType(typ, waitingAttributes, value.Version, buildVersion); err != nil {
				return nil, fmt.Errorf("invalid: %w", err)
			}
			compiled.waitingTypes[typ.Name] = true
			compiled.waitingOrder = append(compiled.waitingOrder, typ.Name)
		}
		for _, parent := range typ.Parents {
			if compiled.admitted[parent] == nil {
				compiled.admitted[parent] = map[string]bool{}
			}
			compiled.admitted[parent][typ.Name] = true
			compiled.placed[typ.Name] = true
		}
		var pointers, server, markdownServer []string
		for _, attribute := range typ.Attributes {
			name, attr := attribute.Name, attribute.BlockAttributeSchema
			if attr.Kind == BlockAttributeBlockList {
				linkKinds[name] = struct{}{}
				pointers = append(pointers, name)
			}
			if attr.Server {
				server = append(server, name)
				if attr.InMarkdown() {
					markdownServer = append(markdownServer, name)
				}
			}
			if err := declare(Element{Kind: AttributeElement, Block: typ.Name, Name: name}, elementVersions(attr.Since, attr.CreatableSince)); err != nil {
				return nil, err
			}
			for choice := range attr.ChoiceVersions {
				if !slices.Contains(attr.Choices, choice) {
					return nil, fmt.Errorf("invalid: type %q attribute %q gives versions to %q, which is not one of its choices", typ.Name, name, choice)
				}
			}
			for _, choice := range attr.Choices {
				if err := declare(Element{Kind: ChoiceElement, Block: typ.Name, Attribute: name, Name: choice}, attr.ChoiceVersions[choice]); err != nil {
					return nil, err
				}
			}
			// A write gives a new block an attribute's default (defaultAttributes), so a default
			// value a build may not create would be created with every block that takes it.
			if fallback, ok := attr.Default.(string); ok && attr.Kind == BlockAttributeEnum && attr.ChoiceVersions[fallback].CreatableSince > attr.CreatableSince {
				return nil, fmt.Errorf("invalid: type %q attribute %q default %q is creatable later than the attribute", typ.Name, name, fallback)
			}
		}
		if len(pointers) > 0 {
			slices.Sort(pointers)
			compiled.pointerAttributes[typ.Name] = pointers
		}
		if len(server) > 0 {
			compiled.serverAttributes[typ.Name] = server
		}
		if len(markdownServer) > 0 {
			compiled.markdownServerAttributes[typ.Name] = markdownServer
		}
	}
	compiled.linkKinds = slices.Sorted(maps.Keys(linkKinds))
	if len(compiled.nodes) == 0 {
		return nil, fmt.Errorf("invalid: must declare its nodes")
	}
	if len(compiled.marks) == 0 {
		return nil, fmt.Errorf("invalid: must declare its marks")
	}
	return compiled, nil
}

// A waiting type uses the same content rule and version-1 attributes as the ask lifecycle. An
// enum must hold, in order, each choice this build reads as of the store's version, and the
// store's choices count only as of the lower of the store's version and this build's: a choice
// that only a newer release reads, which a store that release migrated holds, does not count.
func validateWaitingType(typ BlockTypeSchema, requiredAttributes BlockAttributes, storeVersion, buildVersion int) error {
	if typ.Content != BlockContentParagraphsOptionalBulletList {
		return fmt.Errorf("waiting type %q must have content %q", typ.Name, BlockContentParagraphsOptionalBulletList)
	}
	for _, required := range requiredAttributes {
		want := required.BlockAttributeSchema
		if want.Since != 1 {
			continue
		}
		attr, ok := typ.Attributes.Lookup(required.Name)
		switch {
		case !ok:
			return fmt.Errorf("waiting type %q must declare attribute %q", typ.Name, required.Name)
		case attr.Kind != want.Kind:
			return fmt.Errorf("waiting type %q attribute %q must have kind %q, got %q", typ.Name, required.Name, want.Kind, attr.Kind)
		case attr.Server != want.Server:
			return fmt.Errorf("waiting type %q attribute %q must have server: %t", typ.Name, required.Name, want.Server)
		case attr.InMarkdown() != want.InMarkdown():
			return fmt.Errorf("waiting type %q attribute %q must have markdown: %t", typ.Name, required.Name, want.InMarkdown())
		case attr.Since != want.Since:
			return fmt.Errorf("waiting type %q attribute %q must have since: %d, got %d", typ.Name, required.Name, want.Since, attr.Since)
		case attr.Kind == BlockAttributeEnum && !slices.Equal(
			slices.Collect(readableChoices(attr, min(storeVersion, buildVersion))), slices.Collect(readableChoices(want, storeVersion))):
			return fmt.Errorf("waiting type %q attribute %q must have choices %q as of version %d, got %q", typ.Name, required.Name,
				slices.Collect(readableChoices(want, storeVersion)), storeVersion, slices.Collect(readableChoices(attr, min(storeVersion, buildVersion))))
		}
	}
	return nil
}

// readableChoices projects the choices in declaration order; no since version means version 1.
func readableChoices(attr BlockAttributeSchema, version int) iter.Seq[string] {
	return func(yield func(string) bool) {
		for _, choice := range attr.Choices {
			if max(attr.ChoiceVersions[choice].Since, 1) <= version && !yield(choice) {
				return
			}
		}
	}
}

func normalizeVersions(value *BlockSchema) {
	one := func(since, creatableSince *int) {
		if *since == 0 {
			*since = 1
		}
		if *creatableSince == 0 {
			*creatableSince = 1
		}
	}
	for index := range value.Nodes {
		one(&value.Nodes[index].Since, &value.Nodes[index].CreatableSince)
	}
	for index := range value.Marks {
		one(&value.Marks[index].Since, &value.Marks[index].CreatableSince)
	}
	for index := range value.Types {
		typ := &value.Types[index]
		one(&typ.Since, &typ.CreatableSince)
		for attrIndex := range typ.Attributes {
			attr := &typ.Attributes[attrIndex]
			one(&attr.Since, &attr.CreatableSince)
			if len(attr.Choices) == 0 {
				continue
			}
			choices := make(map[string]BlockElementVersions, len(attr.Choices))
			for _, choice := range attr.Choices {
				versions := attr.ChoiceVersions[choice]
				one(&versions.Since, &versions.CreatableSince)
				choices[choice] = versions
			}
			for choice, versions := range attr.ChoiceVersions {
				if _, listed := choices[choice]; !listed {
					choices[choice] = versions
				}
			}
			attr.ChoiceVersions = choices
		}
	}
}

func validateElementVersions(element Element, versions BlockElementVersions, version int) error {
	switch {
	case versions.Since < 1 || versions.CreatableSince < 1:
		return fmt.Errorf("%s has since %d and creatable_since %d; both must be 1 or more", element, versions.Since, versions.CreatableSince)
	case versions.Since > version:
		return fmt.Errorf("%s has since %d, after the manifest's version %d", element, versions.Since, version)
	case versions.CreatableSince < versions.Since:
		return fmt.Errorf("%s has creatable_since %d, before its since %d", element, versions.CreatableSince, versions.Since)
	}
	return nil
}

// contentRules is the wider rules entries, the content_versions of the node type name whose own
// rule is base, declares, narrowest first (blockContentRules), or the refusal of the first entry
// that cannot stand, naming its field: a key that is no content rule or is base, a since below 1
// or after version, a creatable_since below 1 or before since. The entries pass neither
// normalizeVersions nor validateElementVersions, whose 0-to-1 default would read a missing value
// as creatable, and a store row reaches compileManifest with no JSON Schema check, so this is the
// store's guard too. owner is the kind of element name is.
func contentRules(owner ElementKind, name string, base BlockContentRule, entries map[string]BlockContentVersions, version int) ([]BlockContentRule, error) {
	for _, key := range slices.Sorted(maps.Keys(entries)) {
		field := fmt.Sprintf("%s %q content_versions %q", owner, name, key)
		entry := entries[key]
		switch {
		case !validBlockContentRule(BlockContentRule(key)):
			return nil, fmt.Errorf("%s: its key is no content rule", field)
		case BlockContentRule(key) == base:
			return nil, fmt.Errorf("%s: its key is the type's own content rule, which needs no entry", field)
		case entry.Since < 1:
			return nil, fmt.Errorf("%s has since %d; it must be 1 or more", field, entry.Since)
		case entry.Since > version:
			return nil, fmt.Errorf("%s has since %d, after the manifest's version %d", field, entry.Since, version)
		case entry.CreatableSince != nil && *entry.CreatableSince < 1:
			return nil, fmt.Errorf("%s has creatable_since %d; it must be null or 1 or more", field, *entry.CreatableSince)
		case entry.CreatableSince != nil && *entry.CreatableSince < entry.Since:
			return nil, fmt.Errorf("%s has creatable_since %d, before its since %d", field, *entry.CreatableSince, entry.Since)
		}
	}
	var rules []BlockContentRule
	for _, rule := range blockContentRules {
		if _, declared := entries[string(rule)]; declared {
			rules = append(rules, rule)
		}
	}
	return rules, nil
}

// SchemaVersion returns V, the installed manifest's schema version: the version a client presents
// during document admission. This build reads every element whose since is V or less, and
// creates every element whose creatable_since is V or less.
func SchemaVersion() int {
	return active.Load().schema.Version
}

// SchemaCreatable returns R, the highest since among the elements this build may create: a build
// whose SchemaVersion is R or more reads everything this build writes.
func SchemaCreatable() int {
	return active.Load().creatable
}

func creatable(element Element) bool {
	return !active.Load().uncreatable[element]
}

// createsElement reports whether this build may write element now: one its manifest creates, or
// one it stages while this test process creates what it stages (CreateStagedForTest).
func createsElement(element Element) bool {
	return creatable(element) || createStaged.Load()
}

// ContentCreatable reports whether this build may write e, a content element (ContentElement): its
// entry's creatable_since is a version at or below SchemaVersion, as compileManifest compiled it
// (declareContent), or this test process creates what its manifest stages (CreateStagedForTest).
// A null creatable_since is creatable at no version, whatever raises the manifest's version for
// another element.
func ContentCreatable(e Element) bool {
	if createStaged.Load() {
		return true
	}
	manifest := active.Load()
	_, declared := manifest.contentVersions[e]
	return declared && !manifest.uncreatable[e]
}

// bridgesMinutes reports whether this build writes element, a `minutes` attribute of a typed block
// it reads but cannot create yet (createsElement), as the version-16 build that stored the `m`
// form writes it: a write reads its value in that build's grammar (parseUncreatedMinutesAttribute)
// and sets, changes and gives a document a first value with none of the creating build's checks
// (refuseSetMinutes, refuseUncreatableIn), and the writer writes the value as its count followed by
// one `m` (encodeTypedAttribute), the one form that build reads.
func bridgesMinutes(element Element) bool {
	return active.Load().minutesAttribute(element) && !createsElement(element)
}

// DocumentSince returns D, the highest since among the declared elements doc holds: a client
// whose schema version is D or more can represent all of doc. An element this build's manifest
// does not declare counts for nothing, and a nil doc is 0. The walk stops at the first element
// whose since is the manifest's highest (maxSince), since no later one can raise D.
func DocumentSince(doc *Node) int {
	if doc == nil {
		return 0
	}
	manifest := active.Load()
	highest := 0
	manifest.eachElement([]*Node{doc}, func(element Element) bool {
		if since, declared := manifest.sinceOf(element); declared {
			highest = max(highest, since)
		}
		return highest < manifest.maxSince
	})
	return highest
}

// BlockFacts is DocumentSince of n, one block, and the content elements it holds (ContentElement),
// each once, in document order, read in one walk of it; 0 and none for a nil n.
func BlockFacts(n *Node) (since int, shapes []Element) {
	if n == nil {
		return 0, nil
	}
	manifest := active.Load()
	manifest.eachElement([]*Node{n}, func(element Element) bool {
		if held, declared := manifest.sinceOf(element); declared {
			since = max(since, held)
		}
		if element.Kind == ContentElement && !slices.Contains(shapes, element) {
			shapes = append(shapes, element)
		}
		return true
	})
	return since, shapes
}

// ContentSince is the highest since among the content elements doc holds (ContentElement), read in
// one walk of it, and 0 where it holds none, a nil doc among them.
func ContentSince(doc *Node) int {
	manifest := active.Load()
	if len(manifest.contentVersions) == 0 {
		return 0
	}
	highest := 0
	Walk(doc, func(node *Node) bool {
		if element, shaped := manifest.contentElement(node); shaped {
			highest = max(highest, manifest.contentVersions[element].Since)
		}
		return true
	})
	return highest
}

// sinceOf is e's since in m, a content element's from its entry (contentVersions) and every other
// element's from versions, and false where m does not declare e.
func (m *compiledManifest) sinceOf(e Element) (int, bool) {
	if e.Kind == ContentElement {
		entry, declared := m.contentVersions[e]
		return entry.Since, declared
	}
	versions, declared := m.versions[e]
	return versions.Since, declared
}

// eachElement calls yield with each element of m that nodes hold, in document order, until yield
// returns false: each node, mark and typed block, each attribute a typed block holds a value for,
// each enum attribute's value, and the content element of each node whose children break its own
// rule and keep a wider one m declares for its type (contentElement). It reports whether yield
// never returned false.
func (m *compiledManifest) eachElement(nodes []*Node, yield func(Element) bool) bool {
	for _, node := range nodes {
		if node == nil {
			continue
		}
		if typ, typed := m.types[node.Type]; typed {
			if !yield(Element{Kind: TypedBlockElement, Name: node.Type}) {
				return false
			}
			for name, value := range node.Attrs.Block {
				if value == nil {
					continue
				}
				if !yield(Element{Kind: AttributeElement, Block: node.Type, Name: name}) {
					return false
				}
				if choice, ok := value.(string); ok && typ.Attributes.Get(name).Kind == BlockAttributeEnum {
					if !yield(Element{Kind: ChoiceElement, Block: node.Type, Attribute: name, Name: choice}) {
						return false
					}
				}
			}
		} else if !yield(Element{Kind: NodeElement, Name: node.Type}) {
			return false
		}
		if element, shaped := m.contentElement(node); shaped && !yield(element) {
			return false
		}
		for _, mark := range node.Marks {
			if !yield(Element{Kind: MarkElement, Name: mark.Type}) {
				return false
			}
		}
		if !m.eachElement(node.Children, yield) {
			return false
		}
	}
	return true
}

// contentElement is the content element node holds: where its children break its own content rule,
// the first wider rule m declares for its type that they keep (widerRuleKept), and false where they
// keep its own rule or none it declares. A typed block's rule weighs its content without the blocks
// it closes with (TypedContent); the one core node that may declare a wider rule is list_item
// (compileManifest), whose own rule is listItemContentRule.
func (m *compiledManifest) contentElement(node *Node) (Element, bool) {
	if len(m.contentRules[node.Type]) == 0 {
		return Element{}, false
	}
	base, children := listItemContentRule, node.Children
	if typ, typed := m.types[node.Type]; typed {
		base = typ.Content
		children, _ = splitAdmitted(node.Type, node.Children)
	}
	if contentBreak(base, children) == "" {
		return Element{}, false
	}
	rule, kept := m.widerRuleKept(node.Type, children)
	if !kept {
		return Element{}, false
	}
	return Element{Kind: ContentElement, Block: node.Type, Name: string(rule)}, true
}

// widerRuleKept is the first of the wider rules m declares for node type typeName (contentRules)
// that children keep, and false where they keep none or it declares none.
func (m *compiledManifest) widerRuleKept(typeName string, children []*Node) (BlockContentRule, bool) {
	for _, rule := range m.contentRules[typeName] {
		if contentBreak(rule, children) == "" {
			return rule, true
		}
	}
	return "", false
}

// uncreatableContent is the content element block holds (contentElement) where this build may not
// create it (ContentCreatable) and held, the document the write starts from, holds none of it
// anywhere, as refuseUncreatable judges every element; and false otherwise. A write that changes
// only block's children judges the shape they make by it: InsertInto refuses it, and a splice's
// fit climbs out of block rather than land in it.
func uncreatableContent(block, held *Node) (Element, bool) {
	manifest := active.Load()
	element, shaped := manifest.contentElement(block)
	if !shaped || ContentCreatable(element) {
		return Element{}, false
	}
	holds := false
	Walk(held, func(node *Node) bool {
		found, shaped := manifest.contentElement(node)
		holds = shaped && found == element
		return !holds
	})
	return element, !holds
}

// unknownBeside is err, Validate's refusal of doc, a tree read from a document. Where err refuses a
// known element's shape and doc also holds an element this build does not know, it is the refusal
// of the first such element in document order instead (ErrUnknownElement): a repair of the shape
// replaces the document whole, and would delete what a newer build wrote.
func unknownBeside(doc *Node, err error) error {
	if errors.Is(err, ErrUnknownElement) {
		return err
	}
	manifest := active.Load()
	var unknown Element
	if manifest.eachElement([]*Node{doc}, func(element Element) bool {
		_, declared := manifest.sinceOf(element)
		unknown = element
		return declared
	}) {
		return err
	}
	return unknownElement(fmt.Errorf("%w: %s, in a tree also refused as %v", ErrSchema, unknown, err), unknown.unknownName())
}

// refuseUncreatable is the refusal of a write that makes nodes, the whole document it stores,
// holding an element this build reads but may not create yet (creatable_since above
// SchemaVersion), naming the first one in document order, or nil. It and refuseUncreatableFragment
// run in the validation of every tree a write produces: markdown parsed for a write, Update, and
// the transforms that add content (Splice, InsertTableRows, RetypeBlock, SetBlockAttributes,
// SetBlockBody, InsertInto, InsertAt). A transform that only deletes or moves blocks adds no
// element: a move is held to the base rule of the block it lands in (IntroducedContentBreak), so it
// never gives a block children that keep only a wider rule (ContentElement). Reading a stored tree
// or stored markdown never refuses one. held is the document the write starts from, nil for a
// write that starts from nothing: an element held already holds anywhere is not created by the
// write, which keeps what a newer build wrote and edits beside it. A `minutes`
// attribute this build reads but cannot create yet is no such element: a write sets and changes it
// as the version-16 build that stored its `m` form does, and every rendering writes it in that form
// (refuseSetMinutes). A `minutes` value is judged first, on the block it stands on
// (refuseSetMinutes): where this build creates the attribute, one the block may keep (heldMinutes)
// is kept, and any other outside the bound is refused. That judgement runs in a test process told
// to create what the manifest stages (CreateStagedForTest), which refuses no other element. held is
// called only when nodes hold an element or a value to compare; the one that reads a document
// (heldInFragment) reads it once.
func refuseUncreatable(nodes []*Node, held func() *Node) error {
	return refuseUncreatableIn(nodes, held, true)
}

// refuseUncreatableFragment is refuseUncreatable of nodes, a fragment a write puts into held's
// document beside the blocks it keeps: markdown parsed to be written into a document
// (ParseFragmentHolding, ParseFragmentInto, ParseInline), Splice's `with`, InsertInto's blocks
// and InsertTableRows' rows. Its blocks have no place in held's order (heldMinutes).
func refuseUncreatableFragment(nodes []*Node, held func() *Node) error {
	return refuseUncreatableIn(nodes, held, false)
}

// refuseUncreatableIn is refuseUncreatable of nodes, the whole document a write stores where whole
// is true, and refuseUncreatableFragment otherwise.
func refuseUncreatableIn(nodes []*Node, held func() *Node, whole bool) error {
	if err := refuseSetMinutes(nodes, held, whole); err != nil {
		return err
	}
	manifest := active.Load()
	if len(manifest.uncreatable) == 0 || createStaged.Load() {
		return nil
	}
	var made []Element
	seen := make(map[Element]bool)
	manifest.eachElement(nodes, func(element Element) bool {
		// A `minutes` attribute this build cannot create is one it bridges (bridgesMinutes), read
		// off the snapshot loaded above.
		if manifest.uncreatable[element] && !seen[element] && !manifest.minutesAttribute(element) {
			seen[element] = true
			made = append(made, element)
		}
		return true
	})
	if len(made) == 0 {
		return nil
	}
	present := make(map[Element]bool, len(made))
	if held != nil {
		if source := held(); source != nil {
			manifest.eachElement([]*Node{source}, func(element Element) bool {
				if seen[element] {
					present[element] = true
				}
				return true
			})
		}
	}
	for _, element := range made {
		if !present[element] {
			return uncreatableRefusal(element)
		}
	}
	return nil
}

// uncreatableRefusal is the refusal of a write that makes element, one this build reads but may not
// create yet.
func uncreatableRefusal(element Element) error {
	return fmt.Errorf("%w: this Dispatch build reads %s but cannot write it yet. Remove it from your markdown, or write it again after the next release", ErrSchema, element)
}

// minutesAttribute reports whether element is an attribute of a typed block whose kind is
// `minutes` (bridgesMinutes).
func (m *compiledManifest) minutesAttribute(element Element) bool {
	typ, typed := m.types[element.Block]
	return element.Kind == AttributeElement && typed && typ.Attributes.Get(element.Name).Kind == BlockAttributeMinutes
}
