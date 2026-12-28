package pmdoc

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var ErrBlockPointer = errors.New("block pointer refused")

type BlockPointer struct {
	Block     string
	BlockType string
	Attribute string
	Ref       string
	Target    text.Ref
	Targets   []string
	Scope     BlockAttributeScope
	issueTree issueTreePolicy
}

type issueTreePolicy uint8

const (
	issueTreeDisabled issueTreePolicy = iota
	issueTreeStaged
	issueTreeWritable
)

func (p BlockPointer) ChecksIssueTree(issue string) bool {
	return p.issueTree != issueTreeDisabled && p.Target.IssueKey != issue
}

func BlockPointers(tree *Node) []BlockPointer {
	return CurrentSchemaContext().BlockPointers(tree)
}

// BlockPointers lists the canonical references tree's typed blocks hold under this context.
func (c SchemaContext) BlockPointers(tree *Node) []BlockPointer {
	return c.manifest.blockPointers(tree)
}

func (manifest *compiledManifest) blockPointers(tree *Node) []BlockPointer {
	if len(manifest.linkKinds) == 0 {
		return nil
	}
	var pointers []BlockPointer
	held := make(map[string]struct{})
	Walk(tree, func(node *Node) bool {
		typ, typed := manifest.types[node.Type]
		if !typed {
			return true
		}
		id := nulAsReplacement(node.ID())
		if id != "" {
			if _, repeated := held[id]; repeated {
				return true
			}
			held[id] = struct{}{}
		}
		pointers = appendBlockPointers(pointers, manifest, typ, id, node.Type, node.Attrs)
		return true
	})
	return pointers
}

// BlockPointersOf is what BlockPointers lists for one typed block: each reference the `block[]`
// attributes of attrs hold, in the order the manifest declares those attributes and the block
// writes their values, under the block id id and the block type blockType, each with the targets
// and the scope that type's declaration gives the attribute. A block of a type the manifest does
// not declare, and a schema declaring no `block[]` attribute, list none. The id is taken as the
// markdown writes it, each U+0000 as U+FFFD, which is how BlockPointers lists it.
//
// It parses nothing and walks no tree, so a caller holding a block's id, type and attributes -
// the version's index, listing the pointers of the blocks a write derived - lists them with no
// read of the document. It does not apply the document's repeated-id rule: BlockPointers lists
// nothing for a typed block repeating the id of a typed block before it in document order, and a
// caller listing block by block keeps the first typed holder of each id itself.
func BlockPointersOf(id, blockType string, attrs Attrs) []BlockPointer {
	return CurrentSchemaContext().BlockPointersOf(id, blockType, attrs)
}

// BlockPointersOf is the package function BlockPointersOf under this context.
func (c SchemaContext) BlockPointersOf(id, blockType string, attrs Attrs) []BlockPointer {
	manifest := c.manifest
	typ, typed := manifest.types[blockType]
	if len(manifest.linkKinds) == 0 || !typed {
		return nil
	}
	return appendBlockPointers(nil, manifest, typ, nulAsReplacement(id), blockType, attrs)
}

// appendBlockPointers appends to pointers each canonical reference the `block[]` attributes of
// attrs hold, those of a typed block of type blockType, whose declaration is typ, under the
// block id id: a value that is no canonical block reference (ParseBlockPointerValue), and one
// that is no list of strings, is skipped.
func appendBlockPointers(pointers []BlockPointer, manifest *compiledManifest, typ BlockTypeSchema, id, blockType string, attrs Attrs) []BlockPointer {
	for _, name := range manifest.pointerAttributes[blockType] {
		refs, _ := attrs.Block[name].([]string)
		if len(refs) == 0 {
			continue
		}
		declared := typ.Attributes.Get(name)
		policy := issueTreeDisabled
		if version := declared.IssueTreeCreatableSince; version > 0 {
			policy = issueTreeStaged
			if version <= manifest.schema.Version {
				policy = issueTreeWritable
			}
		}
		for _, ref := range refs {
			target, canonical := text.CanonicalBlockRef(ref)
			if !canonical {
				continue
			}
			pointers = append(pointers, BlockPointer{
				Block: id, BlockType: blockType, Attribute: name, Ref: ref, Target: target,
				Targets: declared.Targets, Scope: declared.Scope,
				issueTree: policy,
			})
		}
	}
	return pointers
}

type BlockTarget struct {
	Types       []string
	Document    string
	Issue       string
	InIssueTree bool
}

type BlockWriting struct {
	Document  string
	Issue     string
	Ancestors []string
}

// CheckBlockPointers refuses a block pointer of tree's read blocks that prior's read blocks do not
// hold and resolve does not find where the pointer may point; a block no edit read writes no
// pointer.
func (c SchemaContext) CheckBlockPointers(tree, prior *SparseDocument, resolve func([]BlockPointer) (BlockWriting, map[string]BlockTarget, error)) error {
	if c.manifest == nil {
		return fmt.Errorf("%w: schema context is missing", ErrSchema)
	}
	pointers := c.manifest.blockPointers(tree.node())
	if len(pointers) == 0 {
		return nil
	}
	held := make(map[[4]string]struct{})
	for _, pointer := range c.manifest.blockPointers(prior.node()) {
		held[[4]string{pointer.Block, pointer.BlockType, pointer.Attribute, pointer.Ref}] = struct{}{}
	}
	var introduced []BlockPointer
	for _, pointer := range pointers {
		if len(pointer.Targets) == 0 {
			continue
		}
		if _, unchanged := held[[4]string{pointer.Block, pointer.BlockType, pointer.Attribute, pointer.Ref}]; unchanged {
			continue
		}
		introduced = append(introduced, pointer)
	}
	if len(introduced) == 0 {
		return nil
	}
	writing, found, err := resolve(introduced)
	if err != nil {
		return err
	}
	for _, pointer := range introduced {
		at := func() string {
			return fmt.Sprintf("typed block %q %s attribute %q points at %s",
				pointer.BlockType, TypedBlockIDAttribute(pointer.Block), pointer.Attribute, pointer.Ref)
		}
		target, holds := found[text.TargetID(pointer.Target)]
		if !holds {
			return fmt.Errorf("%w: %s, which no document holds", ErrBlockPointer, at())
		}
		for _, typ := range target.Types {
			if !slices.Contains(pointer.Targets, typ) {
				return fmt.Errorf("%w: %s, a %q block; it points only at %s",
					ErrBlockPointer, at(), typ, strings.Join(pointer.Targets, ", "))
			}
		}
		switch {
		case writing.Issue == "":
			if target.Document != writing.Document {
				return fmt.Errorf("%w: %s, a block of %s; a document a project holds, which no issue does, points only at a block of itself",
					ErrBlockPointer, at(), target.Document)
			}
		case pointer.ChecksIssueTree(writing.Issue) && target.Issue != "":
			if !target.InIssueTree {
				return fmt.Errorf("%w: %s; it points only at a block of this issue tree", ErrBlockPointer, at())
			}
			if pointer.issueTree == issueTreeStaged && !createStaged.Load() {
				return fmt.Errorf("%w: %s; this Dispatch build reads but cannot introduce needs into other issues", ErrBlockPointer, at())
			}
			continue
		case target.Issue != writing.Issue && !slices.Contains(writing.Ancestors, target.Issue):
			return fmt.Errorf("%w: %s, a block of %s; it points only at a block of %s or of an issue above it",
				ErrBlockPointer, at(), issueOf(target), writing.Issue)
		}
		if pointer.Scope == BlockAttributeScopeDocument && target.Document != writing.Document {
			return fmt.Errorf("%w: %s, a block of %s; it points only at a block of its own document, %s",
				ErrBlockPointer, at(), target.Document, writing.Document)
		}
	}
	return nil
}

// CheckIssueTies refuses an issue tie of tree's read blocks that prior's read blocks do not hold
// and issue does not allow.
func (c SchemaContext) CheckIssueTies(tree, prior *SparseDocument, issue func() (string, error)) error {
	if c.manifest == nil {
		return fmt.Errorf("%w: schema context is missing", ErrSchema)
	}
	ties := c.manifest.issueTies(tree.node())
	if len(ties) == 0 {
		return nil
	}
	held := make(map[issueTie]struct{})
	for _, tie := range c.manifest.issueTies(prior.node()) {
		held[tie] = struct{}{}
	}
	writing := ""
	asked := false
	for _, tie := range ties {
		if _, unchanged := held[tie]; unchanged {
			continue
		}
		if !asked {
			var err error
			if writing, err = issue(); err != nil {
				return err
			}
			asked = true
		}
		if writing == "" {
			return nil
		}
		named := ReferencedIssue(tie.value)
		if named == "" || named == writing {
			continue
		}
		at := fmt.Sprintf("typed block %q %s attribute %q", tie.blockType, TypedBlockIDAttribute(tie.block), tie.attribute)
		if tie.ask {
			return fmt.Errorf("%w: %s names %s, an ask of %s; it names only an ask of its own issue, %s",
				ErrBlockPointer, at, tie.value, named, writing)
		}
		return fmt.Errorf("%w: %s points at %s, a block of %s; it points only at a block of its own issue, %s",
			ErrBlockPointer, at, tie.value, named, writing)
	}
	return nil
}

func ReferencedIssue(value string) string {
	ref, ok := text.ParseRef(value, text.Origins{})
	if !ok {
		return ""
	}
	if ref.IssueKey != "" {
		return ref.IssueKey
	}
	return ref.Project
}

type issueTie struct {
	block, blockType, attribute, value string
	ask                                bool
}

func (manifest *compiledManifest) issueTies(tree *Node) []issueTie {
	var ties []issueTie
	held := make(map[string]struct{})
	Walk(tree, func(node *Node) bool {
		typ, typed := manifest.types[node.Type]
		if !typed {
			return true
		}
		id := nulAsReplacement(node.ID())
		if id != "" {
			if _, repeated := held[id]; repeated {
				return true
			}
			held[id] = struct{}{}
		}
		for _, attribute := range typ.Attributes {
			switch {
			case attribute.Kind == BlockAttributeBlockList && len(attribute.Targets) == 0:
				values, _ := stringSlice(node.Attrs.Block[attribute.Name])
				for _, value := range values {
					ties = append(ties, issueTie{block: id, blockType: node.Type, attribute: attribute.Name, value: value})
				}
			case attribute.Kind == BlockAttributeAsk:
				if value, _ := node.Attrs.Block[attribute.Name].(string); value != "" {
					ties = append(ties, issueTie{block: id, blockType: node.Type, attribute: attribute.Name, value: value, ask: true})
				}
			}
		}
		return true
	})
	return ties
}

func issueOf(target BlockTarget) string {
	if target.Issue == "" {
		return target.Document + ", which a project holds and no issue does"
	}
	return target.Issue
}
