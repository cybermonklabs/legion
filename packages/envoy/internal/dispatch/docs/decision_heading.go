package docs

import (
	"context"
	"fmt"
	"strings"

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
// kept for one release: heading-keep
type HeadingDecision struct {
	Text           string
	TextSHA256     string
	ChangedVersion int
}

// DecisionHeading reads the section that the heading block blockID opens in document artifactID,
// through q, and reports whether there is one. The document must be a decisions document
// (decisions_documents()) and must not have a retirement row, even if the step owes it again.
// The section is cut by the section reader below (decisionSectionsOf), as the decisions documents'
// own reader cut it.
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
	text, found := sectionText(markdown, blockRanges(offsets), ids)
	if !found {
		return HeadingDecision{}, false, nil
	}
	return HeadingDecision{
		Text:           text,
		TextSHA256:     decisionread.TextSum(text),
		ChangedVersion: sectionChangedVersion(changes, ids),
	}, true, nil
}

// The section reader of an issue's decisions document, which the Keep on a heading reads a
// section through (DecisionHeading): a section is each `##` heading outside `## Replaced`, and
// each `###` heading under it, with every top-level block after the heading up to the next heading
// of its level or above.

// replacedPartTitle is the title of the `## Replaced` part of a decisions document, whose `###`
// sections are decisions no longer the design.
//
// kept for one release: heading-keep
const replacedPartTitle = "Replaced"

// decisionSection is one section of a decisions document: its heading block, the heading's level
// and title, whether it stands under `## Replaced`, and the top-level blocks after the heading
// that it holds, in document order.
//
// kept for one release: heading-keep
type decisionSection struct {
	heading  *pmdoc.Node
	level    int
	title    string
	replaced bool
	body     []*pmdoc.Node
}

// headingID is the block id of the section's heading, the id its address names.
//
// kept for one release: heading-keep
func (section decisionSection) headingID() string {
	return section.heading.ID()
}

// blockIDs is the id of the section's heading and of each block it holds, wherever it stands in
// one of them, every typed block and every paragraph alike: the ids the block index keyed the
// section's block_refs rows by.
//
// kept for one release: heading-keep
func (section decisionSection) blockIDs() []string {
	ids := []string{section.headingID()}
	for _, block := range section.body {
		pmdoc.Walk(block, func(node *pmdoc.Node) bool {
			if id := node.ID(); id != "" {
				ids = append(ids, id)
			}
			return true
		})
	}
	return ids
}

// blockRanges is the byte range of each block of a rendering, by block id, as its offsets give it.
//
// kept for one release: heading-keep
func blockRanges(offsets []pmdoc.BlockOffset) map[string][2]int {
	ranges := make(map[string][2]int, len(offsets))
	for _, offset := range offsets {
		ranges[offset.ID] = [2]int{offset.From, offset.To}
	}
	return ranges
}

// sectionText is the markdown of a section whose blocks are ids (decisionSection.blockIDs) in
// markdown, the rendering whose block ranges are ranges (blockRanges): from the start of the first
// of those blocks the rendering holds to the end of the last, and false where it holds none of them
// or that span lies outside markdown.
//
// kept for one release: heading-keep
func sectionText(markdown string, ranges map[string][2]int, ids []string) (string, bool) {
	start, end := -1, -1
	for _, id := range ids {
		span, found := ranges[id]
		if !found {
			continue
		}
		if start < 0 || span[0] < start {
			start = span[0]
		}
		if span[1] > end {
			end = span[1]
		}
	}
	if start < 0 || end > len(markdown) || start > end {
		return "", false
	}
	return markdown[start:end], true
}

// sectionChangedVersion is the greatest version changes, a document's block index
// (refs.BlockChanges), records as changing one of ids, a section's blocks
// (decisionSection.blockIDs), and 0 where it records none.
//
// kept for one release: heading-keep
func sectionChangedVersion(changes map[string]refs.BlockChange, ids []string) int {
	version := 0
	for _, id := range ids {
		if change, found := changes[id]; found && change.Version > version {
			version = change.Version
		}
	}
	return version
}

// decisionSectionsOf cuts tree, a decisions document, into its sections, in document order: each
// `##` heading outside `## Replaced`, and each `###` heading under it, with every top-level block
// after the heading up to the next heading of its level or above. A heading that opens no section
// - the document's title, `## Replaced` itself - and the blocks after it up to the next section
// belong to none.
//
// kept for one release: heading-keep
func decisionSectionsOf(tree *pmdoc.Node) []decisionSection {
	if tree == nil {
		return nil
	}
	var sections []decisionSection
	var current *decisionSection
	inReplaced := false
	for _, block := range tree.Children {
		if level := headingLevel(block); level > 0 {
			title := strings.TrimSpace(pmdoc.TextContent(block))
			if current != nil && level <= current.level {
				sections = append(sections, *current)
				current = nil
			}
			if level <= 2 {
				inReplaced = level == 2 && title == replacedPartTitle
			}
			if current == nil {
				if opensDecisionSection(level, inReplaced) {
					current = &decisionSection{heading: block, level: level, title: title, replaced: inReplaced}
				}
				continue
			}
		}
		if current != nil {
			current.body = append(current.body, block)
		}
	}
	if current != nil {
		sections = append(sections, *current)
	}
	return sections
}

// opensDecisionSection reports whether a heading of level opens a section: a `##` heading outside
// `## Replaced`, or a `###` heading under it.
//
// kept for one release: heading-keep
func opensDecisionSection(level int, inReplaced bool) bool {
	if inReplaced {
		return level == 3
	}
	return level == 2
}

// headingLevel is a heading node's level, 0 for a node that is no heading.
//
// kept for one release: heading-keep
func headingLevel(node *pmdoc.Node) int {
	if node.Type != "heading" {
		return 0
	}
	return pmdoc.HeadingLevel(node)
}
