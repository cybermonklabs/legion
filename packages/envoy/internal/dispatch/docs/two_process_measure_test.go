//go:build testhooks

package docs

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheNewestVersionHoldsWhatTwoProcessesWroteAtOneMoment(t *testing.T) {
	t.Parallel()
	const (
		behind           = "the page's process stores the edit before it takes in the agent's"
		measuredBefore   = "the page's process measures the edit, takes in the agent's, then stores its own"
		settled          = "the page's process measures the edit, takes in the agent's, then a settlement stores its own"
		measuredAfter    = "the page's process takes in the agent's edit before it measures its own"
		onItsOwnWrite    = "the page's process takes in the agent's edit and stores its own while a write of its own waits to be published"
		retyped, awaited = "Second.", ""
		takenBack        = "Second, agent. back to Second."
	)
	for _, c := range []struct {
		name          string
		order         string
		agentReplaces string
		agentDeletes  bool
		pageRetypes   string
		changed       bool
		version       bool
	}{
		{name: "the text that the agent replaces is typed again", order: behind, agentReplaces: "Second.", pageRetypes: retyped, changed: true, version: true},
		{name: "the text that the agent replaces is typed again", order: measuredBefore, agentReplaces: "Second.", pageRetypes: retyped, changed: true, version: true},
		{name: "the text that the agent replaces is typed again", order: settled, agentReplaces: "Second.", pageRetypes: retyped, changed: true, version: true},
		{name: "the text that the agent replaces is typed again", order: onItsOwnWrite, agentReplaces: "Second.", pageRetypes: retyped, changed: true, version: true},
		{name: "the agent's words are taken out", order: onItsOwnWrite, agentReplaces: "Second.", pageRetypes: takenBack, changed: true, version: true},
		{name: "a text beside the agent's is typed again", order: behind, agentReplaces: "First.", pageRetypes: retyped, changed: true},
		{name: "a text beside the agent's is typed again", order: measuredBefore, agentReplaces: "First.", pageRetypes: retyped, changed: true},
		{name: "a text beside the agent's is typed again", order: measuredAfter, agentReplaces: "First.", pageRetypes: retyped},
		{name: "the text that the agent deletes is typed again", order: measuredBefore, agentReplaces: "Second.", agentDeletes: true, pageRetypes: retyped, changed: true, version: true},
		{name: "the text that the agent deletes is typed again", order: settled, agentReplaces: "Second.", agentDeletes: true, pageRetypes: retyped, changed: true, version: true},
		{name: "a text of which the agent deletes a part is typed again", order: measuredBefore, agentReplaces: "ond", agentDeletes: true, pageRetypes: retyped, changed: true, version: true},
		{name: "a text of which the agent deletes a part is typed again", order: settled, agentReplaces: "ond", agentDeletes: true, pageRetypes: retyped, changed: true, version: true},
		{name: "a text typed into the agent's waits for it", order: behind, agentReplaces: "Second.", pageRetypes: awaited, changed: true, version: true},
		{name: "a text typed into the agent's waits for it", order: measuredBefore, agentReplaces: "Second.", pageRetypes: awaited, changed: true, version: true},
	} {
		t.Run(c.name+", "+c.order, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			document := createDocument(t, database, "# First")
			page, gated := newGatedServiceInstance(t, database)
			agent := newTestServiceOn(t, storetest.SecondProcess(t, database))
			agent.settle = time.Hour
			seedServiceText(t, page, document, "First.\n\nSecond.\n")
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
			agentWrites := func() {
				t.Helper()
				if _, err := joinedApplyOps(agent, document, []model.EditOp{{Op: "replace", Find: c.agentReplaces, With: agentsText}}, agentVersionActor, nil); err != nil {
					t.Fatalf("the agent's edit: %v", err)
				}
				settleCurrentGeneration(t, agent, document)
				if err := database.Pool.QueryRow(ctx, `select max(version) from doc_updates where artifact_id = $1`, document).Scan(&stored); err != nil {
					t.Fatalf("read the document's head after the agent's edit: %v", err)
				}
			}
			pageTypes := func() {
				t.Helper()
				if c.pageRetypes == takenBack {
					_, update = peerEdit(t, room, replaceRun(agentsText, "Second."))
				}
				if err := crdt.ApplyUpdateV1(room, update, "peer"); err != nil {
					t.Fatalf("the page's edit: %v", err)
				}
				if c.pageRetypes == awaited {
					page.handOffParked(document)
					testwait.Receive(t, "the page's edit to wait for the agent's", parked)
				}
			}
			pageStores := func() {
				t.Helper()
				gated.release()
				close(parking)
				waitForLandedAppends(t, page, document)
				if err := page.parkedAppends.WaitContext(ctx); err != nil {
					t.Fatalf("wait for the parked edit: %v", err)
				}
			}
			pageTakesIn := func() {
				t.Helper()
				if outcome, err := page.catchUpRoom(ctx, database.Pool, document, room); err != nil || outcome != catchUpApplied {
					t.Fatalf("the page's process takes in the agent's edit: outcome %v (%v), want it applied", outcome, err)
				}
			}
			switch c.pageRetypes {
			case awaited:
				agentWrites()
				if err := agent.warmLiveDocument(ctx, document); err != nil {
					t.Fatalf("open the agent's room: %v", err)
				}
				_, update = peerEdit(t, agent.srv.GetDoc(document), replaceRun(agentsText, strings.TrimSuffix(agentsText, ".")+", bob."))
			case retyped:
				update = retypeRunAsPeer(t, room, c.pageRetypes)
			}
			gated.hold()
			switch c.order {
			case behind:
				if c.pageRetypes != awaited {
					agentWrites()
				}
				pageTypes()
				pageStores()
				pageTakesIn()
			case measuredBefore, settled:
				pageTypes()
				if c.pageRetypes != awaited {
					waitFor(t, roomWait(t), "the page's edit to be measured", func() bool { return gated.waiting.Load() > 0 })
					agentWrites()
				}
				pageTakesIn()
				if c.order == measuredBefore {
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
			if err := database.Pool.QueryRow(ctx, `select content_changed from doc_updates where artifact_id = $1 and version = $2`, document, stored+1).Scan(&changed); err != nil {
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
			if named := slices.Contains(latestVersionAuthors(t, page, document), bob); named != c.version {
				t.Errorf("the newest version names the page's user: %v, want %v", named, c.version)
			}
		})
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
