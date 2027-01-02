//go:build testhooks

package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type relayTap struct {
	roombus.Transport
	relays chan roombus.Relay
}

func (relayTap) MaxPayload() int64 { return 8 << 20 }

func (r relayTap) Publish(subject string, body []byte) error {
	if !strings.HasSuffix(subject, "."+string(roombus.KindRelay)) {
		return r.Transport.Publish(subject, body)
	}
	var relay roombus.Relay
	if err := json.Unmarshal(body, &relay); err != nil {
		return fmt.Errorf("decode the relay published on %s: %w", subject, err)
	}
	r.relays <- relay
	return nil
}

func TestTheNewestVersionHoldsWhatTwoProcessesWroteAtOneMoment(t *testing.T) {
	t.Parallel()
	const (
		behind         = "the page's process stores the edit before it takes in the agent's"
		measuredBefore = "the page's process measures the edit, takes in the agent's, then stores its own"
		waitingFirst   = "the page's process takes in the agent's edit, then stores the part that waited before the edit as it measured it"
		settled        = "the page's process measures the edit, takes in the agent's, then a settlement stores its own"
		measuredAfter  = "the page's process takes in the agent's edit before it measures its own"
		onItsOwnWrite  = "the page's process takes in the agent's edit and stores its own while a write of its own waits to be published"
		retyped        = "Second."
		awaited        = "a text inside the agent's"
		takenBack      = "Second, agent. back to Second."
		derived        = "the plan's id and the labels of the list"
		retypedWithID  = "Second. and the plan's id"
		commented      = "a comment's mark on First."
		awaitedBold    = "bold on the agent's words"
		awaitedRemoval = "the agent's words taken out"
		idAndAwaited   = "the plan's id and a text inside the agent's"
	)
	for _, c := range []struct {
		name          string
		order         string
		agentReplaces string
		agentDeletes  bool
		pageRetypes   string
		relayed       bool
		changed       bool
		version       bool
		named         bool
	}{
		{name: "the text that the agent replaces is typed again", order: behind, agentReplaces: "Second.", pageRetypes: retyped, changed: true, version: true, named: true},
		{name: "the text that the agent replaces is typed again", order: measuredBefore, agentReplaces: "Second.", pageRetypes: retyped, changed: true, version: true, named: true},
		{name: "the text that the agent replaces is typed again", order: settled, agentReplaces: "Second.", pageRetypes: retyped, changed: true, version: true, named: true},
		{name: "the text that the agent replaces is typed again", order: onItsOwnWrite, agentReplaces: "Second.", pageRetypes: retyped, changed: true, version: true, named: true},
		{name: "the agent's words are taken out", order: onItsOwnWrite, agentReplaces: "Second.", pageRetypes: takenBack, changed: true, version: true, named: true},
		{name: "a text beside the agent's is typed again", order: behind, agentReplaces: "First.", pageRetypes: retyped, changed: true, named: true},
		{name: "a text beside the agent's is typed again", order: measuredBefore, agentReplaces: "First.", pageRetypes: retyped, changed: true, named: true},
		{name: "a text beside the agent's is typed again", order: measuredAfter, agentReplaces: "First.", pageRetypes: retyped},
		{name: "the text that the agent deletes is typed again", order: measuredBefore, agentReplaces: "Second.", agentDeletes: true, pageRetypes: retyped, changed: true, version: true, named: true},
		{name: "the text that the agent deletes is typed again", order: settled, agentReplaces: "Second.", agentDeletes: true, pageRetypes: retyped, changed: true, version: true, named: true},
		{name: "a text of which the agent deletes a part is typed again", order: measuredBefore, agentReplaces: "ond", agentDeletes: true, pageRetypes: retyped, changed: true, version: true, named: true},
		{name: "a text of which the agent deletes a part is typed again", order: settled, agentReplaces: "ond", agentDeletes: true, pageRetypes: retyped, changed: true, version: true, named: true},
		{name: "a text typed into the agent's waits for it", order: behind, agentReplaces: "Second.", pageRetypes: awaited, changed: true, version: true, named: true},
		{name: "a text typed into the agent's waits for it", order: measuredBefore, agentReplaces: "Second.", pageRetypes: awaited, changed: true, version: true, named: true},
		{name: "a text typed into the agent's waits for it", order: waitingFirst, agentReplaces: "Second.", pageRetypes: awaited, changed: true, version: true, named: true},
		{name: "the page sets a heading's id and list labels by itself", order: behind, agentReplaces: "Second.", pageRetypes: derived, changed: true},
		{name: "the page sets a heading's id and list labels by itself", order: measuredBefore, agentReplaces: "Second.", pageRetypes: derived, changed: true},
		{name: "the page sets a heading's id and list labels by itself", order: settled, agentReplaces: "Second.", pageRetypes: derived, changed: true},
		{name: "the page sets a heading's id and list labels by itself", order: onItsOwnWrite, agentReplaces: "Second.", pageRetypes: derived, changed: true},
		{name: "a comment marks a text", order: behind, agentReplaces: "Second.", pageRetypes: commented, changed: true},
		{name: "bold on the agent's words waits for them", order: behind, agentReplaces: "Second.", pageRetypes: awaitedBold, changed: true, version: true, named: true},
		{name: "the removal of the agent's words waits for them", order: behind, agentReplaces: "Second.", pageRetypes: awaitedRemoval, changed: true, version: true, named: true},
		{name: "the page sets a heading's id in one update with a text that waits for the agent's", order: behind, agentReplaces: "Second.", pageRetypes: idAndAwaited, changed: true, version: true, named: true},
		{name: "the page sets a heading's id in one update with a text that waits for the agent's", order: measuredBefore, agentReplaces: "Second.", pageRetypes: idAndAwaited, changed: true, version: true, named: true},
		{name: "the page sets a heading's id in one update with a text that waits for the agent's", order: waitingFirst, agentReplaces: "Second.", pageRetypes: idAndAwaited, changed: true, version: true, named: true},
		{name: "a text is typed again and the page sets a heading's id in one update", order: behind, agentReplaces: "Second.", pageRetypes: retypedWithID, changed: true, version: true, named: true},
		{name: "the text that another page replaces is typed again", order: measuredBefore, agentReplaces: "Second.", pageRetypes: retyped, relayed: true, changed: true, version: true, named: true},
		{name: "the text that another page replaces is typed again", order: settled, agentReplaces: "Second.", pageRetypes: retyped, relayed: true, changed: true, version: true, named: true},
		{name: "a text beside another page's is typed again", order: measuredAfter, agentReplaces: "First.", pageRetypes: retyped, relayed: true},
		{name: "the page sets a heading's id and list labels by itself beside another page's edit", order: measuredBefore, agentReplaces: "Second.", pageRetypes: derived, relayed: true, changed: true},
	} {
		arrives := ""
		if c.relayed {
			arrives = ", which arrives as a relay"
		}
		t.Run(c.name+", "+c.order+arrives, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			document := createDocument(t, database, "# First")
			page, gated := newGatedServiceInstance(t, database)
			agent := newTestServiceOn(t, storetest.SecondProcess(t, database))
			agent.settle = time.Hour
			tap := relayTap{Transport: signalWireOf(database), relays: make(chan roombus.Relay, 64)}
			agent.persistence.pgVersioned().roomBus = roombus.New(tap, agent.processID, roombus.Options{})
			seedServiceText(t, page, document, "## Plan\n\nFirst.\n\nSecond.\n\n1. One\n2. Two\n")
			settleCurrentGeneration(t, page, document)
			bob := model.Actor{Kind: "user", ID: "bob"}
			page.addConnection(document, 1, bob)
			room := page.srv.GetDoc(document)
			parking := make(chan struct{})
			parked := make(chan struct{}, 1)
			page.beforeParkedAppend = func(string) {
				parked <- struct{}{}
				<-parking
			}

			var update []byte
			var stored int64
			agentsText := strings.TrimSuffix(c.agentReplaces, ".") + ", agent."
			if c.agentDeletes {
				agentsText = ""
			}
			parks := slices.Contains([]string{awaited, awaitedBold, awaitedRemoval}, c.pageRetypes)
			waits := parks || c.pageRetypes == idAndAwaited
			agentsEdit := model.EditOp{Op: "replace", Find: c.agentReplaces, With: agentsText}
			storedHead := func() (head int64) {
				t.Helper()
				if err := database.Pool.QueryRow(ctx, `select max(version) from doc_updates where artifact_id = $1`, document).Scan(&head); err != nil {
					t.Fatalf("read the document's stored head: %v", err)
				}
				return head
			}
			agentWrites := func() {
				t.Helper()
				if c.relayed {
					if err := agent.warmLiveDocument(ctx, document); err != nil {
						t.Fatalf("open the other page's room: %v", err)
					}
					otherRoom := agent.srv.GetDoc(document)
					if err := crdt.ApplyUpdateV1(otherRoom, transactedEdit(t, otherRoom, replaceRun(c.agentReplaces, agentsText)), "peer"); err != nil {
						t.Fatalf("the other page's edit: %v", err)
					}
				} else if _, err := joinedApplyOps(agent, document, []model.EditOp{agentsEdit}, agentVersionActor, nil); err != nil {
					t.Fatalf("the agent's edit: %v", err)
				}
				settleCurrentGeneration(t, agent, document)
				stored = storedHead()
			}
			pageOrigin := &struct{ page bool }{true}
			page.pageApplies.Store(pageOrigin, struct{}{})
			pageTypes := func() {
				t.Helper()
				if c.pageRetypes == takenBack {
					update = transactedEdit(t, room, replaceRun(agentsText, "Second."))
				}
				if err := crdt.ApplyUpdateV1(room, update, pageOrigin); err != nil {
					t.Fatalf("the page's edit: %v", err)
				}
				if parks {
					page.handOffParked(document)
					testwait.Receive(t, "the page's edit to wait for the agent's", parked)
				}
			}
			storesTheWaitingPart := func() {
				t.Helper()
				close(parking)
				if err := page.parkedAppends.WaitContext(ctx); err != nil {
					t.Fatalf("wait for the parked edit: %v", err)
				}
			}
			pageStores := func() {
				t.Helper()
				if c.order == waitingFirst {
					storesTheWaitingPart()
				}
				gated.release()
				if waits && c.order == measuredBefore {
					waitFor(t, roomWait(t), "the page's edit to be stored as it was measured beside the agent's", func() bool { return storedHead() > stored })
				}
				if c.order != waitingFirst {
					storesTheWaitingPart()
				}
				waitForLandedAppends(t, page, document)
			}
			pageTakesIn := func() {
				t.Helper()
				if c.relayed {
					relay := testwait.Receive(t, "the other process to relay its page's edit", tap.relays)
					relay.Room = document
					page.Relayed(ctx, relay)
					if held := page.instanceOf(room).cursor.heldThrough(); held != stored {
						t.Fatalf("the relay of updates %d to %d leaves the page's room at update %d, want %d without a catch-up", relay.First, relay.Head, held, stored)
					}
					return
				}
				if outcome, err := page.catchUpRoom(ctx, database.Pool, document, room); err != nil || outcome != catchUpApplied {
					t.Fatalf("the page's process takes in the agent's edit: outcome %v (%v), want it applied", outcome, err)
				}
			}
			if waits {
				agentWrites()
				if err := agent.warmLiveDocument(ctx, document); err != nil {
					t.Fatalf("open the agent's room: %v", err)
				}
			}
			switch c.pageRetypes {
			case awaited:
				update = transactedEdit(t, agent.srv.GetDoc(document), replaceRun(agentsText, strings.TrimSuffix(agentsText, ".")+", bob."))
			case idAndAwaited:
				id := transactedEdit(t, room, setHeadingID("plan"))
				text := transactedEdit(t, agent.srv.GetDoc(document), replaceRun(agentsText, strings.TrimSuffix(agentsText, ".")+", bob."))
				merged, err := crdt.MergeUpdatesV1(id, text)
				if err != nil {
					t.Fatalf("join the page's two edits: %v", err)
				}
				update = merged
			case awaitedBold:
				update = transactedEdit(t, agent.srv.GetDoc(document), boldWithin(t, ", agent"))
			case awaitedRemoval:
				update = transactedEdit(t, agent.srv.GetDoc(document), replaceRun(agentsText, "Second."))
			case commented:
				update = transactedEdit(t, room, commentOn("First."))
			case derived:
				update = transactedEdit(t, room, func(tree *pmdoc.Node) *pmdoc.Node { return labelOrderedListItems(setHeadingID("plan")(tree)) })
			case retyped:
				update = retypeRunAsPeer(t, room, retyped)
			case retypedWithID:
				id := transactedEdit(t, room, setHeadingID("plan"))
				merged, err := crdt.MergeUpdatesV1(retypeRunAsPeer(t, room, retyped), id)
				if err != nil {
					t.Fatalf("join the page's two edits: %v", err)
				}
				update = merged
			}
			gated.hold()
			switch c.order {
			case behind:
				if !waits {
					agentWrites()
				}
				pageTypes()
				pageStores()
				pageTakesIn()
			case measuredBefore, waitingFirst, settled:
				pageTypes()
				if !parks {
					waitFor(t, roomWait(t), "the page's edit to be measured", func() bool { return gated.waiting.Load() > 0 })
				}
				if !waits {
					agentWrites()
				}
				pageTakesIn()
				if c.order != settled {
					pageStores()
				}
			case measuredAfter:
				agentWrites()
				pageTakesIn()
				pageTypes()
				pageStores()
			case onItsOwnWrite:
				var once sync.Once
				page.beforePublish = func(*liveWrite) {
					once.Do(func() {
						agentWrites()
						pageTakesIn()
						pageTypes()
						pageStores()
					})
				}
				if _, err := joinedApplyOps(page, document, []model.EditOp{{Op: "replace", Find: "First.", With: "First, own."}}, agentVersionActor, nil); err != nil {
					t.Fatalf("the write of the page's process: %v", err)
				}
			}
			before := latestVersionNumber(t, page, document)
			settleNow(page, document)
			if c.order == settled {
				pageStores()
			}
			var changed bool
			if err := database.Pool.QueryRow(ctx, `
				select content_changed from doc_updates where artifact_id = $1 and version = $2
			`, document, stored+1).Scan(&changed); err != nil {
				t.Fatalf("read the page's stored edit: %v", err)
			}
			if changed != c.changed {
				t.Errorf("the page's edit is stored with content_changed = %v, want %v", changed, c.changed)
			}
			if c.agentDeletes {
				if err := crdt.ApplyUpdateV1(room, retypeRunAsPeer(t, room, "First."), "peer"); err != nil {
					t.Fatalf("the page's next edit: %v", err)
				}
				waitForLandedAppends(t, page, document)
				if err := database.Pool.QueryRow(ctx, `select content_changed from doc_updates where artifact_id = $1 order by version desc limit 1`, document).Scan(&changed); err != nil {
					t.Fatalf("read the page's next edit: %v", err)
				}
				if changed {
					t.Error("the page's next edit, measured after the agent's deletion was taken in, is stored as a change, want none")
				}
			}
			assertStoredOrder(t, page, document)
			for _, service := range []*Service{page, agent} {
				if err := service.Evict(ctx, document); err != nil {
					t.Fatalf("close a room: %v", err)
				}
			}
			live, _, _, err := agent.indexedRead(ctx, document)
			if err != nil {
				t.Fatalf("read the document: %v", err)
			}
			var newest string
			if err := database.Pool.QueryRow(ctx, `select markdown from artifact_versions where artifact_id = $1 order by number desc limit 1`, document).Scan(&newest); err != nil {
				t.Fatalf("read the newest version: %v", err)
			}
			if newest != live {
				t.Errorf("the newest version holds %q and the document %q, want them alike", newest, live)
			}
			if latest := latestVersionNumber(t, page, document); latest != before+map[bool]int{true: 1}[c.version] {
				t.Errorf("the settlement moved the newest version from %d to %d, want a new one: %v", before, latest, c.version)
			}
			if named := slices.Contains(latestVersionAuthors(t, page, document), bob); named != (c.version && c.named) {
				t.Errorf("the newest version names the page's user: %v, want %v", named, c.version && c.named)
			}
			owed := c.named && !c.version
			if pending := slices.Contains(pendingAuthors(t, page, document), bob); pending != owed {
				t.Errorf("the page's user waits for the next version: %v, want %v", pending, owed)
			}
			if _, err := joinedApplyOps(agent, document, []model.EditOp{{Op: "insert", After: "end", Markdown: "The agent's next text."}}, agentVersionActor, nil); err != nil {
				t.Fatalf("the agent's next edit: %v", err)
			}
			settleCurrentGeneration(t, agent, document)
			if named := slices.Contains(latestVersionAuthors(t, agent, document), bob); named != owed {
				t.Errorf("the agent's next version names the page's user: %v, want %v", named, owed)
			}
		})
	}
}

func TestAnEditOfWhatItsRoomHasNotReadIsTakenWhenItIsSentAgain(t *testing.T) {
	t.Parallel()
	const first, second = "agents-plan", "agents-plan-2"
	for _, c := range []struct {
		name     string
		replaces bool
		stores   bool
	}{
		{name: "the first id of another process's heading, which the room's catch-up meets"},
		{name: "the first id of another process's heading, which the room stores before it catches up", stores: true},
		{name: "another id for another process's heading, which the room's catch-up meets", replaces: true},
		{name: "another id for another process's heading, which the room stores before it catches up", replaces: true, stores: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			document := createDocument(t, database, "# First")
			page := newTestServiceOn(t, database)
			agent := newTestServiceOn(t, storetest.SecondProcess(t, database))
			page.settle, agent.settle = time.Hour, time.Hour
			seedServiceText(t, page, document, "## Plan\n\nFirst.")
			settleCurrentGeneration(t, page, document)
			page.addConnection(document, 1, model.Actor{Kind: "user", ID: "bob"})
			room := page.srv.GetDoc(document)
			storing, waiting := make(chan struct{}), make(chan struct{}, 1)
			letStore := sync.OnceFunc(func() { close(storing) })
			testcleanup.Add(t, letStore)
			page.beforeParkedAppend = func(string) {
				select {
				case waiting <- struct{}{}:
				default:
				}
				<-storing
			}

			if _, err := joinedApplyOps(agent, document, []model.EditOp{{Op: "insert", After: "end", Markdown: "## Agent's plan"}}, agentVersionActor, nil); err != nil {
				t.Fatalf("the agent's edit: %v", err)
			}
			settleCurrentGeneration(t, agent, document)
			if err := agent.warmLiveDocument(ctx, document); err != nil {
				t.Fatalf("open the agent's room: %v", err)
			}
			agentsRoom := agent.srv.GetDoc(document)
			id := first
			if c.replaces {
				if err := crdt.ApplyUpdateV1(agentsRoom, transactedEdit(t, agentsRoom, setLastHeadingID(first)), "peer"); err != nil {
					t.Fatalf("the first id of the agent's heading: %v", err)
				}
				waitForLandedAppends(t, agent, document)
				id = second
			}
			update := transactedEdit(t, agentsRoom, setLastHeadingID(id))
			send := func(room *crdt.Doc) {
				t.Helper()
				origin := &struct{ page bool }{true}
				page.pageApplies.Store(origin, struct{}{})
				if err := crdt.ApplyUpdateV1(room, update, origin); err != nil {
					t.Fatalf("the page's edit: %v", err)
				}
			}

			send(room)
			if stats := room.PendingStats(); stats.Items+stats.Guarded == 0 {
				t.Fatal("the page's edit does not wait for the agent's, so nothing here is tested")
			}
			page.handOffParked(document)
			testwait.Receive(t, "the page's edit to be handed to the store", waiting)
			if !c.stores {
				if _, err := page.catchUpRoom(ctx, database.Pool, document, room); !errors.Is(err, ErrRoomBehindHead) {
					t.Fatalf("the page's room takes in the agent's edit: %v, want %v", err, ErrRoomBehindHead)
				}
			}
			letStore()
			waitFor(t, roomWait(t), "the page's room to close", func() bool { return page.srv.GetDoc(document) != room })

			if err := page.warmLiveDocument(ctx, document); err != nil {
				t.Fatalf("open the page's room again: %v", err)
			}
			again := page.srv.GetDoc(document)
			send(again)
			waitForLandedAppends(t, page, document)
			if stats := again.PendingStats(); stats.Items+stats.Guarded+stats.DeleteRanges > 0 {
				t.Errorf("the edit that is sent again waits: %+v", stats)
			}
			for _, service := range []*Service{page, agent} {
				if err := service.Evict(ctx, document); err != nil {
					t.Fatalf("close a room: %v", err)
				}
			}
			tree, _, err := agent.loadTree(ctx, document)
			if err != nil {
				t.Fatalf("read the document: %v", err)
			}
			last := tree.Children[len(tree.Children)-1]
			if attrs, _ := last.Attrs.Core.(pmdoc.HeadingAttrs); last.Type != "heading" || attrs.ID != pmdoc.Some(id) {
				t.Errorf("the document ends with a %s of id %v, want the agent's heading with the page's id %q", last.Type, attrs.ID, id)
			}
			if markers := guardedMarkerCount(t, database, document); markers != 0 {
				t.Errorf("the document stores %d ranges that wait, want none", markers)
			}
			assertStoredOrder(t, page, document)
		})
	}
}

func transactedEdit(t *testing.T, room *crdt.Doc, edit func(*pmdoc.Node) *pmdoc.Node) []byte {
	t.Helper()
	page := crdt.New()
	if err := crdt.ApplyUpdateV1(page, crdt.EncodeStateAsUpdateV1(room, nil), nil); err != nil {
		t.Fatalf("open the page's document: %v", err)
	}
	tree, err := treeOf(page)
	if err != nil {
		t.Fatalf("read the page's document: %v", err)
	}
	fragment := page.GetXmlFragment(fragmentName)
	update := docspeer.Transact(page, func(txn *crdt.Transaction) {
		err = pmdoc.Update(txn, fragment, edit(tree))
	})
	if err != nil {
		t.Fatalf("edit the page's document: %v", err)
	}
	return update
}

func boldWithin(t *testing.T, part string) func(*pmdoc.Node) *pmdoc.Node {
	return func(tree *pmdoc.Node) *pmdoc.Node {
		for _, block := range tree.Children {
			for index, run := range block.Children {
				before, after, found := strings.Cut(run.Text, part)
				if !found {
					continue
				}
				block.Children = slices.Replace(block.Children, index, index+1,
					&pmdoc.Node{Type: "text", Text: before},
					&pmdoc.Node{Type: "text", Text: part, Marks: []pmdoc.Mark{{Type: "strong"}}},
					&pmdoc.Node{Type: "text", Text: after})
				return tree
			}
		}
		t.Fatalf("no text holds %q", part)
		return nil
	}
}

func setLastHeadingID(id string) func(*pmdoc.Node) *pmdoc.Node {
	return func(tree *pmdoc.Node) *pmdoc.Node {
		setHeadingID(id)(&pmdoc.Node{Children: tree.Children[len(tree.Children)-1:]})
		return tree
	}
}

func commentOn(text string) func(*pmdoc.Node) *pmdoc.Node {
	return func(tree *pmdoc.Node) *pmdoc.Node {
		for _, block := range tree.Children {
			for _, run := range block.Children {
				if run.Text == text {
					run.Marks = append(run.Marks, pmdoc.Mark{Type: string(MarkComment), Attrs: testRecordMarkAttrs("c1", "user:bob")})
				}
			}
		}
		return tree
	}
}

func TestAnUpdateIsAPersonsWhereItHoldsWhatNoPageWritesByItself(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		edit             func(*pmdoc.Node) *pmdoc.Node
		measured, waited bool
	}{
		"a word":                 {edit: replaceRun("First.", "First word."), measured: true, waited: true},
		"a block without text":   {edit: appendBlocks(t, "---\n"), measured: true, waited: true},
		"a word taken out":       {edit: replaceRun("First.", "Fir"), waited: true},
		"a word made bold":       {edit: boldBlock(t, "First."), waited: true},
		"a comment's mark":       {edit: commentOn("First."), waited: true},
		"a heading's new id":     {edit: setHeadingID("plan")},
		"the labels of the list": {edit: labelOrderedListItems},
	} {
		room, _ := peerEdit(t, documentOf(t, "## Plan\n\nFirst.\n\n1. One\n2. Two\n"), setHeadingID("old"))
		edited := transactedEdit(t, room, c.edit)
		if got := wroteTextOrBlock(edited); got != c.measured {
			t.Errorf("%s: puts in text or a block = %v, want %v", name, got, c.measured)
		}
		if got := wroteWhileWaiting(edited); got != c.waited {
			t.Errorf("%s, waiting for a missing edit: a person's = %v, want %v", name, got, c.waited)
		}
	}
}

func TestARepairMeasuredBeforeAnotherProcessesEditCountsAsAChange(t *testing.T) {
	t.Parallel()
	service, room := newTestService(t)
	if err := service.warmLiveDocument(t.Context(), room); err != nil {
		t.Fatalf("open the document's room: %v", err)
	}
	cursor := &roomCursor{}
	service.queueUpdateClass(room, emptyUpdateV1, documentUpdateClass{seq: 1, cursor: cursor, othersMeasured: 4}, true)
	repair := func(measured, taken int64, want bool) {
		t.Helper()
		cursor.othersTaken.Store(taken)
		if _, changed, err := service.repairClass(room, cursor, emptyUpdateV1); err != nil || changed != want {
			t.Errorf("a repair measured on another process's update %d, with update %d taken in since, counts as a change: %v (%v), want %v", measured, taken, changed, err, want)
		}
	}
	repair(4, 4, false)
	repair(4, 5, true)
	state := service.lockState(room)
	state.shadow = &roomShadow{doc: documentOf(t, "First.\n"), cursor: cursor, othersMeasured: 3}
	service.unlockState(room, state)
	repair(3, 4, true)
	repair(3, 3, false)
}
