package pmdoc

import (
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"maps"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/contracts"
)

func elementVersions(since, creatableSince int) BlockElementVersions {
	return BlockElementVersions{Since: since, CreatableSince: creatableSince}
}

type ElementKind string

const (
	NodeElement          ElementKind = "node"
	NodeAttributeElement ElementKind = "node attribute"
	MarkElement          ElementKind = "mark"
	TypedBlockElement    ElementKind = "typed block"
	AttributeElement     ElementKind = "attribute"
	ChoiceElement        ElementKind = "value"
)

// Element names one element of the manifest. Name is its own name. Block is the typed block of an
// attribute or of a choice, or the node of a node attribute, and Attribute is the enum attribute
// of a choice.
type Element struct {
	Kind      ElementKind
	Block     string
	Attribute string
	Name      string
}

// String names e as a refusal names it: `typed block "ask"`, `attribute "urgency" of typed block
// "ask"`, `value "low" of attribute "urgency" of typed block "ask"`, `node attribute "image.link"`.
func (e Element) String() string {
	switch e.Kind {
	case AttributeElement:
		return fmt.Sprintf("%s %q of typed block %q", e.Kind, e.Name, e.Block)
	case ChoiceElement:
		return fmt.Sprintf("%s %q of attribute %q of typed block %q", e.Kind, e.Name, e.Attribute, e.Block)
	case NodeAttributeElement:
		return fmt.Sprintf("%s %q", e.Kind, e.Block+"."+e.Name)
	default:
		return fmt.Sprintf("%s %q", e.Kind, e.Name)
	}
}

func (e Element) unknownName() string {
	if e.Kind == ChoiceElement {
		return e.Block + " " + e.Attribute + " " + string(ChoiceElement)
	}
	return e.Name
}

type compiledManifest struct {
	schema                   BlockSchema
	types                    map[string]BlockTypeSchema
	waitingTypes             map[string]bool
	waitingOrder             []string
	nodes                    map[string]bool
	marks                    map[string]bool
	versions                 map[Element]BlockElementVersions
	uncreatable              map[Element]bool
	creatable                int
	nodeAttributes           map[string][]string
	linkKinds                []string
	pointerAttributes        map[string][]string
	serverAttributes         map[string][]string
	markdownServerAttributes map[string][]string
	admitted                 map[string]map[string]bool
	placed                   map[string]bool
	maxSince                 int
	// json is the manifest as GET /api/v2/block-schema serves it (SchemaJSON), held as compiled
	// so a reader takes the whole manifest in one load rather than encoding it again per request.
	json   []byte
	serial uint64
	digest string
}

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

func (m *compiledManifest) writesDefault(block string, attr BlockAttribute) bool {
	return attr.Default != nil && !attr.Server && !m.uncreatable[Element{Kind: AttributeElement, Block: block, Name: attr.Name}]
}

// Install makes value, read from the node store, the installed manifest. The store holds the
// typed blocks alone: the nodes and marks of the Proof schema are this build's own, the ones its
// parser and renderer know, so value is installed with the embedded manifest's. A value whose
// version is above the embedded one is a store a newer build migrated: it is installed at this
// build's own version, with the elements whose since is at or below that version and nothing
// else (asOfVersion), and the process keeps serving, as every build does while two builds serve
// one database: a document holding an element it does not know answers DOC_NEWER_CONTENT, and a
// write never adds an element it may not create. A value whose version is below the embedded one
// is installed at its own version, as its typed blocks are: the nodes keep each attribute this
// build gives versions to whose since is at or below that version and no other
// (embeddedElements), since a manifest declaring an element read after its own version is one
// compileManifest refuses. A value compileManifest refuses installs nothing, and the process
// keeps the manifest it has. A value with the installed manifest's content (Schema.Digest) installs
// nothing either, so what the process keeps under that manifest (ServedSchema) stays current.
//
// A build holds back by its own manifest what it may not create yet (AsServed), so a migration that
// stages an element raises the store's version alone: the rule and its reason stand in
// docs/site/src/content/docs/dispatch/server/processes.md, "Stored documents: the block schema".
func Install(value BlockSchema) error {
	value = AsServed(value)
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("encode block schema: %w", err)
	}
	compiled, err := compileManifest(encoded)
	if err != nil {
		return fmt.Errorf("block schema: %w", err)
	}
	if active.Load().digest == compiled.digest {
		return nil
	}
	compiled.install()
	return nil
}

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
	}
	value.Types = types
	if slices.ContainsFunc(value.Nodes, func(node BlockSchemaNode) bool { return len(node.AttributeVersions) > 0 }) {
		value.Nodes = slices.Clone(value.Nodes)
		for index := range value.Nodes {
			node := &value.Nodes[index]
			if len(node.AttributeVersions) == 0 {
				continue
			}
			node.AttributeVersions = maps.Clone(node.AttributeVersions)
			maps.DeleteFunc(node.AttributeVersions, func(_ string, versions BlockElementVersions) bool { return !reads(versions.Since) })
		}
	}
	value.Version = version
	return value
}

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
// them, each node without the attributes read only after version: compileManifest writes 1 for
// every version an element leaves out, which the served manifest leaves out as the file does.
func embeddedElements(version int) (nodes []BlockSchemaNode, marks []BlockSchemaElement) {
	var declared BlockSchema
	if err := json.Unmarshal(embedded.json, &declared); err != nil {
		panic(fmt.Sprintf("pmdoc: decode embedded block schema: %v", err))
	}
	for index := range declared.Nodes {
		node := &declared.Nodes[index]
		maps.DeleteFunc(node.AttributeVersions, func(_ string, versions BlockElementVersions) bool {
			return max(versions.Since, 1) > version
		})
		if len(node.AttributeVersions) == 0 {
			node.AttributeVersions = nil
		}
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

func waitingOpenerMark(typeName string) string { return ":" + typeName + "{" }

// HoldsWaitingOpener reports whether markdown might hold the opening line of a block of a type
// that waits on a person (WaitingTypes). A match elsewhere, such as in a code block or a sentence,
// counts too: a caller that must know reads the markdown through the parser.
func HoldsWaitingOpener(markdown string) bool {
	return slices.ContainsFunc(WaitingTypes(), func(name string) bool {
		return strings.Contains(markdown, waitingOpenerMark(name))
	})
}

// WaitingOpeners is how the opening line of a block that holds id, of each type that waits on a
// person (WaitingTypes, in manifest order), starts from the fence's last colon: the type's mark
// (waitingOpenerMark), the id as the markdown writes it (TypedBlockIDAttribute), then a space
// before another attribute or the closing brace. The last character keeps a longer id from
// matching. As in HoldsWaitingOpener, a match outside an opening line counts too.
func WaitingOpeners(id string) []string {
	written := TypedBlockIDAttribute(id)
	waiting := WaitingTypes()
	openers := make([]string, 0, 2*len(waiting))
	for _, typeName := range waiting {
		opener := waitingOpenerMark(typeName) + written
		openers = append(openers, opener+" ", opener+"}")
	}
	return openers
}

const readingType = "reading"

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
	canonical, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("encode effective schema: %w", err)
	}
	compiled := &compiledManifest{
		schema:                   value,
		types:                    make(map[string]BlockTypeSchema, len(value.Types)),
		waitingTypes:             make(map[string]bool),
		nodes:                    make(map[string]bool, len(value.Nodes)),
		nodeAttributes:           map[string][]string{},
		marks:                    make(map[string]bool, len(value.Marks)),
		versions:                 make(map[Element]BlockElementVersions),
		uncreatable:              make(map[Element]bool),
		pointerAttributes:        map[string][]string{},
		serverAttributes:         map[string][]string{},
		markdownServerAttributes: map[string][]string{},
		admitted:                 map[string]map[string]bool{},
		placed:                   map[string]bool{},
		json:                     raw,
		serial:                   manifestSerials.Add(1),
		digest:                   contentDigest(canonical),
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
		} else if countsAsCreatable(element) {
			compiled.creatable = max(compiled.creatable, versions.Since)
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
		attributes := slices.Sorted(maps.Keys(node.AttributeVersions))
		for _, attribute := range attributes {
			if attribute == "" {
				return nil, fmt.Errorf("invalid: node %q gives versions to an attribute with no name", node.Name)
			}
			if err := declare(Element{Kind: NodeAttributeElement, Block: node.Name, Name: attribute}, node.AttributeVersions[attribute]); err != nil {
				return nil, err
			}
		}
		if len(attributes) > 0 {
			compiled.nodeAttributes[node.Name] = attributes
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
	if _, declared := compiled.types[readingType]; declared {
		for _, name := range compiled.waitingOrder {
			if !compiled.admitted[name][readingType] {
				return nil, fmt.Errorf("invalid: waiting type %q must be a parent of %q, since a reading stands in a block that waits on a person", name, readingType)
			}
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
		node := &value.Nodes[index]
		one(&node.Since, &node.CreatableSince)
		for attribute, versions := range node.AttributeVersions {
			one(&versions.Since, &versions.CreatableSince)
			node.AttributeVersions[attribute] = versions
		}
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

// SchemaVersion returns V, the installed manifest's schema version: the version a client presents
// during document admission. This build reads every element whose since is V or less, and
// creates every element whose creatable_since is V or less.
func SchemaVersion() int {
	return active.Load().schema.Version
}

// AdmitDeclared admits a stored document version by the schema version it declares, before any
// parse of its text: nil for a declaration of 0, which a version written before the record makes
// and which leaves the version to its parse, and for one this build reads, at most SchemaVersion.
// A declaration above it is a version a newer build wrote while two builds serve one database, and
// its error is a schema refusal of an element this build does not know (ErrSchema and
// ErrUnknownElement), naming both versions, so a reader answers it as it answers such an element.
// Only once it has refused does it parse text, the version's, to name that element first, as a
// parse refuses it (UnknownElements); a parse that finds no such element leaves the versions alone.
func AdmitDeclared(declared int, text string) error {
	reads := SchemaVersion()
	if declared <= reads {
		return nil
	}
	if _, err := ParseRendering(text); errors.Is(err, ErrUnknownElement) {
		return fmt.Errorf("%w; the version declares schema version %d, and this build reads schema version %d and below", err, declared, reads)
	}
	return fmt.Errorf("%w: %w: the version declares schema version %d, and this build reads schema version %d and below",
		ErrSchema, ErrUnknownElement, declared, reads)
}

// SchemaCreatable returns R, the highest since among the elements this build may create, but for
// the link around a picture and its title (contracts.UncountedImageAttributes): a build whose
// SchemaVersion is R or more reads everything else that this build writes, and one that does not
// know those two reads the picture without them.
func SchemaCreatable() int {
	return active.Load().creatable
}

func countsAsCreatable(element Element) bool {
	return element.Kind != NodeAttributeElement || element.Block != "image" || !slices.Contains(contracts.UncountedImageAttributes, element.Name)
}

func creatable(element Element) bool {
	return !active.Load().uncreatable[element]
}

func createsElement(element Element) bool {
	return creatable(element) || createsStaged()
}

func bridgesMinutes(element Element) bool {
	return active.Load().minutesAttribute(element) && !createsElement(element)
}

// DocumentSince returns the schema version a stored version of doc declares (AdmitDeclared): the
// highest since among the declared elements a build must read to read doc's text. A node attribute
// counts for nothing, since a build that does not declare one reads the node without it. An
// element this build's manifest does not declare counts for nothing either, and a nil doc is 0. An
// attribute that a typed block lacks and the writer gives its default counts, since the text names it.
func DocumentSince(doc *Node) int {
	held := elementsSince(doc, func(element Element) bool { return element.Kind != NodeAttributeElement })
	return max(held, active.Load().writtenDefaultsSince(doc))
}

func (m *compiledManifest) writtenDefaultsSince(doc *Node) int {
	highest := 0
	Walk(doc, func(node *Node) bool {
		typ := m.types[node.Type]
		for _, declared := range typ.Attributes {
			if _, held := node.Attrs.Block[declared.Name]; held || !m.writesDefault(typ.Name, declared) {
				continue
			}
			eachAttributeElement(typ, declared.Name, declared.Default, func(element Element) bool {
				highest = max(highest, m.versions[element].Since)
				return true
			})
		}
		return true
	})
	return highest
}

// LiveDocumentSince returns D, the highest since among the declared elements doc holds, each
// versioned attribute a node holds a value for among them: a client whose schema version is D or
// more can represent all of doc in its copy of the live document. An attribute that a typed block
// lacks counts for nothing here, since the live document does not hold its default.
func LiveDocumentSince(doc *Node) int {
	return elementsSince(doc, func(Element) bool { return true })
}

// elementsSince is the highest since among the declared elements of doc that counts. The walk
// stops at the first element whose since is the manifest's highest (maxSince), since no later one
// can raise it.
func elementsSince(doc *Node, counts func(Element) bool) int {
	if doc == nil {
		return 0
	}
	manifest := active.Load()
	highest := 0
	manifest.eachElement([]*Node{doc}, func(element Element) bool {
		if versions, declared := manifest.versions[element]; declared && counts(element) {
			highest = max(highest, versions.Since)
		}
		return highest < manifest.maxSince
	})
	return highest
}

// eachElement calls yield with each element of m that nodes hold, in document order, until yield
// returns false: each node, mark and typed block, each attribute a typed block holds a value for,
// each versioned attribute a node holds a value for, and each enum attribute's value. It reports
// whether yield never returned false.
func (m *compiledManifest) eachElement(nodes []*Node, yield func(Element) bool) bool {
	for _, node := range nodes {
		if node != nil && (!m.ownElements(node, yield) || !m.eachElement(node.Children, yield)) {
			return false
		}
	}
	return true
}

func (m *compiledManifest) ownElements(node *Node, yield func(Element) bool) bool {
	if typ, typed := m.types[node.Type]; typed {
		if !yield(Element{Kind: TypedBlockElement, Name: node.Type}) {
			return false
		}
		for _, name := range slices.Sorted(maps.Keys(node.Attrs.Block)) {
			if !eachAttributeElement(typ, name, node.Attrs.Block[name], yield) {
				return false
			}
		}
	} else {
		if !yield(Element{Kind: NodeElement, Name: node.Type}) {
			return false
		}
		for _, name := range m.nodeAttributes[node.Type] {
			if holdsNodeAttribute(node, name) && !yield(Element{Kind: NodeAttributeElement, Block: node.Type, Name: name}) {
				return false
			}
		}
	}
	for _, mark := range node.Marks {
		if !yield(Element{Kind: MarkElement, Name: mark.Type}) {
			return false
		}
	}
	return true
}

func eachAttributeElement(typ BlockTypeSchema, name string, value any, yield func(Element) bool) bool {
	if value == nil {
		return true
	}
	if !yield(Element{Kind: AttributeElement, Block: typ.Name, Name: name}) {
		return false
	}
	choice, ok := value.(string)
	return !ok || typ.Attributes.Get(name).Kind != BlockAttributeEnum ||
		yield(Element{Kind: ChoiceElement, Block: typ.Name, Attribute: name, Name: choice})
}

func holdsNodeAttribute(node *Node, name string) bool {
	if image, ok := node.Attrs.Core.(ImageAttrs); ok {
		switch {
		case name == "link" && image.Link.Or("") != "", name == "linkTitle" && image.LinkTitle.Or("") != "":
			return true
		}
	}
	value, carried := node.Attrs.carried[name]
	return carried && value != nil && value != ""
}

func unknownBeside(doc *Node, err error) error {
	if errors.Is(err, ErrUnknownElement) {
		return err
	}
	manifest := active.Load()
	var unknown Element
	if manifest.eachElement([]*Node{doc}, func(element Element) bool {
		_, declared := manifest.versions[element]
		unknown = element
		return declared
	}) {
		return err
	}
	return unknownElement(fmt.Errorf("%w: %s, in a tree also refused as %v", ErrSchema, unknown, err), unknown.unknownName())
}

func refuseUncreatable(nodes []*Node, held func() *Node) error {
	return refuseUncreatableIn(eachNode(nodes), nodes, held)
}

func refuseUncreatableChange(out, held *Node, unnamed bool) error {
	var made []*Node
	otherMinutes := unnamed
	eachChange(held.Children, out.Children, func(was, now *Node) {
		otherMinutes = otherMinutes || minutesKey(was) != minutesKey(now)
		if now != nil {
			made = append(made, now)
		}
	})
	each := func(visit func(*Node)) {
		for _, node := range made {
			visit(node)
		}
	}
	if otherMinutes {
		each = eachNode(out.Children)
	}
	return refuseUncreatableIn(each, out.Children, func() *Node { return held })
}

func refuseUncreatableFragment(nodes []*Node, held func() *Node) error {
	return refuseUncreatableIn(eachNode(nodes), nil, held)
}

// RefuseUncreatable is what a write that puts written into held's document is refused for
// (refuseUncreatableFragment).
func RefuseUncreatable(written, held *Node) error {
	return refuseUncreatableFragment([]*Node{written}, func() *Node { return held })
}

func eachNode(nodes []*Node) func(visit func(*Node)) {
	return func(visit func(*Node)) {
		for _, node := range nodes {
			visitAll(node, visit)
		}
	}
}

func refuseUncreatableIn(made func(visit func(*Node)), written []*Node, held func() *Node) error {
	if err := refuseSetMinutes(made, written, held); err != nil {
		return err
	}
	manifest := active.Load()
	if len(manifest.uncreatable) == 0 || createsStaged() {
		return nil
	}
	var uncreatable []Element
	seen := make(map[Element]bool)
	made(func(node *Node) {
		manifest.ownElements(node, func(element Element) bool {
			// A `minutes` attribute this build cannot create is one it bridges (bridgesMinutes), read
			// off the snapshot loaded above.
			if manifest.uncreatable[element] && !seen[element] && !manifest.minutesAttribute(element) {
				seen[element] = true
				uncreatable = append(uncreatable, element)
			}
			return true
		})
	})
	if len(uncreatable) == 0 {
		return nil
	}
	present := make(map[Element]bool, len(uncreatable))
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
	for _, element := range uncreatable {
		if !present[element] {
			return uncreatableRefusal(element, manifest.versions[element].CreatableSince)
		}
	}
	return nil
}

func uncreatableRefusal(element Element, creatable int) error {
	return fmt.Errorf("%w: this Dispatch build reads %s but cannot write it yet. Remove it from your markdown, or write it again once Dispatch serves block schema version %d, the version that creates it", ErrSchema, element, creatable)
}

func (m *compiledManifest) minutesAttribute(element Element) bool {
	typ, typed := m.types[element.Block]
	return element.Kind == AttributeElement && typed && typ.Attributes.Get(element.Name).Kind == BlockAttributeMinutes
}
