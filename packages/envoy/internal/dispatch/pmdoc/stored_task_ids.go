package pmdoc

import (
	"fmt"
	"iter"
	"slices"
	"strings"

	"github.com/yuin/goldmark/ast"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// StoredTaskContext identifies normalized effective schema content, independent
// of the allocation or declared integer of an installed manifest.
type StoredTaskContext [32]byte

// CurrentStoredTaskContext identifies the installed effective schema. The
// schema-install coordinator owns ordering extraction and publication with it.
func CurrentStoredTaskContext() StoredTaskContext { return CurrentSchemaContext().Identity() }

type blockTaskIDs struct {
	block   int32
	ids     []string
	refused bool
}

type storedWholeTaskOutcome struct {
	ids     []string
	refusal error
	stages  *storedTaskStages
}

type storedTaskInventory struct {
	blocks   []blockTaskIDs
	whole    *storedWholeTaskOutcome
	schema   StoredTaskContext
	manifest *compiledManifest
	spelling bool
	exact    bool
}

// StoredTaskIDs belongs to one final stored rendering. Its zero value is missing,
// not an admitted rendering with no tasks.
type StoredTaskIDs struct{ inventory *storedTaskInventory }

// Context identifies the effective schema used to establish the retained facts.
func (s StoredTaskIDs) Context() StoredTaskContext {
	if s.inventory == nil {
		return StoredTaskContext{}
	}
	return s.inventory.schema
}

// IDs resolves the literal plan_task gate and stored-reader refusal before
// yielding nonempty saved IDs. Duplicate occurrences are preserved.
func (s StoredTaskIDs) IDs() (iter.Seq[string], error) {
	return s.IDsForContext(CurrentSchemaContext())
}

// IDsForContext resolves facts for a captured context. Its caller owns the
// installation lifetime through consumption of the returned iterator.
func (s StoredTaskIDs) IDsForContext(context SchemaContext) (iter.Seq[string], error) {
	if context.manifest == nil {
		return nil, fmt.Errorf("%w: schema context is missing", ErrSchema)
	}
	r := s.inventory
	if r == nil {
		return nil, fmt.Errorf("%w: stored task inventory is missing", ErrSchema)
	}
	if r.spelling {
		if r.schema != context.Identity() {
			return nil, fmt.Errorf("%w: stored task inventory requires its schema-install refresh", ErrSchema)
		}
		if !r.exact {
			return nil, fmt.Errorf("%w: stored task inventory has no document admission", ErrSchema)
		}
		if r.whole != nil && r.whole.refusal != nil {
			return nil, r.whole.refusal
		}
	}
	return func(yield func(string) bool) {
		if !r.spelling {
			return
		}
		if r.whole != nil {
			for _, id := range r.whole.ids {
				if !yield(id) {
					return
				}
			}
			return
		}
		for _, block := range r.blocks {
			for _, id := range block.ids {
				if !yield(id) {
					return
				}
			}
		}
	}, nil
}

// StoredTaskIDsFromText initializes an exact whole-text source. Rendering owners
// use their layout's result instead; this entrypoint is for genuine text inputs.
func StoredTaskIDsFromText(markdown string) StoredTaskIDs {
	return CurrentSchemaContext().StoredTaskIDsFromText(markdown)
}

// StoredTaskIDsFromText establishes the exact stored outcome under this context.
func (c SchemaContext) StoredTaskIDsFromText(markdown string) StoredTaskIDs {
	if c.manifest == nil {
		return StoredTaskIDs{}
	}
	r := &storedTaskInventory{
		spelling: strings.Contains(markdown, "plan_task"),
		exact:    true,
		schema:   c.Identity(),
		manifest: c.manifest,
	}
	if !r.spelling {
		return StoredTaskIDs{r}
	}
	blocks, err := c.VersionSource(markdown)
	whole := &storedWholeTaskOutcome{refusal: err}
	for _, block := range blocks {
		if block.Type == "plan_task" && block.SavedID != "" {
			whole.ids = append(whole.ids, strings.Clone(block.SavedID))
		}
	}
	r.whole = whole
	return StoredTaskIDs{r}
}

// StoredTaskIDs returns the inventory established with l's rendering. It never
// reads Markdown, initializes missing metadata or consults a live document.
func (l *Layout) StoredTaskIDs() StoredTaskIDs {
	if l == nil {
		return StoredTaskIDs{}
	}
	return StoredTaskIDs{l.tasks}
}

// WithSameBytesStoredTaskIDs carries an established result when the caller has
// proved both renderings' bytes equal. Missing or unjudged sources stay so.
func (l *Layout) WithSameBytesStoredTaskIDs(from *Layout) *Layout {
	if l == nil || l.tasks == nil || from == nil || from.tasks == nil || !from.tasks.exact {
		return l
	}
	next, tasks := *l, *l.tasks
	tasks.exact, tasks.whole, tasks.schema = true, from.tasks.whole, from.tasks.schema
	tasks.manifest = from.tasks.manifest
	next.tasks = &tasks
	return &next
}

// WithAdmittedStoredTaskIDs records the successful complete block-mode premise
// of StoredVerdictFromBlocks. AgentSplice success alone is not that premise.
func (l *Layout) WithAdmittedStoredTaskIDs() *Layout {
	if l == nil || l.tasks == nil || l.tasks.exact {
		return l
	}
	next, tasks := *l, *l.tasks
	tasks.exact, tasks.whole = true, nil
	for _, block := range tasks.blocks {
		if block.refused {
			tasks.exact = false
		}
	}
	next.tasks = &tasks
	return &next
}

// WithAttributeStrippedStoredTaskIDs resolves a successful attribute-only strip.
// changed lists its top-level holders in ascending order; children, labels,
// fences, line counts and holder order must be unchanged.
func (l *Layout) WithAttributeStrippedStoredTaskIDs(from *Layout, markdown string, changed []int) *Layout {
	if l == nil || l.tasks == nil || from == nil || from.tasks == nil {
		return l
	}
	if !from.tasks.exact {
		return l
	}
	if from.tasks.whole != nil && from.tasks.whole.refusal != nil {
		prior := from.tasks.whole.stages
		if prior == nil || l.tasks.manifest != from.tasks.manifest {
			return l
		}
		context := SchemaContext{manifest: from.tasks.manifest}
		stages := prior.stripped(l, markdown, context, changed)
		next, tasks := *l, *l.tasks
		tasks.exact = true
		tasks.whole = nil
		if refusal := stages.refusal(); refusal != nil {
			tasks.whole = &storedWholeTaskOutcome{refusal: refusal, stages: stages}
		} else {
			for _, block := range tasks.blocks {
				if block.refused {
					tasks.exact = false
				}
			}
		}
		next.tasks = &tasks
		return &next
	}
	return l.WithAdmittedStoredTaskIDs()
}

// WithWholeStoredTaskIDs records the exact stored outcome at an already selected
// whole-document judgment. It does not select a whole path.
func (l *Layout) WithWholeStoredTaskIDs(markdown string) *Layout {
	if l == nil || l.tasks != nil && l.tasks.exact {
		return l
	}
	next := *l
	context := CurrentSchemaContext()
	if l.tasks != nil {
		context = SchemaContext{manifest: l.tasks.manifest}
	}
	context.recordTaskIDs(&next, markdown)
	return &next
}

// RefreshStoredTaskIDs returns a new layout with facts re-established from its
// exact rendering at a schema-install lifecycle boundary, never on an edit.
func (l *Layout) RefreshStoredTaskIDs(markdown string) (*Layout, error) {
	return CurrentSchemaContext().RefreshStoredTaskIDs(l, markdown)
}

// RefreshStoredTaskIDs prepares task identities and byte-parse acceptance only.
// It preserves original-written comparisons and element provenance; owners that
// use sparse stored verdicts must use RefreshLayoutForSchema with their written
// block reader. The owner fences the result by exact rendering identity.
func (c SchemaContext) RefreshStoredTaskIDs(l *Layout, markdown string) (*Layout, error) {
	if c.manifest == nil {
		return nil, fmt.Errorf("%w: schema context is missing", ErrSchema)
	}
	if l == nil {
		return nil, nil
	}
	next := *l
	if len(l.ends) == 1 && l.ends[0] == 0 && markdown == "" {
		next.tasks = &storedTaskInventory{exact: true, schema: c.Identity(), manifest: c.manifest}
		return &next, nil
	}
	if len(l.ends) == 0 || len(markdown) != int(l.ends[len(l.ends)-1])+len("\n") {
		return nil, fmt.Errorf("%w: stored task refresh length does not match layout", ErrSchema)
	}
	c.recordTaskIDs(&next, markdown)
	c.refreshStoredAdmission(&next, markdown)
	return &next, nil
}

func (l *Layout) recordTaskIDs(markdown string) {
	CurrentSchemaContext().recordTaskIDs(l, markdown)
}

func (c SchemaContext) recordTaskIDs(l *Layout, markdown string) {
	schema := c.Identity()
	if !strings.Contains(markdown, "plan_task") {
		l.tasks = &storedTaskInventory{exact: true, schema: schema, manifest: c.manifest}
		return
	}
	normalized := LineFeeds(markdown)
	var starts []int
	read := storedStageRead{}
	reader := storedVersionReader
	reader.stages = &read
	doc, err := c.manifest.parseMarkdown(reader, normalized, fromStart, dropLeadingMark, true, "", readBackBudget(), func(parsed *Node, root ast.Node, _ []byte, rest int, offsets markdownOffsets) {
		starts = startsInMarkdown(sourceStarts(parsed, root, rest), offsets)
	})
	tasks := &storedTaskInventory{spelling: true, exact: true, schema: schema, manifest: c.manifest}
	if err == nil && l.measuredBlocks && len(normalized) == len(markdown) && len(l.ends) > 0 {
		for index := range l.ends {
			if strings.Contains(markdown[l.start(index):l.ends[index]], "plan_task") {
				tasks.blocks = append(tasks.blocks, blockTaskIDs{block: int32(index)})
			}
		}
		tasks.blocks = exactTaskBlocks(tasks.blocks)
		block := 0
		for index, child := range doc.Children {
			group := 0
			if start := starts[index]; start >= 0 {
				if block > 0 && start <= int(l.ends[block-1]) {
					block = 0
				}
				for block < len(l.ends)-1 && start > int(l.ends[block]) {
					block++
				}
				group = block
			}
			if at, found := slices.BinarySearchFunc(tasks.blocks, int32(group), func(entry blockTaskIDs, target int32) int {
				return int(entry.block - target)
			}); found {
				collectSavedTaskIDs(child, &tasks.blocks[at].ids)
			}
		}
		l.tasks = tasks
		return
	}
	whole := &storedWholeTaskOutcome{refusal: err}
	if err == nil {
		for _, child := range doc.Children {
			collectSavedTaskIDs(child, &whole.ids)
		}
	}
	tasks.whole = whole
	for index := range l.ends {
		own := markdown[l.start(index):l.ends[index]]
		if strings.Contains(own, "plan_task") {
			ids, refused := c.readStoredBlockTaskIDs(own, index == 0, l.footnoteKeys())
			tasks.blocks = append(tasks.blocks, blockTaskIDs{block: int32(index), ids: ids, refused: refused})
		}
	}
	tasks.blocks = exactTaskBlocks(tasks.blocks)
	if err != nil {
		tasks.recordStages(l, markdown, normalized, read, err)
	}
	l.tasks = tasks
}

func exactTaskBlocks(blocks []blockTaskIDs) []blockTaskIDs {
	if len(blocks) == 0 {
		return nil
	}
	if len(blocks) == cap(blocks) {
		return blocks
	}
	exact := make([]blockTaskIDs, len(blocks))
	copy(exact, blocks)
	return exact
}

func collectSavedTaskIDs(node *Node, out *[]string) {
	if node.Type == "plan_task" && node.ID() != "" {
		*out = append(*out, strings.Clone(node.ID()))
	}
	for _, child := range node.Children {
		if !isInlineNodeType(child.Type) {
			collectSavedTaskIDs(child, out)
		}
	}
}

func (c SchemaContext) readStoredBlockTaskIDs(markdown string, first bool, keys FootnoteLabelKeys) ([]string, bool) {
	normalized, leading, boundary, standIns := storedBlockSource(markdown, first, keys)
	var ids []string
	_, err := c.manifest.parseMarkdown(storedVersionReader, normalized+standIns, fromStart, leading, first, "", readBackBudget(), func(doc *Node, root ast.Node, _ []byte, rest int, _ markdownOffsets) {
		for _, node := range blockNodes(doc, sourceStarts(doc, root, rest), boundary) {
			collectSavedTaskIDs(node, &ids)
		}
	})
	if err != nil {
		return nil, true
	}
	return ids, false
}

func storedBlockSource(markdown string, first bool, keys FootnoteLabelKeys) (normalized string, leading leadingMark, boundary int, standIns string) {
	normalized = LineFeeds(markdown)
	leading = keepLeadingMark
	if first {
		leading = dropLeadingMark
	}
	standIns = blockStandIns(normalized, keys)
	if first {
		unmarked, _ := text.WithoutLeadingMark(normalized)
		source := nulAsReplacement(unmarked)
		_, rest, _ := parseFrontmatterBlock([]byte(source + standIns))
		if rest >= len(source) {
			standIns = ""
		}
	}
	boundary = len(nulAsReplacement(normalized))
	if first {
		_, mark := text.WithoutLeadingMark(normalized)
		boundary -= mark
	}
	return
}
