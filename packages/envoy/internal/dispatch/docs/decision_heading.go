package docs

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/decisionread"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// kept for one release: heading-keep
type HeadingDecision struct {
	Text           string
	TextSHA256     string
	ChangedVersion int
}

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
	var tree *pmdoc.Node
	load := func() (err error) {
		tree, _, err = s.loadTree(ctx, artifactID)
		return err
	}
	var err error
	if tx, holds := q.(pgx.Tx); holds {
		err = idleWhileLoading(ctx, tx, load)
	} else {
		err = load()
	}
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
