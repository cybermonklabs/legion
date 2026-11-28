package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	"github.com/reearth/ygo/persistence"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// roomRebuilding is where holdRoomForRebuild found the document for an upload's rebuild that
// another rebuild holds (uploadRebuildRefused).
const roomRebuilding = "is being rebuilt by another request"

// documentRebuiltCloseReason is the reason refuseRetiredClients closes a browser with. The editor
// reads only the close's code (DocumentSchemaCloseCode).
const documentRebuiltCloseReason = "the document was rebuilt after this page loaded it"

// rebuildUpload stores op, an upload whose live state refuseUndecodable refused, as a fresh history
// of the document in place of an append: one seed update that holds what the upload left in the
// fork - tree, the fork's tree with every block id and anchor mark, and the fork's margin records -
// and none of the items the document's earlier versions deleted. Those deleted items are what take
// the live state past the decode cap. Each version an upload writes deletes the items of the tree
// before it and adds the items of its own, and the live state keeps both, so a document rewritten
// often enough refuses its next version whatever its size: a 12 KB document of 4,096 paragraphs
// does at its 127th version (TestAnUploadPastTheDecodeCapRebuildsTheDocument). The seed holds one
// version's items, which fit wherever that version's text does, and RebuildTx refuses a seed that
// does not as too large to store. It returns the seed and the version RebuildTx stores it at, which
// the record keeps as the operation's update and version, so the write's version, its credit and
// its publish follow as an append's do. The fork the transaction's later operations and reads take
// is the seed's, under a client of its own.
//
// It is a rebuild, so it first takes what a person's rebuild takes (holdRoomForRebuild), with
// roomHeld as its test of this process: a room resident or still loading here, or one another
// process holds, refuses it, and so does a fork the write did not read cold. A rebuild under an
// open room would leave that room holding the replaced history, which the write's publish would
// merge into the rebuilt one. Such a refusal is still the decode cap's, ErrDocumentTooLarge, and
// says what works next (uploadRebuildRefused).
//
// The seed lists every client of the history it replaces under retiredMapName (historyClients),
// so a browser that held the document before the rebuild and connects again after it cannot hand
// the old history back (refuseRetiredClients).
//
// A rebuild deletes the document's stored edit history, which on the rebuild route only a person
// may ask for. An upload's rebuild needs no person: the history it deletes holds nothing the upload
// keeps, since the upload replaces every word of the document, and every saved version stays, as
// do the block ids, anchors and margin records an append would have kept. api's rebuildArtifact
// says who decided it.
func (s *Service) rebuildUpload(ctx context.Context, op *liveOperation, tree *pmdoc.Node) ([]byte, persistence.Version, error) {
	write := op.write
	artifactID := write.artifactID
	if !write.cold {
		return nil, 0, uploadRebuildRefused(roomOpenHere)
	}
	where, err := s.holdRoomForRebuild(ctx, op.tx, artifactID, s.roomHeld)
	if errors.Is(err, ErrDocumentLive) {
		return nil, 0, uploadRebuildRefused(roomRebuilding)
	}
	if err != nil {
		return nil, 0, err
	}
	if where != "" {
		return nil, 0, uploadRebuildRefused(where)
	}
	seed, err := rebuiltSeed(tree, tree, historyClients(op.fork), marginRecords(op.fork))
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
	// The replaced history's clients are retired, this write's own among them, so the fork the
	// write goes on with writes under a client of its own.
	client := crdt.NewClientID()
	fork, err := buildFork(client, seed)
	if err != nil {
		return nil, 0, fmt.Errorf("decode rebuilt document: %w", err)
	}
	op.fork, write.fork, write.clientID = fork, fork, client
	slog.Info("dispatch: an upload past the decode cap rebuilt its document's history",
		"room", artifactID, "removed_updates", report.RemovedUpdates, "removed_snapshots", report.RemovedSnapshots, "head", report.Head)
	return seed, persistence.Version(report.Head), nil
}

// uploadRebuildRefused is the refusal of an upload past the decode cap that could not rebuild its
// document, which where says why: roomOpenHere, roomOpenElsewhere or roomRebuilding.
func uploadRebuildRefused(where string) error {
	return fmt.Errorf("%w: this upload would leave the document's live state past the %d items ygo decodes in one update, because that state keeps every item the document's earlier versions deleted. An upload removes those items only while no browser has the document open, and the document %s. Close it in every browser, then upload again after two minutes",
		ErrDocumentTooLarge, maxUpdateItems, where)
}

// rebuiltSeed writes tree into a fresh document, as encodeDocumentTreeHolding does with held, the
// tree the document already holds (nil for none): an element this build reads and may not create
// yet is put back where held holds it, not created (pmdoc.UpdateHolding). Beside it go the retired
// clients, listed under retiredMapName, each its client id in decimal against the clock it had
// reached, and margin, the margin records the document keeps, in the marks map under their keys,
// each map written in the order of its keys. It returns the document's first durable update.
func rebuiltSeed(tree, held *pmdoc.Node, retired map[crdt.ClientID]uint64, margin map[string]any) ([]byte, error) {
	doc := crdt.New()
	fragment := doc.GetXmlFragment(fragmentName)
	marks := doc.GetMap(marksMapName)
	list := doc.GetMap(retiredMapName)
	if err := doc.TransactE(func(transaction *crdt.Transaction) error {
		for _, client := range slices.Sorted(maps.Keys(retired)) {
			list.Set(transaction, strconv.FormatUint(uint64(client), 10), int64(retired[client]))
		}
		for _, key := range slices.Sorted(maps.Keys(margin)) {
			marks.Set(transaction, key, margin[key])
		}
		return pmdoc.UpdateHolding(transaction, fragment, tree, held)
	}); err != nil {
		return nil, err
	}
	return crdt.EncodeStateAsUpdateV1(doc, nil), nil
}

// historyClients is what a rebuild of history, a history that decodes, retires: every client its
// state vector names, at the clock it reached, and every client the history itself lists as retired
// by an earlier rebuild, so a browser holding any history the document has had is refused.
func historyClients(history *crdt.Doc) map[crdt.ClientID]uint64 {
	retired := retiredClientsOf(history)
	if retired == nil {
		retired = make(map[crdt.ClientID]uint64)
	}
	for client, clock := range history.StateVector() {
		retired[client] = max(retired[client], clock)
	}
	return retired
}

// retiredClientsOf is the clients doc lists under retiredMapName, each at the clock it had reached,
// nil for a document no rebuild seeded. A clock is stored as the integer rebuiltSeed wrote, which a
// decode reads back as an int64, a float64 past 32 bits or a BigInt past 53 (encoding.WriteAny).
// An entry whose key or value does not read as a client and a clock is no client.
func retiredClientsOf(doc *crdt.Doc) map[crdt.ClientID]uint64 {
	var retired map[crdt.ClientID]uint64
	doc.GetMap(retiredMapName).ForEach(func(key string, value any) {
		client, err := strconv.ParseUint(key, 10, 64)
		if err != nil {
			return
		}
		var clock uint64
		switch value := value.(type) {
		case int64:
			clock = uint64(max(value, 0))
		case float64:
			clock = uint64(max(value, 0))
		case encoding.BigInt:
			clock = uint64(max(int64(value), 0))
		default:
			return
		}
		if retired == nil {
			retired = make(map[crdt.ClientID]uint64)
		}
		retired[crdt.ClientID(client)] = clock
	})
	return retired
}

// marginRecords is every margin record history's marks map holds, under its key.
func marginRecords(history *crdt.Doc) map[string]any {
	return history.GetMap(marksMapName).Entries()
}

// refuseRetiredClients refuses a browser's update that carries the history its document's rebuild
// replaced: a struct or a delete range of a client the rebuilt history lists as retired
// (retiredMapName, which the room's instance read at its load). Such a browser held the document
// before the rebuild and connects again with it, and its whole-state message hands back every
// struct of the old history, of which the rebuilt room holds none: applied, the old document would
// stand beside the rebuilt one, every block twice, and settle as the document's next version. The
// close is the one the deployed editor answers by dropping its copy of the document and loading it
// again from the room (DocumentSchemaCloseCode, the dashboard's connection.ts), which then holds
// only the rebuilt history. A room whose history retired no client reads nothing of the update, and
// an update the scan cannot read is left to the apply, which refuses what ygo cannot decode.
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
			if at, retired := instance.retired[client]; retired {
				slog.Info("dispatch: refused a browser's update carrying the history its document's rebuild replaced",
					"room", info.Room, "update_bytes", len(info.Update), "client", uint64(client), "retired_at", at)
				return &websocket.PeerClose{Code: documentSchemaCloseCode, Reason: documentRebuiltCloseReason}
			}
		}
	}
	return nil
}
