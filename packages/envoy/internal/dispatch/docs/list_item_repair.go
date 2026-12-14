package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Two concurrent deletions of a list item's paragraphs can leave the item with no leading
// paragraph, which the schema refuses and an editor cannot build: y-prosemirror deletes such an
// item, nested text and all, in every page that holds it. So every apply into a room that leaves
// a list item so is repaired in its own transaction, before anything stores or relays it: an
// empty paragraph goes in at the item's start, and every child keeps its Yjs item
// (repairListItems). The repair is recorded with the row that stores it (doc_list_item_repairs),
// and the record guards the item against a page that never saw the repair: such a page cleans the
// item up as soon as it holds the merge, by deleting the item with each child it knows, which
// cannot name the repair's paragraph, and that deletion is dropped (listItemRepairs.guard).

// listItemRepair is one repair: the item, the paragraph it inserted at the item's start, and the
// IDs of the structs it wrote, the paragraph and its block ID.
type listItemRepair struct {
	item, paragraph crdt.ID
	structs         *crdt.IDSet
}

// listItemRepairs is a room instance's record of its document's repaired items: each item's ID
// and the IDs of the paragraphs repairs inserted in it, from the room's own repairs, its load
// (readListItemRepairs) and its catch-ups (readCatchUp). An item whose deletion a page applied is
// let go, since nothing deletes it again.
type listItemRepairs struct {
	mu    sync.Mutex
	items map[crdt.ID][]crdt.ID
}

func (r *listItemRepairs) add(item, paragraph crdt.ID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.items == nil {
		r.items = make(map[crdt.ID][]crdt.ID)
	}
	if !slices.Contains(r.items[item], paragraph) {
		r.items[item] = append(r.items[item], paragraph)
	}
}

// pageApply is a page's apply in flight (onPeerUpdate): guarded is set when the delete filter
// dropped its deletion of a repaired item.
type pageApply struct {
	guarded atomic.Bool
}

// installListItemRepair installs the room's repair (crdt.Doc.SetApplyRepair) and its guard
// (crdt.Doc.SetDeleteFilter) after the room's trusted load, so neither sees the load's apply. The
// repair runs for every remote apply that stands and changes a type: a page's frame, a catch-up
// batch, the room's apply of a published write and a guarded landing.
func (s *Service) installListItemRepair(doc *crdt.Doc, rendering *roomRendering, repairs *listItemRepairs) {
	fragment := rendering.fragment
	doc.SetApplyRepair(func(txn *crdt.Transaction, view *crdt.ApplyView) error {
		made := repairListItems(txn, view, fragment)
		for _, repair := range made {
			repairs.add(repair.item, repair.paragraph)
		}
		rendering.noteRepairs(txn, made)
		return nil
	})
	doc.SetDeleteFilter(func(origin any, view *crdt.ApplyView, deletes *crdt.IDSet) *crdt.IDSet {
		value, page := s.pageApplies.Load(origin)
		if !page {
			return nil
		}
		drop := repairs.guard(view, deletes)
		if apply, ok := value.(*pageApply); ok && drop != nil {
			apply.guarded.Store(true)
		}
		return drop
	})
}

// repairListItems inserts an empty paragraph, with a block ID of its own, at the start of each
// list item the transaction changed that is live under fragment and does not start with a
// paragraph. It reads only the types the transaction changed. An item it repaired already starts
// with a paragraph, so a second run in the same commit (a guarded landing that also drains) writes
// nothing.
func repairListItems(txn *crdt.Transaction, view *crdt.ApplyView, fragment *crdt.YXmlFragment) []listItemRepair {
	var made []listItemRepair
	for _, changed := range view.ChangedTypes() {
		item, ok := changed.(*crdt.YXmlElement)
		if !ok || item.NodeName != "list_item" || leadsWithParagraph(item) || !liveUnder(view, item, fragment) {
			continue
		}
		paragraph := crdt.NewYXmlElement("paragraph")
		paragraph.SetAttributeValue(txn, pmdoc.BlockIDAttr, pmdoc.MintBlockID())
		item.InsertElement(txn, 0, paragraph)
		itemID, _ := view.ItemID(item)
		paragraphID, _ := view.ItemID(paragraph)
		made = append(made, listItemRepair{item: itemID, paragraph: paragraphID, structs: view.SubtreeIDs(paragraph)})
	}
	return made
}

func leadsWithParagraph(item *crdt.YXmlElement) bool {
	leads := false
	item.EachChild(func(_ int, child crdt.XMLNode) bool {
		element, ok := child.(*crdt.YXmlElement)
		leads = ok && element.NodeName == "paragraph"
		return false
	})
	return leads
}

// liveUnder reports whether node and each type above it is live, up to fragment.
func liveUnder(view *crdt.ApplyView, node crdt.SharedType, fragment *crdt.YXmlFragment) bool {
	for node != nil {
		if node == crdt.SharedType(fragment) {
			return true
		}
		if view.Deleted(node) {
			return false
		}
		node = node.Parent()
	}
	return false
}

// guard is what the room drops of a page frame's deletes: for each recorded item that the frame
// deletes, itself or by deleting a type above it, while it deletes none of the item's recorded
// paragraphs, the item's subtree and the types above it that the frame deletes. A page that held
// a repair and deletes the item, or a type above it, deletes the repair's paragraph with it, so
// its deletion applies whole; a page that never saw the repair cannot name the paragraph, so its
// deletion, a cleanup of the merged item or a deliberate deletion made before the repair reached
// it, is dropped. The rest of the frame applies. Nil drops nothing.
func (r *listItemRepairs) guard(view *crdt.ApplyView, deletes *crdt.IDSet) *crdt.IDSet {
	r.mu.Lock()
	defer r.mu.Unlock()
	var drop *crdt.IDSet
	for item, paragraphs := range r.items {
		if slices.ContainsFunc(paragraphs, deletes.HasID) {
			continue
		}
		element, ok := view.TypeByID(item)
		if !ok {
			continue
		}
		if view.Deleted(element) {
			delete(r.items, item)
			continue
		}
		above := deletedAbove(view, element, deletes)
		if !deletes.HasID(item) && above.IsEmpty() {
			continue
		}
		if drop == nil {
			drop = crdt.NewIDSet()
		}
		drop = crdt.MergeIDSets(drop, crdt.IntersectIDSets(deletes, view.SubtreeIDs(element)), above)
	}
	return drop
}

// deletedAbove is the items of the types above element that deletes names. Deleting one of them
// would delete element with it.
func deletedAbove(view *crdt.ApplyView, element crdt.SharedType, deletes *crdt.IDSet) *crdt.IDSet {
	above := crdt.NewIDSet()
	for node := element.Parent(); node != nil; node = node.Parent() {
		if id, ok := view.ItemID(node); ok && deletes.HasID(id) {
			above.Add(id.Client, id.Clock, 1)
		}
	}
	return above
}

// errRepairedItemGuarded is the cause a page's socket is closed with when the room dropped its
// frame's deletion of a repaired item it never saw (listItemRepairs.guard). ygo reads CloseCode off
// the cause and sends that close frame.
var errRepairedItemGuarded error = repairedItemGuarded{}

type repairedItemGuarded struct{}

func (repairedItemGuarded) Error() string {
	return "the page deleted a repaired list item it never saw; it reads the document again"
}

// CloseCode is the schema close, on which the page drops its copy of the document, reads it again
// and shows the item, keeping its unsent edits.
func (repairedItemGuarded) CloseCode() (int, string) {
	return documentSchemaCloseCode, contracts.DocumentSchemaCloseReason
}

// closeGuardedPage closes the socket of a page whose frame the room took without its deletion of a
// repaired item. The frame stood, so ygo ignores a refusal the hook returns; the socket's own
// context is cancelled instead, as a re-check closes one.
func (s *Service) closeGuardedPage(info websocket.PeerUpdateInfo) {
	if info.Context == nil {
		return
	}
	connection, ok := info.Context.Value(connectionContextKey{}).(*connectionState)
	if !ok || connection == nil || connection.admission == nil {
		return
	}
	s.log().Info("dispatch: close a page whose update deleted a repaired list item it never saw; the page reads the document again",
		"room", info.Room, "connection", connection.id)
	connection.admission.cancel(errRepairedItemGuarded)
}

// insertListItemRepairsStatement records the repairs one stored row holds, with the row's version.
const insertListItemRepairsStatement = `
	insert into doc_list_item_repairs (artifact_id, version, item_client, item_clock, paragraph_client, paragraph_clock)
	select $1::uuid, $2::bigint, item_client, item_clock, paragraph_client, paragraph_clock
	from unnest($3::bigint[], $4::bigint[], $5::bigint[], $6::bigint[]) as recorded(item_client, item_clock, paragraph_client, paragraph_clock)
	on conflict do nothing`

func repairColumns(repairs []listItemRepair) (itemClients, itemClocks, paragraphClients, paragraphClocks []int64) {
	for _, repair := range repairs {
		itemClients = append(itemClients, int64(uint64(repair.item.Client)))
		itemClocks = append(itemClocks, int64(repair.item.Clock))
		paragraphClients = append(paragraphClients, int64(uint64(repair.paragraph.Client)))
		paragraphClocks = append(paragraphClocks, int64(repair.paragraph.Clock))
	}
	return
}

// readListItemRepairs is every repair recorded for room, which a room's load reads.
func readListItemRepairs(ctx context.Context, q store.Queryer, room string) ([]listItemRepair, error) {
	rows, err := q.Query(ctx, `
		select item_client, item_clock, paragraph_client, paragraph_clock
		from doc_list_item_repairs where artifact_id = $1`, room)
	if err != nil {
		return nil, fmt.Errorf("read the document's list item repairs: %w", err)
	}
	defer rows.Close()
	var repairs []listItemRepair
	for rows.Next() {
		var itemClient, itemClock, paragraphClient, paragraphClock int64
		if err := rows.Scan(&itemClient, &itemClock, &paragraphClient, &paragraphClock); err != nil {
			return nil, fmt.Errorf("read the document's list item repairs: %w", err)
		}
		repairs = append(repairs, recordedRepair(itemClient, itemClock, paragraphClient, paragraphClock))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the document's list item repairs: %w", err)
	}
	return repairs, nil
}

func recordedRepair(itemClient, itemClock, paragraphClient, paragraphClock int64) listItemRepair {
	return listItemRepair{
		item:      crdt.ID{Client: crdt.ClientID(uint64(itemClient)), Clock: uint64(itemClock)},
		paragraph: crdt.ID{Client: crdt.ClientID(uint64(paragraphClient)), Clock: uint64(paragraphClock)},
	}
}

// decodeRepairRecords reads the catch-up's sixth column: a JSON array of [item client, item clock,
// paragraph client, paragraph clock], nil for none.
func decodeRepairRecords(column []byte) ([]listItemRepair, error) {
	if len(column) == 0 {
		return nil, nil
	}
	var records [][4]int64
	if err := json.Unmarshal(column, &records); err != nil {
		return nil, fmt.Errorf("read the list item repairs of the rows a catch-up takes in: %w", err)
	}
	repairs := make([]listItemRepair, len(records))
	for index, record := range records {
		repairs[index] = recordedRepair(record[0], record[1], record[2], record[3])
	}
	return repairs, nil
}

// repairStructs is the client-clock ranges of the structs repairs wrote, for crdt.CutUpdateV1.
func repairStructs(repairs []listItemRepair) map[crdt.ClientID][]crdt.ClockRange {
	ranges := make(map[crdt.ClientID][]crdt.ClockRange)
	for _, repair := range repairs {
		for _, client := range repair.structs.Clients() {
			for _, span := range repair.structs.Ranges(client) {
				ranges[client] = append(ranges[client], crdt.ClockRange{Clock: span.Clock, Len: span.Len})
			}
		}
	}
	return ranges
}

// repairWait is where the writer of a stored commit - a catch-up, a published write - learns
// whether the room stored the repair that rode in its commit (queueRepairOfStoredCommit), set by
// the commit's drain before the writer's apply returns.
type repairWait struct {
	result atomic.Pointer[chan bool]
}

// stored waits for the room's store of the repair the commit held, and reports whether the room
// stored it: true for a commit that held none.
func (w *repairWait) stored() bool {
	result := w.result.Load()
	if result == nil {
		return true
	}
	return <-*result
}

// queueRepairOfStoredCommit queues the repairs of a commit whose own update is stored already - a
// catch-up's batch, a published write - as an update of the room instance's own: the repair's
// structs, cut from the commit, at the commit's position, stored by the room's persistence as a
// page's update is, with the records in the same transaction, and answers on wait whether it was
// stored. ygo hands the room's persistence the commit alone, whose class is stored, so the room's
// persistence is handed the repair here, on a goroutine of its own: a catch-up can run under a
// settlement that holds the document's advisory lock, which the append waits for, and that
// settlement stores the repair itself when it flushes the room. The writer relays the commit only
// once the repair is stored (catchUpRoom, publishLiveUpdate), unless a settlement's transaction
// stores it; an append that fails fails the room, as for any of its updates, and the room reloads
// from the store having relayed nothing of the repair.
func (s *Service) queueRepairOfStoredCommit(room string, instance *roomInstance, logged crdt.LoggedUpdate, seq uint64, repairs []listItemRepair, wait *repairWait) {
	result := make(chan bool, 1)
	wait.result.Store(&result)
	_, cut, err := crdt.CutUpdateV1(logged.Update, repairStructs(repairs))
	if err != nil {
		s.failRoom(room, fmt.Errorf("cut a list item repair from the commit it rode in: %w", err))
		result <- false
		return
	}
	class := documentUpdateClass{
		seq:            seq,
		contentChanged: true,
		durable:        true,
		cursor:         &instance.cursor,
		resident:       instance.resident,
		observed:       time.Now(),
		instance:       instance,
		repairs:        repairs,
	}
	queued := s.queueUpdateClass(room, cut, class, false)
	instance.listUnstored(queued)
	if !s.admit(&s.repairStores) {
		result <- false
		return
	}
	go func() {
		defer s.repairStores.Done()
		// The writer waits for this append before it relays, so the append lingers for nothing.
		asked := s.askRoomAppends(room)
		defer asked()
		adapter := &servicePersistenceAdapter{store: s.persistence, service: s}
		stored, _ := adapter.StoreUpdateStored(context.Background(), room, queued.update)
		result <- stored
	}()
}
