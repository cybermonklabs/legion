package docs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Service) rebuildUpload(ctx context.Context, op *liveOperation, tree *pmdoc.Node) ([]byte, persistence.Version, error) {
	artifactID := op.write.artifactID
	if !op.write.cold {
		return nil, 0, s.refuseCapRebuild(ctx, op, roomOpenHere)
	}
	retired := op.fork.StateVector()
	seed, err := encodeDocumentTreeHolding(tree, tree, op.fork.GetMap(marksMapName))
	if err != nil {
		return nil, 0, fmt.Errorf("seed rebuilt document tree: %w", err)
	}
	stored, err := transactionHistoryHead(ctx, op.tx, artifactID)
	if err != nil {
		return nil, 0, err
	}
	waiting := readCapRebuildWaiting(ctx, op.tx, artifactID, stored.head, op.fork, op.write.rebuilt)
	claim, cause, err := s.holdRoomForRebuild(ctx, op.tx, artifactID, s.roomHeld)
	if errors.Is(err, ErrDocumentLive) {
		return nil, 0, s.refuseCapRebuild(ctx, op, roomRebuilding)
	}
	if err != nil {
		return nil, 0, err
	}
	if cause != "" {
		return nil, 0, s.refuseCapRebuild(ctx, op, cause)
	}
	report, err := s.persistence.RebuildTx(ctx, op.tx, artifactID, persistence.Version(stored.head), stored.generation, seed, claim)
	var refusal *liveRebuildError
	if errors.As(err, &refusal) {
		s.log().Warn("dispatch: refuse a write's rebuild of the document", "room", artifactID, "error", err)
		return nil, 0, s.refuseCapRebuild(ctx, op, refusal.cause)
	}
	if err != nil {
		return nil, 0, err
	}
	if err := storeRetiredClients(ctx, op.tx, artifactID, retired); err != nil {
		return nil, 0, err
	}
	fork, err := op.write.reseatRebuilt(seed, stored.generation+1)
	if err != nil {
		return nil, 0, err
	}
	op.fork = fork
	op.write.loss = nil
	ledger, operation := ledgerFrom(ctx), "an "+op.capRebuild.words().noun
	// kept for one release: decisions-step
	if op.decisionsStep {
		operation = "a decisions step"
		ledger.stepRebuilt = append(ledger.stepRebuilt, RebuiltDocument{
			Artifact: artifactID, RemovedUpdates: report.RemovedUpdates, RemovedSnapshots: report.RemovedSnapshots,
			Head: report.Head, ReplacedHistoryClients: len(retired),
		})
	}
	fields := []any{
		"room", artifactID, "removed_updates", report.RemovedUpdates, "removed_snapshots", report.RemovedSnapshots,
		"head", report.Head, "replaced_history_clients", len(retired),
	}
	fields = append(fields, waiting.fields()...)
	ledger.onceCommitted(func() {
		s.log().Info("dispatch: "+operation+" past the decode cap rebuilt its document's history in its transaction", fields...)
	})
	return seed, persistence.Version(report.Head), nil
}

type capRebuildWords struct {
	noun                                          string
	closeThen, afterAnswer, afterDeploy, readThen string
}

func (kind capRebuildKind) words() capRebuildWords {
	if kind == capRebuildEdit {
		return capRebuildWords{"edit", closeThenEdit, editAfterAnswer, editAfterDeploy, readThenEdit}
	}
	return capRebuildWords{"upload", closeThenUpload, uploadAfterAnswer, uploadAfterDeploy, readThenUpload}
}

func (s *Service) refuseCapRebuild(ctx context.Context, op *liveOperation, cause string) error {
	deploying := cause == roomOtherBuild
	if cause == roomOpenHere {
		oneBuild, err := processes.EveryLiveServes(ctx, op.tx, s.buildCommit)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrServiceUnavailable, err)
		}
		deploying = !oneBuild
	}
	return op.rebuildRefused(cause, deploying)
}

func capRebuildRefused(kind capRebuildKind, cause string, deploying bool) error {
	words := kind.words()
	next, refusal := words.readThen, ErrDocumentTooLarge
	switch cause {
	case roomOpenHere, roomOpenElsewhere:
		next = words.closeThen
	case roomOwnerUnanswered, roomOwnerCutOff:
		next, refusal = words.afterAnswer, fmt.Errorf("%w: %w", ErrDocumentLive, ErrDocumentTooLarge)
	}
	if deploying {
		next = words.afterDeploy
	}
	return fmt.Errorf("%w: this %s would leave the document's live state past the %d items ygo decodes in one update, because that state keeps every item the document's earlier versions deleted. An %s removes those items only while no Dispatch process may hold a room of the document, and the document %s. %s",
		refusal, words.noun, maxUpdateItems, words.noun, cause, next)
}

func readRetiredClients(ctx context.Context, q store.Queryer, artifactID string) (map[crdt.ClientID]struct{}, error) {
	rows, err := q.Query(ctx, `select client from doc_retired_clients where artifact_id = $1`, artifactID)
	if err != nil {
		return nil, fmt.Errorf("read the document's retired clients: %w", err)
	}
	defer rows.Close()
	var retired map[crdt.ClientID]struct{}
	for rows.Next() {
		var client int64
		if err := rows.Scan(&client); err != nil {
			return nil, fmt.Errorf("read the document's retired clients: %w", err)
		}
		if retired == nil {
			retired = make(map[crdt.ClientID]struct{})
		}
		retired[crdt.ClientID(uint64(client))] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the document's retired clients: %w", err)
	}
	return retired, nil
}

func retiredColumn(retired crdt.StateVector) []int64 {
	clients := slices.Sorted(maps.Keys(retired))
	column := make([]int64, len(clients))
	for index, client := range clients {
		column[index] = int64(uint64(client))
	}
	return column
}

func (s *Service) refuseRetiredClients(info websocket.PeerUpdateInfo) error {
	instance := s.instanceOf(info.Doc)
	if instance == nil || len(instance.retired) == 0 {
		return nil
	}
	ids, err := crdt.ContentIDsFromUpdateV1(info.Update)
	if err != nil {
		return nil
	}
	for _, carried := range []*crdt.IDSet{ids.Inserts, ids.Deletes} {
		for _, client := range carried.Clients() {
			if _, retired := instance.retired[client]; retired {
				s.log().Info("dispatch: refused a browser's update carrying the history its document's rebuild replaced",
					"room", info.Room, "update_bytes", len(info.Update), "client", uint64(client))
				return &websocket.PeerClose{Code: documentSchemaCloseCode, Reason: contracts.DocumentRebuiltCloseReason}
			}
		}
	}
	return nil
}
