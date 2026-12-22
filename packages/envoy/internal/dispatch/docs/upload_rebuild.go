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

// rebuildUpload stores op as a fresh history of the document in place of an append when
// refuseUndecodable refuses its live state and recordLiveOperation permits the rebuild: one seed
// update that holds what the write left in the fork - tree, every block id and anchor mark, and
// the fork's margin records - and none of the items the document's earlier versions deleted. Those
// deleted items are what take the live state past the decode cap. Each version an upload writes
// deletes the items of the tree before it and adds the items of its own, and the live state keeps
// both, so a document rewritten often enough refuses its next version whatever its size: a 12 KB
// document of 4,096 paragraphs does at its 127th version
// (TestAnUploadPastTheDecodeCapRebuildsTheDocument). The seed holds one version's items, which fit
// wherever that version's text does, and RebuildTx refuses a seed that does not as too large to
// store. It returns the seed and the version RebuildTx stores it at, which the record keeps as
// the operation's update and version, so the write's version, its credit and its publish follow
// as an append's do, and it seats the write on the fresh history (liveWrite.reseatRebuilt).
// An edit of such a document is refused for the same items, and is rebuilt the same way
// (TestAnEditPastTheDecodeCapRebuildsTheDocument).
//
// It is a rebuild, so it first takes what a person's rebuild takes (holdRoomForRebuild), with
// roomHeld as its test of this process and every live process required to answer: a room
// resident or loading here, one another process holds, resident or loading, a live process it
// could not ask or that did not answer, and a live process of another build each refuse it. A
// rebuild under an open room would leave that room serving the replaced history, whose edits no
// store would then take. Such a refusal is still the decode cap's, ErrDocumentTooLarge, and says
// what works next (liveOperation.rebuildRefused). holdRoomForRebuild names the cases it does not
// fence: a room that starts to load elsewhere after its process answered, and a member that no
// longer counts as live hiding a live process that is no member. A fork the write read warm is
// refused first: a room stood when the write read, which roomHeld finds too unless it has closed
// since, so the cold check is a second guard. Asking the other processes waits up to
// roomQueryWait for their answers, and loading, decoding and encoding the history is CRDT work
// that grows with it, so a write its route prepared (WithPrepared), the decisions step's among
// them, asks before its transaction begins and has its document rebuilt as it is stored, ahead of
// the write's next attempt and outside its transaction (rebuildHold, rebuildAhead); a dry run of
// the step has that rebuild made outside its transaction too, and only written in it
// (readyDryRebuild). The rebuild in this transaction is a write's its route did not prepare.
//
// The transaction also stores every client of the replaced history as the document's retired
// clients (doc_retired_clients), outside the document, where no browser writes; the clients of an
// earlier rebuild's history stay there, since nothing but the document's delete removes a row. A
// room reads them at its load, so a browser that held the document before a rebuild and connects
// again after it cannot hand the old history back (refuseRetiredClients).
//
// A rebuild deletes the document's stored edit history, which on the rebuild route only a person
// may ask for. This automatic rebuild needs no person: every saved version stays, as do the tree's
// block ids, anchors and margin records. api's rebuildArtifact says on what that rests.
//
// The write's record of the text it inserted (liveWrite.loss), which an edit's batch leaves, names
// the replaced history's client and clocks, which the seed no longer holds, so a check against the
// rebuilt document would find every run lost. It goes with the history it described: no room held
// the document when the rebuild was taken, in this process or in another that answered, so no
// concurrent change is there for the check before the commit (refuseLostWrite) to find. The check
// after the publish (recordPublishedLoss) then has no record to read either: it answers that the
// write lost nothing without reading the document, so a change that removes the edit's text
// between the commit and the publish goes unreported for a rebuilt edit.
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
	// The write holds the document's advisory lock from its read on, so the head it reads here is
	// the head of the history its fork was read from, which RebuildTx replaces only while it stands.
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
		// A later write of the step's pass can still roll this rebuild back, so the step logs it
		// once the pass has committed, or ended as a dry run (DecisionIssue.Rebuilt).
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

// rebuildHold is holdRoomForRebuild for rebuildUpload. A write its route prepared (WithPrepared)
// takes up what its preparation readied for its rebuild outside every transaction (adoptRebuild);
// where nothing is readied it records the need and answers ErrPreparationStale, so its caller
// rolls the transaction back and prepares again, which readies the rebuild (readyRebuild) and
// rebuilds the document ahead of the write where no room of it may be open, and writes again. A
// write its route did not prepare asks the other processes inside its transaction.
func (s *Service) rebuildHold(ctx context.Context, tx pgx.Tx, artifactID string) (string, error) {
	if prepared := preparedDocumentFor(ctx, artifactID); prepared != nil {
		if prepared.rebuild == nil || !prepared.rebuild.ready {
			prepared.rebuild = &preparedRebuild{}
			return "", prepared.stale("its rebuild has not yet asked the other processes whether they hold its room")
		}
		return s.adoptRebuild(ctx, prepared.rebuild, artifactID)
	}
	return s.holdRoomForRebuild(ctx, tx, artifactID, s.roomHeld, true)
}

// readyRebuild readies the rebuild of d's document outside every transaction (preparedRebuild),
// reading through the pool whether a room of it may be open in this process or another
// (roomOpenForRebuild), and, where none may, rebuilding the document as it is stored before the
// write's next attempt begins (rebuildAhead), so that attempt writes on the one-row history, or,
// for a dry run (dry), making that rebuild without storing it (readyDryRebuild). It leaves no
// mark: the write's next attempt reads its fork before its rebuild takes the answer up, and a mark
// would refuse that read (refuseIfRebuilding). A rebuild ahead that has committed is not readied
// again; a dry run's is made again for each attempt, whose rollback took the last one back.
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

// dryRebuild is a rebuild a dry run's preparation made and stored nowhere (readyDryRebuild): the
// seed of the history read at head, and the clients of that history.
type dryRebuild struct {
	head    int64
	seed    []byte
	retired crdt.StateVector
}

// readyDryRebuild makes the rebuild of d's document for a dry run, which commits nothing, with no
// transaction open: it loads and decodes the stored document and encodes the seed, as rebuildAhead
// does, and decodes that seed as d's stored read in place of the history it replaces. Each attempt's
// transaction then writes the seed (writeDryRebuilds) before any read of it, and the attempt's
// reads take the seed's document up, so the attempt writes on the rebuilt history as the run that
// commits does, and the dry run's rollback takes the rebuild back with the rest.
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

// writeDryRebuilds writes in tx, a dry run's attempt's transaction, each rebuild its preparation
// made (readyDryRebuild) as rebuildAhead stores one: the seed above the head it was read at and
// the floor (RebuildTx), and the replaced history's clients. It then stamps each document's stored
// read, the seed's, at what tx holds, so the attempt's reads take that read up (catchUpPrepared).
// None of these writes reads a replaced row. A head that moved since the seed was read refuses the
// rebuild, and the attempt is stale.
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

// adoptRebuild takes up what a preparation read for the rebuild of artifactID (readyRebuild): it
// marks the document as rebuilding for the transaction ctx joined, as holdRoomForRebuild does, and
// asks this process again, since a room may have begun to load here after the preparation asked;
// the other processes' answers stand as the preparation read them. A write that still passes the
// decode cap once its document was rebuilt ahead of it passes it on any history of that document,
// and is too large.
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

// rebuildAheadLockWait bounds rebuildAhead's wait for the document's room lock: every writer of
// the document holds it only for its own write, each within 5 s, so a wait past that is a writer
// that does not end, and the rebuild leaves the write to fail on its own rather than queue behind
// it.
const rebuildAheadLockWait = 5 * time.Second

// rebuildAhead rebuilds artifactID's document as it is stored, ahead of the write that found it
// past the decode cap (readyRebuild), and answers the rebuild's report, or the cause a room of it
// may be open (holdRoomForRebuild's causes). It marks the document as rebuilding in this process,
// so no room of it loads here meanwhile, and holds the document's room lock at session level on a
// connection of its own, waited for within rebuildAheadLockWait, before any transaction begins:
// the lock every writer of the document's history holds outside its transaction, so writers queue
// at their own holds and none appends from the read to the commit. With that lock held and no
// transaction open it loads and decodes the stored document (LoadDocument) and encodes the seed of
// its tree, marks and margin records, the rebuild's CRDT work. Only then does it begin, on the
// held connection: the transaction takes the room's lock at transaction level, granted at once,
// and RebuildTx checks the head is the one the load read and writes the seed above it and the
// floor, with the replaced history's clients (doc_retired_clients). Neither write reads a replaced
// row, so the transaction stays short whatever the history's size. Rows below the floor go to the
// deleter once it commits (deleteSupersededLater).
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
	seed, retired, err := s.storedSeed(artifactID, loaded)
	if err != nil {
		return "", nil, err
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

// storedSeed is the seed of a rebuild of artifactID's document as loaded read it from the store:
// its tree, every block id and anchor mark, and its margin records, encoded as one update, with
// the clients of the history the seed replaces.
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

// storeRetiredClients stores in tx the clients of artifactID's history a rebuild replaced
// (doc_retired_clients).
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

// capRebuildWords is what capRebuildRefused says in the words of the write it refuses, and the
// next step it names for each cause.
type capRebuildWords struct {
	noun                                          string
	closeThen, afterAnswer, afterDeploy, readThen string
}

// words is the wording of a rebuild refusal of a write of this kind, an upload's unless it is an
// edit's: only a write that may rebuild is refused by one.
func (kind capRebuildKind) words() capRebuildWords {
	if kind == capRebuildEdit {
		return capRebuildWords{"edit", closeThenEdit, editAfterAnswer, editAfterDeploy, readThenEdit}
	}
	return capRebuildWords{"upload", closeThenUpload, uploadAfterAnswer, uploadAfterDeploy, readThenUpload}
}

// capRebuildRefused is the decode cap's refusal of a write (kind) whose rebuild a room of the
// document may hold off, for cause, with the next step that cause calls for.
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

// refuseRetiredClients refuses a browser's update that carries the history a rebuild of its
// document replaced: a struct or a delete range of a client the document's rebuilds retired, which
// the room's instance read at its load (roomInstance.retired). Such a browser held the document
// before the rebuild and connects again with it, and its whole-state message hands back every
// struct of the old history, of which the rebuilt room holds none: applied, the old document would
// stand beside the rebuilt one, every block twice, and settle as the document's next version. A
// fresh browser never takes a retired client id, so any struct of one is refused, whatever its
// clock. The close is the one the deployed editor answers by dropping its copy of the document and
// loading it again from the room (DocumentSchemaCloseCode, which this is its second use of), which
// then holds only the rebuilt history. A room whose document no rebuild retired a client of reads
// nothing of the update. On a rebuilt room every update is read once here to find its clients
// (crdt.ContentIDsFromUpdateV1), beside the apply's own read. An update that read cannot decode is
// left to the apply, which refuses what ygo cannot decode.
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
