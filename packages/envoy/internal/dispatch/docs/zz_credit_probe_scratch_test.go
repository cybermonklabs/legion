package docs

import (
	"slices"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestZZProbeRetakenReadPointCreditsTheEditItHolds(t *testing.T) {
	t.Parallel()
	service, artifactID, _, bob := aliceEditFixture(t, "First.\n\nSecond.\n")
	landed := landOnReadDrain(t, service, artifactID, replaceRun("Second.", "Second, bob."))
	retaken := service.liveWrites.readPointsRetaken.Load()
	version := agentWriteVersion(t, service, artifactID)
	if !landed() {
		t.Fatal("the write's read never reached its drain")
	}
	t.Logf("read points retaken by the write: %d", service.liveWrites.readPointsRetaken.Load()-retaken)
	_, markdown, _ := latestDocumentVersion(t, service.store, artifactID)
	t.Logf("named version %d markdown %q authors %+v", version.Number, markdown, version.Authors)
	if !slices.Contains(version.Authors, bob) {
		t.Errorf("the version holding bob's edit lists %+v, want bob", version.Authors)
	}
	notice, named := readEditNotice(t, service, artifactID)
	t.Logf("notice named=%t last=%+v editors=%v", named, notice.lastEditor, notice.editors)
	if !named || notice.lastEditor != bob {
		t.Errorf("the notice names %+v last, want bob", notice.lastEditor)
	}
}

func TestZZProbeAForkReadRaceStoresBobsUpdateInTheWrite(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	service, gated := newGatedServiceInstance(t, database)
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	if _, err := joinedReplaceText(service, artifactID, "First, alice.\n\nSecond.\n", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("alice's edit: %v", err)
	}
	stored := len(storedContentChanges(t, service.store, artifactID))
	service.addConnection(artifactID, 1, model.Actor{Kind: "user", ID: "bob"})
	room := service.srv.GetDoc(artifactID)
	update := retypedUnderAReplacement.update(t, room)
	gated.hold()
	service.afterForkRead = onFirst(artifactID, func() {
		if err := crdt.ApplyUpdateV1(room, update, "peer"); err != nil {
			t.Errorf("apply bob's update: %v", err)
		}
	})
	retaken := service.liveWrites.readPointsRetaken.Load()
	if err := retypedUnderAReplacement.write(service, artifactID); err != nil {
		t.Fatalf("the agent's write: %v", err)
	}
	service.afterForkRead = nil
	changes := storedContentChanges(t, service.store, artifactID)
	t.Logf("read points retaken: %d; the write's commit stored %d updates, classes %v", service.liveWrites.readPointsRetaken.Load()-retaken, len(changes)-stored, changes[stored:])
	measured := false
	service.beforeCaptureMeasure = func(name string) {
		if name == artifactID {
			measured = true
		}
	}
	before := latestVersionNumber(t, service, artifactID)
	settleNow(service, artifactID)
	t.Logf("settlement's capture measured an unstored update: %t; versions %d -> %d", measured, before, latestVersionNumber(t, service, artifactID))
}
