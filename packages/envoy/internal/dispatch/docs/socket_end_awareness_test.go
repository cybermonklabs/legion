//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Awareness sent by a revoked page never reaches another reader, even briefly before teardown
// removes it. A live announcement before the revoke proves the same stream reaches that reader.
// The close and a subsequent document answer put the reader's FIFO awareness history past the
// revoked page's input; final awareness state alone could hide an announcement behind its removal.
func TestARevokedPagesAwarenessNeverReachesTheRoomAfterItsEnd(t *testing.T) {
	// Not parallel: pmdoc.UseStagedBlockForTest replaces the process-wide block manifest.
	restore, err := pmdoc.UseStagedBlockForTest("future", false)
	if err != nil {
		t.Fatalf("stage the future block as not creatable: %v", err)
	}
	testcleanup.Add(t, restore)
	version, creatable := pmdoc.SchemaVersion(), pmdoc.SchemaCreatable()
	alicePage := schemaPage{version: version - 1, creatable: creatable, valid: true}
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "A small document.\n")
	server := newRecordingServer(t, service)
	bob := connectBrowser(t, server.URL, artifactID, "bob")
	// Dial asks once and connectBrowser asks again; consume both initial answers before the
	// post-close ask below so no older answer can stand in for that barrier.
	testwait.Receive(t, "bob's remaining initial document answer", bob.Answers)
	alice, _, aliceWire := server.dialUnreadPage(t, artifactID, page(alicePage.version, alicePage.creatable), slowPageReceiveBuffer)
	waitForTheDocumentOnTheWire(t, aliceWire, time.Now())

	const beforeClient, afterClient uint64 = 8_087_002, 8_087_001
	beforeMark := "beforeend" + uuid.NewString()
	beforeState := fmt.Sprintf(`{"user":{"name":%q}}`, beforeMark)
	if err := alice.WriteMessage(gws.BinaryMessage, awarenessMessageOf(artifactID, awarenessStates(beforeClient, 1, 1, beforeState))); err != nil {
		t.Fatalf("send alice's awareness before the revoke: %v", err)
	}
	requireAwareness(t, bob, holdsAwareness(beforeClient, map[string]any{"user": map[string]any{"name": beforeMark}}), "alice's pre-revoke awareness reaching bob")

	fleetProcess(t, service, version+1, version, store.OwnerLockProtocol, 0)
	fleet, err := readSchemaFleet(context.Background(), service.store.Pool)
	if err != nil {
		t.Fatalf("read the newer fleet: %v", err)
	}
	revoked := service.schemaAdmissions.revokeUnless(fleet)
	if len(revoked) != 1 || revoked[0].key.room != artifactID || revoked[0].page != alicePage {
		t.Fatalf("the re-check revoked %+v; want exactly alice's admission of room %q presenting %+v", revoked, artifactID, alicePage)
	}
	// No fresh auth token follows the revoke: the revoked admission would answer it read-only.
	afterMark := "revokedawareness" + uuid.NewString()
	afterState := fmt.Sprintf(`{"user":{"name":%q}}`, afterMark)
	if err := alice.WriteMessage(gws.BinaryMessage, awarenessMessageOf(artifactID, awarenessStates(afterClient, 1, 1, afterState))); err != nil {
		t.Fatalf("send alice's awareness immediately after the revoke: %v", err)
	}
	requireRevokedSocketEnded(t, &service.schemaAdmissions, revoked[0])
	requireRevokedClose(t, alice, "alice's revoked awareness socket")
	if err := bob.AskForDocument(); err != nil {
		t.Fatalf("ask bob's document barrier after alice's close: %v", err)
	}
	testwait.Receive(t, "bob's document answer after alice's close", bob.Answers)

	if len(bob.Awareness) == cap(bob.Awareness) {
		t.Fatalf("bob's %d-entry awareness channel is full; its history is an incomplete observation", cap(bob.Awareness))
	}
	sawBefore := false
	for {
		select {
		case entries := <-bob.Awareness:
			for _, entry := range entries {
				if entry.Client == beforeClient && strings.Contains(string(entry.State), beforeMark) {
					sawBefore = true
				}
				if entry.Client == afterClient {
					t.Fatalf("revoked page awareness reached bob after its end: room=%s client=%d state=%s mark=%q (a removal also proves it reached bob)", artifactID, afterClient, entry.State, afterMark)
				}
			}
		default:
			if !sawBefore {
				t.Fatal("bob's awareness history lost alice's positive pre-revoke announcement")
			}
			return
		}
	}
}
