package docs

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// kept for one release: decisions-step
const replacedPartTitle = "Replaced"

// kept for one release: decisions-step
const unsurePrefix = "Unsure:"

// kept for one release: decisions-step
type decisionSection struct {
	heading  *pmdoc.Node
	level    int
	title    string
	replaced bool
	body     []*pmdoc.Node
}

// kept for one release: decisions-step
func (section decisionSection) headingID() string {
	return section.heading.ID()
}

// kept for one release: decisions-step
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

// kept for one release: decisions-step
func blockRanges(offsets []pmdoc.BlockOffset) map[string][2]int {
	ranges := make(map[string][2]int, len(offsets))
	for _, offset := range offsets {
		ranges[offset.ID] = [2]int{offset.From, offset.To}
	}
	return ranges
}

// kept for one release: decisions-step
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

// kept for one release: decisions-step
func sectionChangedVersion(changes map[string]refs.BlockChange, ids []string) int {
	version := 0
	for _, id := range ids {
		if change, found := changes[id]; found && change.Version > version {
			version = change.Version
		}
	}
	return version
}

// kept for one release: decisions-step
func (section decisionSection) unsure() (*pmdoc.Node, string) {
	for _, block := range section.body {
		if block.Type != "paragraph" {
			continue
		}
		text := strings.TrimSpace(pmdoc.TextContent(block))
		if rest, found := strings.CutPrefix(text, unsurePrefix); found {
			return block, strings.TrimSpace(rest)
		}
	}
	return nil, ""
}

// kept for one release: decisions-step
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

// kept for one release: decisions-step
func opensDecisionSection(level int, inReplaced bool) bool {
	if inReplaced {
		return level == 3
	}
	return level == 2
}

// kept for one release: decisions-step
type sectionTies struct {
	spec map[string][]string
	asks map[string][]string
}

// kept for one release: decisions-step
func readSectionTies(ctx context.Context, q store.Queryer, decisionsID, specID string) (sectionTies, error) {
	ties := sectionTies{spec: map[string][]string{}, asks: map[string][]string{}}
	rows, err := q.Query(ctx, `
		select distinct r.block_id, t.block_id
		from block_refs r
		cross join lateral (
			select coalesce(
				(select held.node_id from document_blocks held where held.node_id = r.to_id limit 1),
				block_moved_to(r.to_id)) as node_id
		) target
		join document_blocks t on t.node_id = target.node_id and t.artifact_id = $2::uuid
		where r.artifact_id = $1::uuid and r.to_kind = '`+refs.BlockNodeKind+`'
		order by r.block_id, t.block_id
	`, decisionsID, specID)
	if err != nil {
		return sectionTies{}, fmt.Errorf("read the spec blocks the decisions document %s links: %w", decisionsID, err)
	}
	if err := collectTies(rows, ties.spec); err != nil {
		return sectionTies{}, fmt.Errorf("read the spec blocks the decisions document %s links: %w", decisionsID, err)
	}
	rows, err = q.Query(ctx, `
		select distinct block_id, to_id from block_refs
		where artifact_id = $1::uuid and to_kind = '`+graphstore.KindAsk+`' and kind = 'mentions'
		order by block_id, to_id
	`, decisionsID)
	if err != nil {
		return sectionTies{}, fmt.Errorf("read the asks the decisions document %s cites: %w", decisionsID, err)
	}
	if err := collectTies(rows, ties.asks); err != nil {
		return sectionTies{}, fmt.Errorf("read the asks the decisions document %s cites: %w", decisionsID, err)
	}
	return ties, nil
}

// kept for one release: decisions-step
func collectTies(rows pgx.Rows, ties map[string][]string) error {
	defer rows.Close()
	for rows.Next() {
		var block, target string
		if err := rows.Scan(&block, &target); err != nil {
			return err
		}
		ties[block] = append(ties[block], target)
	}
	return rows.Err()
}

// kept for one release: decisions-step
func tiesOf(section decisionSection, ties map[string][]string) []string {
	var targets []string
	seen := map[string]struct{}{}
	for _, id := range section.blockIDs() {
		for _, target := range ties[id] {
			if _, listed := seen[target]; listed {
				continue
			}
			seen[target] = struct{}{}
			targets = append(targets, target)
		}
	}
	return targets
}

// ReadDecisionsCensus reads, through q, what the census of `census --store` prints of the
// decisions step's second phase (graphcensus.DecisionsCensus): the decisions documents that stand
// (decisions_documents()), how many sections they hold still - each one a section no rule has
// converted yet, read off the newest version of each through the section reader - and each spec
// whose answered asks left it (graphcensus.ReadRestoreWork), with those asks. A newest version
// outside the Proof schema, or one that declares a schema version this build does not read
// (versions.Stored.Tree), is counted as one unconverted section, since the step cannot read it.
//
// The census of `census --store` reads it only where the store census found the store present
// (graphcensus.StoreReport.Absent false), which graphcensus' storeAbsence allows only over a
// database that records every migration this build embeds. So the newest version's text
// (versions.TextOf) and the schema version it declares (versions.SchemaVersionOf, 0 for none) are
// read as this build's schema stores them.
//
// kept for one release: decisions-documents-fn
func ReadDecisionsCensus(ctx context.Context, q store.Queryer) (graphcensus.DecisionsCensus, error) {
	var census graphcensus.DecisionsCensus
	rows, err := q.Query(ctx, `
		select coalesce(newest.text, ''), coalesce(newest.declared, 0)
		from decisions_documents() d
		left join lateral (
			select `+versions.TextOf("v")+` as text, `+versions.SchemaVersionOf("v")+` as declared
			from artifact_versions v where v.artifact_id = d.id order by v.number desc limit 1
		) newest on true
		order by d.issue_key, d.id
	`)
	if err != nil {
		return census, fmt.Errorf("read the decisions documents: %w", err)
	}
	newest, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (versions.Stored, error) {
		var stored versions.Stored
		err := row.Scan(&stored.Text, &stored.SchemaVersion)
		return stored, err
	})
	if err != nil {
		return census, fmt.Errorf("read the decisions documents: %w", err)
	}
	census.Documents = int64(len(newest))
	for _, stored := range newest {
		tree, err := stored.Tree()
		if err != nil {
			census.UnconvertedSections++
			continue
		}
		census.UnconvertedSections += int64(len(decisionSectionsOf(tree)))
	}
	work, err := graphcensus.ReadRestoreWork(ctx, q)
	if err != nil {
		return census, err
	}
	census.SpecsWithMovedAnswers = graphcensus.SpecsWithMovedAnswersOf(work)
	return census, nil
}
