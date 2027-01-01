package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

type preloadedEdit struct {
	artifactID string
	loaded     LoadedDocument
	room       *roomInstance
	seq        uint64
	commits    *commitFollower
	read       markedTree
	rendered   *pmdoc.RenderedDocument
	names      mentions.Names
	foldFirst  bool
}

type markedTree struct {
	tree   pmdoc.ValidDocument
	schema pmdoc.Schema
}

type preloadedEditKey struct{}

// LoadBeforeLock is what an edit of artifactID prepares in its turn, before its transaction
// (store.Pool.BeginInTurnLoading), and the context in which the edit's ApplyOps finds it. The edit
// locks owner. It loads and renders the stored document, or copies the one that is open in this
// process, reads its tree, and searches its text for references. An open document that cannot be
// copied yet has nothing to load, and the edit copies it under the lock. Where the stored history
// leaves no document that an edit can own, the locked load folds that history without trying the
// edit's load again.
//
// An opening that runs again keeps what the edit prepared, and ApplyOps takes in what came since.
// ApplyOps writes into that document, so a second run of the edit itself loads its own. The copy of
// an open document follows that document's commits, at most 1 MiB of them, until ApplyOps takes the
// copy or ctx ends. It serves after its room has closed too, if the store took all that the room held
// at the copy.
func (s *Service) LoadBeforeLock(ctx context.Context, artifactID string, owner store.Owner) (context.Context, store.TurnLoad) {
	edit, following := &preloadedEdit{artifactID: artifactID}, ctx
	return context.WithValue(ctx, preloadedEditKey{}, edit), store.TurnLoad{
		Owner: owner,
		Key:   artifactID,
		Needed: func() bool {
			live := s.noteDocumentOpen(ctx, artifactID)
			return live == nil || s.cursorOf(live) != nil && s.renderingOf(live) != nil
		},
		Load: func(ctx context.Context) error {
			defer s.hooks.parkBeforeLock(s.logger, artifactID)
			if live := s.srv.GetDoc(artifactID); live != nil {
				s.copyOpen(following, edit, live)
				return nil
			}
			loaded, err := func() (LoadedDocument, error) {
				defer accesslog.EditOf(ctx).Load()()
				return s.persistence.LoadForEdit(ctx, artifactID, crdt.NewClientID())
			}()
			if err != nil {
				err = clientEndedLoad(ctx, err)
				if blamesDocument(err) {
					s.log().Warn("dispatch: the load before a document edit's lock failed", "room", artifactID, "error", roomFailureClass(err), roomFailureSQLState(err))
				}
				return editLoadError(err)
			}
			edit.loaded, edit.foldFirst = loaded, loaded.Doc == nil
			if !edit.foldFirst {
				s.readPreloaded(edit)
			}
			return nil
		},
		Forget: func() { *edit = preloadedEdit{} },
	}
}

func (s *Service) copyOpen(ctx context.Context, edit *preloadedEdit, live *crdt.Doc) {
	room, rendering := s.instanceOf(live), s.renderingOf(live)
	if room == nil || rendering == nil {
		return
	}
	commits := rendering.follow()
	s.commitHooks.openCopyFollows(edit.artifactID)
	var seq uint64
	loaded := LoadedDocument{Stamp: DocumentStamp{Version: room.cursor.heldInDocument()}, Generation: room.cursor.historyGeneration()}
	var laid *layoutRendering
	live.View(func(view *crdt.ApplyView) {
		seq, laid = rendering.seq, rendering.withSettledReading()
		loaded.Doc = view.Clone(forkOptions(crdt.NewClientID())...)
	})
	if parks(loaded.Doc) {
		commits.stop()
		return
	}
	context.AfterFunc(ctx, commits.stop)
	edit.loaded, edit.room, edit.seq, edit.commits = loaded, room, seq, commits
	read, err := s.readMarkedTree(loaded.Doc)
	if err != nil {
		return
	}
	edit.read = read
	if laid.madeUnder(read.schema) {
		edit.rendered = laid.of(read.tree.Node())
		edit.names = s.searchNames(edit.rendered)
	}
}

func (s *Service) readMarkedTree(doc *crdt.Doc) (markedTree, error) {
	schema := pmdoc.ServedSchema()
	tree, err := s.readForkTree(doc)
	return markedTree{tree: tree, schema: schema}, err
}

func (s *Service) readPreloaded(edit *preloadedEdit) {
	edit.read, edit.rendered = markedTree{}, nil
	read, err := s.readMarkedTree(edit.loaded.Doc)
	if err != nil {
		return
	}
	edit.read = read
	if rendered, err := renderedDocumentOf(read.schema, read.tree); err == nil {
		rendered.Layout = rendered.Layout.WithReading(edit.loaded.reading.Of(rendered.Markdown))
		edit.rendered, edit.names = rendered, s.searchNames(rendered)
	}
}

func (s *Service) searchNames(rendered *pmdoc.RenderedDocument) mentions.Names {
	ends := rendered.Layout.BlockEnds()
	if ends == nil {
		return mentions.Names{}
	}
	return mentions.SearchNames(rendered.Markdown, ends, s.origins)
}

func (e *preloadedEdit) bringForward(apply func(doc *crdt.Doc) (bool, error)) (bool, error) {
	doc := e.loaded.Doc
	fragment := doc.GetXmlFragment(fragmentName)
	kept := e.read.blocksOf(fragment)
	changed := false
	var blocks noteScratch
	doc.SetCommitNote(func(txn *crdt.Transaction, _ *crdt.ApplyView) any {
		for _, kind := range txn.ChangedTypes() {
			block, under := blocks.topLevelBlock(fragment, kind)
			changed = changed || under
			delete(kept, block)
		}
		return nil
	})
	applied, err := apply(doc)
	doc.SetCommitNote(nil)
	if err != nil || !applied {
		return false, err
	}
	if !changed || e.read.tree.Node() == nil {
		return true, nil
	}
	read, rendered := e.read, e.rendered
	e.read, e.rendered = markedTree{}, nil
	if read.tree, err = pmdoc.ReadUnsharedAfter(read.tree, fragment, func(block *crdt.YXmlElement) *pmdoc.Node { return kept[block] }); err != nil {
		return true, nil
	}
	e.read = read
	if rendered == nil {
		return true, nil
	}
	if after, _, err := renderedAfter(rendered, read.schema, read.tree); err == nil {
		e.rendered = after
	}
	return true, nil
}

func (m markedTree) blocksOf(fragment *crdt.YXmlFragment) map[crdt.SharedType]*pmdoc.Node {
	tree := m.tree.Node()
	if tree == nil {
		return nil
	}
	children := fragment.Children()
	if len(children) != len(tree.Children) {
		return nil
	}
	blocks := make(map[crdt.SharedType]*pmdoc.Node, len(children))
	for index, child := range children {
		block, element := child.(*crdt.YXmlElement)
		if !element {
			return nil
		}
		blocks[block] = tree.Children[index]
	}
	return blocks
}

func (e *preloadedEdit) prepared() (markedTree, *pmdoc.RenderedDocument) {
	if e.read.schema != pmdoc.ServedSchema() {
		return markedTree{}, nil
	}
	return e.read, e.rendered
}

const (
	historySizeLimit   = 250 * time.Millisecond
	storedHistoryBytes = `select coalesce(sum(octet_length(update)), 0) from doc_updates where artifact_id = $1`
)

// StoredHistoryBytes answers the size of artifactID's stored history, for the request line of an
// edit. It reads on pool in a transaction of its own, and PostgreSQL ends the read after 250 ms, so
// a slow read holds up no edit for longer. The wait for a connection of pool, and the preparation of
// the statement on a connection that has not run it yet, come before that limit.
func (s *Service) StoredHistoryBytes(ctx context.Context, pool *store.Pool, artifactID string) (int64, error) {
	var bytes int64
	batch := &pgx.Batch{}
	store.QueueBoundedRead(batch, s.historySizeLimit)
	batch.Queue(storedHistoryBytes, artifactID).QueryRow(func(row pgx.Row) error { return row.Scan(&bytes) })
	if err := pool.SendBatch(ctx, batch).Close(); err != nil {
		return 0, fmt.Errorf("read the size of a stored history: %w", err)
	}
	return bytes, nil
}

func preloadedFor(ctx context.Context, write *liveWrite) *preloadedEdit {
	edit, ok := ctx.Value(preloadedEditKey{}).(*preloadedEdit)
	if !ok || edit.artifactID != write.artifactID || edit.loaded.Doc == nil {
		return nil
	}
	return edit
}

func (s *Service) catchUpOpen(edit *preloadedEdit, live *crdt.Doc) (roomPoint, pointRead, error) {
	if edit.room == nil || edit.room != s.instanceOf(live) {
		edit.drop()
		return roomPoint{}, pointRead{}, nil
	}
	point, read, err := s.pointNow(edit.artifactID, live)
	if err != nil {
		return roomPoint{}, pointRead{}, err
	}
	commits, followed := edit.commits.between(edit.seq, point.seq)
	if followed {
		edit.rendered = nil
		followed, _ = edit.bringForward(func(doc *crdt.Doc) (bool, error) {
			for _, commit := range commits {
				if err := crdt.ApplyUpdateV1With(doc, commit, nil, crdt.WithoutFormatCleanup()); err != nil {
					return false, err
				}
			}
			return !parks(doc), nil
		})
	}
	if !followed {
		edit.drop()
		return roomPoint{}, pointRead{}, nil
	}
	edit.seq = point.seq
	read.mark.noPendingDeletes = true
	return point, read, nil
}

func (e *preloadedEdit) drop() {
	if e.commits != nil {
		e.commits.stop()
	}
	*e = preloadedEdit{}
}

const (
	maxFollowedBytes    = 1 << 20
	followedCommitBytes = 32
)

type commitFollower struct {
	rendering *roomRendering
	commits   []followedCommit
	bytes     int
	lost      bool
}

type followedCommit struct {
	seq    uint64
	update []byte
}

func (r *roomRendering) follow() *commitFollower {
	follower := &commitFollower{rendering: r}
	r.deliver.Lock()
	defer r.deliver.Unlock()
	r.followers = append(r.followers, follower)
	return follower
}

func (f *commitFollower) stop() {
	f.rendering.deliver.Lock()
	defer f.rendering.deliver.Unlock()
	f.leave()
}

func (f *commitFollower) leave() {
	f.rendering.followers = slices.DeleteFunc(f.rendering.followers, func(other *commitFollower) bool { return other == f })
	f.commits, f.lost = nil, true
}

func (f *commitFollower) take(commit crdt.LoggedUpdate, seq uint64, noted bool) {
	if f.lost || seq == 0 && len(commit.Parked) == 0 && len(commit.Guarded) == 0 {
		return
	}
	f.bytes += len(commit.Update) + followedCommitBytes
	if !noted || len(commit.Parked) > 0 || len(commit.Guarded) > 0 || f.bytes > maxFollowedBytes {
		f.commits, f.lost = nil, true
		return
	}
	f.commits = append(f.commits, followedCommit{seq: seq, update: commit.Update})
}

func (f *commitFollower) between(after, through uint64) (updates [][]byte, whole bool) {
	f.rendering.deliver.Lock()
	defer f.rendering.deliver.Unlock()
	defer f.leave()
	if f.lost {
		return nil, after == through
	}
	for _, commit := range f.commits {
		if commit.seq <= after {
			continue
		}
		if commit.seq > through || commit.seq != after+1 {
			break
		}
		updates, after = append(updates, commit.update), commit.seq
	}
	return updates, after == through
}

func (s *Service) preloaded(ctx context.Context, write *liveWrite) (*preloadedEdit, error) {
	edit := preloadedFor(ctx, write)
	if edit == nil {
		return nil, nil
	}
	if edit.room != nil {
		if !edit.room.storedThrough(edit.seq) {
			edit.drop()
			return nil, nil
		}
		edit.commits.stop()
		edit.room = nil
	}
	tx, _ := txFromContext(ctx)
	stand := roomStand{through: edit.loaded.Stamp.Version, generation: edit.loaded.Generation}
	var bounds storedBounds
	kept, err := edit.bringForward(func(doc *crdt.Doc) (kept bool, err error) {
		defer accesslog.EditOf(ctx).Load()()
		bounds, kept, err = caughtUp(ctx, tx, write.artifactID, stand, doc, min(s.maxPendingItems, maxUpdateItems))
		return kept, err
	})
	if err != nil {
		return nil, err
	}
	if !kept {
		*edit = preloadedEdit{}
		return nil, nil
	}
	edit.loaded.Stamp, edit.loaded.Generation = DocumentStamp{Version: bounds.high}, bounds.generation
	return edit, nil
}

func foldsFirst(ctx context.Context, artifactID string) bool {
	edit, ok := ctx.Value(preloadedEditKey{}).(*preloadedEdit)
	return ok && edit.artifactID == artifactID && edit.foldFirst
}

func editLoadError(err error) error {
	if !blamesDocument(err) || errors.Is(err, ErrDocumentUnloadable) || errors.Is(err, ErrServiceUnavailable) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrServiceUnavailable, err)
}
