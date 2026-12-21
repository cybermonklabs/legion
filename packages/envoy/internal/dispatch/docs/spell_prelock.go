package docs

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// The builds below are each request's tree made before its transaction begins, from what can be
// read with no lock held: the resident room's tree in memory, else the stored document read on the
// pool that owns loads, and the latest version's seeds read on a pooled connection returned before
// the spelling. Each builds the tree with the code its write runs under the lock and spells it into
// the request's run (spellInRun), and makes through the run's memo every other search that write
// makes under the lock (writeSearches): the render of the document before the write where the room
// keeps no rendering of it (applyLiveOperationIn), the checks and read-backs of the write's own
// build, and the judgement of an edit's stored text (refuseWrittenTree). So the write under the
// lock only reuses what the build made. A build that fails, or reads a tree the lock then finds
// otherwise (a room another process holds, an edit landing in between), costs only a try of the
// write: the tree under the lock is the one stored, spelled before a later try (SpellingTries). So
// a build answers nothing.

// SpellUploadBeforeLock spells, into ctx's run, the tree an upload of markdown as the whole text
// of artifactID stores: a new document's seed where created (SeedText), the replacement of the
// document's tree otherwise (ReplaceText), with the render of the document it replaces, which the
// replacement compares its own with.
func (s *Service) SpellUploadBeforeLock(ctx context.Context, artifactID, markdown string, created bool) {
	if created {
		_, _, _, _, _ = s.seedRendering(ctx, artifactID, markdown)
		return
	}
	current, _, err := s.treeBeforeLock(ctx, artifactID)
	if err != nil {
		return
	}
	w := s.searchesOf(ctx)
	_, _, _ = w.documentMarkdown(current)
	target, _, err := w.parseWrittenReplacing(current, markdown)
	if err != nil {
		return
	}
	_, _ = s.spellInRun(ctx, artifactID, pathReplace, pmdoc.Form{}, target)
}

// SpellEditBeforeLock spells, into ctx's run, the tree an edit batch of ops writes into
// artifactID: the batch the edit routes run under the lock (ApplyOps), from the document's tree as
// it stands, with the latest version's seeds (spellWrite), and makes the searches of that write's
// judgement of the text it stores (refuseWrittenTree). Where that spelling's update would pass the
// decode cap, it spells the tree as written too (foreseeDecodeCap).
func (s *Service) SpellEditBeforeLock(ctx context.Context, artifactID string, ops []model.EditOp, precondition *model.EditPrecondition) {
	if len(ops) == 0 {
		return
	}
	tree, kept, err := s.treeBeforeLock(ctx, artifactID)
	if err != nil {
		return
	}
	start := newBatchTree(tree)
	before := ""
	if precondition != nil {
		if before, err = checkEditPrecondition(start.node, *precondition); err != nil {
			return
		}
	}
	w := s.searchesOf(ctx)
	stampAskBlockIDs(w, start.node)
	s.renderBeforeLock(ctx, tree, kept)
	batch, err := applyBatch(w, start, ops, nil, before)
	if err != nil {
		return
	}
	if batch, err = settleBatchTree(batch); err != nil {
		return
	}
	next := pmdoc.Form{}.Tree(batch.tree)
	seeds := s.seedsBeforeLock(ctx, artifactID)
	if seeds.seed(next) != nil {
		return
	}
	spelling, err := s.spellInRun(ctx, artifactID, pathEdit, pmdoc.Form{}, next)
	if err != nil {
		return
	}
	w.judgementSearches(tree, next, spelling)
	s.foreseeDecodeCap(ctx, artifactID, tree, batch.tree, spelling, seeds)
}

// foreseeDecodeCap finds, before an edit's lock, what its record step finds under the lock
// (recordLiveOperation): whether the update of spelling, the edit's spelling in this build's own
// form of the tree it writes over before, would pass the decode cap over the live state the edit
// forks. Where it would, the edit's run starts the write from that state in the tree as written
// (spellRun.foreseenForm), which the record step would retry it in (formRetry), and written, the
// batch's tree, is spelled in that form here with its judgement's searches, seeded from seeds: the
// write under the lock then makes one run of the write and one decode of its state, as the
// release before makes for the same write.
func (s *Service) foreseeDecodeCap(ctx context.Context, artifactID string, before, written *pmdoc.Node, spelling pmdoc.DocumentSpelling, seeds *storedSeeds) {
	run := spellRunFrom(ctx)
	if run == nil || !spelling.Rendered || len(spelling.Losses) == 0 {
		return
	}
	state, err := s.stateBeforeLock(ctx, artifactID)
	if err != nil {
		return
	}
	if current, err := treeOf(state); err != nil || !current.Equal(before) {
		return
	}
	valid, err := pmdoc.ValidateDocument(spelling.Tree, "Update")
	if err != nil {
		return
	}
	vector := state.StateVector()
	fragment := state.GetXmlFragment(fragmentName)
	var updateErr error
	state.Transact(func(transaction *crdt.Transaction) {
		updateErr = pmdoc.Form{}.UpdateDocument(transaction, fragment, valid, before)
	})
	if updateErr != nil || refuseUndecodable(state) == nil {
		return
	}
	form := pmdoc.Form{}.Unspelled()
	run.foresee(artifactID, vector, form)
	next := form.Tree(written)
	if seeds.seed(next) != nil {
		return
	}
	if unspelled, err := s.spellInRun(ctx, artifactID, pathEdit, form, next); err == nil {
		s.searchesOf(ctx).judgementSearches(before, next, unspelled)
	}
}

// stateBeforeLock is a private copy of artifactID's live state as a write's fork reads it, read
// with no lock held: the resident room's state, cloned in one read of it (forkPoint), else the
// stored history, loaded on the pool that owns loads (coldFork).
func (s *Service) stateBeforeLock(ctx context.Context, artifactID string) (*crdt.Doc, error) {
	if live := s.srv.GetDoc(artifactID); live != nil {
		var state *crdt.Doc
		live.View(func(view *crdt.ApplyView) { state = view.Clone(forkOptions(crdt.NewClientID())...) })
		return state, nil
	}
	loaded, err := s.persistence.Load(ctx, artifactID)
	if err != nil {
		return nil, err
	}
	return buildFork(crdt.NewClientID(), loaded.Update)
}

// SpellCaptureBeforeLock spells, into ctx's run, the tree a version of artifactID's room takes
// with no write of its own (captureLiveTextAndAuthors): the room's tree as it stands, with the
// latest version's seeds, in the form a version stores it in (versionRendering), and reads the
// losses that version stages (renderedTree.versionLosses).
func (s *Service) SpellCaptureBeforeLock(ctx context.Context, artifactID string) {
	tree, _, err := s.treeBeforeLock(ctx, artifactID)
	if err != nil {
		return
	}
	if s.seedsBeforeLock(ctx, artifactID).seed(tree) != nil {
		return
	}
	rendered, err := s.versionRendering(ctx, artifactID, pathNamedVersion, tree)
	if err != nil {
		return
	}
	_, _ = rendered.versionLosses(s.searchesOf(ctx))
}

// SpellSuggestionBeforeLock spells, into ctx's run, the tree accepting (accept) or rejecting the
// suggestion mark markID of artifactID writes (suggestedTree), with the latest version's seeds
// (spellWrite).
func (s *Service) SpellSuggestionBeforeLock(ctx context.Context, artifactID, markID, replaceWith string, accept bool) {
	tree, kept, err := s.treeBeforeLock(ctx, artifactID)
	if err != nil {
		return
	}
	s.renderBeforeLock(ctx, tree, kept)
	valid, err := pmdoc.ValidateDocument(tree, "Update")
	if err != nil {
		return
	}
	_, splice, next, _, err := suggestedTree(s.searchesOf(ctx), valid, markID, replaceWith, accept)
	if err != nil || !splice {
		return
	}
	s.spellSeededBeforeLock(ctx, artifactID, pathSuggestion, next)
}

// SpellAskBlockBeforeLock spells, into ctx's run, the tree an edit of the ask block blockID of
// artifactID writes (askBlockEditTree), with the latest version's seeds (spellWrite).
func (s *Service) SpellAskBlockBeforeLock(ctx context.Context, artifactID, blockID string, edit AskBlockEdit) {
	tree, kept, err := s.treeBeforeLock(ctx, artifactID)
	if err != nil {
		return
	}
	s.renderBeforeLock(ctx, tree, kept)
	next, _, err := askBlockEditTree(s.searchesOf(ctx), tree, blockID, edit)
	if err != nil || next.EqualWithBlockIDs(tree) {
		return
	}
	s.spellSeededBeforeLock(ctx, artifactID, pathAskBlock, next)
}

// SpellRebuildBeforeLock spells, into ctx's run, the seed a rebuild of artifactID writes
// (RebuildDocument): of markdown as a new document's seed is spelled, or, for none, of the latest
// version's markdown with no bound. A closed issue's rebuild writes the close's ask states into
// that tree under the lock, which this build does not read.
func (s *Service) SpellRebuildBeforeLock(ctx context.Context, artifactID string, markdown *string) {
	if markdown != nil {
		tree, err := s.searchesOf(ctx).parseInput(*markdown)
		if err != nil {
			return
		}
		_, _, _, _ = s.seedInForm(ctx, artifactID, pathRebuild, tree)
		return
	}
	var latest string
	if err := s.store.Pool.QueryRow(ctx, `
		select v.markdown from artifact_versions v where v.artifact_id = $1
		order by v.number desc limit 1
	`, artifactID).Scan(&latest); err != nil {
		return
	}
	tree, err := uploadedInput(s.searchesOf(ctx).memo().ParseRendering(latest))
	if err != nil {
		return
	}
	_, _, _ = s.spelledSeed(ctx, artifactID, pathRebuild, pmdoc.Form{}, tree)
}

// spellSeededBeforeLock spells tree, a write's whole tree of artifactID, into ctx's run, with the
// latest version's seeds, in the form the write's first run writes it in (spellWrite).
func (s *Service) spellSeededBeforeLock(ctx context.Context, artifactID, path string, tree *pmdoc.Node) {
	if s.seedsBeforeLock(ctx, artifactID).seed(tree) != nil {
		return
	}
	_, _ = s.spellInRun(ctx, artifactID, path, pmdoc.Form{}, tree)
}

// treeBeforeLock is artifactID's tree as it stands, read with no lock held, and whether its room
// keeps a rendering of it, which a write's fork of the room takes in place of rendering the tree
// before the write (warmFork, applyLiveOperationIn): the resident room's tree, read in memory,
// else the stored document's, read on the pool that owns loads (storedTree), whose connection
// goes back before the tree is spelled, which no room's rendering stands for (coldFork).
func (s *Service) treeBeforeLock(ctx context.Context, artifactID string) (*pmdoc.Node, bool, error) {
	live := s.srv.GetDoc(artifactID)
	if live == nil {
		tree, err := s.storedTree(ctx, artifactID)
		return tree, false, err
	}
	rendering := s.renderingOf(live)
	var snapshot *pmdoc.Node
	var readErr error
	kept := false
	if err := s.readLive(live, func(view *crdt.ApplyView, fragment *crdt.YXmlFragment) {
		snapshot, readErr = pmdoc.ReadOwnedInView(view, fragment)
		kept = rendering != nil && rendering.rendering != nil
	}); err != nil {
		return nil, false, err
	}
	valid, err := validOwnedTree(snapshot, readErr)
	if err != nil {
		return nil, false, err
	}
	return valid.Node(), kept, nil
}

// renderBeforeLock renders tree, artifactID's as treeBeforeLock read it, through the write's memo
// where its room keeps no rendering (kept), as the write's operation renders the document before
// it then (applyLiveOperationIn).
func (s *Service) renderBeforeLock(ctx context.Context, tree *pmdoc.Node, kept bool) {
	if !kept {
		_, _, _ = s.searchesOf(ctx).documentMarkdown(tree)
	}
}

// seedsBeforeLock is the seeds of artifactID's latest stored version, read on a pooled connection
// returned before the read answers: none where the document has no version or the read fails.
func (s *Service) seedsBeforeLock(ctx context.Context, artifactID string) *storedSeeds {
	var markdown string
	err := s.store.Pool.QueryRow(ctx, `
		select v.markdown from artifact_versions v where v.artifact_id = $1
		order by v.number desc limit 1
	`, artifactID).Scan(&markdown)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	seeds := seedsOf(markdown)
	return &seeds
}
