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

func typedBlockPointer(blockType, attribute, value string) (text.Ref, bool) {
	if blockType == "plan_task" && attribute == "serves" || blockType == "decision" && attribute == "shaped" {
		ref, ok := text.ParseRef(value, text.Origins{})
		if ok && ref.Kind == "requirement" && value == "dispatch://requirement/"+ref.ID {
			return ref, true
		}
	}
	return text.CanonicalBlockRef(value)
}

func BlockPointers(tree *Node) []BlockPointer {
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
			policy := issueTreeDisabled
			if version := declared.IssueTreeCreatableSince; version > 0 {
				policy = issueTreeStaged
				if version <= manifest.schema.Version {
					policy = issueTreeWritable
				}
			}
			for _, ref := range refs {
				target, canonical := typedBlockPointer(node.Type, name, ref)
				if !canonical {
					continue
				}
				targets := declared.Targets
				if target.Kind == "requirement" {
					targets = []string{"requirement"}
				}
				pointers = append(pointers, BlockPointer{
					Block: id, BlockType: node.Type, Attribute: name, Ref: ref, Target: target,
					Targets: targets, Scope: declared.Scope,
					issueTree: policy,
				})
			}
		}
		return true
	})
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

func CheckBlockPointers(tree, prior *Node, resolve func([]BlockPointer) (BlockWriting, map[string]BlockTarget, error)) error {
	pointers := BlockPointers(tree)
	if len(pointers) == 0 {
		return nil
	}
	held := make(map[[4]string]struct{})
	for _, pointer := range BlockPointers(prior) {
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
		case pointer.Target.Kind == "requirement" && pointer.Attribute == "shaped" && target.Issue != writing.Issue:
			return fmt.Errorf("%w: %s; it points only at a requirement of its own issue", ErrBlockPointer, at())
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
