package docs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Service) rebuildUpload(ctx context.Context, op *liveOperation, tree *pmdoc.Node) ([]byte, persistence.Version, error) {
	artifactID := op.write.artifactID
	if !op.write.cold {
		return nil, 0, op.rebuildRefused(roomOpenHere)
	}
	cause, err := s.rebuildHold(ctx, op.tx, artifactID)
	if errors.Is(err, ErrDocumentLive) {
		return nil, 0, op.rebuildRefused(roomRebuilding)
	}
	if err != nil {
		return nil, 0, err
	}
	if cause != "" {
		return nil, 0, op.rebuildRefused(cause)
	}
	retired := op.fork.StateVector()
	seed, err := encodeDocumentTreeHolding(tree, tree, op.fork.GetMap(marksMapName).Entries())
	if err != nil {
		return nil, 0, fmt.Errorf("seed rebuilt document tree: %w", err)
	}
	head, err := transactionHead(ctx, op.tx, artifactID)
	if err != nil {
		return nil, 0, err
	}
	report, err := s.persistence.RebuildTx(ctx, op.tx, artifactID, persistence.Version(head), seed)
	if err != nil {
		return nil, 0, err
	}
	if err := write(ctx, op.tx, func(b *store.WriteBatch) error {
		b.Queue("store the clients of the replaced document history", `
			insert into doc_retired_clients (artifact_id, client)
			select $1, unnest($2::bigint[])
			on conflict do nothing
		`, artifactID, retiredColumn(retired))
		return nil
	}); err != nil {
		return nil, 0, err
	}
	fork, err := op.write.reseatRebuilt(seed)
	if err != nil {
		return nil, 0, err
	}
	op.fork = fork
	op.write.loss = nil
	// kept for one release: decisions-step
	if op.decisionsStep {
		ledger := ledgerFrom(ctx)
		ledger.stepRebuilt = append(ledger.stepRebuilt, RebuiltDocument{
			Artifact: artifactID, RemovedUpdates: report.RemovedUpdates, RemovedSnapshots: report.RemovedSnapshots,
			Head: report.Head, ReplacedHistoryClients: len(retired),
		})
		return seed, persistence.Version(report.Head), nil
	}
	s.log().Info("dispatch: an "+op.capRebuild.words().noun+" past the decode cap rebuilt its document's history",
		"room", artifactID, "removed_updates", report.RemovedUpdates, "removed_snapshots", report.RemovedSnapshots,
		"head", report.Head, "replaced_history_clients", len(retired))
	return seed, persistence.Version(report.Head), nil
}

func (s *Service) rebuildHold(ctx context.Context, tx pgx.Tx, artifactID string) (string, error) {
	// A prepared write asks the other processes and rebuilds before its transaction, since the ask waits up to roomQueryWait.
	if prepared := preparedDocumentFor(ctx, artifactID); prepared != nil {
		if prepared.rebuild == nil || !prepared.rebuild.ready {
			prepared.rebuild = &preparedRebuild{}
			return "", prepared.stale("its rebuild has not yet asked the other processes whether they hold its room")
		}
		return s.adoptRebuild(ctx, prepared.rebuild, artifactID)
	}
	return s.holdRoomForRebuild(ctx, tx, artifactID, s.roomHeld, true)
}

func (s *Service) readyRebuild(ctx context.Context, d *preparedDocument, dry bool) {
	r := d.rebuild
	if r.rebuilt != nil && !dry {
		return
	}
	r.ready, r.rebuilt, r.dry = true, nil, nil
	r.cause, r.err = s.roomOpenForRebuild(ctx, s.queryFrom(ctx), d.artifactID, s.roomHeld, true)
	if r.cause != "" || r.err != nil {
		return
	}
	if dry {
		r.err = s.readyDryRebuild(ctx, d)
		return
	}
	r.cause, r.rebuilt, r.err = s.rebuildAhead(ctx, d.artifactID)
}

type dryRebuild struct {
	head    int64
	seed    []byte
	retired crdt.StateVector
}

func (s *Service) readyDryRebuild(ctx context.Context, d *preparedDocument) error {
	loaded, err := s.persistence.LoadDocument(ctx, d.artifactID)
	if err != nil {
		return err
	}
	seed, retired, err := s.storedSeed(d.artifactID, loaded)
	if err != nil {
		return err
	}
	doc, err := buildFork(crdt.NewClientID(), seed)
	if err != nil {
		return fmt.Errorf("decode rebuilt document: %w", err)
	}
	d.dropStored()
	d.stored, d.doc = true, doc
	d.rebuild.dry = &dryRebuild{head: loaded.Stamp.Version, seed: seed, retired: retired}
	return nil
}

func (p *Preparation) writeDryRebuilds(ctx context.Context, tx pgx.Tx) error {
	if !p.active() || !p.dry {
		return nil
	}
	s := p.service
	for _, artifactID := range p.order {
		d := p.documents[artifactID]
		if d.rebuild == nil || d.rebuild.dry == nil {
			continue
		}
		dry := d.rebuild.dry
		report, err := s.persistence.RebuildTx(ctx, tx, artifactID, persistence.Version(dry.head), dry.seed)
		if errors.Is(err, ErrDocumentLive) {
			return d.stale("its history moved since the dry run read it for its rebuild")
		}
		if err != nil {
			return err
		}
		if err := storeRetiredClients(ctx, tx, artifactID, dry.retired); err != nil {
			return err
		}
		if d.stamp, err = readDocumentStamp(ctx, tx, artifactID); err != nil {
			return err
		}
		d.rebuild.rebuilt = &RebuiltDocument{Artifact: artifactID, RemovedUpdates: report.RemovedUpdates,
			RemovedSnapshots: report.RemovedSnapshots, Head: report.Head, ReplacedHistoryClients: len(dry.retired)}
	}
	return nil
}

func (s *Service) adoptRebuild(ctx context.Context, r *preparedRebuild, artifactID string) (string, error) {
	if r.rebuilt != nil {
		return "", fmt.Errorf("%w: this write would leave document %s past the %d items ygo decodes in one update even on the history rebuilt just before it, which holds only the document's present items",
			ErrDocumentTooLarge, artifactID, maxUpdateItems)
	}
	if err := s.markRebuilding(artifactID); err != nil {
		return "", err
	}
	ledgerFrom(ctx).holdRebuild(artifactID)
	if s.roomHeld(artifactID) {
		return roomOpenHere, nil
	}
	return r.cause, r.err
}

const rebuildAheadLockWait = 5 * time.Second

func (s *Service) rebuildAhead(ctx context.Context, artifactID string) (string, *RebuiltDocument, error) {
	if err := s.markRebuilding(artifactID); err != nil {
		return roomRebuilding, nil, nil
	}
	defer s.rebuilding.Delete(artifactID)
	if s.roomHeld(artifactID) {
		return roomOpenHere, nil, nil
	}
	conn, err := s.store.Pool.Acquire(ctx)
	if err != nil {
		return "", nil, fmt.Errorf("acquire the rebuild's connection: %w", err)
	}
	defer conn.Release()
	key := store.RoomKey(artifactID)
	waitCtx, cancel := context.WithTimeout(ctx, rebuildAheadLockWait)
	held, err := store.WaitForSessionLock(waitCtx, conn, key.Session, key.Unlock, key.Args...)
	cancel()
	if err != nil {
		if held {
			freeRoomLock(s.log(), conn, artifactID)
		}
		return "", nil, fmt.Errorf("hold the room lock of document %s for its rebuild: %w", artifactID, err)
	}
	defer freeRoomLock(s.log(), conn, artifactID)
	loaded, err := s.persistence.LoadDocument(ctx, artifactID)
	if err != nil {
		return "", nil, err
	}
	if s.afterRebuildAheadLoad != nil {
		s.afterRebuildAheadLoad(artifactID)
	}
	seed, retired, err := s.storedSeed(artifactID, loaded)
	if err != nil {
		return "", nil, err
	}
	// A room load takes no room lock, so another process may have opened a room of the document
	// during the lock wait or the read, whose browsers would keep the history this rebuild replaces:
	// the other processes are asked again just before the transaction.
	if cause, err := s.roomOpenForRebuild(ctx, conn, artifactID, s.roomHeld, true); cause != "" || err != nil {
		return cause, nil, err
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		return "", nil, fmt.Errorf("begin the rebuild of document %s: %w", artifactID, err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if err := lockDocumentRoom(ctx, tx, artifactID); err != nil {
		return "", nil, err
	}
	report, err := s.persistence.RebuildTx(ctx, tx, artifactID, persistence.Version(loaded.Stamp.Version), seed)
	if err != nil {
		return "", nil, err
	}
	if err := storeRetiredClients(ctx, tx, artifactID, retired); err != nil {
		return "", nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", nil, fmt.Errorf("commit the rebuild of document %s: %w", artifactID, err)
	}
	s.deleteSupersededLater()
	rebuilt := &RebuiltDocument{Artifact: artifactID, RemovedUpdates: report.RemovedUpdates,
		RemovedSnapshots: report.RemovedSnapshots, Head: report.Head, ReplacedHistoryClients: len(retired)}
	s.log().Info("dispatch: a write past the decode cap rebuilt its document's history ahead of it",
		"room", artifactID, "removed_updates", report.RemovedUpdates, "removed_snapshots", report.RemovedSnapshots,
		"head", report.Head, "replaced_history_clients", len(retired))
	return "", rebuilt, nil
}

func (s *Service) storedSeed(artifactID string, loaded LoadedDocument) ([]byte, crdt.StateVector, error) {
	if loaded.Doc == nil {
		return nil, nil, fmt.Errorf("document %s holds no stored update to rebuild", artifactID)
	}
	current, err := s.readForkTree(loaded.Doc)
	if err != nil {
		return nil, nil, err
	}
	seed, err := encodeDocumentTreeHolding(current.Node(), current.Node(), loaded.Doc.GetMap(marksMapName).Entries())
	if err != nil {
		return nil, nil, fmt.Errorf("seed rebuilt document tree: %w", err)
	}
	return seed, loaded.Doc.StateVector(), nil
}

func storeRetiredClients(ctx context.Context, tx pgx.Tx, artifactID string, retired crdt.StateVector) error {
	if _, err := tx.Exec(ctx, `
		insert into doc_retired_clients (artifact_id, client)
		select $1, unnest($2::bigint[])
		on conflict do nothing
	`, artifactID, retiredColumn(retired)); err != nil {
		return fmt.Errorf("store the clients of the replaced document history: %w", err)
	}
	return nil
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

func capRebuildRefused(kind capRebuildKind, cause string) error {
	words := kind.words()
	next := words.closeThen
	switch cause {
	case roomUnanswered:
		next = words.afterAnswer
	case roomOtherBuild:
		next = words.afterDeploy
	case roomRebuilding:
		next = words.readThen
	}
	return fmt.Errorf("%w: this %s would leave the document's live state past the %d items ygo decodes in one update, because that state keeps every item the document's earlier versions deleted. An %s removes those items only while no Dispatch process may hold a room of the document, and the document %s. %s",
		ErrDocumentTooLarge, words.noun, maxUpdateItems, words.noun, cause, next)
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
