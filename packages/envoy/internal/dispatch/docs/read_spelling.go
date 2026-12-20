package docs

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// readSpellingPath is the path a read's spelling names in the lines it logs and to a request's run
// (spellInRun).
const readSpellingPath = "read"

// readRendering is tree, a document's tree that a read serves, rendered as the read serves it,
// with whether the rendering reads back as tree, so that a room may keep it (kept). A read runs no
// search outside a place: it renders tree with no search, reading every block back at its first
// reading (pmdoc.ValidDocument.RenderUnsearchedReading), and serves that where every block reads
// back. Where one does not, it serves what the transaction ctx carries already wrote of this very
// tree, or else a spelling of tree (spellRead), which reads back as tree wherever it loses nothing.
// A tree outside the schema answers the document's refusal (documentSchemaError).
func (s *Service) readRendering(ctx context.Context, artifactID string, tree *pmdoc.Node) (rendering *layoutRendering, kept bool, err error) {
	valid, err := pmdoc.ValidateReadDocument(tree)
	if err != nil {
		return nil, false, documentSchemaError(err)
	}
	return s.readValidRendering(ctx, artifactID, valid)
}

// readValidRendering is readRendering of a tree its caller validated already.
func (s *Service) readValidRendering(ctx context.Context, artifactID string, valid pmdoc.ValidDocument) (rendering *layoutRendering, kept bool, err error) {
	if written := ledgerFrom(ctx).writtenRendering(artifactID); written.tree != nil && len(written.losses) == 0 && written.tree.EqualWithBlockIDs(valid.Node()) {
		return layoutRenderingWith(written.markdown, written.offsets, written.layout), true, nil
	}
	if rendering, err = unsearchedValidRendering(valid); err != nil || rendering != nil {
		return rendering, rendering != nil, err
	}
	return s.spelledReadRendering(ctx, artifactID, valid)
}

// spelledReadRendering is valid's rendering a read spells (spellRead), for a tree a block of which
// does not read back at its first reading, with whether it reads back as the tree: where the
// spelling loses nothing, took no hold path and the work bound did not stop it.
func (s *Service) spelledReadRendering(ctx context.Context, artifactID string, valid pmdoc.ValidDocument) (*layoutRendering, bool, error) {
	spelling, err := s.spellRead(ctx, artifactID, valid.Node())
	if err != nil {
		return nil, false, err
	}
	if !spelling.Rendered {
		// A tree holding no candidate renders once and reads nothing back.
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

// everyBlock names every top-level block for a reading (pmdoc.ValidDocument.RenderUnsearchedReading).
func everyBlock(int) bool { return true }

// readMarkdown is readRendering's markdown alone.
func (s *Service) readMarkdown(ctx context.Context, artifactID string, tree *pmdoc.Node) (string, error) {
	rendering, _, err := s.readRendering(ctx, artifactID, tree)
	if err != nil {
		return "", err
	}
	return rendering.markdown, nil
}

// spellRead spells tree as a read serves it (pmdoc.Form{}, the spelling with no room, which a render
// of the tree writes), outside every lock and within a read's place, seeded from artifactID's
// latest stored version as a write's tree is (storedSeeds): its seeds are read, on a connection
// the query returns, before the read waits for its place. A read inside a transaction, which can
// hold its issue's owner lock or a document's advisory lock, spells through the request's run
// (spellInRun) instead, which spells before the lock. A spelling that reaches its place's deadline
// takes the hold path (pmdoc.HeldSpelling) and one the work bound stops leaves the nodes it did
// not read in their nearest spelling: each is logged as a write's is, and counted
// (SpellingEventsMetric). The tree is not changed: the seeds go on a copy.
func (s *Service) spellRead(ctx context.Context, artifactID string, tree *pmdoc.Node) (pmdoc.DocumentSpelling, error) {
	seeded := treeCopy(tree)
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
	spelling, err := pmdoc.Form{}.In(place).Spell(seeded)
	if err != nil {
		return pmdoc.DocumentSpelling{}, documentSchemaError(err)
	}
	s.logReadSpellingStops(artifactID, issue, spelling)
	return spelling, nil
}

// logReadSpellingStops logs and counts where a read's spelling stopped: at the hold bound once,
// naming each top-level block whose stored parse differs, and at the work bound once for each
// node the stop left in its nearest spelling, counted once, through the functions that write the
// lines the alert reads (logHoldBoundStop, logWorkBoundStop). issue is the document's issue key,
// "" for a project document.
func (s *Service) logReadSpellingStops(artifactID, issue string, spelling pmdoc.DocumentSpelling) {
	if held := spelling.Held; held != nil {
		logHoldBoundStop(s.log(), artifactID, issue, readSpellingPath, held.Blocks, held.Passes)
		s.countSpellingEvent(spellingEventHoldBound)
	}
	if !spelling.Stopped {
		return
	}
	for _, loss := range spelling.Losses {
		if loss.Cause == pmdoc.CauseWorkBound {
			logWorkBoundStop(s.log(), artifactID, issue, readSpellingPath, loss.Writer, loss.Shape, loss.BlockID)
		}
	}
	s.countSpellingEvent(spellingEventWorkBound)
}

// readSpellingSource is what a read's spelling of artifactID reads before it takes its place, in
// one statement on a connection of the service's pool, which the query returns before it answers:
// the document's issue key, "" for a project document, which its lines name, and its latest stored
// version's markdown, "" for a document with none, which seeds its tree.
func (s *Service) readSpellingSource(ctx context.Context, artifactID string) (issue, latest string, err error) {
	err = s.store.Pool.QueryRow(ctx, `
		select coalesce(a.issue_key, ''),
			coalesce((select v.markdown from artifact_versions v where v.artifact_id = a.id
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

// treeCopy is tree with each node copied, its attributes and marks shared, so a spelling can seed
// it (pmdoc.Seeds) while other readers hold tree.
func treeCopy(tree *pmdoc.Node) *pmdoc.Node {
	if tree == nil {
		return nil
	}
	copied := *tree
	if tree.Children != nil {
		copied.Children = make([]*pmdoc.Node, len(tree.Children))
		for index, child := range tree.Children {
			copied.Children[index] = treeCopy(child)
		}
	}
	return &copied
}

// treeAtFirstChoices is tree with each node copied without the rung its markdown wrote it at
// (pmdoc's source), its attributes and marks shared, so a render with no search writes each node
// at its first choice whichever markdown, if any, it was read from.
func treeAtFirstChoices(tree *pmdoc.Node) *pmdoc.Node {
	if tree == nil {
		return nil
	}
	copied := &pmdoc.Node{Type: tree.Type, Attrs: tree.Attrs, Text: tree.Text, Marks: tree.Marks}
	if tree.Children != nil {
		copied.Children = make([]*pmdoc.Node, len(tree.Children))
		for index, child := range tree.Children {
			copied.Children[index] = treeAtFirstChoices(child)
		}
	}
	return copied
}
