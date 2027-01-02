package docs

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func (s *Service) warmLiveDocument(ctx context.Context, artifactID string) error {
	err := s.whileRoomLoads(ctx, artifactID, func() error {
		return s.srv.Apply(ctx, artifactID, func(_ *crdt.Doc, _ func(func(*crdt.Transaction))) {})
	})
	if err != nil && !errors.Is(err, websocket.ErrNoChanges) {
		return err
	}
	return nil
}

func (s *Service) captureLiveTextAndAuthors(ctx context.Context, room string, actor *model.Actor) (renderedTree, authorCapture, error) {
	tx, _ := txFromContext(ctx)
	if write := joinedLiveWrite(ctx, room); write != nil {
		return s.captureWrite(ctx, tx, room, write, actor)
	}
	if _, err := s.joinRead(ctx, room); err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	if err := s.warmLiveDocument(ctx, room); err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	s.serviceSeams.runAfterReadWarm(room)
	history, deletes, err := historyHeadUnderDocumentLock(ctx, tx, room)
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	state := s.lockState(room)
	through := state.creditSeq.Load()
	s.unlockState(room, state)
	s.serviceSeams.runAfterCaptureAuthorsTake(room)
	fromStore, err := s.closedIssueCommentAnchor(ctx, tx, room)
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	if fromStore {
		if live := s.residentRoomAt(room, deletes); live != nil {
			if _, err := s.roomBehindHead(ctx, room, live, history); err != nil {
				return renderedTree{}, authorCapture{}, err
			}
		}
	}
	var read []byte
	var point roomPoint
	offHistory := false
	if !fromStore {
		if err := s.residentCursorResolved(ctx, room); err != nil {
			return renderedTree{}, authorCapture{}, err
		}
		var readErr error
		err = s.whileRoomLoads(ctx, room, func() error {
			return s.srv.Apply(ctx, room, func(live *crdt.Doc, _ func(func(*crdt.Transaction))) {
				if s.closeStaleRoom(room, s.instanceOf(live), deletes) {
					fromStore = true
					return
				}
				if cursor := s.cursorOf(live); cursor != nil && (roomOffHistory(cursor.stand(), history) || cursor.droppedRefusal()) {
					fromStore = true
					offHistory = history.generation > cursor.historyGeneration()
					return
				}
				read, point, _, readErr = s.readPoint(room, live)
				if readErr == nil && point.cursor.droppedRefusal() {
					read, point, fromStore = nil, roomPoint{}, true
				}
			})
		})
		if offHistory {
			s.catchUps.request(room, catchUpAsked)
		}
		if readErr != nil {
			return renderedTree{}, authorCapture{}, readErr
		}
		if err != nil && !errors.Is(err, websocket.ErrNoChanges) {
			return renderedTree{}, authorCapture{}, fmt.Errorf("warm live document: %w", err)
		}
	}
	if !fromStore {
		if err := s.storeRoomAhead(ctx, tx, room, state, point, "a version"); err != nil {
			return renderedTree{}, authorCapture{}, err
		}
	}
	render := func() (renderedTree, error) {
		if fromStore {
			return renderStorable(ctx, tx, room, func() (*pmdoc.Node, error) { return s.storedTree(ctx, room) })
		}
		return renderStorable(ctx, tx, room, func() (*pmdoc.Node, error) { return stateTree(read) })
	}
	rendered, err := render()
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	stored, err := transactionHistoryHead(ctx, tx, room)
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	bound := s.readCreditBound(ctx, room, through, point)
	capture, err := s.capturePendingAuthors(ctx, tx, room, nil, actor, bound)
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	if fromStore {
		capture = capture.withoutInflight(nil, actor)
	}
	rendered.head, rendered.again = &stored.head, render
	return rendered, capture, nil
}

func renderStorable(ctx context.Context, tx pgx.Tx, artifactID string, read func() (*pmdoc.Node, error)) (renderedTree, error) {
	schema := pmdoc.ServedSchema()
	tree, err := read()
	if err != nil {
		return renderedTree{}, err
	}
	storable, err := storableVersionTree(ctx, tx, artifactID, tree)
	if err != nil {
		return renderedTree{}, err
	}
	markdown, offsets, err := documentMarkdownWithOffsets(storable)
	if err != nil {
		return renderedTree{}, err
	}
	return renderedTree{tree: storable, markdown: markdown, offsets: offsets, schema: schema, otherTree: storable != tree}, nil
}

func storableVersionTree(ctx context.Context, tx pgx.Tx, artifactID string, tree *pmdoc.Node) (*pmdoc.Node, error) {
	// kept for one release: stored-ask-state
	withAsk, err := keptAskBlocks(ctx, tx, artifactID, tree)
	if err != nil {
		return tree, err
	}
	return withAskBlocks(tree, func(node *pmdoc.Node) (*pmdoc.Node, bool) {
		taken := attributesOf(node)
		strip := withoutStoredAskAttributes
		// kept for one release: stored-ask-state
		if withAsk[node.ID()] {
			strip = withoutUnkeptAskAttributes
		}
		if !strip(taken) {
			return node, false
		}
		copied := *node
		copied.Attrs = taken.Attrs
		return &copied, true
	}), nil
}

// kept for one release: stored-ask-state
func keptAskBlocks(ctx context.Context, tx pgx.Tx, artifactID string, tree *pmdoc.Node) (map[string]bool, error) {
	kept := false
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		kept = pmdoc.TypeWaitsOnPerson(node.Type) && holdsKeptAskAttribute(node)
		return !kept
	})
	if !kept {
		return nil, nil
	}
	return askBlocksWithAnAsk(ctx, tx, artifactID, tree)
}

func (s *Service) refuseFailedRoom(room string, state *roomState) error {
	err := state.failure()
	if err != nil {
		s.log().Warn("dispatch: refuse a joined write on a failed document room", "room", room, "error", LoggedError(err))
	}
	return err
}

func (s *Service) storeRoomAhead(ctx context.Context, tx pgx.Tx, room string, state *roomState, point roomPoint, ahead string) error {
	if err := ledgerFrom(ctx).flushThrough(ctx, tx, room, point); err != nil {
		return fmt.Errorf("store the room's updates ahead of %s: %w", ahead, err)
	}
	return s.refuseFailedRoom(room, state)
}

func (s *Service) captureWrite(ctx context.Context, tx pgx.Tx, room string, write *liveWrite, actor *model.Actor) (renderedTree, authorCapture, error) {
	fork := write.fork
	stands, err := s.renderedWithoutCopy(ctx, write)
	if err == nil && !stands {
		fork, err = s.forkLive(ctx, write)
	}
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	if err := s.storeRoomAhead(ctx, tx, room, write.state, write.point, "a version"); err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	bound := s.readCreditBound(ctx, room, write.forkSeq, write.point)
	capture, err := s.capturePendingAuthors(ctx, tx, room, write, actor, bound)
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	if err := s.refuseOthersChanges(ctx, tx, room, write, actor); err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	s.serviceSeams.runAfterCaptureFork(room)
	if write.cold {
		capture = capture.withoutInflight(write, actor)
	}
	render := func() (renderedTree, error) {
		return renderStorable(ctx, tx, room, func() (*pmdoc.Node, error) {
			fork, err := s.forkLive(ctx, write)
			if err != nil {
				return nil, err
			}
			valid, err := s.readForkTree(fork)
			return valid.Node(), err
		})
	}
	rendered, reused := s.reuseRendering(write, fork, "capture")
	if reused {
		tree, err := storableVersionTree(ctx, tx, room, rendered.tree)
		if err != nil {
			return renderedTree{}, authorCapture{}, err
		}
		if tree != rendered.tree {
			markdown, offsets, err := documentMarkdownWithOffsets(tree)
			if err != nil {
				return renderedTree{}, authorCapture{}, err
			}
			rendered = renderedTree{tree: tree, markdown: markdown, offsets: offsets, schema: rendered.schema, otherTree: true}
		}
	} else if rendered, err = render(); err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	rendered.again = render
	return rendered, capture, nil
}
