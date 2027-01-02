package docs

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type preloadedEdit struct {
	artifactID string
	loaded     LoadedDocument
	room       *roomInstance
	seq        uint64
	commits    *commitFollower
	read       markedTree
	rendered   *pmdoc.RenderedDocument
	text       summedText
	unstored   roomPoint
	foldFirst  bool
	again      accesslog.EditCase
}

type summedText struct {
	markdown string
	sha256   []byte
}

func (e *preloadedEdit) drop(again accesslog.EditCase) {
	e.unfollow()
	*e = preloadedEdit{artifactID: e.artifactID, foldFirst: e.foldFirst, again: again}
}

func (e *preloadedEdit) unfollow() {
	if e.commits != nil {
		e.commits.stop()
	}
	e.commits = nil
}

func (e *preloadedEdit) take() preloadedEdit {
	taken := *e
	e.commits = nil
	e.drop("")
	return taken
}

func (e *preloadedEdit) overtakenByInstall() bool {
	return e.read.tree.Node() != nil && e.read.schema != pmdoc.ServedSchema()
}

type markedTree struct {
	tree   pmdoc.ValidDocument
	schema pmdoc.Schema
}

type preloadedEditKey struct{}

// LoadBeforeLock is what an edit of artifactID prepares in its turn, before its transaction
// (store.Pool.BeginInTurnLoading), and the context in which the edit's ApplyOps finds it. The edit
// locks owner. The document that is open in this process takes the rows stored after its own, and
// the edit copies it; without an open one that reaches the stored head, the edit loads and renders
// the stored document. It then reads the document's tree. Where nothing says that an open document's
// text reads back as the document, as after a person typed, the edit reads the whole text back here.
// An open document that holds an update which waits for a missing one is copied under the lock. Where
// the edit's own load finds no document that an edit can own, the edit folds the stored history
// instead.
//
// An opening that runs again keeps what the edit prepared, and ApplyOps takes in what came since.
// ApplyOps writes into that document, so a second run of the edit itself loads its own. The copy of
// an open document follows that document's commits until ApplyOps takes the copy or ctx ends, but at
// most 1 MiB of them. After more, and where another document is open than the copied one, ApplyOps asks
// the open document for what the copy lacks. The copy serves after its room has closed too, if the
// store took all that the room held at the copy. Where that document is open and the store lacks some
// of it, the edit stores that first.
//
// The load waits for the close of a room that failed, because an operation inside a transaction is
// refused until that close has ended: the close takes the lock that the transaction holds.
func (s *Service) LoadBeforeLock(ctx context.Context, artifactID string, owner store.Owner) (context.Context, store.TurnLoad) {
	edit, waited, following := &preloadedEdit{artifactID: artifactID}, &openRoomWaited{}, ctx
	ctx = context.WithValue(ctx, preloadedEditKey{}, edit)
	return context.WithValue(ctx, openRoomWaitedKey{}, waited), store.TurnLoad{
		Owner: owner,
		Key:   artifactID,
		Load: func(ctx context.Context) error {
			defer s.hooks.parkBeforeLock(s.logger, artifactID)
			s.noteDocumentOpen(ctx, artifactID)
			if err := s.awaitRoomRecovery(ctx, artifactID); err != nil {
				return err
			}
			if live := s.openRoomReady(ctx, artifactID, waited); live != nil && s.copyOpen(following, edit, live) {
				return nil
			}
			loaded, err := func() (LoadedDocument, error) {
				defer accesslog.EditOf(ctx).Load()()
				loaded, err := s.persistence.LoadForEdit(ctx, artifactID, crdt.NewClientID())
				if err != nil || loaded.Doc != nil {
					return loaded, err
				}
				edit.foldFirst = true
				return s.foldedDocument(ctx, artifactID, crdt.NewClientID())
			}()
			if err != nil {
				return s.failedBeforeLock(ctx, artifactID, err)
			}
			edit.loaded = loaded
			s.readPreloaded(edit)
			return nil
		},
		Forget: func() {
			edit.drop("")
			*edit = preloadedEdit{}
		},
	}
}

func (s *Service) failedBeforeLock(ctx context.Context, artifactID string, err error) error {
	err = clientEndedLoad(ctx, err)
	if blamesDocument(err) {
		s.log().Warn("dispatch: the load before a document edit's lock failed", "room", artifactID, "error", roomFailureClass(err), roomFailureSQLState(err))
	}
	return editLoadError(err)
}

func (s *Service) openRoomReady(ctx context.Context, room string, waited *openRoomWaited) *crdt.Doc {
	live := s.srv.GetDoc(room)
	if live == nil {
		return nil
	}
	rooms, err := s.store.Pool.Rooms()
	ready := false
	if err == nil {
		ready, err = s.readyOpenRoom(ctx, rooms, room, live, waited, "before the edit's lock", func(wait context.Context) (catchUpOutcome, error) {
			return s.catchUpRoomFromPool(ctx, wait, rooms, room, live)
		})
	}
	if err != nil && ctx.Err() == nil {
		s.log().Warn("dispatch: load a document again for an edit, because its open room did not reach the stored head", "room", room, "error", roomFailureClass(err), roomFailureSQLState(err))
	}
	if !ready {
		return nil
	}
	return live
}

func preloadedEditOf(ctx context.Context, artifactID string) *preloadedEdit {
	if edit, ok := ctx.Value(preloadedEditKey{}).(*preloadedEdit); ok && edit.artifactID == artifactID {
		return edit
	}
	return nil
}

func carriesLoadedDocument(ctx context.Context, artifactID string) bool {
	edit := preloadedEditOf(ctx, artifactID)
	return edit != nil && edit.loaded.Doc != nil && edit.room == nil
}

func (s *Service) copyOpen(ctx context.Context, edit *preloadedEdit, live *crdt.Doc) (open bool) {
	room, rendering := s.instanceOf(live), s.renderingOf(live)
	if room == nil || rendering == nil {
		return false
	}
	commits := rendering.follow(maxFollowedBytes)
	s.commitHooks.openCopyFollows(edit.artifactID)
	var seq uint64
	loaded := LoadedDocument{Stamp: DocumentStamp{Version: room.cursor.heldInDocument()}, Generation: room.cursor.historyGeneration()}
	var laid *layoutRendering
	var kept keptBlocks
	live.View(func(view *crdt.ApplyView) {
		seq, laid = rendering.seq, rendering.withSettledReading()
		kept = rendering.keptTree()
		loaded.Doc = view.Clone(forkOptions(crdt.NewClientID())...)
	})
	if parks(loaded.Doc) {
		commits.stop()
		edit.foldFirst = true
		edit.drop(accesslog.EditWaitingUpdate)
		return true
	}
	context.AfterFunc(ctx, commits.stop)
	edit.loaded, edit.room, edit.seq, edit.commits = loaded, room, seq, commits
	read, err := s.readKeepingTree(loaded.Doc, kept)
	read.tree = read.tree.WithDistinctBlockIDs()
	if err != nil {
		return true
	}
	edit.read = read
	if laid.madeUnder(read.schema) {
		edit.rendered = laid.of(read.tree.Node())
	} else if rendered, err := renderedDocumentOf(read.schema, read.tree); err == nil {
		edit.rendered = rendered
	}
	if rendered := edit.rendered; rendered != nil {
		if !rendered.Layout.Reading().Known() {
			rendered.Layout = rendered.Layout.WithReading(pmdoc.ReadWhole(rendered.Tree, rendered.Markdown))
		}
		sum := pmdoc.TextSum(rendered.Markdown)
		edit.text = summedText{markdown: rendered.Markdown, sha256: sum[:]}
	}
	return true
}

func (s *Service) readMarkedTree(doc *crdt.Doc) (markedTree, error) {
	schema := pmdoc.ServedSchema()
	tree, err := s.readForkTree(doc)
	return markedTree{tree: tree, schema: schema}, err
}

func (s *Service) readForEdit(doc *crdt.Doc) (markedTree, error) {
	read, err := s.readMarkedTree(doc)
	read.tree = read.tree.WithDistinctBlockIDs()
	return read, err
}

func (s *Service) readPreloaded(edit *preloadedEdit) {
	edit.read, edit.rendered = markedTree{}, nil
	read, err := s.readForEdit(edit.loaded.Doc)
	if err != nil {
		return
	}
	edit.read = read
	if rendered, err := renderedDocumentOf(read.schema, read.tree); err == nil {
		reading := edit.loaded.reading.Of(rendered.Markdown)
		rendered.Layout = rendered.Layout.WithReading(reading)
		edit.rendered = rendered
		if reading.Known() {
			edit.text = summedText{markdown: rendered.Markdown, sha256: edit.loaded.reading.TextSHA256}
		}
	}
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
	if after, runs, err := renderedAfter(rendered, read.schema, read.tree); err == nil {
		after.Layout = after.Layout.WithReading(rendered.ReadChanges(after, runs, nil))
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

func (s *Service) catchUpOpen(edit *preloadedEdit, live *crdt.Doc) (roomPoint, pointRead, error) {
	if edit.loaded.Doc == nil {
		return roomPoint{}, pointRead{}, nil
	}
	instance, rendering := s.instanceOf(live), s.renderingOf(live)
	switch {
	case instance == nil || rendering == nil || instance.cursor.historyGeneration() != edit.loaded.Generation:
		edit.drop(accesslog.EditReplacedHistory)
		return roomPoint{}, pointRead{}, nil
	case edit.room != nil && edit.room != instance && !edit.room.storedThrough(edit.seq):
		edit.drop(accesslog.EditUnstoredText)
		return roomPoint{}, pointRead{}, nil
	}
	stored := instance.cursor.heldInDocument()
	point, read, updates, whole, err := s.changesSince(edit, live)
	if err != nil {
		return roomPoint{}, pointRead{}, err
	}
	if whole {
		if read.rendering != nil && edit.rendered != nil && !edit.rendered.Layout.Reading().Known() {
			edit.rendered = nil
		}
		whole, _ = edit.bringForward(func(doc *crdt.Doc) (bool, error) {
			for _, update := range updates {
				if err := crdt.ApplyUpdateV1With(doc, update, nil, crdt.WithoutFormatCleanup()); err != nil {
					return false, err
				}
			}
			return !parks(doc), nil
		})
		if after := edit.rendered; after != nil && read.rendering.madeUnder(after.Schema) && read.rendering.markdown == after.Markdown {
			read.rendering = read.rendering.withReading(after.Layout.Reading())
		}
	}
	if !whole {
		edit.drop(accesslog.EditWaitingUpdate)
		return roomPoint{}, pointRead{}, nil
	}
	edit.unfollow()
	edit.loaded.Stamp, edit.room, edit.seq = DocumentStamp{Version: stored}, instance, point.seq
	read.mark.noPendingDeletes = true
	return point, read, nil
}

func (s *Service) changesSince(edit *preloadedEdit, live *crdt.Doc) (point roomPoint, read pointRead, updates [][]byte, whole bool, err error) {
	if edit.commits != nil && edit.room == s.instanceOf(live) {
		if point, read, err = s.pointNow(edit.artifactID, live); err != nil {
			return roomPoint{}, pointRead{}, nil, false, err
		}
		if updates, whole = edit.commits.between(edit.seq, point.seq); whole {
			return point, read, updates, true, nil
		}
	}
	return s.differenceFrom(edit, live)
}

func (s *Service) differenceFrom(edit *preloadedEdit, live *crdt.Doc) (point roomPoint, read pointRead, updates [][]byte, whole bool, err error) {
	commits := s.renderingOf(live).follow(math.MaxInt)
	defer commits.stop()
	from, _, err := s.pointNow(edit.artifactID, live)
	if err != nil || parks(live) {
		return roomPoint{}, pointRead{}, nil, false, err
	}
	difference := crdt.EncodeStateAsUpdateV1(live, edit.loaded.Doc.StateVector())
	s.commitHooks.differenceTaken(edit.artifactID, len(difference))
	if point, read, err = s.pointNow(edit.artifactID, live); err != nil {
		return roomPoint{}, pointRead{}, nil, false, err
	}
	updates, whole = commits.between(from.seq, point.seq)
	return point, read, append([][]byte{difference}, updates...), whole, nil
}

func (s *Service) returnCopy(ctx context.Context, write *liveWrite) {
	edit := preloadedEditOf(ctx, write.artifactID)
	if edit == nil || write.copied.loaded.Doc != write.fork {
		return
	}
	*edit = write.copied
	edit.read = write.prepared
	if tree := write.prepared.tree.Node(); tree != nil {
		if rendered := write.renderingOf(tree); rendered != nil && rendered.Schema == write.prepared.schema {
			edit.rendered = rendered
		}
	}
}

const (
	maxFollowedBytes    = 1 << 20
	followedCommitBytes = 32
)

type commitFollower struct {
	rendering *roomRendering
	commits   []followedCommit
	bytes     int
	limit     int
	lost      bool
}

type followedCommit struct {
	seq    uint64
	update []byte
}

func (r *roomRendering) follow(limit int) *commitFollower {
	follower := &commitFollower{rendering: r, limit: limit}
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
	if noted && len(commit.Parked) == 0 && len(commit.Guarded) == 0 && f.bytes <= f.limit {
		f.commits = append(f.commits, followedCommit{seq: seq, update: commit.Update})
		return
	}
	f.commits, f.lost = nil, true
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
	edit := preloadedEditOf(ctx, write.artifactID)
	if edit == nil || edit.loaded.Doc == nil {
		return nil, nil
	}
	if edit.room != nil {
		if !edit.room.storedThrough(edit.seq) {
			if !s.canStoreThrough(edit) {
				s.loadAgain(edit, accesslog.EditUnstoredText)
				return nil, nil
			}
			edit.unstored = roomPoint{cursor: &edit.room.cursor, seq: edit.seq}
		}
		edit.unfollow()
		edit.room = nil
	}
	tx, _ := txFromContext(ctx)
	stand := roomStand{through: edit.loaded.Stamp.Version, generation: edit.loaded.Generation}
	var bounds storedBounds
	added, err := edit.bringForward(func(doc *crdt.Doc) (added bool, err error) {
		defer accesslog.EditOf(ctx).Load()()
		bounds, added, err = caughtUp(ctx, tx, write.artifactID, stand, doc)
		return added, err
	})
	if err != nil {
		return nil, err
	}
	switch {
	case bounds.generation > stand.generation || bounds.high < stand.through:
		s.loadAgain(edit, accesslog.EditReplacedHistory)
		return nil, nil
	case storedHistoryReplaced(stand, bounds):
		s.loadAgain(edit, accesslog.EditCompactedHistory)
		return nil, nil
	case !added || (!edit.foldFirst && !s.editCanOwn(edit.loaded.Doc)):
		edit.foldFirst = true
		s.loadAgain(edit, accesslog.EditUnfitUpdate)
		return nil, nil
	}
	edit.loaded.Stamp, edit.loaded.Generation = DocumentStamp{Version: bounds.high}, bounds.generation
	return edit, nil
}

func (s *Service) loadedUnderLock(ctx context.Context, write *liveWrite) (LoadedDocument, error) {
	line := accesslog.EditOf(ctx)
	edit := preloadedEditOf(ctx, write.artifactID)
	if edit != nil {
		line.WorkedAgain(edit.again)
	}
	if edit == nil || !edit.foldFirst {
		var document LoadedDocument
		line.LoadsUnderLock()
		err := whileLoading(ctx, func() (err error) {
			document, err = s.persistence.LoadForEdit(ctx, write.artifactID, write.clientID)
			return err
		})
		if err != nil || document.Doc != nil {
			return document, err
		}
		if edit != nil {
			edit.foldFirst = true
		}
	}
	line.LoadsUnderLock()
	folded, err := s.foldedDocument(ctx, write.artifactID, write.clientID)
	if err == nil {
		s.commitHooks.coldForkDecoded(write.artifactID)
	}
	return folded, err
}

var errFoldDoesNotDecode = errors.New("decode live document")

func (s *Service) foldedDocument(ctx context.Context, artifactID string, client crdt.ClientID) (LoadedDocument, error) {
	loaded, err := s.loadForWrite(ctx, artifactID)
	if err != nil {
		return LoadedDocument{}, err
	}
	fork, err := buildFork(client, loaded.Update)
	if err != nil {
		return LoadedDocument{}, fmt.Errorf("%w: %w", errFoldDoesNotDecode, err)
	}
	return LoadedDocument{Doc: fork, Stamp: DocumentStamp{Version: int64(loaded.Version)}, Generation: loaded.Generation}, nil
}

func (s *Service) editCanOwn(doc *crdt.Doc) bool {
	return eligibleEditDocument(doc, min(s.maxPendingItems, maxUpdateItems))
}

func (s *Service) loadAgain(edit *preloadedEdit, why accesslog.EditCase) {
	edit.foldFirst = edit.foldFirst || !s.editCanOwn(edit.loaded.Doc)
	edit.drop(why)
}

func (s *Service) canStoreThrough(edit *preloadedEdit) bool {
	live := s.srv.GetDoc(edit.artifactID)
	if live == nil || s.instanceOf(live) != edit.room {
		return false
	}
	rendering := s.renderingOf(live)
	if rendering == nil {
		return false
	}
	if s.drainReadPoint(edit.artifactID, rendering, edit.seq) {
		s.scheduleSettle(edit.artifactID)
	}
	return edit.room.canStoreThrough(edit.seq)
}

func (s *Service) storeCopiedText(ctx context.Context, write *liveWrite, edit *preloadedEdit) error {
	if edit.unstored.cursor == nil {
		return nil
	}
	tx, _ := txFromContext(ctx)
	write.point = edit.unstored
	err := ledgerFrom(ctx).flushThrough(ctx, tx, write.artifactID, edit.unstored)
	write.point, edit.unstored = roomPoint{}, roomPoint{}
	if err != nil {
		return fmt.Errorf("store the text of an edit's copy ahead of the edit: %w", err)
	}
	return nil
}

func editLoadError(err error) error {
	if errors.Is(err, errFoldDoesNotDecode) {
		return fmt.Errorf("%w: %w", ErrDocumentUnloadable, err)
	}
	if !blamesDocument(err) || errors.Is(err, ErrDocumentUnloadable) || errors.Is(err, ErrServiceUnavailable) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrServiceUnavailable, err)
}
