package docs

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const readSpellingPath = "read"

func (s *Service) readRendering(ctx context.Context, artifactID string, tree *pmdoc.Node) (rendering *layoutRendering, kept bool, err error) {
	valid, err := pmdoc.ValidateReadDocument(tree)
	if err != nil {
		return nil, false, documentSchemaError(err)
	}
	return s.readValidRendering(ctx, artifactID, valid)
}

func (s *Service) readValidRendering(ctx context.Context, artifactID string, valid pmdoc.ValidDocument) (rendering *layoutRendering, kept bool, err error) {
	if written := ledgerFrom(ctx).writtenRendering(artifactID); written.tree != nil && len(written.losses) == 0 && written.tree.EqualWithBlockIDs(valid.Node()) {
		return layoutRenderingWith(written.markdown, written.offsets, written.layout), !written.base, nil
	}
	s.places.mayTake(ctx, true)
	if rendering, err = unsearchedValidRendering(valid); err != nil || rendering != nil {
		return rendering, rendering != nil, err
	}
	return s.spelledReadRendering(ctx, artifactID, valid)
}

func (s *Service) spelledReadRendering(ctx context.Context, artifactID string, valid pmdoc.ValidDocument) (*layoutRendering, bool, error) {
	spelling, err := s.spellRead(ctx, artifactID, valid.Node())
	if err != nil {
		return nil, false, err
	}
	if !spelling.Rendered {
		markdown, offsets, layout, err := valid.RenderUnsearched()
		countDocumentRender(markdown)
		if err != nil {
			return nil, false, documentSchemaError(err)
		}
		return layoutRenderingWith(markdown, offsets, layout), true, nil
	}
	countDocumentRender(spelling.Markdown)
	kept := len(spelling.Losses) == 0 && spelling.Held == nil && !spelling.Stopped
	return layoutRenderingWith(spelling.Markdown, spelling.Offsets, spelling.Layout), kept, nil
}

func everyBlock(int) bool { return true }

func (s *Service) readMarkdown(ctx context.Context, artifactID string, tree *pmdoc.Node) (string, error) {
	rendering, _, err := s.readRendering(ctx, artifactID, tree)
	if err != nil {
		return "", err
	}
	return rendering.markdown, nil
}

func (s *Service) spellRead(ctx context.Context, artifactID string, tree *pmdoc.Node) (pmdoc.DocumentSpelling, error) {
	seeded := withBlockIDs(tree, nil)
	if _, inTransaction := txFromContext(ctx); inTransaction {
		if err := writeSeeds(ctx, artifactID).seed(seeded); err != nil {
			return pmdoc.DocumentSpelling{}, err
		}
		return s.spellInRun(ctx, artifactID, readSpellingPath, pmdoc.Form{}, seeded)
	}
	issue, latest, err := s.readSpellingSource(ctx, artifactID)
	if err != nil {
		return pmdoc.DocumentSpelling{}, err
	}
	seeds := seedsOf(latest)
	if err := seeds.seed(seeded); err != nil {
		return pmdoc.DocumentSpelling{}, err
	}
	place, err := s.places.take(ctx, true)
	if err != nil {
		return pmdoc.DocumentSpelling{}, err
	}
	defer place.release()
	s.renderPaths.readSpellings.Add(1)
	spelling, err := heldForm(readSpellingPath, pmdoc.Form{}).In(place).Spell(seeded)
	if err != nil {
		return pmdoc.DocumentSpelling{}, documentSchemaError(err)
	}
	s.logBounds(issue, artifactID, readSpellingPath, spelling)
	return spelling, nil
}

func (s *Service) readSpellingSource(ctx context.Context, artifactID string) (issue, latest string, err error) {
	err = s.store.Pool.QueryRow(ctx, `
		select coalesce(a.issue_key, ''),
			coalesce((select `+versions.TextOf("v")+` from artifact_versions v where v.artifact_id = a.id
				order by v.number desc limit 1), '')
		from artifacts a where a.id = $1
	`, artifactID).Scan(&issue, &latest)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", nil
	}
	if err != nil {
		return "", "", fmt.Errorf("read the document's issue and latest version for its read's spelling: %w", err)
	}
	return issue, latest, nil
}
