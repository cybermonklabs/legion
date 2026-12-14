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
	"github.com/reearth/ygo/persistence"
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
// (repairListItems). A history that already holds such an item is repaired as its room loads
// (repairLoadedListItems). The repair is recorded with the row that stores it
// (doc_list_item_repairs), and a commit that holds a repair reaches no page before that row is
// stored. The record guards the item against a page that never saw the repair: such a page cleans
// the item up as soon as it holds the merge, by deleting the item with each child it knows, which
// cannot name the repair's paragraph, and that deletion is dropped (listItemRepairs.guard).

// repairStoreTimeout bounds the store of a repair that rode in a stored commit, which waits for
// the document's lock: a store that takes longer fails the room, which reloads and repairs the
// item again at its load.
const repairStoreTimeout = 30 * time.Second

// listItemRepair is one repair: the item, the paragraph it inserted at the item's start, and the
// IDs of the structs it wrote, the paragraph and its block ID.
type listItemRepair struct {
	item, paragraph crdt.ID
	structs         *crdt.IDSet
}

// listItemRepairs is a room instance's record of its document's repaired items: each item's ID
// and the IDs of the paragraphs repairs inserted in it, from the room's own repairs, its load
// (readListItemRepairs) and its catch-ups (readCatchUp). A record is let go once its item is
// deleted, or once none of its paragraphs is live (listItemRepairs.guard).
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

func (r *listItemRepairs) addAll(repairs []listItemRepair) {
	for _, repair := range repairs {
		r.add(repair.item, repair.paragraph)
	}
}

// pageApply is a page's apply in flight (onPeerUpdate): guarded is set when the delete filter
// dropped its deletion of a repaired item, keep is the judgement a reconnect's SyncStep2 is applied
// under (judgeReconnect), nil for any other frame, and kept counts the items the keep rule kept.
type pageApply struct {
	guarded atomic.Bool
	keep    *keepJudgement
	kept    atomic.Int32
}

// installListItemRepair installs the room's repair (crdt.Doc.SetApplyRepair) and its guard
// (crdt.Doc.SetDeleteFilter) after the room's trusted load, so neither sees the load's apply. The
// repair runs for every remote apply that stands and changes a type: a page's frame, a catch-up
// batch, the room's apply of a published write and a guarded landing. A catch-up's records join
// the room's inside the apply of the rows that hold their paragraphs, so the guard never judges a
// record whose paragraph the room does not hold yet.
func (s *Service) installListItemRepair(doc *crdt.Doc, rendering *roomRendering, repairs *listItemRepairs) {
	fragment := rendering.fragment
	doc.SetApplyRepair(func(txn *crdt.Transaction, view *crdt.ApplyView) error {
		if catchUp, ok := txn.Origin.(*remoteUpdateOrigin); ok {
			repairs.addAll(catchUp.records)
		}
		made := repairListItems(txn, view, fragment)
		repairs.addAll(made)
		rendering.noteRepairs(txn, made)
		return nil
	})
	doc.SetDeleteFilter(func(origin any, view *crdt.ApplyView, deletes *crdt.IDSet) *crdt.IDSet {
		value, page := s.pageApplies.Load(origin)
		if !page {
			return nil
		}
		drop := repairs.guard(view, deletes)
		apply, ok := value.(*pageApply)
		if !ok {
			return drop
		}
		if drop != nil {
			apply.guarded.Store(true)
		}
		if apply.keep == nil {
			return drop
		}
		kept, items := repairs.keep(view, deletes, apply.keep)
		if items == 0 {
			return drop
		}
		apply.kept.Store(int32(items))
		if drop == nil {
			return kept
		}
		return crdt.MergeIDSets(drop, kept)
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
		paragraph := insertRepairParagraph(txn, item)
		itemID, _ := view.ItemID(item)
		paragraphID, _ := view.ItemID(paragraph)
		made = append(made, listItemRepair{item: itemID, paragraph: paragraphID, structs: view.SubtreeIDs(paragraph)})
	}
	return made
}

func insertRepairParagraph(txn *crdt.Transaction, item *crdt.YXmlElement) *crdt.YXmlElement {
	paragraph := crdt.NewYXmlElement("paragraph")
	paragraph.SetAttributeValue(txn, pmdoc.BlockIDAttr, pmdoc.MintBlockID())
	item.InsertElement(txn, 0, paragraph)
	return paragraph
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
//
// A record none of whose paragraphs is live guards nothing, and is let go: a page that deletes
// such an item cannot name a live repair paragraph, whether a later edit deleted the paragraphs or
// the history no longer holds them (the release before this one prunes rows without their
// records). The item, should it lose its leading paragraph again, is repaired again.
func (r *listItemRepairs) guard(view *crdt.ApplyView, deletes *crdt.IDSet) *crdt.IDSet {
	r.mu.Lock()
	defer r.mu.Unlock()
	var drop *crdt.IDSet
	for item, paragraphs := range r.items {
		if slices.ContainsFunc(paragraphs, deletes.HasID) {
			continue
		}
		element, ok := view.TypeByID(item)
		if !ok || view.Deleted(element) || !slices.ContainsFunc(paragraphs, func(paragraph crdt.ID) bool { return liveType(view, paragraph) }) {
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

// liveType is whether the document holds a type at id that is not deleted.
func liveType(view *crdt.ApplyView, id crdt.ID) bool {
	held, ok := view.TypeByID(id)
	return ok && !view.Deleted(held)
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

// keepCatchUpTimeout bounds the flush and catch-up a reconnect's SyncStep2 waits for before the
// keep rule judges it (catchUpForKeep): a room that cannot catch up within it keeps the items it
// would keep all the same, and never refuses the frame, which would loop while one process is
// slow and leave the page's unrelated edits unstored.
const keepCatchUpTimeout = 10 * time.Second

// keepJudgement is what a reconnect's SyncStep2 is judged under by the keep rule
// (listItemRepairs.keep): candidates, the live list items the frame deletes, and whether the room
// had caught up every update any process stored before the frame.
type keepJudgement struct {
	candidates []crdt.ID
	caughtUp   bool
}

// judgeReconnect prepares the keep rule's judgement of a reconnect's SyncStep2: a page that was
// offline can hold a merged item that no repair reached, which y-prosemirror cleaned up by deleting
// it, and send that cleanup with its own half of the merge in one frame, where no record of a
// repair can name it. Only a frame that deletes a live list item is judged, after the room has
// caught up (catchUpForKeep); every other frame answers nil at the cost of a decode of its delete
// set.
func (s *Service) judgeReconnect(info websocket.PeerUpdateInfo) *keepJudgement {
	ids, err := crdt.ContentIDsFromUpdateV1(info.Update)
	if err != nil || ids.Deletes.IsEmpty() {
		return nil
	}
	fragment := s.fragmentOf(info.Doc)
	var candidates []crdt.ID
	info.Doc.View(func(view *crdt.ApplyView) {
		walkListItems(view.XMLChildren(fragment), func(item *crdt.YXmlElement) {
			if id, ok := view.ItemID(item); ok && ids.Deletes.HasID(id) {
				candidates = append(candidates, id)
			}
		})
	})
	if len(candidates) == 0 {
		return nil
	}
	return &keepJudgement{candidates: candidates, caughtUp: s.catchUpForKeep(info.Room, info.Doc)}
}

// catchUpForKeep asks every other process that holds room to store its updates, catches the room
// up to the stored head, and reports whether the room then holds every update any process applied
// before the frame: an unanswered flush, a failed read, or a catch-up that does not finish within
// keepCatchUpTimeout is not caught up.
func (s *Service) catchUpForKeep(room string, live *crdt.Doc) bool {
	ctx, cancel := s.clock.WithTimeout(context.Background(), keepCatchUpTimeout)
	defer cancel()
	rooms, err := s.store.Pool.Rooms()
	if err != nil {
		return false
	}
	if _, _, unanswered, err := s.roomQueries.askMembers(ctx, rooms, room, roomQueryFlush); err != nil || len(unanswered) > 0 {
		return false
	}
	outcome, err := s.catchUpRoom(ctx, rooms, room, live)
	return err == nil && (outcome == catchUpCurrent || outcome == catchUpApplied)
}

// keep is what the room keeps back of a reconnect's SyncStep2 under the keep rule, with how many
// items it keeps. A list item is kept when the frame deletes it together with every leading
// paragraph it still holds (its paragraphs before its first child of another type), no repair
// record names a paragraph of it that is live and that the frame does not delete, and another
// child of the item was deleted before the frame: the other half of the merge the page cleaned up.
// A room that could not catch up may lack that other half, and keeps such an item all the same.
// What is kept back is the deletion of the item, of the types above it that the frame deletes, and
// of everything under the item but those leading paragraphs: their deletion applies, and the repair
// gives the item a leading paragraph of its own in the same apply. A deliberate deletion of such a
// whole item in such a frame comes back too, and the person deletes it again.
func (r *listItemRepairs) keep(view *crdt.ApplyView, deletes *crdt.IDSet, judged *keepJudgement) (*crdt.IDSet, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	drop := crdt.NewIDSet()
	kept := 0
	for _, id := range judged.candidates {
		held, _ := view.TypeByID(id)
		item, ok := held.(*crdt.YXmlElement)
		if !ok || view.Deleted(item) || !deletes.HasID(id) {
			continue
		}
		if slices.ContainsFunc(r.items[id], func(paragraph crdt.ID) bool { return liveType(view, paragraph) && !deletes.HasID(paragraph) }) {
			continue
		}
		leading := leadingParagraphs(view, item)
		if len(leading) == 0 || slices.ContainsFunc(leading, func(paragraph *crdt.YXmlElement) bool {
			paragraphID, _ := view.ItemID(paragraph)
			return !deletes.HasID(paragraphID)
		}) {
			continue
		}
		if judged.caughtUp && len(view.DeletedChildren(item)) == 0 {
			continue
		}
		keptBack := crdt.IntersectIDSets(deletes, view.SubtreeIDs(item))
		for _, paragraph := range leading {
			keptBack = crdt.ExcludeIDSet(keptBack, view.SubtreeIDs(paragraph))
		}
		drop = crdt.MergeIDSets(drop, keptBack, deletedAbove(view, item, deletes))
		kept++
	}
	return drop, kept
}

// leadingParagraphs is item's live children before its first child of another type.
func leadingParagraphs(view *crdt.ApplyView, item *crdt.YXmlElement) []*crdt.YXmlElement {
	var leading []*crdt.YXmlElement
	for _, child := range view.XMLChildren(item) {
		paragraph, ok := child.(*crdt.YXmlElement)
		if !ok || paragraph.NodeName != "paragraph" {
			break
		}
		leading = append(leading, paragraph)
	}
	return leading
}

// closeNarrowedPage closes, with the schema close, the socket of a page whose frame the room took
// without its deletion of a list item - a repaired item it never saw (listItemRepairs.guard), or
// one the keep rule kept (listItemRepairs.keep) - so the page reads the document again and shows
// the item, keeping its unsent edits. The frame stood, so ygo ignores a refusal the hook returns;
// ClosePeer sends the close after the frame's answer, which has the page drop the edit rather than
// send the deletion again on its next connection. The lines it logs name no text of the document.
func (s *Service) closeNarrowedPage(info websocket.PeerUpdateInfo, apply *pageApply) {
	var connection uint64
	if info.Context != nil {
		if state, ok := info.Context.Value(connectionContextKey{}).(*connectionState); ok && state != nil {
			connection = state.id
		}
	}
	if kept := apply.kept.Load(); kept > 0 {
		s.log().Info("dispatch: keep a list item a reconnecting page deleted with its leading paragraphs; the page reads the document again",
			"room", info.Room, "connection", connection, "items", kept, "caught_up", apply.keep.caughtUp)
	}
	if apply.guarded.Load() {
		s.log().Info("dispatch: close a page whose update deleted a repaired list item it never saw; the page reads the document again",
			"room", info.Room, "connection", connection)
	}
	s.srv.ClosePeer(info.Origin, documentSchemaCloseCode, contracts.DocumentSchemaCloseReason)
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

// repairWait is where the writer of a stored commit - a catch-up, a published write - finds the
// repair that rode in its commit, which the commit's drain queued for the room's persistence
// before the writer's apply returned (queueRepairOfStoredCommit).
type repairWait struct {
	queued atomic.Pointer[queuedRepair]
}

// queuedRepair is a stored commit's repair as its room queued it: the bytes its class is queued
// under, or failed where cutting it from the commit failed the room.
type queuedRepair struct {
	update []byte
	failed bool
}

// held is whether the writer's commit held a repair.
func (w *repairWait) held() bool {
	return w.queued.Load() != nil
}

// queueRepairOfStoredCommit queues the repairs of a commit whose own update is stored already - a
// catch-up's batch, a published write - as an update of the room instance's own: the repair's
// structs, cut from the commit, at the commit's position, stored by the room's persistence as a
// page's update is, with the records in the same transaction (relayOnceRepairStored). ygo hands
// the room's persistence the commit alone, whose class is stored.
func (s *Service) queueRepairOfStoredCommit(room string, instance *roomInstance, logged crdt.LoggedUpdate, seq uint64, repairs []listItemRepair, wait *repairWait) {
	_, cut, err := crdt.CutUpdateV1(logged.Update, repairStructs(repairs))
	if err != nil {
		s.failRoom(room, fmt.Errorf("cut a list item repair from the commit it rode in: %w", err))
		wait.queued.Store(&queuedRepair{failed: true})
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
	wait.queued.Store(&queuedRepair{update: queued.update})
}

// relayOnceRepairStored stores the repair a stored commit held (wait), with its record, and runs
// relay, the commit's relay to room's pages, only once it is stored, so no page receives a repair
// no row holds. It stores on a goroutine of its own and returns at once: the writer can hold the
// room's catch-up mutex, which a settlement that holds the document's lock waits for, and the
// append waits for that lock. The append is bounded (repairStoreTimeout), and one that fails fails
// the room, as any failed append of the room's does, which relays nothing of the commit and
// reloads from the store, repairing the item at its load (repairLoadedListItems).
func (s *Service) relayOnceRepairStored(room string, wait *repairWait, relay func()) {
	queued := wait.queued.Load()
	if queued == nil || queued.failed || !s.admit(&s.repairStores) {
		return
	}
	go func() {
		defer s.repairStores.Done()
		ctx, cancel := context.WithTimeout(context.Background(), repairStoreTimeout)
		defer cancel()
		// The commit's relay waits for this append, so the append lingers for nothing.
		asked := s.askRoomAppends(room)
		defer asked()
		adapter := &servicePersistenceAdapter{store: s.persistence, service: s}
		if stored, _ := adapter.StoreUpdateStored(ctx, room, queued.update); stored {
			relay()
		}
	}()
}

// repairLoadedListItems repairs, in doc as room's load decoded it, each live list item that does
// not start with a paragraph, and stores the repair with its record before the room serves any
// page: a history an earlier build stored, or one whose repair's store failed, can hold such an
// item, which no page can build. It answers the version the repair is stored at and the repairs,
// and 0 when doc holds no such item. The repair is written before the room's observers exist, so
// nothing else stores or relays it, and a repair that cannot be stored refuses the load, so no
// page reads the item without it.
func (s *Service) repairLoadedListItems(ctx context.Context, room string, doc *crdt.Doc) (persistence.Version, []listItemRepair, error) {
	var broken []*crdt.YXmlElement
	walkListItems(doc.GetXmlFragment(fragmentName).Children(), func(item *crdt.YXmlElement) {
		if !leadsWithParagraph(item) {
			broken = append(broken, item)
		}
	})
	if len(broken) == 0 {
		return 0, nil, nil
	}
	var update []byte
	unsubscribe := doc.OnUpdate(func(committed []byte, _ any) {
		update = append([]byte(nil), committed...)
	})
	paragraphs := make([]*crdt.YXmlElement, len(broken))
	doc.Transact(func(txn *crdt.Transaction) {
		for index, item := range broken {
			paragraphs[index] = insertRepairParagraph(txn, item)
		}
	})
	unsubscribe()
	repairs := make([]listItemRepair, len(broken))
	doc.View(func(view *crdt.ApplyView) {
		for index, item := range broken {
			repairs[index].item, _ = view.ItemID(item)
			repairs[index].paragraph, _ = view.ItemID(paragraphs[index])
		}
	})
	ctx, cancel := context.WithTimeout(ctx, repairStoreTimeout)
	defer cancel()
	version, err := s.persistence.AppendUpdatesWithCredit(ctx, room, []BrowserUpdate{{
		Update:         update,
		ContentChanged: true,
		Observed:       time.Now(),
		repairs:        repairs,
	}})
	if err != nil {
		return 0, nil, fmt.Errorf("store the repair of the list items the document's stored history left with no leading paragraph: %w", err)
	}
	s.log().Info("dispatch: repaired list items the document's stored history left with no leading paragraph",
		"room", room, "items", len(repairs), "version", version)
	return version, repairs, nil
}

// walkListItems calls visit for each list item under nodes, outermost first.
func walkListItems(nodes []crdt.XMLNode, visit func(item *crdt.YXmlElement)) {
	for _, node := range nodes {
		element, ok := node.(*crdt.YXmlElement)
		if !ok {
			continue
		}
		if element.NodeName == "list_item" {
			visit(element)
		}
		walkListItems(element.Children(), visit)
	}
}
