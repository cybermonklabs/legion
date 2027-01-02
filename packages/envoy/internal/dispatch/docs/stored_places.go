package docs

import (
	"context"
	"slices"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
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
	ctx := context.WithValue(withSettlementLoad(context.Background()), peerReadLoopKey{}, true)
	owes, err := s.roomOwesPlaces(ctx, info.Room, info.Doc)
	if err != nil {
		s.log().Warn("dispatch: leave the places of a document's marks to its next settlement", "room", info.Room, "error", LoggedError(err))
	}
	if owes {
		state := s.lockState(info.Room)
		if state.liveWriter != nil || (!s.takeSettleTimer(state.settle) && !s.admit(&s.settles)) {
			s.unlockState(info.Room, state)
			return
		}
		s.settleAdmittedLocked(ctx, info.Room, state)
	}
	instance.placed.Store(true)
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
	return decidePlaces(tree, withoutTheMarkOf(marks, decided))
}

func withoutTheMarkOf(marks []anchoredMark, decided string) []anchoredMark {
	at := slices.IndexFunc(marks, func(mark anchoredMark) bool { return mark.isComment(decided) })
	if at < 0 {
		return marks
	}
	shared := marks[at].markRef()
	return slices.DeleteFunc(marks, func(mark anchoredMark) bool { return mark.markRef() == shared })
}

func (s *Service) withPlacesDecided(ctx context.Context, tx batchSender, artifactID string, tree *pmdoc.Node) (*pmdoc.Node, error) {
	if write := joinedLiveWrite(ctx, artifactID); write != nil && len(write.updates) > 0 {
		return tree, nil
	}
	decision, err := s.placesOwed(ctx, tx, artifactID, tree, "")
	if err != nil || !decision.outside {
		return tree, err
	}
	placed, _ := pmdoc.KeepMarksWithin(tree, decision.kept)
	return placed, nil
}

func (s *Service) placeOnFork(ctx context.Context, op *liveOperation, before pmdoc.ValidDocument) (pmdoc.ValidDocument, *settledPlaces, error) {
	if op.step == nil && needsDecodeCapCheck(op.fork) {
		return before, nil, nil
	}
	decision, err := s.placesOwed(ctx, op.tx, op.write.artifactID, before.Node(), op.decidedComment)
	if err != nil || !decision.outside {
		return before, nil, err
	}
	if op.step != nil {
		return before, nil, &needsCopy{accesslog.EditOwedPlaces}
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
		return before, nil, err
	}
	placed, err := s.readForkTree(op.fork)
	if err != nil {
		return before, nil, err
	}
	if op.write.rendered != nil {
		rendered := *op.write.rendered
		rendered.Tree, rendered.Token = placed.Node(), ""
		op.write.rendered = &rendered
	}
	return placed, &decision.settledPlaces, nil
}
