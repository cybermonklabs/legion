//go:build testhooks

package docs

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/reearth/ygo/persistence"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAnOwnHistoryReplacementEndsTheResidentSocket(t *testing.T) {
	t.Parallel()
	for _, operation := range []string{"prune", "delete"} {
		t.Run(operation, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "# First")
			service, server := newTestServiceInstance(t, database)
			const base = "Base paragraph.\n"
			const obsolete = "Base paragraph.\n\nObsolete branch.\n"
			seedServiceText(t, service, artifactID, base)
			waitForLandedAppends(t, service, artifactID)
			closeDocumentRoom(t, service, artifactID)
			writer := newProofHistory(t, 1001, storedUpdatesInOrder(t, database, artifactID)...)
			if _, err := service.persistence.AppendUpdate(ctx, artifactID, writer.write(obsolete)); err != nil {
				t.Fatalf("append the branch to replace: %v", err)
			}
			generation, head := docRoomStateRow(t, database, artifactID)
			alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", obsolete)
			resident := service.srv.GetDoc(artifactID)
			if cursor := service.cursorOf(resident); cursor == nil || cursor.heldThrough() != head || cursor.historyGeneration() != generation {
				t.Fatal("the browser's resident room did not load the original generation and head")
			}
			takeQueryOwner(t, service, artifactID)
			setRoomFaults(t, service, roombus.FaultSettings{RereadOff: true})
			notes := runCatchUps(t, service)
			awaitCatchUpLane(t, service)
			drain(notes.decided)
			testwait.Eventually(t, "the resident room's ownership to settle before pruning", func() bool {
				return service.roomOwners.Owns(artifactID)
			})
			heard := listenForDocumentChanges(t, database)

			want := base
			switch operation {
			case "prune":
				if err := service.persistence.PruneAfter(ctx, artifactID, persistence.Version(head-1), nil); err != nil {
					t.Fatalf("prune this process's stored history: %v", err)
				}
				for range 2 {
					requireAnnouncement(t, heard, artifactID, head-1, generation+1, service.processID, "this process's prune")
				}
			case "delete":
				if err := service.persistence.Delete(ctx, artifactID); err != nil {
					t.Fatalf("delete this process's stored history: %v", err)
				}
				requireAnnouncement(t, heard, artifactID, 0, generation+1, service.processID, "this process's history delete")
			}
			waitNote(t, notes.decided, artifactID, "the own-process replacement notification to be decided")
			awaitCatchUpLane(t, service)
			requireEnds(t, alice, "an own-process "+operation+" without a later browser write")

			if operation == "delete" {
				want = "Replacement after the delete.\n"
				replacement := newProofHistory(t, 1002)
				if _, err := service.persistence.AppendUpdate(ctx, artifactID, replacement.write(want)); err != nil {
					t.Fatalf("append the replacement after the socket ended: %v", err)
				}
			}
			if got := storedMarkdown(t, database, artifactID); got != want {
				t.Fatalf("stored history after %s = %q, want %q", operation, got, want)
			}
			if gotGeneration, _ := docRoomStateRow(t, database, artifactID); gotGeneration != generation+1 {
				t.Fatalf("the %s raised generation from %d to %d, want %d", operation, generation, gotGeneration, generation+1)
			}
			requireSocketEndedAndReloads(t, service, server.URL, artifactID, alice, "own-process "+operation, want, "Obsolete branch.")
		})
	}
}

func TestAnOwnAppendAtTheResidentGenerationDoesNotCatchUpOrClose(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	statements := &readerStatements{}
	database := storetest.TracedStore(t, storetest.Open(t), statements)
	artifactID := createDocument(t, database, "# First")
	service, server := newTestServiceInstance(t, database)
	const base = "Base paragraph.\n"
	seedServiceText(t, service, artifactID, base)
	waitForLandedAppends(t, service, artifactID)
	closeDocumentRoom(t, service, artifactID)
	head := storedHead(t, database, artifactID)
	if err := service.persistence.PruneAfter(ctx, artifactID, persistence.Version(head), nil); err != nil {
		t.Fatalf("raise the stored generation before loading the room: %v", err)
	}
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", base)
	resident := service.srv.GetDoc(artifactID)
	cursor := service.cursorOf(resident)
	if cursor == nil || cursor.historyGeneration() == 0 {
		t.Fatal("the control room did not load the raised generation")
	}
	through := cursor.heldThrough()
	setRoomFaults(t, service, roombus.FaultSettings{RereadOff: true})
	notes := runCatchUps(t, service)
	awaitCatchUpLane(t, service)
	drain(notes.reads)
	drain(notes.decided)
	heard := listenForDocumentChanges(t, database)
	writer := newProofHistory(t, 1003, storedUpdatesInOrder(t, database, artifactID)...)
	service.catchUps.mu.Lock()
	lane := service.catchUps.lane
	service.catchUps.mu.Unlock()
	counting := make(chan struct{})
	lane.push(func(context.Context) {
		statements.reader.Store(goroutinetest.ID())
		close(counting)
	})
	testwait.Receive(t, "the catch-up lane to begin counting its statements", counting)
	if _, err := service.persistence.AppendUpdate(ctx, artifactID, writer.write("Base paragraph.\n\nOwn append.\n")); err != nil {
		t.Fatalf("append at the resident generation: %v", err)
	}
	generation, head := docRoomStateRow(t, database, artifactID)
	requireAnnouncement(t, heard, artifactID, head, generation, service.processID, "the same-generation own append")
	waitNote(t, notes.decided, artifactID, "the own head notification to be decided")
	waitNote(t, notes.decided, artifactID, "the own bare notification to be decided")
	awaitCatchUpLane(t, service)
	if reads := countNotes(notes.reads, artifactID); reads != 0 {
		t.Fatalf("the same-generation own append made %d catch-up reads, want none", reads)
	}
	if made := statements.count.Load(); made != 0 {
		t.Fatalf("the same-generation own append made %d statements on the catch-up lane, want none", made)
	}
	if service.srv.GetDoc(artifactID) != resident || cursor.heldThrough() != through || generation != cursor.historyGeneration() {
		t.Fatal("the same-generation own append replaced or caught up the resident room")
	}
	select {
	case <-alice.Ended:
		t.Fatal("the same-generation own append ended the browser's socket")
	default:
	}
	requireKeptRoomHead(t, service, artifactID, generation, head, "after the same-generation own append")
}

func TestAClosedIssueCommentRetiresTheReplacedGeneration(t *testing.T) {
	t.Parallel()
	for _, operation := range []string{"comment", "version_capture", "discarded_comment", "missing_mark"} {
		t.Run(operation, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "# First")
			service, server := newTestServiceInstance(t, database)
			seedServiceText(t, service, artifactID, lostEditDocument)
			aliceActor := model.Actor{Kind: "user", ID: "alice"}
			if _, err := commentAnchor(service, artifactID, "c1", "Alpha", aliceActor); err != nil {
				t.Fatalf("create the mark the later comment uses: %v", err)
			}
			waitForLandedAppends(t, service, artifactID)
			closeDocumentRoom(t, service, artifactID)
			closeIssueAgo(t, database, "DOC-1", closeMargin+30*time.Second)
			setRoomFaults(t, service, roombus.FaultSettings{RereadOff: true})
			notes := runCatchUps(t, service)
			alice := connectWithScope(t, server.URL, artifactID, "alice", "readonly", lostEditDocument)
			waitNote(t, notes.reads, artifactID, "the closed room's initial catch-up to finish")
			waitForLandedAppends(t, service, artifactID)
			awaitCatchUpLane(t, service)
			resident := service.srv.GetDoc(artifactID)
			if resident == nil {
				t.Fatal("the closed issue has no resident browser room")
			}
			resume := holdCatchUpLane(t, service)
			generation, head := docRoomStateRow(t, database, artifactID)
			if cursor := service.cursorOf(resident); cursor == nil || cursor.historyGeneration() != generation || cursor.heldThrough() != head {
				t.Fatal("the closed browser room did not load the generation and head being replaced")
			}
			replacement := "<span data-proof=\"comment\" data-id=\"c1\" data-by=\"user:alice\">Replacement</span> paragraph.\n\nBravo replacement.\n"
			const want = "Replacement paragraph.\n\nBravo replacement.\n"
			if operation == "missing_mark" {
				replacement = want
			}
			replaceHistoryAtSameHead(t, database, artifactID, generation+1, head, replacement)
			if gotGeneration, gotHead := docRoomStateRow(t, database, artifactID); gotGeneration != generation+1 || gotHead != head {
				t.Fatalf("the silent replacement left (%d, %d), want (%d, %d)", gotGeneration, gotHead, generation+1, head)
			}
			if got := storedMarkdown(t, database, artifactID); got != want {
				t.Fatalf("the silent replacement renders %q, want %q", got, want)
			}
			if service.srv.GetDoc(artifactID) != resident {
				t.Fatal("the silent replacement retired the room before the comment read it")
			}
			versionsBefore := storedVersions(t, database, artifactID)

			var anchored Anchored
			var snapshot VersionResult
			switch operation {
			case "comment":
				var err error
				anchored, snapshot, err = anchorToAMark(service, artifactID, "c1", aliceActor)
				if err != nil {
					t.Fatalf("comment on the closed issue's existing mark: %v", err)
				}
			case "version_capture":
				var err error
				anchored, snapshot, err = verifyAndPin(service, artifactID, "c1", aliceActor)
				if err != nil {
					t.Fatalf("verify and capture the closed issue's stored mark: %v", err)
				}
			case "discarded_comment":
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin the discarded comment: %v", err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				joined, ledger := service.Join(WithCommentMarks(ctx), tx)
				defer ledger.Discard()
				anchored, err = service.VerifyMark(joined, artifactID, MarkComment, "c1")
				if err != nil {
					t.Fatalf("verify the discarded comment's stored mark: %v", err)
				}
				if err := service.ProjectMark(joined, artifactID, "c1", MarkRecord{
					Kind: "comment", By: "user:alice", CreatedAt: "2026-12-26T00:00:00Z", Text: "About the replacement.",
				}, aliceActor); err != nil {
					t.Fatalf("fork the discarded comment from the store: %v", err)
				}
				if snapshot, err = service.SnapshotVersion(joined, artifactID, aliceActor); err != nil {
					t.Fatalf("capture the discarded comment's replacement history: %v", err)
				}
				if err := tx.Rollback(ctx); err != nil {
					t.Fatalf("discard the comment without publishing: %v", err)
				}
				ledger.Discard()
			case "missing_mark":
				_, _, err := verifyAndPin(service, artifactID, "c1", aliceActor)
				if !errors.Is(err, ErrAnchorMissing) {
					t.Fatalf("verify the closed issue's disappeared mark: %v, want ErrAnchorMissing", err)
				}
			}
			if operation != "missing_mark" {
				if anchored.Quote != "Replacement" {
					t.Fatalf("the existing mark quoted %q, want the stored replacement's quote", anchored.Quote)
				}
				if snapshot.Version.Number == 0 || !snapshot.Wrote {
					t.Fatalf("the replacement's version capture = %+v, want a newly captured version", snapshot)
				}
				if operation != "discarded_comment" {
					if got := versionMarkdown(t, database, artifactID, snapshot.Version.Number); got != want {
						t.Fatalf("the comment pinned %q, want the replacement history %q", got, want)
					}
				}
			}
			if operation == "discarded_comment" || operation == "missing_mark" {
				if got := storedVersions(t, database, artifactID); got != versionsBefore {
					t.Fatalf("the %s left %d versions, want unchanged %d", operation, got, versionsBefore)
				}
			}
			if got := storedMarkdown(t, database, artifactID); got != want {
				t.Fatalf("the comment left stored text %q, want %q", got, want)
			}
			if operation != "comment" {
				if got := storedHead(t, database, artifactID); got != head {
					t.Fatalf("the %s advanced the stored head to %d, want unchanged %d", operation, got, head)
				}
			}
			resume()
			requireSocketEndedAndReloads(t, service, server.URL, artifactID, alice, "closed-issue "+operation, want, "Alpha paragraph.")
		})
	}
}

func TestAForcedStoreReadAtMatchingGenerationOrColdDoesNotCatchUpOrOpenARoom(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	deps := testServiceDeps(database)
	deps.Settle = time.Hour
	service := New(deps)
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), service); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	ended := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		service.ServeHTTP(w, req)
		if socketRoom(req) == artifactID {
			ended <- struct{}{}
		}
	}))
	testcleanup.Add(t, server.Close)
	seedServiceText(t, service, artifactID, lostEditDocument)
	aliceActor := model.Actor{Kind: "user", ID: "alice"}
	if _, err := commentAnchor(service, artifactID, "c1", "Alpha", aliceActor); err != nil {
		t.Fatalf("create the comment mark: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	closeDocumentRoom(t, service, artifactID)
	head := storedHead(t, database, artifactID)
	if err := service.persistence.PruneAfter(ctx, artifactID, persistence.Version(head), nil); err != nil {
		t.Fatalf("raise the stored generation before opening the room: %v", err)
	}
	closeIssueAgo(t, database, "DOC-1", closeMargin+30*time.Second)
	setRoomFaults(t, service, roombus.FaultSettings{RereadOff: true})
	notes := runCatchUps(t, service)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "readonly", lostEditDocument)
	waitNote(t, notes.reads, artifactID, "the closed room's initial catch-up to finish")
	waitForLandedAppends(t, service, artifactID)
	awaitCatchUpLane(t, service)
	drain(notes.reads)
	resident := service.srv.GetDoc(artifactID)
	cursor := service.cursorOf(resident)
	if cursor == nil || cursor.historyGeneration() == 0 {
		t.Fatal("the resident room did not load the raised generation")
	}
	generation := cursor.historyGeneration()

	if _, _, err := verifyAndPin(service, artifactID, "missing", aliceActor); !errors.Is(err, ErrAnchorMissing) {
		t.Fatalf("verify a missing mark at the matching generation: %v, want ErrAnchorMissing", err)
	}
	if _, err := service.foldDocument(ctx, artifactID, pmdoc.ServedSchema()); err != nil {
		t.Fatalf("fold read at the matching generation: %v", err)
	}
	awaitCatchUpLane(t, service)
	if reads := countNotes(notes.reads, artifactID); reads != 0 {
		t.Fatalf("same-generation forced store read made %d catch-up reads, want none", reads)
	}
	if service.srv.GetDoc(artifactID) != resident || cursor.historyGeneration() != generation {
		t.Fatal("same-generation forced store read replaced the resident room")
	}
	select {
	case <-alice.Ended:
		t.Fatal("same-generation forced store read ended the browser's socket")
	default:
	}

	closeDocumentRoom(t, service, artifactID)
	testwait.Receive(t, "the closed room's socket handler and settlement retirement to finish", ended)
	closeDocumentRoom(t, service, artifactID)
	awaitCatchUpLane(t, service)
	drain(notes.reads)
	if _, err := service.storedTree(ctx, artifactID); err != nil {
		t.Fatalf("cold forced store read: %v", err)
	}
	if _, err := service.foldDocument(ctx, artifactID, pmdoc.ServedSchema()); err != nil {
		t.Fatalf("cold fold read: %v", err)
	}
	awaitCatchUpLane(t, service)
	if reads := countNotes(notes.reads, artifactID); reads != 0 {
		t.Fatalf("cold store reads made %d catch-up reads, want none", reads)
	}
	if service.srv.GetDoc(artifactID) != nil {
		t.Fatal("cold store reads opened a resident room")
	}
}
