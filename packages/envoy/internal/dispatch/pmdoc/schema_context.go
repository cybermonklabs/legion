package pmdoc

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/reearth/ygo/crdt"
)

// SchemaContext binds stored parsing and admission facts to one immutable manifest.
// Its zero value is not a parser context; obtain one by compilation or capture.
// Capturing a context does not acquire a schema-install operation lifetime.
type SchemaContext struct{ manifest *compiledManifest }

// CurrentSchemaContext captures the installed manifest without following later installs.
func CurrentSchemaContext() SchemaContext { return SchemaContext{manifest: active.Load()} }

// Version returns the schema version of this captured parser context.
func (c SchemaContext) Version() int {
	if c.manifest == nil {
		return 0
	}
	return c.manifest.schema.Version
}

// CompileSchemaContext prepares the manifest Install would publish, without publishing it.
// The result owns its schema data independently of value.
func CompileSchemaContext(value BlockSchema) (SchemaContext, error) {
	if built := embedded.schema.Version; value.Version > built {
		value = asOfVersion(value, built)
	}
	value.Nodes, value.Marks = embeddedElements()
	encoded, err := json.Marshal(value)
	if err != nil {
		return SchemaContext{}, fmt.Errorf("encode block schema: %w", err)
	}
	compiled, err := compileManifest(encoded)
	if err != nil {
		return SchemaContext{}, fmt.Errorf("block schema: %w", err)
	}
	return SchemaContext{manifest: compiled}, nil
}

// Identity identifies normalized effective content, not a compilation allocation.
func (c SchemaContext) Identity() StoredTaskContext {
	if c.manifest == nil {
		return StoredTaskContext{}
	}
	return c.manifest.taskContext
}

// EqualEffective compares normalized effective bytes, independently of their hash.
func (c SchemaContext) EqualEffective(other SchemaContext) bool {
	if c.manifest == nil || other.manifest == nil {
		return false
	}
	return c.manifest == other.manifest || bytes.Equal(c.manifest.effective, other.manifest.effective)
}

func (c SchemaContext) publish() {
	c.manifest.install()
}

func effectiveSchema(value BlockSchema) ([]byte, error) {
	value.Types = slices.Clone(value.Types)
	for typeIndex := range value.Types {
		typ := &value.Types[typeIndex]
		typ.Attributes = slices.Clone(typ.Attributes)
		for attrIndex := range typ.Attributes {
			attr := &typ.Attributes[attrIndex]
			if attr.InMarkdown() {
				attr.Markdown = nil
			}
		}
	}
	return json.Marshal(value)
}

func (l *Layout) schemaContext() SchemaContext {
	if l == nil {
		return SchemaContext{}
	}
	return SchemaContext{manifest: l.manifest}
}

// SchemaContext identifies the parser that established this layout's facts.
func (l *Layout) SchemaContext() SchemaContext { return l.schemaContext() }

func (c SchemaContext) ValidateReadDocument(doc *Node) (ValidDocument, error) {
	if c.manifest == nil || doc == nil || doc.Type != "doc" {
		return ValidDocument{}, wantsDocument("ValidateReadDocument")
	}
	if err := c.manifest.validateNode(doc, 0); err != nil {
		return ValidDocument{}, c.manifest.unknownBeside(doc, err)
	}
	return ValidDocument{doc: doc, schema: c}, nil
}

func (c SchemaContext) ReadOwnedInView(view *crdt.ApplyView, fragment *crdt.YXmlFragment) (*Node, error) {
	children, err := c.manifest.readChildren(fragment, viewTextReader(view), 1, true)
	if err != nil {
		return nil, err
	}
	return &Node{Type: "doc", Children: children}, nil
}

func (c SchemaContext) ReadInView(view *crdt.ApplyView, fragment *crdt.YXmlFragment) (*Node, error) {
	children, err := c.manifest.readChildren(fragment, viewTextReader(view), 1, false)
	if err != nil {
		return nil, err
	}
	doc := &Node{Type: "doc", Children: children}
	valid, err := c.ValidateReadDocument(doc)
	return valid.Node(), err
}

func (c SchemaContext) ReadUnsharedInTransaction(txn *crdt.Transaction, fragment *crdt.YXmlFragment) (ValidDocument, error) {
	children, err := c.manifest.readChildrenInTransaction(txn, fragment, 1)
	if err != nil {
		return ValidDocument{}, err
	}
	return c.ValidateReadDocument(&Node{Type: "doc", Children: children})
}

func (c SchemaContext) ReadInTransaction(txn *crdt.Transaction, fragment *crdt.YXmlFragment) (*Node, error) {
	if txn == nil {
		return nil, fmt.Errorf("%w: ReadInTransaction requires transaction", ErrSchema)
	}
	children, err := c.manifest.readChildren(fragment, readTextInTransaction, 1, true)
	if err != nil {
		return nil, err
	}
	doc := &Node{Type: "doc", Children: children}
	valid, err := c.ValidateReadDocument(doc)
	return valid.Node(), err
}

func (c SchemaContext) RenderWithBlockOffsets(doc *Node) (string, []BlockOffset, error) {
	r, err := c.manifest.renderDocument(doc, maxSpanCells, true, false)
	if err != nil {
		return "", nil, err
	}
	return r.b.String(), r.blockOffsets, nil
}

func (c SchemaContext) DocumentSince(doc *Node) int { return c.manifest.documentSince(doc) }

func (c SchemaContext) Read(fragment *crdt.YXmlFragment) (*Node, error) {
	children, err := c.manifest.readChildren(fragment, readLiveText, 1, true)
	if err != nil {
		return nil, err
	}
	doc := &Node{Type: "doc", Children: children}
	valid, err := c.ValidateReadDocument(doc)
	return valid.Node(), err
}

// ReadForRendering is ReadForRendering under this captured context.
func (c SchemaContext) ReadForRendering(fragment *crdt.YXmlFragment) (*Node, error) {
	if c.manifest == nil {
		return nil, fmt.Errorf("%w: schema context is missing", ErrSchema)
	}
	return c.manifest.readDocument(fragment, readLiveText, false)
}

// ParseRendering reads stored rendering bytes under this captured context.
func (c SchemaContext) ParseRendering(markdown string) (*Node, error) {
	if c.manifest == nil {
		return nil, fmt.Errorf("%w: schema context is missing", ErrSchema)
	}
	observeParse()
	doc, err := c.manifest.parseMarkdown(blockReader, markdown, fromStart, dropLeadingMark, true, "", readBackBudget(), nil)
	if err != nil {
		return nil, err
	}
	ensureBlockIDs(doc, mintBlockID)
	return doc, nil
}

// ParseRenderingWithBlockIDs is ParseRenderingWithBlockIDs under this captured context.
func (c SchemaContext) ParseRenderingWithBlockIDs(markdown string, mint func() string) (*Node, error) {
	if c.manifest == nil {
		return nil, fmt.Errorf("%w: schema context is missing", ErrSchema)
	}
	return c.manifest.parseStampedAt(markdown, fromStart, dropLeadingMark, readBackBudget(), mint)
}

// Parse is Parse under this captured context.
func (c SchemaContext) Parse(markdown string) (*Node, error) {
	if c.manifest == nil {
		return nil, fmt.Errorf("%w: schema context is missing", ErrSchema)
	}
	observeParse()
	return c.manifest.parseStampedAt(markdown, fromStart, dropLeadingMark, NewWriteBudget(), mintBlockID)
}

// RetypeBlock retypes a whole document under this captured context.
func (c SchemaContext) RetypeBlock(doc *Node, blockID, typeName string, attributes map[string]any) (*Node, error) {
	if c.manifest == nil {
		return nil, fmt.Errorf("%w: schema context is missing", ErrSchema)
	}
	return c.manifest.retypeBlock(doc, blockID, typeName, attributes, c.manifest.validateWholeTransform)
}

// SetBlockAttributes is SetBlockAttributes under this captured context.
func (c SchemaContext) SetBlockAttributes(doc *Node, blockID string, attributes map[string]any) (*Node, error) {
	if c.manifest == nil {
		return nil, fmt.Errorf("%w: schema context is missing", ErrSchema)
	}
	return c.manifest.setBlockAttributes(doc, blockID, attributes, c.manifest.validateWholeTransform)
}

// SetBlockBody is SetBlockBody under this captured context.
func (c SchemaContext) SetBlockBody(doc *Node, blockID string, children []*Node, attributes map[string]any) (*Node, error) {
	if c.manifest == nil {
		return nil, fmt.Errorf("%w: schema context is missing", ErrSchema)
	}
	return c.manifest.setBlockBody(doc, blockID, children, attributes, c.manifest.validateWholeTransform)
}

// Update is Update with want validated and written under this captured context.
func (c SchemaContext) Update(txn *crdt.Transaction, frag *crdt.YXmlFragment, want *Node) error {
	return c.updateHolding(txn, frag, want, heldInFragment(frag))
}

// UpdateHolding is UpdateHolding with want validated and written under this captured context.
func (c SchemaContext) UpdateHolding(txn *crdt.Transaction, frag *crdt.YXmlFragment, want, held *Node) error {
	return c.updateHolding(txn, frag, want, func() *Node { return held })
}

func (c SchemaContext) updateHolding(txn *crdt.Transaction, frag *crdt.YXmlFragment, want *Node, held func() *Node) error {
	if c.manifest == nil {
		return fmt.Errorf("%w: schema context is missing", ErrSchema)
	}
	if err := updateShape(txn, frag, want); err != nil {
		return err
	}
	if err := c.manifest.validateNode(want, 0); err != nil {
		return err
	}
	return writeDocument(txn, frag, want, held, c.manifest)
}
