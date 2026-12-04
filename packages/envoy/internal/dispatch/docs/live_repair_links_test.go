package docs

// The settlement's memory of the links its last live repair wrote (doc_live_repair_links, section
// 5, item 8 of INFRA-4848's plan): a person's keystroke made before the repair's write reached
// their editor and applied after it can leave that link on part of an address, and the next
// settlement repairs it.

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	ygws "github.com/reearth/ygo/provider/websocket"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// crossingRoom is a live room a browser peer pasted shapes into, served by service over database,
// and, where a cell asks for one, stale: a second peer's copy of the room as it stood before the
// first settlement's live repair, which a keystroke is typed into after that repair has written.
// writer is the client id of the room that wrote the repair.
type crossingRoom struct {
	database   *store.Store
	service    *Service
	shutdown   func()
	artifactID string
	browser    *docstest.Peer
	stale      *crdt.Doc
	writer     crdt.ClientID
}

// startCrossingService is a service over database that runs each settlement itself, and its
// shutdown, which runs once whether a restart or the test's cleanup asks for it first.
func startCrossingService(t *testing.T, database *store.Store) (*Service, func()) {
	t.Helper()
	service := New(testServiceDeps(database))
	service.SetFormGate(formKept)
	service.settle = time.Hour // the test runs each settlement itself
	var once sync.Once
	shutdown := func() {
		once.Do(func() {
			if err := service.Shutdown(context.Background()); err != nil {
				t.Errorf("shutdown document service: %v", err)
			}
		})
	}
	testcleanup.Add(t, shutdown)
	return service, shutdown
}

// newCrossingRoom is a document seeded "First.\n" and settled, over which browser bob pasted
// paste, as the engine reads it (pmdoc.Parse); where peer is not 0, stale is a copy of the room
// as it then stands, under a client id peer below or above the room's (-1, +1).
func newCrossingRoom(t *testing.T, paste string, peer int) *crossingRoom {
	t.Helper()
	database := storetest.Open(t)
	room := &crossingRoom{database: database, artifactID: createDocument(t, database, "# First")}
	room.service, room.shutdown = startCrossingService(t, database)
	seedServiceText(t, room.service, room.artifactID, "First.\n")
	settleCurrentGeneration(t, room.service, room.artifactID)
	room.browser = connectBrowser(t, newTestServer(t, room.service).URL, room.artifactID, "bob")
	pasted, err := pmdoc.Parse(paste)
	if err != nil {
		t.Fatalf("Parse(%q): %v", paste, err)
	}
	typeAsBrowser(t, room.service, room.artifactID, room.browser, pasted)
	var state []byte
	err = room.service.srv.Apply(context.Background(), room.artifactID, func(doc *crdt.Doc, _ func(func(*crdt.Transaction))) {
		room.writer, state = doc.ClientID(), crdt.EncodeStateAsUpdateV1(doc, nil)
	})
	if err != nil && !errors.Is(err, ygws.ErrNoChanges) {
		t.Fatalf("read the room's state: %v", err)
	}
	if peer != 0 {
		room.stale = newDocumentCopy(crdt.WithClientID(room.writer + crdt.ClientID(peer)))
		if err := crdt.ApplyUpdateV1(room.stale, state, nil); err != nil {
			t.Fatalf("copy the room's state to the keystroke's peer: %v", err)
		}
	}
	return room
}

// settle runs the room's settlement (settleCurrentGeneration) and fails the test on a room it
// failed; it answers the room's tree before and after the settlement and the number of repairs
// the settlement wrote into the room.
func (r *crossingRoom) settle(t *testing.T) (before, after *pmdoc.Node, repairs int32) {
	t.Helper()
	before = liveTree(t, r.service, r.artifactID)
	count := countRepairs(t, r.service, r.artifactID)
	settleCurrentGeneration(t, r.service, r.artifactID)
	repairs = count()
	if err := r.service.roomFailure(r.artifactID); err != nil {
		t.Fatalf("the settlement failed the room: %v", err)
	}
	requireSettledAtLatestVersion(t, r.service, r.artifactID)
	return before, liveTree(t, r.service, r.artifactID), repairs
}

// restart closes the room's service, as a restart of Dispatch does, and serves the document from a
// new service over the same database, which bob's browser connects to again.
func (r *crossingRoom) restart(t *testing.T) {
	t.Helper()
	r.shutdown()
	r.service, r.shutdown = startCrossingService(t, r.database)
	r.browser = connectBrowser(t, newTestServer(t, r.service).URL, r.artifactID, "bob")
}

// typeStaleAt types x at the end of the index-th paragraph of the stale copy that holds text, and
// sends the room that keystroke's update through bob's connection, as the second peer's provider
// sends one it made before the room's repair reached it. It returns once the room's update
// observer has run for it.
func (r *crossingRoom) typeStaleAt(t *testing.T, text string, index int) {
	t.Helper()
	var target *crdt.YXmlText
	for _, child := range r.stale.GetXmlFragment(fragmentName).Children() {
		element, ok := child.(*crdt.YXmlElement)
		if !ok {
			continue
		}
		for _, inline := range element.Children() {
			if run, ok := inline.(*crdt.YXmlText); ok && strings.Contains(run.ToString(), text) {
				if index == 0 {
					target = run
				}
				index--
			}
		}
	}
	if target == nil {
		t.Fatalf("the keystroke's peer holds no paragraph with %q", text)
	}
	before := r.stale.StateVector()
	r.stale.Transact(func(txn *crdt.Transaction) { target.Insert(txn, target.Len(), "x", nil) })
	update := crdt.EncodeStateAsUpdateV1(r.stale, before)
	client := r.stale.ClientID()
	room := r.service.srv.GetDoc(r.artifactID)
	if room == nil {
		t.Fatal("the room is not resident while its browser is connected")
	}
	sentFrom := room.StateVector().Clock(client)
	recorded := make(chan struct{})
	var once sync.Once
	unsubscribe := room.OnUpdate(func([]byte, any) {
		if room.StateVector().Clock(client) > sentFrom {
			once.Do(func() { close(recorded) })
		}
	})
	defer unsubscribe()
	if err := r.browser.Write(ygsync.EncodeUpdate(update)); err != nil {
		t.Fatalf("send the keystroke: %v", err)
	}
	select {
	case <-recorded:
	case <-time.After(roomWait(t)):
		t.Fatal("the room did not record the keystroke within roomWait")
	}
}

// editAsBrowserTree makes browser's copy of the document hold what edit makes of it and sends
// the room the update, as a person's edit reaches it, once that copy holds the room's tree, the
// first settlement's repair included, and returns once the room holds the edited tree. It waits on
// the room's tree rather than on the browser's clock in the room (sendChangeAsBrowser's signal): an
// edit that only deletes, as taking a link off or a block out can, adds no item and moves no
// clock.
func editAsBrowserTree(t *testing.T, r *crossingRoom, edit func(*pmdoc.Node) *pmdoc.Node) {
	t.Helper()
	room := liveTree(t, r.service, r.artifactID)
	waitFor(t, roomWait(t), "the browser to hold the room's tree", func() bool {
		held := browserTree(r.browser)
		return held != nil && held.EqualWithBlockIDs(room)
	})
	var edited *pmdoc.Node
	_, unsubscribe := sendChangeAsBrowser(t, r.service, r.artifactID, r.browser, func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		current, err := treeOfTransaction(txn, fragment)
		if err != nil {
			return err
		}
		edited = edit(current)
		return pmdoc.Update(txn, fragment, edited)
	})
	defer unsubscribe()
	waitFor(t, roomWait(t), "the room to hold the browser's edit", func() bool {
		return liveTree(t, r.service, r.artifactID).Equal(edited)
	})
}

// liveRepairRow is the document's doc_live_repair_links row: the links its last live repair wrote,
// and whether there is a row.
func liveRepairRow(t *testing.T, database *store.Store, artifactID string) ([]liveRepairLink, bool) {
	t.Helper()
	var raw []byte
	err := database.Pool.QueryRow(context.Background(), `select links from doc_live_repair_links where artifact_id = $1::uuid`, artifactID).Scan(&raw)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, false
	case err != nil:
		t.Fatalf("read the document's live repair links: %v", err)
	}
	var links []liveRepairLink
	if err := json.Unmarshal(raw, &links); err != nil {
		t.Fatalf("decode the document's live repair links %s: %v", raw, err)
	}
	return links, true
}

// requireLiveRepairRow fails unless the document's row of live repair links holds want, in any
// order, or no row is there where want is empty.
func requireLiveRepairRow(t *testing.T, database *store.Store, artifactID, after string, want ...liveRepairLink) {
	t.Helper()
	links, ok := liveRepairRow(t, database, artifactID)
	if len(want) == 0 {
		if ok {
			t.Errorf("after %s the document's live repair links are %+v, want no row", after, links)
		}
		return
	}
	sorted := func(links []liveRepairLink) []liveRepairLink {
		out := slices.Clone(links)
		slices.SortFunc(out, func(a, b liveRepairLink) int { return strings.Compare(a.BlockID+a.Text, b.BlockID+b.Text) })
		return out
	}
	if !ok || !slices.Equal(sorted(links), sorted(want)) {
		t.Errorf("after %s the document's live repair links are %+v (a row: %t), want %+v", after, links, ok, want)
	}
}

// paragraphsHolding is the block id of each paragraph of tree whose text holds text, in order.
func paragraphsHolding(tree *pmdoc.Node, text string) []string {
	var ids []string
	for _, block := range tree.Children {
		if block.Type == "paragraph" && strings.Contains(blockText(block), text) {
			ids = append(ids, blockID(block))
		}
	}
	return ids
}

// linkedTextIn is the text of each run of the paragraph with block id that holds a link to href,
// in order.
func linkedTextIn(tree *pmdoc.Node, id, href string) []string {
	for _, block := range tree.Children {
		if blockID(block) != id {
			continue
		}
		text := blockText(block)
		var linked []string
		for _, link := range blockLinks(block) {
			if link.href == href {
				linked = append(linked, text[link.from:link.to])
			}
		}
		return linked
	}
	return nil
}

// requireOneWholeLinkIn fails unless the paragraph of tree with block id holds one link on the
// whole of address to its mailto: URL, and none to the address the first repair linked where that
// is another, as the room and the version must after the settlement repairs a crossed link.
func requireOneWholeLinkIn(t *testing.T, what string, tree *pmdoc.Node, id, address string) {
	t.Helper()
	if got := linkedTextIn(tree, id, "mailto:"+address); !slices.Equal(got, []string{address}) {
		t.Errorf("%s holds %s, linking %q to mailto:%s, want one link on the whole %s", what, linkSummary(tree), got, address, address)
	}
	if address != laterAddress {
		if got := linkedTextIn(tree, id, "mailto:"+laterAddress); len(got) != 0 {
			t.Errorf("%s holds %s, still linking %q to mailto:%s", what, linkSummary(tree), got, laterAddress)
		}
	}
}

// requireCrossing fails unless the room holds, in the paragraph with block id, the result the
// keystroke's client id gives under ygo, the server's Yjs: inside the repair's link, so that the
// link covers `smith@example.comx`, where the keystroke's peer's client id is below the writer's,
// and after it, the link on `smith@example.com` and the `x` plain, where it is above, as the
// planner's yjs run gave (the writer's link inside where the writer's client id is the higher).
func requireCrossing(t *testing.T, r *crossingRoom, id string, peer int) {
	t.Helper()
	tree := liveTree(t, r.service, r.artifactID)
	want := []string{laterAddress + "x"}
	if peer > 0 {
		want = []string{laterAddress}
	}
	if got := linkedTextIn(tree, id, "mailto:"+laterAddress); !slices.Equal(got, want) {
		t.Fatalf("with the keystroke's client id %+d of the writer's, ygo leaves the room holding %s, the repair's link on %q, want %q", peer, linkSummary(tree), got, want)
	}
	if !strings.Contains(blockText(topBlockWithID(tree, id)), laterAddress+"x") {
		t.Fatalf("the room holds %s, without the keystroke after %s", linkSummary(tree), laterAddress)
	}
}

// topBlockWithID is the document-level block of tree with block id, or an empty paragraph.
func topBlockWithID(tree *pmdoc.Node, id string) *pmdoc.Node {
	for _, block := range tree.Children {
		if blockID(block) == id {
			return block
		}
	}
	return &pmdoc.Node{Type: "paragraph"}
}

// The cells of item 8's table. Bob pastes `b-_www.@example.com./bob-smith@example.com`, whose
// rule tree the renderer cannot write, and the first settlement's live repair gives
// `smith@example.com` the base's link, which it remembers (doc_live_repair_links). Then, before
// the next settlement, each cell's event: a keystroke typed at the end of that link by a peer whose
// copy of the room predates the repair, applied after the repair's write, its client id below the
// writer's (the keystroke lands inside the link) or above it (after it), alone or beside a writer's
// link and a link the editor's property made; a person's edit that takes the remembered link off,
// or deletes its block; an API edit between the two settlements; a second settlement of updates
// the first covered; and an edit that leaves the room needing no repair. Each cell runs once with
// the next settlement on the same service and once after a restart of Dispatch, the document
// served by a new service over the same database (newTestServiceOn's database, startCrossingService).
func TestASettlementRepairsALinkItWroteThatAKeystrokeCrossed(t *testing.T) {
	t.Parallel()
	const shape = "b-_www.@example.com./bob-smith@example.com"
	const crossed = laterAddress + "x"
	writer := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	remembered := func(id, address string) liveRepairLink {
		return liveRepairLink{BlockID: id, Text: address, Target: "mailto:" + address}
	}
	type cell struct {
		name, paste string
		// peer is the keystroke's client id below (-1) or above (+1) the writer's, 0 for none.
		peer int
		// event acts on the room between the two settlements; check on the room after the
		// second. shapes is the block id of each paragraph holding the shape, in order.
		event func(t *testing.T, r *crossingRoom, shapes []string)
		check func(t *testing.T, r *crossingRoom, shapes []string, before, after *pmdoc.Node, repairs int32)
	}
	crossedRepaired := func(t *testing.T, r *crossingRoom, shapes []string, before, after *pmdoc.Node, repairs int32) {
		t.Helper()
		if repairs != 1 {
			t.Errorf("the second settlement wrote %d repairs into the room, want 1", repairs)
		}
		requireOneWholeLinkIn(t, "the room after the second settlement", after, shapes[0], crossed)
		// The version's read-back holds no block id: its block is found by its text, and it holds
		// one link on the whole address and none on any part of it (requireSettledAsItReadsBack).
		requireSettledAsItReadsBack(t, before, after, latestVersionMarkdown(t, r.service, r.artifactID), crossed)
		requireLiveRepairRow(t, r.database, r.artifactID, "the second settlement", remembered(shapes[0], crossed))
	}
	cells := []cell{
		{
			name:  "a link the last repair added, untouched",
			paste: shape + "\n\nOther words.\n",
			event: func(t *testing.T, r *crossingRoom, _ []string) {
				editAsBrowserTree(t, r, replaceRun("Other words.", "Other words, edited."))
			},
			check: func(t *testing.T, r *crossingRoom, shapes []string, before, after *pmdoc.Node, repairs int32) {
				if repairs != 0 {
					t.Errorf("the second settlement wrote %d repairs into the room, want none", repairs)
				}
				requireOneWholeLinkIn(t, "the room after the second settlement", after, shapes[0], laterAddress)
				requireSettledAsItReadsBack(t, before, after, latestVersionMarkdown(t, r.service, r.artifactID), laterAddress)
				requireLiveRepairRow(t, r.database, r.artifactID, "a second settlement whose repair wrote no link")
			},
		},
		{
			name: "a keystroke that landed inside the link", paste: shape + "\n", peer: -1,
			event: func(t *testing.T, r *crossingRoom, shapes []string) {
				r.typeStaleAt(t, "bob-"+laterAddress, 0)
				requireCrossing(t, r, shapes[0], -1)
			},
			check: crossedRepaired,
		},
		{
			name: "a keystroke that landed after the link", paste: shape + "\n", peer: +1,
			event: func(t *testing.T, r *crossingRoom, shapes []string) {
				r.typeStaleAt(t, "bob-"+laterAddress, 0)
				requireCrossing(t, r, shapes[0], +1)
			},
			check: crossedRepaired,
		},
		{
			name:  "a writer's link and a link the editor's property made beside it",
			paste: "Write to [us](mailto:a@b.co) or " + shape + "\n\nMail alice@example.com today.\n", peer: -1,
			event: func(t *testing.T, r *crossingRoom, shapes []string) {
				r.typeStaleAt(t, "bob-"+laterAddress, 0)
				requireCrossing(t, r, shapes[0], -1)
			},
			check: func(t *testing.T, r *crossingRoom, shapes []string, before, after *pmdoc.Node, repairs int32) {
				crossedRepaired(t, r, shapes, before, after, repairs)
				if got := linkedTextIn(after, shapes[0], "mailto:a@b.co"); !slices.Equal(got, []string{"us"}) {
					t.Errorf("the room holds %s, the writer's link on %q, want it on \"us\" as written", linkSummary(after), got)
				}
				alice := paragraphsHolding(after, "alice@example.com")
				if len(alice) != 1 || !slices.Equal(linkedTextIn(after, alice[0], "mailto:alice@example.com"), []string{"alice@example.com"}) {
					t.Errorf("the room holds %s, without the editor's link on alice@example.com as it was", linkSummary(after))
				}
			},
		},
		{
			name:  "a remembered link a person's edit took off",
			paste: shape + "\n",
			event: func(t *testing.T, r *crossingRoom, _ []string) {
				editAsBrowserTree(t, r, func(tree *pmdoc.Node) *pmdoc.Node {
					for _, block := range tree.Children {
						if strings.Contains(blockText(block), laterAddress) {
							for _, node := range block.Children {
								if node.Text == laterAddress {
									node.Marks = nil
								}
							}
							block.Children = joinedTexts(block.Children)
						}
					}
					return tree
				})
			},
			check: func(t *testing.T, r *crossingRoom, shapes []string, before, after *pmdoc.Node, repairs int32) {
				if repairs != 1 {
					t.Errorf("the second settlement wrote %d repairs into the room, want the live repair of the text as it stands", repairs)
				}
				requireOneWholeLinkIn(t, "the room after the second settlement", after, shapes[0], laterAddress)
				requireSettledAsItReadsBack(t, before, after, latestVersionMarkdown(t, r.service, r.artifactID), laterAddress)
				requireLiveRepairRow(t, r.database, r.artifactID, "the second settlement", remembered(shapes[0], laterAddress))
			},
		},
		{
			name:  "a remembered link whose block is gone",
			paste: shape + "\n\nOther words.\n",
			event: func(t *testing.T, r *crossingRoom, shapes []string) {
				editAsBrowserTree(t, r, func(tree *pmdoc.Node) *pmdoc.Node {
					tree.Children = slices.DeleteFunc(tree.Children, func(block *pmdoc.Node) bool { return blockID(block) == shapes[0] })
					return tree
				})
			},
			check: func(t *testing.T, r *crossingRoom, _ []string, before, after *pmdoc.Node, repairs int32) {
				if repairs != 0 {
					t.Errorf("the second settlement wrote %d repairs into the room, want none", repairs)
				}
				requireSettledAsItReadsBack(t, before, after, latestVersionMarkdown(t, r.service, r.artifactID), "")
				requireLiveRepairRow(t, r.database, r.artifactID, "a second settlement whose repair wrote no link")
			},
		},
		{
			name:  "an API edit between the two settlements",
			paste: shape + "\n\n" + shape + "\n", peer: -1,
			event: func(t *testing.T, r *crossingRoom, shapes []string) {
				first := 0
				if err := joinedWrite(r.service, func(ctx context.Context) error {
					_, err := r.service.ApplyOps(ctx, r.artifactID, []model.EditOp{{Op: "replace", Find: laterAddress, Occurrence: &first, With: "[write to smith](mailto:smith@example.com)"}}, writer, nil)
					return err
				}); err != nil {
					t.Fatalf("replace the first address's link with a writer's: %v", err)
				}
				edited := liveTree(t, r.service, r.artifactID)
				if got := linkedTextIn(edited, shapes[0], "mailto:"+laterAddress); !slices.Equal(got, []string{"write to smith"}) {
					t.Fatalf("the edit left the room holding %s, the first paragraph linking %q, want the writer's link alone", linkSummary(edited), got)
				}
				requireLiveRepairRow(t, r.database, r.artifactID, "an API edit of the first paragraph", remembered(shapes[1], laterAddress))
				r.typeStaleAt(t, "bob-"+laterAddress, 1)
				requireCrossing(t, r, shapes[1], -1)
			},
			check: func(t *testing.T, r *crossingRoom, shapes []string, before, after *pmdoc.Node, repairs int32) {
				crossedRepaired(t, r, shapes[1:], before, after, repairs)
				if got := linkedTextIn(after, shapes[0], "mailto:"+laterAddress); !slices.Equal(got, []string{"write to smith"}) {
					t.Errorf("the room holds %s, the first paragraph linking %q to mailto:%s, want the writer's link as written", linkSummary(after), got, laterAddress)
				}
			},
		},
		{
			name:  "a second settlement of updates the first one covered",
			paste: shape + "\n",
			event: func(t *testing.T, r *crossingRoom, shapes []string) {
				ctx := context.Background()
				tx, err := r.database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin the second clear: %v", err)
				}
				defer tx.Rollback(ctx)
				if err := lockDocumentRoom(ctx, tx, r.artifactID); err != nil {
					t.Fatalf("lock the document: %v", err)
				}
				other := []liveRepairLink{remembered(shapes[0], "other@example.com")}
				for _, clear := range []func() error{
					func() error { return clearSettlementPending(ctx, tx, r.artifactID, nil, nil) },
					func() error { return clearSettlementPending(ctx, tx, r.artifactID, nil, other) },
					func() error { return clearSettlementPendingRow(ctx, tx, r.artifactID, nil) },
					func() error { return clearSettlementPendingRow(ctx, tx, r.artifactID, other) },
				} {
					if err := clear(); err != nil {
						t.Fatalf("clear the pending settlement the first one deleted: %v", err)
					}
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatalf("commit the second clear: %v", err)
				}
				requireLiveRepairRow(t, r.database, r.artifactID, "clears that found no pending row", remembered(shapes[0], laterAddress))
			},
			check: func(t *testing.T, r *crossingRoom, shapes []string, before, after *pmdoc.Node, _ int32) {
				requireOneWholeLinkIn(t, "the room after a settlement owed nothing", after, shapes[0], laterAddress)
				requireLiveRepairRow(t, r.database, r.artifactID, "a settlement that found no pending row", remembered(shapes[0], laterAddress))
			},
		},
		{
			name:  "an edit after which the repair writes no link",
			paste: shape + "\n",
			event: func(t *testing.T, r *crossingRoom, shapes []string) {
				editAsBrowserTree(t, r, func(tree *pmdoc.Node) *pmdoc.Node {
					for _, block := range tree.Children {
						if blockID(block) == shapes[0] {
							block.Children = []*pmdoc.Node{{Type: "text", Text: "Plain words, and no address."}}
						}
					}
					return tree
				})
			},
			check: func(t *testing.T, r *crossingRoom, _ []string, before, after *pmdoc.Node, repairs int32) {
				if repairs != 0 {
					t.Errorf("the second settlement wrote %d repairs into the room, want none", repairs)
				}
				requireSettledAsItReadsBack(t, before, after, latestVersionMarkdown(t, r.service, r.artifactID), "")
				requireLiveRepairRow(t, r.database, r.artifactID, "a second settlement whose repair wrote no link")
			},
		},
	}
	for _, cell := range cells {
		for _, restart := range []bool{false, true} {
			name := cell.name + ", the next settlement"
			if restart {
				name = cell.name + ", a restart and the next settlement"
			}
			t.Run(name, func(t *testing.T) {
				r := newCrossingRoom(t, cell.paste, cell.peer)
				_, first, repairs := r.settle(t)
				if repairs != 1 {
					t.Fatalf("the first settlement wrote %d repairs into the room, want the one that gives %s the base's link", repairs, laterAddress)
				}
				shapes := paragraphsHolding(first, "bob-"+laterAddress)
				var links []liveRepairLink
				for _, id := range shapes {
					requireOneWholeLinkIn(t, "the room after the first settlement", first, id, laterAddress)
					links = append(links, remembered(id, laterAddress))
				}
				requireLiveRepairRow(t, r.database, r.artifactID, "the first settlement", links...)
				if cell.peer != 0 {
					var wrote uint64
					if err := r.service.srv.Apply(context.Background(), r.artifactID, func(doc *crdt.Doc, _ func(func(*crdt.Transaction))) {
						wrote = doc.StateVector().Clock(r.writer)
					}); err != nil && !errors.Is(err, ygws.ErrNoChanges) {
						t.Fatalf("read the room's state: %v", err)
					}
					if wrote <= r.stale.StateVector().Clock(r.writer) {
						t.Fatalf("the room's client %d wrote nothing the keystroke's peer lacks: the repair was another client's", r.writer)
					}
				}
				if restart {
					r.restart(t)
				}
				cell.event(t, r, shapes)
				before, after, repairs := r.settle(t)
				cell.check(t, r, shapes, before, after, repairs)
			})
		}
	}
}

// withoutCrossedLinks leaves the text it takes a crossed link off in one text node with the
// unmarked text on each side of it, as the reader reads such text: a room's text node with no
// marks holds none (pmdoc.Read leaves Marks nil), and the text that loses its link holds none
// either.
func TestWithoutCrossedLinksJoinsTheTextItUnlinksWithTheTextBesideIt(t *testing.T) {
	t.Parallel()
	const id = "crossed"
	target := "mailto:" + laterAddress
	tree := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{{
		Type:  "paragraph",
		Attrs: pmdoc.Attrs{pmdoc.BlockIDAttr: id},
		Children: []*pmdoc.Node{
			{Type: "text", Text: "Write to "},
			{Type: "text", Text: laterAddress + "x", Marks: []pmdoc.Mark{{Type: "link", Attrs: pmdoc.Attrs{"href": target}}}},
			{Type: "text", Text: " today."},
		},
	}}}
	untangled := withoutCrossedLinks(tree, []liveRepairLink{{BlockID: id, Text: laterAddress, Target: target}})
	children := untangled.Children[0].Children
	if want := "Write to " + laterAddress + "x today."; len(children) != 1 || children[0].Text != want || len(children[0].Marks) != 0 {
		t.Fatalf("withoutCrossedLinks leaves %s, want one unmarked text node %q", linkSummary(untangled), want)
	}
}

// joinedTexts is nodes with neighbouring text nodes under the same marks one, as the parser joins
// them.
func joinedTexts(nodes []*pmdoc.Node) []*pmdoc.Node {
	var out []*pmdoc.Node
	for _, node := range nodes {
		if last := len(out) - 1; node.Type == "text" && last >= 0 && out[last].Type == "text" && sameMarks(out[last].Marks, node.Marks) {
			out[last] = &pmdoc.Node{Type: "text", Attrs: out[last].Attrs, Text: out[last].Text + node.Text, Marks: out[last].Marks}
			continue
		}
		out = append(out, node)
	}
	return out
}
