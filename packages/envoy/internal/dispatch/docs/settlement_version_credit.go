package docs

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type settlementVersionCredit struct {
	capture    authorCapture
	state      *roomState
	authors    []model.Actor
	actor      model.Actor
	kept       bool
	askSources askBlockSources
}

func (credit settlementVersionCredit) settlementActor() model.Actor {
	return SettlementActor.After(append([]model.Actor{credit.actor}, credit.authors...)...)
}

func (credit settlementVersionCredit) writer() model.Actor {
	return credit.actor.After(credit.authors...)
}

func (credit settlementVersionCredit) versionActor() model.Actor {
	if credit.kept {
		return credit.settlementActor()
	}
	return credit.writer()
}

type settlementRead struct {
	tree    *pmdoc.Node
	at      textPoint
	point   roomPoint
	through uint64
}

func (s *Service) readSettlementTree(state *roomState, doc *crdt.Doc, room string, followUp bool) (settlementRead, error) {
	through := state.creditSeq.Load()
	s.serviceSeams.runAfterSettleAuthorsTake(room)
	tree, point, at, settles, err := s.treePoint(room, doc)
	if settles && followUp {
		s.scheduleSettle(room)
	}
	if err != nil {
		return settlementRead{}, err
	}
	return settlementRead{tree: tree, at: at, point: point, through: through}, nil
}

func (s *Service) settlementCredit(ctx context.Context, tx pgx.Tx, state *roomState, room string, read settlementRead) (settlementVersionCredit, error) {
	owed, err := transactionPendingAuthors(ctx, tx, room)
	if err != nil {
		return settlementVersionCredit{}, err
	}
	bound := s.readCreditBound(ctx, room, read.through, read.point)
	recorded, recordedKept, err := readSettlementEditSource(ctx, tx, room)
	if err != nil {
		return settlementVersionCredit{}, err
	}
	durableLatest, err := transactionLastPerson(ctx, tx, room)
	if err != nil {
		return settlementVersionCredit{}, err
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	return settlementAuthors(state, owed, recorded, recordedKept, durableLatest, bound), nil
}

func settlementAuthors(state *roomState, owed map[string]model.Actor, recorded *model.Actor, recordedKept bool, durableLatest *model.Actor, bound creditBound) settlementVersionCredit {
	capture := captureAuthors(state, owed, durableLatest, nil, nil, bound)
	credit := settlementVersionCredit{capture: capture, state: state, authors: actorSlice(capture.authors)}
	latest := owedUpdates{lastActor: recorded}
	for _, record := range capture.inflight {
		latest.fold(record.lastActor, record.authors)
	}
	if latest.lastActor != nil {
		if _, found := capture.authors[actorKey(*latest.lastActor)]; found || len(credit.authors) == 0 {
			credit.actor = *latest.lastActor
			credit.kept = !found && !latest.credited && recordedKept
			return credit
		}
	}
	credit.actor = SettlementActor
	return credit
}

func (credit settlementVersionCredit) consumeAskAuthorsLocked(blockIDs []string) {
	for _, blockID := range blockIDs {
		delete(credit.state.askAuthors, blockID)
	}
}
