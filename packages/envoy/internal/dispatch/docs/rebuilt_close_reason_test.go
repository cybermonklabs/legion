package docs

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/reearth/ygo/provider/websocket"
)

// deployedRebuiltCloseReason is the reason the deployed release's page compares a close with, as
// it stands in that release's @legion/contracts (DOCUMENT_REBUILT_CLOSE_REASON): that page drops
// its copy of the document and loads it afresh on this close alone, and keeps its editor offline
// on any other outside-schema close, so the reason this build writes is that page's input.
const deployedRebuiltCloseReason = "the document was rebuilt after this page loaded it"

// A page of the release before reads the close of a socket whose update carried the history a
// rebuild replaced by its reason, compared exactly. This release judges an outside-schema answer by
// its read, not by its close, so it changes no close reason: the rebuilt close keeps the code and
// the reason the deployed page compares.
func TestTheRebuiltCloseReasonIsUnchanged(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	holdRoomsResident(t, service)
	seedServiceText(t, service, artifactID, "Text.\n")
	if _, err := service.store.Pool.Exec(context.Background(),
		`insert into doc_retired_clients (artifact_id, client) values ($1, 7)`, artifactID); err != nil {
		t.Fatalf("store the document's retired client: %v", err)
	}
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("open the rebuilt room: %v", err)
	}
	live := service.srv.GetDoc(artifactID)
	if live == nil {
		t.Fatal("the rebuilt room is not resident")
	}
	err := service.onPeerUpdate(websocket.PeerUpdateInfo{
		Room: artifactID, Doc: live, Update: newProofHistory(t, 7).write("Old text.\n"),
	}, func() error { return nil })
	var closed *websocket.PeerClose
	if !errors.As(err, &closed) {
		t.Fatalf("the replaced history's update was answered %v, want a close", err)
	}
	if closed.Code != documentSchemaCloseCode || closed.Reason != deployedRebuiltCloseReason {
		t.Fatalf("the rebuilt close is %d %q, want %d %q, the code and the reason the deployed page compares",
			closed.Code, closed.Reason, documentSchemaCloseCode, deployedRebuiltCloseReason)
	}
}
