package pmdoc

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

var ErrBlockPointer = errors.New("block pointer refused")

type BlockPointer struct {
	Block       string
	BlockType   string
	Attribute   string
	Ref         string
	Target      text.Ref
	Targets     []string
	Scope       BlockAttributeScope
	outsideTree bool
	issueTree   issueTreePolicy
}

type issueTreePolicy uint8

const (
	issueTreeDisabled issueTreePolicy = iota
	issueTreeStaged
	issueTreeWritable
)

func issueTreePolicyAt(version, creatableSince int) issueTreePolicy {
	switch {
	case creatableSince <= 0:
		return issueTreeDisabled
	case version < creatableSince:
		return issueTreeStaged
	default:
		return issueTreeWritable
	}
}

func (policy issueTreePolicy) canIntroduce() bool {
	return policy == issueTreeWritable || policy == issueTreeStaged && createsStaged()
}

// CanIntroduceQualifiedPlanNeed applies the document writer's schema gate to plan selection.
func CanIntroduceQualifiedPlanNeed() bool {
	manifest := active.Load()
	needs := manifest.types["plan_task"].Attributes.Get("needs")
	return issueTreePolicyAt(manifest.schema.Version, needs.IssueTreeCreatableSince).canIntroduce()
}

func (p BlockPointer) ChecksIssueTree(issue string) bool {
	return p.issueTree != issueTreeDisabled && p.Target.IssueKey != issue
}

func BlockPointers(tree *Node) []BlockPointer {
	return blockPointers(tree, false)
}

func blockPointers(tree *Node, includeIssueNeeds bool) []BlockPointer {
	manifest := active.Load()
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
		for _, name := range manifest.pointerAttributes[node.Type] {
			refs, _ := node.Attrs.Block[name].([]string)
			if len(refs) == 0 {
				continue
			}
			declared := typ.Attributes.Get(name)
			policy := issueTreePolicyAt(manifest.schema.Version, declared.IssueTreeCreatableSince)
			outsideTree := planNeedAttribute(node.Type, name, declared) && rolePlanTask(node)
			for _, ref := range refs {
				target, canonical := text.CanonicalBlockRef(ref)
				if !canonical && includeIssueNeeds && outsideTree {
					target, canonical = issuePlanNeedTarget(ref)
				}
				if !canonical {
					continue
				}
				pointers = append(pointers, BlockPointer{
					Block: id, BlockType: node.Type, Attribute: name, Ref: ref, Target: target,
					Targets: declared.Targets, Scope: declared.Scope,
					outsideTree: outsideTree, issueTree: policy,
				})
			}
		}
		return true
	})
	return pointers
}

func planNeedAttribute(blockType, name string, declared BlockAttributeSchema) bool {
	return blockType == "plan_task" && name == "needs" && declared.IssueTreeCreatableSince > 0
}

const (
	planServes             = "serves"
	requirementNodeAddress = "dispatch://requirement/"
)

func planServesAttribute(blockType, name string) bool {
	return blockType == "plan_task" && name == planServes
}

// RequirementNodeID is the id of the requirement node of a conversation tree that value addresses,
// dispatch://requirement/<uuid> with the uuid as the store writes it.
func RequirementNodeID(value string) (string, bool) {
	id, addressed := strings.CutPrefix(value, requirementNodeAddress)
	parsed, err := uuid.Parse(id)
	return id, addressed && err == nil && parsed.String() == id
}

// ParseTypedBlockPointerValue reads raw as the block[] attribute name of a typed block of blockType
// holds it, with the forms that attribute alone takes.
func ParseTypedBlockPointerValue(blockType, name, raw string) ([]string, error) {
	declared := active.Load().types[blockType].Attributes.Get(name)
	return parseBlockPointerValue(raw, planNeedAttribute(blockType, name, declared), planServesAttribute(blockType, name))
}

type requirementNodePointer struct {
	block, ref, id string
}

func requirementNodePointers(tree *Node) []requirementNodePointer {
	var pointers []requirementNodePointer
	held := make(map[string]struct{})
	Walk(tree, func(node *Node) bool {
		if !planServesAttribute(node.Type, planServes) {
			return true
		}
		block := nulAsReplacement(node.ID())
		if block != "" {
			if _, repeated := held[block]; repeated {
				return true
			}
			held[block] = struct{}{}
		}
		values, _ := stringSlice(node.Attrs.Block[planServes])
		for _, value := range values {
			if id, ok := RequirementNodeID(value); ok {
				pointers = append(pointers, requirementNodePointer{block: block, ref: value, id: id})
			}
		}
		return true
	})
	return pointers
}

// CheckRequirementNodes refuses a write whose plan tasks' serves name a requirement node that the
// same task did not name in prior. This build reads such an address and adds none: it refuses every
// new one, as it refuses a qualified need, unless the process creates what the next release creates
// (CreateStagedForTest); the next release drops that condition. Past it, resolve is given the ids of
// the new nodes, once, and answers the issue of the document written and the ids among them of the
// requirements of that issue's conversation tree or of an issue above it, of whichever project, that
// the writer may read. A node resolve does not hold is refused in the same words whatever the reason.
func CheckRequirementNodes(tree, prior *Node, resolve func(ids []string) (issue string, held map[string]bool, err error)) error {
	named := make(map[[2]string]struct{})
	for _, pointer := range requirementNodePointers(prior) {
		named[[2]string{pointer.block, pointer.ref}] = struct{}{}
	}
	var introduced []requirementNodePointer
	var ids []string
	for _, pointer := range requirementNodePointers(tree) {
		if _, unchanged := named[[2]string{pointer.block, pointer.ref}]; unchanged {
			continue
		}
		introduced = append(introduced, pointer)
		if !slices.Contains(ids, pointer.id) {
			ids = append(ids, pointer.id)
		}
	}
	if len(introduced) == 0 {
		return nil
	}
	at := func(pointer requirementNodePointer) string {
		return fmt.Sprintf("typed block %q %s attribute %q points at %s", "plan_task", TypedBlockIDAttribute(pointer.block), planServes, pointer.ref)
	}
	if !createsStaged() {
		return fmt.Errorf("%w: %s; this Dispatch build reads but cannot introduce a requirement of a conversation tree", ErrBlockPointer, at(introduced[0]))
	}
	issue, held, err := resolve(ids)
	if err != nil {
		return err
	}
	for _, pointer := range introduced {
		switch {
		case issue == "":
			return fmt.Errorf("%w: %s; a document no issue holds names no requirement of a conversation tree", ErrBlockPointer, at(pointer))
		case !held[pointer.id]:
			return fmt.Errorf("%w: %s, which names no requirement of the conversation tree of %s or of an issue above it, or names a deleted one", ErrBlockPointer, at(pointer), issue)
		}
	}
	return nil
}

func rolePlanTask(node *Node) bool {
	role, _ := node.Attrs.Block["role"].(string)
	steps, _ := node.Attrs.Block["steps"].(string)
	owner, _ := node.Attrs.Block["owner"].(string)
	return strings.TrimSpace(role) != "" && strings.TrimSpace(steps) == "" && owner == ""
}

// BlockTarget is what a pointer's target was found to be. Unsettled is the refusal of a pointer
// that Types does not admit while a newer version of Document can still change them, and nil
// where they are final: no later index can make a pointer that they do not admit valid.
type BlockTarget struct {
	Types       []string
	Document    string
	Issue       string
	InIssueTree bool
	Unsettled   error
}

// Admits reports whether the types found for target are ones the pointer may name. A block with
// no type is one that no index lists, which no pointer may name; an issue has none to compare.
func (p BlockPointer) Admits(target BlockTarget) bool {
	if p.Target.Kind == "issue" {
		return true
	}
	_, refused := p.refusedType(target)
	return !refused && len(target.Types) != 0
}

func (p BlockPointer) refusedType(target BlockTarget) (string, bool) {
	for _, typ := range target.Types {
		if !slices.Contains(p.Targets, typ) {
			return typ, true
		}
	}
	return "", false
}

type BlockWriting struct {
	Document  string
	Issue     string
	Ancestors []string
}

// CheckBlockPointers checks each pointer that tree adds to prior. A pointer that no later index
// can make valid is refused before any target's Unsettled is answered, wherever it stands in the
// tree: Unsettled asks for the same write again, which that pointer would fail again.
func CheckBlockPointers(tree, prior *Node, resolve func([]BlockPointer) (BlockWriting, map[string]BlockTarget, error)) error {
	pointers := blockPointers(tree, true)
	if len(pointers) == 0 {
		return nil
	}
	held := make(map[[4]string]bool)
	for _, pointer := range blockPointers(prior, true) {
		held[[4]string{pointer.Block, pointer.BlockType, pointer.Attribute, pointer.Ref}] = pointer.outsideTree
	}
	var introduced []BlockPointer
	for _, pointer := range pointers {
		if len(pointer.Targets) == 0 {
			continue
		}
		key := [4]string{pointer.Block, pointer.BlockType, pointer.Attribute, pointer.Ref}
		if outsideTree, unchanged := held[key]; unchanged && (!outsideTree || pointer.outsideTree) {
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
	var unsettled error
	for _, pointer := range introduced {
		at := func() string {
			return fmt.Sprintf("typed block %q %s attribute %q points at %s",
				pointer.BlockType, TypedBlockIDAttribute(pointer.Block), pointer.Attribute, pointer.Ref)
		}
		target, holds := found[text.TargetID(pointer.Target)]
		if !holds && pointer.Target.Kind == "issue" {
			return fmt.Errorf("%w: %s, which names no accessible issue", ErrBlockPointer, at())
		}
		if !pointer.Admits(target) {
			if target.Unsettled == nil {
				if typ, refused := pointer.refusedType(target); refused {
					return fmt.Errorf("%w: %s, a %q block; it points only at %s",
						ErrBlockPointer, at(), typ, strings.Join(pointer.Targets, ", "))
				}
				return fmt.Errorf("%w: %s, which no document holds", ErrBlockPointer, at())
			}
			if unsettled == nil {
				unsettled = target.Unsettled
			}
		}
		switch {
		case writing.Issue == "":
			if target.Document != writing.Document {
				return fmt.Errorf("%w: %s, a block of %s; a document a project holds, which no issue does, points only at a block of itself",
					ErrBlockPointer, at(), target.Document)
			}
		case pointer.Target.Kind == "issue" || pointer.ChecksIssueTree(writing.Issue) && target.Issue != "":
			if !pointer.outsideTree && !target.InIssueTree {
				return fmt.Errorf("%w: %s; it points only at a block of this issue tree", ErrBlockPointer, at())
			}
			if pointer.issueTree == issueTreeStaged && !pointer.issueTree.canIntroduce() {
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
	return unsettled
}

func CheckIssueTies(tree, prior *Node, issue func() (string, error)) error {
	ties := issueTies(tree)
	if len(ties) == 0 {
		return nil
	}
	held := make(map[issueTie]struct{})
	for _, tie := range issueTies(prior) {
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

func issueTies(tree *Node) []issueTie {
	manifest := active.Load()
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
