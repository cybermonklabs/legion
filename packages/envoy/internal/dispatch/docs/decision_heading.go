package docs

import (
	"context"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/decisionread"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// HeadingDecision is a section of an issue's decisions document, read on its heading block for
// a Keep. Text is the section's markdown, from its heading
// to its last block. TextSHA256 is the sum of that text (decisionread.TextSum): the sum the
// release before's Decisions read served, and the sum the conversion compares a Keep with
// (issueRestore.sectionKeeps). ChangedVersion is the greatest version the block index recorded
// for one of the section's blocks, as that read gave it. DecisionHeading alone answers it.
//
// The rest is what a Keep of the section consumed beside its text: Tree, the live tree the
// section was cut from whole, the section's source context; TopLevel, the half-open range of
// Tree's top-level blocks the section is, its heading first; BlockIDs, the ids Text was cut by, in
// document order; and Cut, Text's byte range in Tree's rendering. Tree is the document service's
// and is read, never changed.
//
// kept for one release: heading-keep
type HeadingDecision struct {
	Text           string
	TextSHA256     string
	ChangedVersion int
	Tree           *pmdoc.Node
	TopLevel       [2]int
	BlockIDs       []string
	Cut            [2]int
}

// HeadingInputReader names the selection a heading Keep's input repeats: the section
// DecisionHeading cuts off the live tree, at the revision of that rule.
//
// kept for one release: heading-keep
const HeadingInputReader = "docs.DecisionHeading live section r1"

// HeadingInputRenderer names the serializer of a heading Keep's text: the whole tree's rendering,
// cut at the section's blocks (sectionText), as this build renders it.
//
// kept for one release: heading-keep
func HeadingInputRenderer() string {
	return fmt.Sprintf("docs.sectionText of pmdoc.RenderWithBlockOffsets renderer %d schema %d", pmdoc.RendererVersion, pmdoc.SchemaVersion())
}

// DecisionHeading reads the section that the heading block blockID opens in document artifactID,
// through q, and reports whether there is one. The document must be a decisions document
// (decisions_documents()) and must not have a retirement row, even if the step owes it again.
// The section is cut by the decisions step's section reader (decisionSectionsOf).
// Other documents, a block that opens no section, and a section under `## Replaced` return
// found false.
//
// kept for one release: heading-keep
func (s *Service) DecisionHeading(ctx context.Context, q store.Queryer, artifactID, blockID string) (HeadingDecision, bool, error) {
	var standing bool
	if err := q.QueryRow(ctx, `
		select exists (select 1 from decisions_documents() where id = $1::uuid)
		   and not exists (select 1 from artifact_retirements where artifact_id = $1::uuid)
	`, artifactID).Scan(&standing); err != nil {
		return HeadingDecision{}, false, fmt.Errorf("read whether %s is a decisions document: %w", artifactID, err)
	}
	if !standing {
		return HeadingDecision{}, false, nil
	}
	tree, _, err := s.loadTree(ctx, artifactID)
	if err != nil || tree == nil {
		return HeadingDecision{}, false, err
	}
	var section *decisionSection
	for _, candidate := range decisionSectionsOf(tree) {
		if candidate.headingID() == blockID && !candidate.replaced {
			section = &candidate
			break
		}
	}
	if section == nil {
		return HeadingDecision{}, false, nil
	}
	markdown, offsets, err := renderTreeWithOffsets(tree)
	if err != nil {
		return HeadingDecision{}, false, err
	}
	changes, err := refs.BlockChanges(ctx, q, artifactID)
	if err != nil {
		return HeadingDecision{}, false, err
	}
	ids := section.blockIDs()
	ranges := blockRanges(offsets)
	text, found := sectionText(markdown, ranges, ids)
	if !found {
		return HeadingDecision{}, false, nil
	}
	first := slices.Index(tree.Children, section.heading)
	// The heading is the section's first block, so its rendering opens the section's text.
	start := ranges[blockID][0]
	if first < 0 || start+len(text) > len(markdown) || markdown[start:start+len(text)] != text {
		return HeadingDecision{}, false, fmt.Errorf("the section of heading %s of %s does not open at its heading", blockID, artifactID)
	}
	return HeadingDecision{
		Text:           text,
		TextSHA256:     decisionread.TextSum(text),
		ChangedVersion: sectionChangedVersion(changes, ids),
		Tree:           tree,
		TopLevel:       [2]int{first, first + 1 + len(section.body)},
		BlockIDs:       ids,
		Cut:            [2]int{start, start + len(text)},
	}, true, nil
}

// KeepSection is the section as pmdoc.DecisionContentDigest takes a heading Keep's input: a doc
// holding the section's top-level blocks, its heading first, then each footnote definition the
// tree holds outside them that those blocks call, in the order of the calls, with those
// definitions' labels as the calls write them. A call the tree defines nowhere adds nothing, and a
// label the tree defines twice adds its first definition, as a reading resolves it.
//
// kept for one release: heading-keep
func (heading HeadingDecision) KeepSection() (*pmdoc.Node, []string) {
	section := &pmdoc.Node{Type: "doc", Children: slices.Clone(heading.Tree.Children[heading.TopLevel[0]:heading.TopLevel[1]])}
	called := pmdoc.CalledFootnoteLabels(section)
	if len(called) == 0 {
		return section, nil
	}
	wanted := make(map[string]*pmdoc.Node, len(called))
	for _, label := range called {
		wanted[pmdoc.FootnoteLabelKey(label)] = nil
	}
	for index, block := range heading.Tree.Children {
		if index >= heading.TopLevel[0] && index < heading.TopLevel[1] {
			continue
		}
		pmdoc.Walk(block, func(node *pmdoc.Node) bool {
			if node.Type != "footnote_definition" {
				return true
			}
			core, _ := node.Attrs.Core.(pmdoc.FootnoteAttrs)
			if label, held := core.Label.Get(); held {
				key := pmdoc.FootnoteLabelKey(label)
				if definition, asked := wanted[key]; asked && definition == nil {
					wanted[key] = node
				}
			}
			return true
		})
	}
	var labels []string
	for _, label := range called {
		key := pmdoc.FootnoteLabelKey(label)
		if definition := wanted[key]; definition != nil {
			section.Children = append(section.Children, definition)
			labels = append(labels, label)
			delete(wanted, key)
		}
	}
	return section, labels
}
