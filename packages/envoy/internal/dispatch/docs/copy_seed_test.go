package docs

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestCopySeedUpdateKeepsWhatTheStoredVersionHolds verifies that CopySeedUpdate preserves both an
// answered ask's recorded server-owned attributes and an ask block with options and an empty
// question (which the upload validator refuses), writes no extra version when the room reopens
// over /ws/doc/{room}, and lets a subsequent browser edit persist and settle into the next saved
// version.
func TestCopySeedUpdateKeepsWhatTheStoredVersionHolds(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()

	// Stored markdown after key remapping (e.g. ACME-1 -> ACME-11): one answered ask with recorded
	// server-owned state, one ask with options and an empty question, and a prose paragraph.
	remappedMarkdown := strings.Join([]string{
		"Intro paragraph referencing dispatch://ACME-11.",
		"",
		`:::ask{#answered-1 urgency="med" multiple="false" state="answered" answered_by="alice" answered_at="2026-10-02T10:00:00Z" selected="[&#x22;Yes&#x22;]" answer="Proceed with ACME-11."}`,
		"Should we proceed with dispatch://ACME-11?",
		"",
		"- Yes: Go ahead.",
		"- No: Hold off.",
		":::",
		"",
		`:::ask{#empty-q urgency="low" multiple="false"}`,
		"- First: Option one.",
		"- Second: Option two.",
		":::",
		"",
	}, "\n")

	// Confirm the upload validator would refuse the empty-question ask with options, proving
	// CopySeedUpdate runs the stored-version rule rather than the upload path.
	parsedCheck, err := pmdoc.ParseRendering(remappedMarkdown)
	if err != nil {
		t.Fatalf("parse remapped markdown: %v", err)
	}
	if err := validateWrittenAskBlocks(parsedCheck); err == nil {
		t.Fatalf("expected validateWrittenAskBlocks to refuse an ask with options and an empty question")
	}

	artifactID := createDocument(t, database, "initial\n")

	// Seed the document as the copy does: replace newest version markdown, empty the room's Yjs
	// rows, encode via CopySeedUpdate, append through PgVersioned.AppendUpdateTx, and align
	// artifact_versions.doc_update_version to the appended room version in the same transaction.
	seed, err := CopySeedUpdate(remappedMarkdown)
	if err != nil {
		t.Fatalf("CopySeedUpdate: %v", err)
	}

	persist := NewPgVersioned(database)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin copy seed tx: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	for _, stmt := range []string{
		`delete from doc_updates where artifact_id = $1`,
		`delete from doc_snapshots where artifact_id = $1`,
		`delete from doc_checkpoints where artifact_id = $1`,
		`delete from doc_settlements_pending where artifact_id = $1`,
	} {
		if _, err := tx.Exec(ctx, stmt, artifactID); err != nil {
			t.Fatalf("empty room (%s): %v", stmt, err)
		}
	}
	if _, err := tx.Exec(ctx, `
		update artifact_versions set markdown = $2
		where artifact_id = $1 and number = (select max(number) from artifact_versions where artifact_id = $1)
	`, artifactID, remappedMarkdown); err != nil {
		t.Fatalf("store remapped version markdown: %v", err)
	}
	ver, err := persist.AppendUpdateTx(ctx, tx, artifactID, seed, true)
	if err != nil {
		t.Fatalf("AppendUpdateTx: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		update artifact_versions set doc_update_version = $2
		where artifact_id = $1 and number = (select max(number) from artifact_versions where artifact_id = $1)
	`, artifactID, int64(ver)); err != nil {
		t.Fatalf("update doc_update_version: %v", err)
	}
	if _, err := tx.Exec(ctx, `delete from doc_settlements_pending where artifact_id = $1`, artifactID); err != nil {
		t.Fatalf("clear pending settlement after seed: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit copy seed tx: %v", err)
	}

	service := newTestServiceOnTo(t, database, nil)
	service.settle = 24 * time.Hour
	beforeVersion := latestVersionNumber(t, service, artifactID)
	if beforeVersion != 1 {
		t.Fatalf("version before reopening room = %d, want 1", beforeVersion)
	}
	httpServer := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, httpServer.Close)

	// Reopen the room over /ws/doc/{room} as a browser whose token made its socket writable, and
	// verify the peer receives the exact remapped tree holding both asks as stored (including
	// server-owned attributes on #answered-1 and the empty-question #empty-q ask).
	editor := connectWriter(t, httpServer.URL, artifactID, "alice")
	if err := editor.WaitForText(peerMarkdown, remappedMarkdown, 10*time.Second); err != nil {
		t.Fatalf("wait for seeded markdown over /ws/doc/{room}: %v (got %q)", err, peerMarkdown(editor))
	}

	gotTree, err := pmdoc.Read(editor.Doc.GetXmlFragment(fragmentName))
	if err != nil {
		t.Fatalf("read peer tree: %v", err)
	}
	answeredBlock := blockByID(gotTree, "answered-1")
	if answeredBlock == nil {
		t.Fatalf("reopened room missing #answered-1 block")
	}
	for attr, want := range map[string]any{
		"state":       "answered",
		"answered_by": "alice",
		"answered_at": "2026-10-02T10:00:00Z",
		"answer":      "Proceed with ACME-11.",
	} {
		if got := answeredBlock.Attrs.Block[attr]; got != want {
			t.Errorf("#answered-1 attr %s = %#v, want %#v", attr, got, want)
		}
	}
	emptyQBlock := blockByID(gotTree, "empty-q")
	if emptyQBlock == nil {
		t.Fatalf("reopened room missing #empty-q block")
	}

	// Opening the room and even running a settlement without edits must not add a version.
	if afterOpen := latestVersionNumber(t, service, artifactID); afterOpen != beforeVersion {
		t.Fatalf("version count after reopening room = %d, want %d (no extra version)", afterOpen, beforeVersion)
	}

	// Now send one browser edit over /ws/doc/{room}, wait for the room to record it and for it to
	// persist, settle it, and verify the next saved version holds the edit.
	typeOverRecorded(t, service, artifactID, editor, "Intro paragraph referencing dispatch://ACME-11.", "Edited paragraph referencing dispatch://ACME-11.")
	waitForSettlementOwed(t, service, artifactID)
	settleCurrentGeneration(t, service, artifactID)

	afterNumber, afterMarkdown, _ := latestDocumentVersion(t, database, artifactID)
	if afterNumber != beforeVersion+1 {
		t.Fatalf("version after browser edit and settlement = %d, want %d", afterNumber, beforeVersion+1)
	}
	if !strings.Contains(afterMarkdown, "Edited paragraph referencing dispatch://ACME-11.") {
		t.Fatalf("settled version %d markdown does not hold browser edit:\n%s", afterNumber, afterMarkdown)
	}
}
