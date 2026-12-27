package pmdoc

import (
	"fmt"
	"slices"
)

// RereadBlockID preserves an identity synthesized by the original stored parse.
type RereadBlockID struct {
	Ordinal int
	Type    string
	ID      string
}

// CaptureSchemaRenderingPair captures two owners at one schema publication boundary.
func CaptureSchemaRenderingPair(first, second *SchemaRendering) (a, b SchemaRenderingFacts) {
	schemaLifecycle.Lock()
	defer schemaLifecycle.Unlock()
	if first != nil {
		a = *first.facts.Load()
	}
	if second != nil {
		b = *second.facts.Load()
	}
	return a, b
}

// ParseRenderingForReread captures synthesized identities without retaining the parsed tree.
func (c SchemaContext) ParseRenderingForReread(markdown string) (*Node, []RereadBlockID, error) {
	if c.manifest == nil {
		return nil, nil, fmt.Errorf("%w: schema context is missing", ErrSchema)
	}
	observeParse()
	doc, err := c.manifest.parseMarkdown(blockReader, markdown, fromStart, dropLeadingMark, true, "", readBackBudget(), nil)
	if err != nil {
		return nil, nil, err
	}
	var ids []RereadBlockID
	err = stampRereadIDs(doc, func(ordinal int, node *Node) (string, error) {
		id := mintBlockID()
		ids = append(ids, RereadBlockID{Ordinal: ordinal, Type: node.Type, ID: id})
		return id, nil
	})
	return doc, ids, err
}

// ReplayRendering restores the original stored parse's synthesized identities.
func (c SchemaContext) ReplayRendering(markdown string, ids []RereadBlockID) (*Node, error) {
	if c.manifest == nil {
		return nil, fmt.Errorf("%w: schema context is missing", ErrSchema)
	}
	observeParse()
	doc, err := c.manifest.parseMarkdown(blockReader, markdown, fromStart, dropLeadingMark, true, "", readBackBudget(), nil)
	if err != nil {
		return nil, err
	}
	at := 0
	err = stampRereadIDs(doc, func(ordinal int, node *Node) (string, error) {
		if at >= len(ids) || ids[at].Ordinal != ordinal || ids[at].Type != node.Type || ids[at].ID == "" {
			return "", fmt.Errorf("%w: reread identity does not match block %d of type %q", ErrSchema, ordinal, node.Type)
		}
		id := ids[at].ID
		at++
		return id, nil
	})
	if err != nil {
		return nil, err
	}
	if at != len(ids) {
		return nil, fmt.Errorf("%w: reread retained %d unused synthesized identities", ErrSchema, len(ids)-at)
	}
	return doc, nil
}

type rereadIdentityError struct{ err error }

func stampRereadIDs(doc *Node, mint func(int, *Node) (string, error)) (err error) {
	defer func() {
		if failure := recover(); failure != nil {
			if identity, ok := failure.(rereadIdentityError); ok {
				err = identity.err
			} else {
				panic(failure)
			}
		}
	}()
	seen := blockIDSet{}
	ordinal := 0
	Walk(doc, func(node *Node) bool {
		if err != nil || node.Type == "doc" || isInlineNodeType(node.Type) || node.Unfilled() {
			return err == nil
		}
		shallow := *node
		shallow.Children = nil
		ensureBlockIDsSeen(&shallow, seen, func() string {
			id, mintErr := mint(ordinal, node)
			if mintErr != nil {
				panic(rereadIdentityError{err: mintErr})
			}
			return id
		})
		if err == nil {
			node.Attrs = shallow.Attrs
		}
		ordinal++
		return err == nil
	})
	return err
}

// AdmitDeclared applies stored-version declaration precedence under this context.
func (c SchemaContext) AdmitDeclared(declared int) error {
	if c.manifest == nil {
		return fmt.Errorf("%w: schema context is missing", ErrSchema)
	}
	if reads := c.manifest.schema.Version; declared > reads {
		return fmt.Errorf("%w: %w: the version declares schema version %d, and this build reads schema version %d and below", ErrSchema, ErrUnknownElement, declared, reads)
	}
	return nil
}

// Render renders a document under this captured context.
func (c SchemaContext) Render(doc *Node) (string, error) {
	r, err := c.manifest.renderDocument(doc, maxSpanCells, true, false)
	if err != nil {
		return "", err
	}
	return r.b.String(), nil
}

// TypeWaitsOnPerson reports this context's ask classification.
func (c SchemaContext) TypeWaitsOnPerson(name string) bool { return c.manifest.waitingTypes[name] }

// IsTypedBlock reports whether this context declares the block type.
func (c SchemaContext) IsTypedBlock(name string) bool {
	_, held := c.manifest.typedBlock(name)
	return held
}

// TypedContent splits trailing admitted children under this captured context.
func (c SchemaContext) TypedContent(node *Node) (content, admitted []*Node) {
	return c.manifest.splitAdmitted(node.Type, node.Children)
}

// ServerAttributesInMarkdown returns this context's server-owned Markdown attributes.
func (c SchemaContext) ServerAttributesInMarkdown(name string) []string {
	return c.manifest.markdownServerAttributes[name]
}

// WithoutCarryAskAttributes applies the established attribute transform under this context.
func (c SchemaContext) WithoutCarryAskAttributes(tree *Node) (*Node, bool) {
	return c.manifest.withoutCarryAskAttributes(tree)
}

// WithoutCarryReadings applies the established trailing-reading transform under this context.
func (c SchemaContext) WithoutCarryReadings(tree *Node, answered map[string]bool) (*Node, bool) {
	return c.manifest.withoutCarryReadings(tree, answered)
}

// CarryTypedIDs classifies retained offsets under this context without reading blocks.
func (c SchemaContext) CarryTypedIDs(offsets []BlockOffset) map[string]struct{} {
	ids := make(map[string]struct{})
	for _, offset := range offsets {
		if c.IsTypedBlock(offset.Type) {
			ids[offset.ID] = struct{}{}
		}
	}
	return ids
}

func (c SchemaContext) refreshCarryLayout(layout *Layout, markdown string, readOriginal func(int) (*Node, error)) (*Layout, error) {
	units, held := layout.carryUnits()
	if !held {
		return layout, nil
	}
	nextUnits := slices.Clone(units)
	for index, held := range units {
		if !held.unit.simple && len(held.unit.nodes) == 0 && held.unit.extra().record == nil {
			continue
		}
		if readOriginal == nil {
			return nil, fmt.Errorf("%w: carry schema refresh requires its original source", ErrSchema)
		}
		original, err := readOriginal(int(held.block))
		if err != nil {
			return nil, err
		}
		unit, err := c.refreshCarryUnit(held.unit, original, markdown[layout.start(int(held.block)):layout.ends[held.block]])
		if err != nil {
			return nil, err
		}
		nextUnits[index].unit = unit
	}
	return layoutWithCarryUnits(layout, nextUnits), nil
}

func layoutWithCarryUnits(layout *Layout, units []blockCarryUnit) *Layout {
	next := *layout
	next.census = &units
	if measured := layout.measuredRecords(); measured != nil {
		records := *measured
		records.carryUnits = units
		next.records = heldRecords(&records)
	} else if layout.records != nil {
		next.records = &layoutRecords{}
		next.records.witness.Store(layout.records.witness.Load())
	}
	return &next
}

func (c SchemaContext) refreshCarryUnit(unit *carryUnit, original *Node, own string) (*carryUnit, error) {
	if original == nil || original.Unfilled() {
		return nil, fmt.Errorf("%w: carry refresh has no original block", ErrSchema)
	}
	next := *unit
	written := asWritten(original)
	if unit.simple {
		return c.refreshCompactCarry(unit, written, original, own), nil
	}
	next.nodes = c.manifest.carryNodes(written, original, -1, nil)
	if record := unit.extra().record; record != nil {
		fact := 0
		refreshed, err := c.refreshCarryRecord(record, written, &fact)
		if err != nil {
			return nil, err
		}
		more := *unit.extra()
		more.record = refreshed
		next.more = &more
	}
	return &next, nil
}

func (c SchemaContext) refreshCarryRecord(record *carryRecord, original *Node, fact *int) (*carryRecord, error) {
	if original == nil || record.typ != original.Type || record.children != nil && len(record.children) != len(original.Children) {
		return nil, fmt.Errorf("%w: carry record does not match its original block", ErrSchema)
	}
	next := *record
	next.fact = -1
	if c.manifest.carryFact(original.Type) {
		next.fact = *fact
		*fact++
	}
	typ, typed := c.manifest.typedBlock(original.Type)
	next.typed, next.paragraphFirst = typed, c.manifest.opensWithAParagraph(original.Type)
	if typed {
		next.attrs[0], _, next.attrErr[0] = c.manifest.renderTypedAttributes(original, typ)
		for slot := 1; slot < len(next.attrs); slot++ {
			next.attrs[slot], next.attrErr[slot] = next.attrs[0], next.attrErr[0]
		}
		switch {
		case c.TypeWaitsOnPerson(original.Type):
			attributes, both := carrySlot(actionAttributes), carrySlot(actionReadings|actionAttributes)
			next.attrs[attributes], next.attrErr[attributes] = c.manifest.neutralTypedAttrs(original, typ, 0)
			next.attrs[both], next.attrErr[both] = next.attrs[attributes], next.attrErr[attributes]
		case original.Type == "check":
			held := CheckMarksOf(original)
			for gained := CheckSubjectMark; gained <= CheckSubjectMark|CheckProgramMark; gained++ {
				if gained&^held == 0 {
					slot := carrySlot(uint8(gained) << actionMarkShift)
					next.attrs[slot], next.attrErr[slot] = c.manifest.neutralTypedAttrs(original, typ, gained)
				}
			}
		}
	}
	changed := typed || next.fact != record.fact || next.typed != record.typed || next.paragraphFirst != record.paragraphFirst
	var children []*carryRecord
	for index, child := range record.children {
		refreshed, err := c.refreshCarryRecord(child, original.Children[index], fact)
		if err != nil {
			return nil, err
		}
		if refreshed != child {
			if children == nil {
				children = slices.Clone(record.children)
			}
			children[index] = refreshed
			changed = true
		}
	}
	if !changed {
		return record, nil
	}
	if children != nil {
		next.children = children
	}
	return &next, nil
}

func (c SchemaContext) refreshSplicedCarryLayout(next, prior *Layout, markdown string, runs []BlockRun, changed map[int]*Node) (*Layout, error) {
	before, held := prior.carryUnits()
	if !held {
		return nil, fmt.Errorf("%w: prepared carry source has no records", ErrSchema)
	}
	current, held := next.carryUnits()
	if !held {
		return nil, fmt.Errorf("%w: spliced carry has no records", ErrSchema)
	}
	var units []blockCarryUnit
	oldAt, newAt, oldIndex, index := 0, 0, 0, 0
	for _, run := range runs {
		for range run.Blocks {
			if run.Edit == BlockDeleted {
				oldIndex++
				continue
			}
			if original := changed[index]; original != nil {
				for newAt < len(current) && int(current[newAt].block) < index {
					newAt++
				}
				if newAt < len(current) && int(current[newAt].block) == index {
					unit, err := c.refreshCarryUnit(current[newAt].unit, original, markdown[next.start(index):next.ends[index]])
					if err != nil {
						return nil, err
					}
					units = append(units, blockCarryUnit{block: int32(index), unit: unit})
				}
			} else if run.Edit == BlockKept {
				for oldAt < len(before) && int(before[oldAt].block) < oldIndex {
					oldAt++
				}
				if oldAt < len(before) && int(before[oldAt].block) == oldIndex {
					units = append(units, blockCarryUnit{block: int32(index), unit: before[oldAt].unit})
				}
			} else {
				return nil, fmt.Errorf("%w: changed carry holder %d has no original source", ErrStandIn, index)
			}
			if run.Edit != BlockInserted {
				oldIndex++
			}
			index++
		}
	}
	if index != len(next.ends) || oldIndex != len(prior.ends) {
		return nil, fmt.Errorf("%w: candidate carry splice holder count differs", ErrSchema)
	}
	return layoutWithCarryUnits(next, units), nil
}

// CarryClosingAsks returns asks with trailing admitted children in these captured records.
func (l *Layout) CarryClosingAsks() map[string]bool {
	units, _ := l.carryUnits()
	var closing map[string]bool
	for _, block := range units {
		for _, node := range block.unit.nodes {
			if node.isAsk() && node.closesWithReadings {
				if closing == nil {
					closing = make(map[string]bool)
				}
				closing[node.id] = true
			}
		}
	}
	return closing
}

// ServerAttributes returns the captured type's server-owned attributes.
func (c SchemaContext) ServerAttributes(name string) []string {
	return c.manifest.serverAttributes[name]
}
