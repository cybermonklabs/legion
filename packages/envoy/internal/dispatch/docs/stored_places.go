package docs

import (
	"context"
	"slices"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type peerReadLoopKey struct{}

func onPeerReadLoop(ctx context.Context) bool {
	return ctx.Value(peerReadLoopKey{}) != nil
}

func (s *Service) placeBeforeFirstEdit(info websocket.PeerUpdateInfo, instance *roomInstance) {
	if instance == nil || instance.placed.Load() {
		return
	}
	if held, err := crdt.DocContainsUpdateV1(info.Doc, info.Update); err != nil || held {
		return
	}
	instance.placing.Lock()
	defer instance.placing.Unlock()
	if instance.placed.Load() {
		return
	}
	defer instance.placed.Store(true)
	ctx := context.WithValue(withSettlementLoad(context.Background()), peerReadLoopKey{}, true)
	owes, err := s.roomOwesPlaces(ctx, info.Room, info.Doc)
	if err != nil {
		s.log().Warn("dispatch: leave the places of a document's marks to its next settlement", "room", info.Room, "error", LoggedError(err))
		return
	}
	if !owes {
		return
	}
	state := s.lockState(info.Room)
	if state.liveWriter != nil || (!s.takeSettleTimer(state.settle) && !s.admit(&s.settles)) {
		s.unlockState(info.Room, state)
		return
	}
	s.settleAdmittedLocked(ctx, info.Room, state)
}

func (s *Service) roomOwesPlaces(ctx context.Context, room string, live *crdt.Doc) (bool, error) {
	tree, err := s.liveTree(live)
	if err != nil {
		return false, err
	}
	decision, err := s.placesOwed(ctx, s.store.Pool, room, tree, "")
	return decision.outside, err
}

func (s *Service) placesOwed(ctx context.Context, tx batchSender, artifactID string, tree *pmdoc.Node, decided string) (placeDecision, error) {
	if several, _ := marksOnSeveralTexts(tree); len(several) == 0 {
		return placeDecision{}, nil
	}
	marks, err := s.marksToPlace(ctx, tx, artifactID, tree)
	if err != nil {
		return placeDecision{}, err
	}
	return decidePlaces(tree, slices.DeleteFunc(marks, func(mark anchoredMark) bool { return mark.isComment(decided) }))
}

func (s *Service) placeOnFork(ctx context.Context, op *liveOperation, start *liveStart) (*settledPlaces, error) {
	if needsDecodeCapCheck(op.fork) {
		return nil, nil
	}
	decision, err := s.placesOwed(ctx, op.tx, op.write.artifactID, start.before.Node(), op.decidedComment)
	if err != nil || !decision.outside {
		return nil, err
	}
	if _, err := op.change(func() error {
		_, err := rewriteLiveWith(op.fork, func(live *pmdoc.Node) bool {
			kept, unmarked := pmdoc.KeepMarksWithin(live, decision.kept)
			*live = *kept
			return unmarked
		}, writeJudged, func(rewrite liveRewrite) error {
			return op.fork.TransactE(rewrite.uncounted, nil)
		})
		return err
	}); err != nil {
		return nil, err
	}
	before, err := s.readForkTree(op.fork)
	if err != nil {
		return nil, err
	}
	start.before = before
	return &decision.settledPlaces, nil
}
