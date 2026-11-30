package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// An ask block a session writes just before its issue closes - inside the settle delay, so no
// settlement indexed it yet - is still that session's ask once the issue reopens and the document
// settles: the asking session can reword it, and readers can tell who asked.
func TestAnAskWrittenJustBeforeItsIssueClosedKeepsItsAuthorAfterAReopen(t *testing.T) {
	t.Parallel()
	fake := clocktest.Held()
	service, artifactID := newTestServiceOnClock(t, fake)
	service.settle = time.Hour // the issue closes before the edit's own settlement runs
	actor := model.Actor{Kind: "session", ID: "asking-session"}
	seedServiceText(t, service, artifactID, "# Decision\n\nContext.\n")

	writeAskBeforeClose(t, service, artifactID, actor)
	closeTestIssue(t, service)
	reopenTestIssue(t, service)
	service.settle = DefaultSettle
	service.ScheduleSettlement(artifactID)
	// ScheduleSettlement arms the timer synchronously via scheduleSettle.
	fake.Advance(service.settle)
	waitForAskAuthor(t, service, artifactID, actor)
}

// The author recorded for an ask block written just before its issue closes also survives a
// process restart between the close and the reopen, where the old service's room state is
// unavailable. The restarted service's resumption settles the document on the closed issue, unless
// the old service's shutdown drain already did: either way the block gets no ask, the version
// shows it resolved, and doc_ask_block_authors keeps its author (reconcileAskBlocks). The reopen
// marks the document owed (MarkReopenOwedAskDocuments), and the resumption after it opens the
// block's ask, credited to that recorded author.
func TestAnAskWrittenJustBeforeItsIssueClosedKeepsItsAuthorAfterRestartAndReopen(t *testing.T) {
	t.Parallel()
	// Nothing moves the fake, so closeRowFactsTimeout never ends the read.
	service, artifactID := newTestServiceOnClock(t, clocktest.Held())
	holdRoomsResident(t, service)
	service.settle = time.Hour // the issue closes before the edit's own settlement runs
	service.shutdownDrain = clock.DeadlineAt(testwait.GiveUpAt(t))
	ctx := context.Background()
	actor := model.Actor{Kind: "session", ID: "restarted-asking-session"}
	seedServiceText(t, service, artifactID, "# Decision\n\nContext.\n")

	writeAskBeforeClose(t, service, artifactID, actor)
	closeTestIssue(t, service)
	if err := docstest.Shutdown(t, ctx, service); err != nil {
		t.Fatalf("stop the service between close and reopen: %v", err)
	}
	restarted, fake := newRestartedService(t, service.store)
	holdRoomsResident(t, restarted)
	if err := restarted.resumeOwedSettlements(ctx, 0); err != nil {
		t.Fatalf("resume the closed issue's owed settlement: %v", err)
	}
	// resumeOwedSettlements arms each selected room's timer before returning.
	fake.Advance(restarted.settle)
	waitForSettlementToClear(t, restarted, artifactID, "the closed issue's document to settle on the restarted service")
	if asks := asksOn(t, restarted, artifactID); asks != 0 {
		t.Fatalf("the closed issue's settlement left %d asks on the document, want none while the issue is closed", asks)
	}
	const resolved = `#closing-ask urgency="med" multiple="false" state="resolved"`
	if _, markdown, _ := latestDocumentVersion(t, restarted.store, artifactID); !strings.Contains(markdown, resolved) {
		t.Fatalf("the closed issue's settlement left the latest version reading:\n%s\nwant the block saved resolved: %s", markdown, resolved)
	}
	if recorded := recordedAskAuthors(t, restarted.store, artifactID); recorded["closing-ask"] != actor {
		t.Fatalf("doc_ask_block_authors after the closed issue's settlement = %+v, want closing-ask recorded as %+v", recorded, actor)
	}

	reopenTestIssue(t, restarted)
	if err := restarted.resumeOwedSettlements(ctx, 0); err != nil {
		t.Fatalf("resume the reopened document's settlement: %v", err)
	}
	// resumeOwedSettlements arms each selected room's timer before returning.
	fake.Advance(restarted.settle)
	waitForAskAuthor(t, restarted, artifactID, actor)
}

// newRestartedService resumes settlements from the previous process's database, with production's
// settle on a fake the test moves. Its shutdown drain ends where the shared wait for shutdown does.
func newRestartedService(t *testing.T, database *store.Store) (*Service, *clocktest.Fake) {
	t.Helper()
	fake := clocktest.Held()
	service := New(Deps{
		Store:                 database,
		Events:                events.NewBroker(),
		Settle:                DefaultSettle,
		Clock:                 fake,
		ShutdownDrainDeadline: clock.DeadlineAt(testwait.GiveUpAt(t)),
	})
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), service); err != nil {
			t.Errorf("shutdown restarted document service: %v", err)
		}
	})
	return service, fake
}

func waitForSettlementToClear(t *testing.T, service *Service, artifactID, what string) {
	t.Helper()
	ctx := testwait.Context(t)
	testwait.Until(t, what, func() (string, bool) {
		owed, err := settlementPending(ctx, service.store.Pool, artifactID)
		return fmt.Sprintf("settlement owed: %t, read error: %v", owed, err), err == nil && !owed
	})
}

// A request can be canceled immediately after its transaction commits. That must not leave the
// document's pending settlement naming the earlier seed author instead of this committed edit's
// author, or its pending authors without this edit's author.
func TestCommittedLedgerWritePersistsSettlementCreditWhenCallerContextCancelsAfterCommit(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "# Decision\n\nContext.\n")

	ctx, cancel := context.WithCancel(context.Background())
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin edit: %v", err)
	}
	defer tx.Rollback(context.Background())
	joined, ledger := service.Join(ctx, &cancelAfterCommitTx{Tx: tx, cancel: cancel})
	defer ledger.Discard()
	actor := model.Actor{Kind: "session", ID: "canceled-after-commit-session"}
	if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{{
		Op: "insert", After: "end", Markdown: ":::ask{#canceled-credit urgency=\"med\" multiple=\"false\"}\nWho wrote this?\n:::\n",
	}}, actor, nil); err != nil {
		t.Fatalf("write the ask block: %v", err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the ask block: %v", err)
	}

	owed, lastActor, err := readOwedSettlement(context.Background(), service.store.Pool, artifactID)
	if err != nil {
		t.Fatalf("read the document's pending settlement: %v", err)
	}
	if !owed || lastActor == nil || *lastActor != actor {
		t.Fatalf("pending settlement after the canceled-context commit names %+v (owed %t), want last actor %+v", lastActor, owed, actor)
	}
	if pending := pendingAuthorRows(t, service.store, artifactID); !slices.Contains(pending, actor) {
		t.Fatalf("pending authors after the canceled-context commit = %+v, want %+v", pending, actor)
	}
}

// Once a settlement consumes its final credit, closing the document's issue must not recreate a
// pending settlement from the already-consumed last actor.
func TestCloseAfterSettlementDoesNotRecreatePendingSettlementFromConsumedLastActor(t *testing.T) {
	t.Parallel()
	fake := clocktest.Held()
	service, artifactID := newTestServiceOnClock(t, fake)
	actor := model.Actor{Kind: "session", ID: "settled-before-close-session"}
	seedServiceText(t, service, artifactID, "# Decision\n\nContext.\n")

	writeAskBeforeClose(t, service, artifactID, actor)
	// writeAskBeforeClose ends with ScheduleSettlement, which arms the timer synchronously.
	fake.Advance(service.settle)
	waitForAskAuthor(t, service, artifactID, actor)
	waitForSettlementToClear(t, service, artifactID, "the ask settlement to clear its pending row")

	closeTestIssue(t, service)
	owed, err := settlementPending(context.Background(), service.store.Pool, artifactID)
	if err != nil {
		t.Fatalf("read settlement row after close: %v", err)
	}
	if owed {
		t.Fatal("closing an already settled document recreated a pending settlement from its consumed last actor")
	}
}

// A pending-settlement row naming a latest edit source other than an ask block's own author still
// lets its document load and settle, and the ask settles to the author its own introducing write
// registered (registerAskAuthors), here the seed: the room tracks that independently of the row,
// and it takes precedence over the row's last_actor, the fallback for a block no write registered
// (LEGION-503).
func TestADocumentLoadsAPendingSettlementRowNamingAnotherLastActor(t *testing.T) {
	t.Parallel()
	fake := clocktest.Held()
	service, artifactID := newTestServiceOnClock(t, fake)
	service.settle = time.Hour // the seed's own settlement never runs
	ctx := context.Background()
	seed := model.Actor{Kind: "user", ID: "seed"}
	seedServiceText(t, service, artifactID, ":::ask{#null-pending-ask urgency=\"med\" multiple=\"false\"}\nWho asked?\n:::\n")
	writer := model.Actor{Kind: "session", ID: "null-pending-writer"}
	if _, err := service.store.Pool.Exec(ctx, `
		update doc_settlements_pending set last_actor = $2::jsonb where artifact_id = $1
	`, artifactID, writer); err != nil {
		t.Fatalf("store the pending-settlement row: %v", err)
	}
	service.settle = DefaultSettle
	if err := service.warmLiveDocument(ctx, artifactID); err != nil {
		t.Fatalf("load the document: %v", err)
	}
	// warmLiveDocument waits for onLoadDocument, which arms the owed settlement before returning.
	fake.Advance(service.settle)
	var author model.Actor
	waitCtx := testwait.Context(t)
	testwait.Until(t, "the loaded document's settlement to index its ask", func() (error, bool) {
		err := service.store.Pool.QueryRow(waitCtx, `
			select author from asks where block_artifact_id = $1 and block_id = 'null-pending-ask'
		`, artifactID).Scan(&author)
		return err, err == nil
	})
	if author != seed {
		t.Fatalf("the ask settled from a row naming another last actor is %+v's, want %+v's, its seed", author, seed)
	}
}

// Two sessions that each write a document inside the settle delay are both credited on the version
// a later process settles, when the process that took their writes ended without settling them.
func TestTwoCreditedWritersBothSurviveACrashRestart(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour // the writing process never settles them
	ctx := context.Background()
	seedServiceText(t, service, artifactID, "# Decision\n\nContext.\n")
	first := model.Actor{Kind: "session", ID: "first-writer-session"}
	second := model.Actor{Kind: "session", ID: "second-writer-session"}
	writeThroughLedger(t, service, artifactID, first, "First writer's paragraph.\n", withoutVersion)
	writeThroughLedger(t, service, artifactID, second, "Second writer's paragraph.\n", withoutVersion)

	restarted, fake := newRestartedService(t, service.store)
	if err := restarted.resumeOwedSettlements(ctx, 0); err != nil {
		t.Fatalf("resume the document's settlement: %v", err)
	}
	// resumeOwedSettlements arms each selected room's timer before returning.
	fake.Advance(restarted.settle)
	waitForSettlementToClear(t, service, artifactID, "the resumed settlement to commit")
	if authors := latestVersionAuthors(t, service, artifactID); !reflect.DeepEqual(authors, []model.Actor{first, second}) {
		t.Fatalf("resumed settlement version authors = %+v, want %+v and %+v", authors, first, second)
	}
}

// An issue's close reaches its rooms on the room-sync lane (issueOpenChanged), whose context the
// pool tracks as one caller holding at most one connection. Every closing document still records
// its latest edit source and releases its state, however many documents the issue has.
func TestClosingAnIssueOnATrackedContextPersistsEveryDocumentsCredit(t *testing.T) {
	// Not parallel: it sets the whole process's GOMAXPROCS to 4 and then to 16 for its subtests
	// (runtime.GOMAXPROCS).
	for _, procs := range []int{4, 16} {
		t.Run(fmt.Sprintf("GOMAXPROCS=%d", procs), func(t *testing.T) {
			defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(procs))
			// Nothing moves the fake, so closeRowFactsTimeout never ends the read.
			service, _ := newTestServiceOnClock(t, clocktest.Held())
			holdRoomsResident(t, service)
			database := service.store
			service.settle = time.Hour
			ctx := context.Background()
			ids := createDocuments(t, database, 500)
			writer := model.Actor{Kind: "session", ID: "closing-writer"}
			service.recordActorIn(t, ids, writer)
			if _, err := database.Pool.Exec(ctx, `update issues set closed_at = now() where key = 'DOC-1'`); err != nil {
				t.Fatalf("close the documents' issue: %v", err)
			}
			// What the room-sync lane hands it (roomSync.register).
			service.issueOpenChanged(store.WithTransactionTracking(ctx), "DOC-1")

			var persisted int
			if err := database.Pool.QueryRow(ctx, `
				select count(*) from doc_settlements_pending
				where artifact_id::text = any($1) and last_actor is not null
			`, ids).Scan(&persisted); err != nil {
				t.Fatalf("read the documents' latest edit sources: %v", err)
			}
			retained := 0
			service.rooms.Range(func(_, _ any) bool {
				retained++
				return true
			})
			if persisted != len(ids) || retained != 0 {
				t.Fatalf("closing %d documents persisted %d latest edit sources and kept %d states, want %d and 0",
					len(ids), persisted, retained, len(ids))
			}
		})
	}
}

// ledgerWriteVersion is the version, if any, a test's ledger write commits with its edit.
type ledgerWriteVersion int

const (
	withoutVersion ledgerWriteVersion = iota
	// withSnapshotVersion is the version POST /edits writes for an edit without a summary.
	withSnapshotVersion
	// withNamedVersion is the version POST /edits writes for an edit with a summary.
	withNamedVersion
)

// writeThroughLedger writes markdown at the document's end as actor in one transaction, as POST
// /edits does, with the version the same transaction writes, if any.
func writeThroughLedger(t *testing.T, service *Service, artifactID string, actor model.Actor, markdown string, version ledgerWriteVersion) {
	t.Helper()
	if err := ledgerWrite(context.Background(), service, artifactID, actor, markdown, version); err != nil {
		t.Fatal(err)
	}
}

// ledgerWrite returns its error so a concurrent test can fail on the test goroutine.
func ledgerWrite(ctx context.Context, service *Service, artifactID string, actor model.Actor, markdown string, version ledgerWriteVersion) error {
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin %s's write: %w", actor.ID, err)
	}
	defer tx.Rollback(context.Background())
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: markdown}}, actor, nil); err != nil {
		return fmt.Errorf("apply %s's write: %w", actor.ID, err)
	}
	switch version {
	case withSnapshotVersion:
		_, err = service.SnapshotVersion(joined, artifactID, actor)
	case withNamedVersion:
		_, err = service.NamedVersion(joined, artifactID, actor.ID+"'s version", actor)
	}
	if err != nil {
		return fmt.Errorf("write %s's version: %w", actor.ID, err)
	}
	if err := ledger.Commit(ctx); err != nil {
		return fmt.Errorf("commit %s's write: %w", actor.ID, err)
	}
	return nil
}

// An author whose edit wrote its own version is not owed that credit again: the next version after
// the document's issue closes and reopens credits only the author who wrote it.
func TestAReopenedDocumentsNextVersionCreditsOnlyItsOwnAuthor(t *testing.T) {
	t.Parallel()
	// Nothing moves the fake, so closeRowFactsTimeout never ends the read.
	service, artifactID := newTestServiceOnClock(t, clocktest.Held())
	service.settle = time.Hour // no settlement runs between the edits
	seedServiceText(t, service, artifactID, "# Decision\n\nContext.\n")
	alpha := model.Actor{Kind: "session", ID: "alpha-session"}
	delta := model.Actor{Kind: "session", ID: "delta-session"}

	writeThroughLedger(t, service, artifactID, alpha, "Alpha's paragraph.\n", withSnapshotVersion)
	closeTestIssue(t, service)
	reopenTestIssue(t, service)
	writeThroughLedger(t, service, artifactID, delta, "Delta's paragraph.\n", withSnapshotVersion)

	if authors := latestVersionAuthors(t, service, artifactID); !reflect.DeepEqual(authors, []model.Actor{delta}) {
		t.Fatalf("the reopened document's next version credits %+v, want %+v alone", authors, delta)
	}
}

// A session that named a version for its edit is not credited again once the issue closes and
// reopens: the settlement credits the later writer's ask and version to that writer alone.
func TestAVersionedAuthorIsNotCreditedAgainAfterAReopen(t *testing.T) {
	t.Parallel()
	fake := clocktest.Held()
	service, artifactID := newTestServiceOnClock(t, fake)
	service.settle = time.Hour // the issue closes before any settlement runs
	seedServiceText(t, service, artifactID, "# Decision\n\nContext.\n")
	versioned := model.Actor{Kind: "session", ID: "versioned-session"}
	asking := model.Actor{Kind: "session", ID: "asking-session"}

	writeThroughLedger(t, service, artifactID, versioned, "The versioned session's paragraph.\n", withNamedVersion)
	writeAskBeforeClose(t, service, artifactID, asking)
	closeTestIssue(t, service)
	reopenTestIssue(t, service)
	service.settle = DefaultSettle
	service.ScheduleSettlement(artifactID)
	// ScheduleSettlement arms the timer synchronously via scheduleSettle.
	fake.Advance(service.settle)

	waitForAskAuthor(t, service, artifactID, asking)
	waitForSettlementToClear(t, service, artifactID, "the reopened document's settlement to commit")
	if authors := latestVersionAuthors(t, service, artifactID); !reflect.DeepEqual(authors, []model.Actor{asking}) {
		t.Fatalf("the reopened settlement's version credits %+v, want %+v alone", authors, asking)
	}
}

// The same holds when the process that took both writes ends without settling them: the next
// process's settlement credits the ask to the session that wrote it, not to one already versioned.
func TestAVersionedAuthorIsNotCreditedAgainAfterACrashRestart(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour // the writing process never settles them
	ctx := context.Background()
	seedServiceText(t, service, artifactID, "# Decision\n\nContext.\n")
	versioned := model.Actor{Kind: "session", ID: "versioned-session"}
	asking := model.Actor{Kind: "user", ID: "asking-user"}

	writeThroughLedger(t, service, artifactID, versioned, "The versioned session's paragraph.\n", withNamedVersion)
	writeAskBeforeClose(t, service, artifactID, asking)

	restarted, fake := newRestartedService(t, service.store)
	if err := restarted.resumeOwedSettlements(ctx, 0); err != nil {
		t.Fatalf("resume the document's settlement: %v", err)
	}
	// resumeOwedSettlements arms each selected room's timer before returning.
	fake.Advance(restarted.settle)
	waitForAskAuthor(t, restarted, artifactID, asking)
}

// A browser edit the room observes while an API edit's transaction holds the document, and before
// that edit reads it, is listed only once. The edit's read takes carol's update in, its transaction
// stores the update ahead of its own (Ledger.flushThrough), and its version reads carol's in-flight
// credit (the room holds it from the moment it observes her edit, before her own durable append
// runs) and marks it consumed, and her update stored, as it commits; carol's own durable append -
// queued behind the transaction, which holds the document's advisory lock for its whole duration -
// then finds her update stored and records nothing. Without that, the reopened document's next
// version would list carol again alongside delta.
func TestABrowserEditQueuedBehindAnOpenVersionIsNotCreditedAgainAfterAReopen(t *testing.T) {
	t.Parallel()
	// Nothing moves the fake, so the browser's awarenessRelay.query send bound does not expire.
	service, artifactID := newTestServiceOnClock(t, clocktest.Held())
	// Each socket write ends at the test's give-up, not at ygo's ten seconds of the wall clock.
	service.srv.PeerWriteTimeout = socketWriteTimeout(clock.DeadlineAt(testwait.GiveUpAt(t)))
	service.settle = time.Hour // no settlement runs between the edits
	ctx := context.Background()
	seedServiceText(t, service, artifactID, "# Decision\n\nContext.\n")
	httpServer := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, httpServer.Close)

	agent := model.Actor{Kind: "session", ID: "agent-session"}
	delta := model.Actor{Kind: "session", ID: "delta-session"}

	// Hold the document's locks, in their order, for the whole agent transaction, from before
	// carol edits, so her durable append queues behind it.
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the agent's transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if _, _, err := lockArtifactOwner(ctx, tx, artifactID); err != nil {
		t.Fatalf("lock the document's owner: %v", err)
	}
	if err := lockDocumentRoom(ctx, tx, artifactID); err != nil {
		t.Fatalf("lock the document: %v", err)
	}

	// Carol, a connected browser, edits while the agent's transaction holds the document's
	// advisory lock, so her durable append - which the room's persistence worker drives
	// asynchronously - queues behind it. She stays connected until the issue's close ends her
	// connection, so no last-browser settlement runs before delta's version.
	carol := connectBrowser(t, httpServer.URL, artifactID, "carol")
	editAsBrowser(t, service, artifactID, carol, "# Decision\n\nContext.\n\nCarol's paragraph.\n")
	if !service.hasDurableAppend(artifactID) {
		t.Fatal("carol's durable append finished before the agent's transaction released the document lock")
	}
	if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: "Agent's paragraph.\n"}}, agent, nil); err != nil {
		t.Fatalf("apply the agent's edit: %v", err)
	}

	result, err := service.SnapshotVersion(joined, artifactID, agent)
	if err != nil {
		t.Fatalf("snapshot the agent's version: %v", err)
	}
	if authors := result.Version.Authors; len(authors) < 2 {
		t.Fatalf("agent's version authors = %+v, want at least the agent and carol", authors)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the agent's transaction: %v", err)
	}

	// Carol's queued append can now take the lock the commit released.
	waitForPersistedUpdates(t, service, artifactID, 2)

	closeTestIssue(t, service)
	reopenTestIssue(t, service)
	writeThroughLedger(t, service, artifactID, delta, "Delta's paragraph.\n", withSnapshotVersion)

	if authors := latestVersionAuthors(t, service, artifactID); !reflect.DeepEqual(authors, []model.Actor{delta}) {
		t.Fatalf("the reopened document's next version credits %+v, want %+v alone", authors, delta)
	}
}

// connectBrowser connects login's browser to artifactID's room (connectPeer) and returns once the
// browser holds the room's document. The browser stays connected until the caller closes it or the
// room closes it. A room's last browser leaving settles what the room is owed at once
// (settleLastPeer), so a test that needs credit left pending keeps a browser connected until the
// issue's close, which stops that settlement first.
func connectBrowser(t *testing.T, serverURL, artifactID, login string) *docstest.Peer {
	t.Helper()
	browser := connectPeer(t, serverURL, artifactID, login)
	if err := browser.AskForDocument(); err != nil {
		t.Fatalf("ask the room for its document: %v", err)
	}
	answered := make(chan bool, 1)
	go func() {
		select {
		case <-browser.Answers:
			answered <- true
		case <-browser.Ended:
			answered <- false
		}
	}()
	if !testwait.Receive(t, "the room to send "+login+" the document", answered) {
		t.Fatalf("%s's connection closed before the room sent the document", login)
	}
	return browser
}

// editAsBrowser replaces the document's text from browser's own copy and sends the room the update,
// as a keystroke does: the copy's tree is read and rewritten in the one transaction that makes the
// update, under the copy's own lock, which the browser's reader applies the room's updates under.
// ygo applies the update to the room in its own transaction, under the room's lock - the path every
// browser edit takes. It returns once the room's update observer has run for that update -
// creditContentChange credited it and queueUpdateClass counted its durable append - whether or not
// the append has reached storage. The signal is an observer this helper registers on the room after
// the service's own: ygo fires a transaction's update observers in the order they were registered
// (reearth/ygo crdt/doc.go, the onUpdate snapshot loop), so this one runs after the service's has
// finished with the same update.
func editAsBrowser(t *testing.T, service *Service, artifactID string, browser *docstest.Peer, markdown string) {
	t.Helper()
	recorded, unsubscribe := sendAsBrowser(t, service, artifactID, browser, markdown)
	defer unsubscribe()
	testwait.Receive(t, "the room to record the browser's edit", recorded)
}

// sendAsBrowser sends the room the edit editAsBrowser sends and returns at once, with the channel
// editAsBrowser waits on - closed once the room's update observer has run for that update - and
// what removes that observer.
func sendAsBrowser(t *testing.T, service *Service, artifactID string, browser *docstest.Peer, markdown string) (<-chan struct{}, func()) {
	t.Helper()
	// These take the copy's lock themselves, so they are read before the transaction that holds it.
	fragment := browser.Doc.GetXmlFragment(fragmentName)
	client := browser.Doc.ClientID()
	sentFrom := browser.Doc.StateVector().Clock(client)
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		t.Fatal("the room is not resident while its browser is connected")
	}
	recorded := make(chan struct{})
	var once sync.Once
	unsubscribe := room.OnUpdate(func([]byte, any) {
		if room.StateVector().Clock(client) > sentFrom {
			once.Do(func() { close(recorded) })
		}
	})
	var changeErr error
	if _, err := browser.Send(func(txn *crdt.Transaction) {
		current, err := treeOfTransaction(txn, fragment)
		if err != nil {
			changeErr = fmt.Errorf("read the browser's copy of the document: %w", err)
			return
		}
		target, err := parseReplacing(current, markdown)
		if err != nil {
			changeErr = fmt.Errorf("parse the browser's edit: %w", err)
			return
		}
		changeErr = pmdoc.Update(txn, fragment, target)
	}); err != nil || changeErr != nil {
		unsubscribe()
		t.Fatalf("send the browser's edit: %v %v", err, changeErr)
	}
	return recorded, unsubscribe
}

// roomWait bounds a wait on a document room's own work - sending a browser the document,
// recording an edit, landing an append, finishing an eviction - which takes as long as the loaded
// machine takes. It is the smaller of roomWaitCap and what the test binary's deadline leaves after
// roomWaitMargin (testwait.Remaining), so a room that never finishes fails the test by name, and
// leaves the binary's timeout to the package's later tests. A deadline that leaves no more than
// roomWaitMargin to begin with fails once, by name, saying whether the -timeout was too short or
// the tests before used it up.
func roomWait(t *testing.T) time.Duration {
	t.Helper()
	return min(testwait.Remaining(t, roomWaitMargin), roomWaitCap)
}

const (
	// roomWaitCap is far above the longest run of a test that uses roomWait measured on the
	// development machine (2.1 s, at load 17), so a loaded runner is not mistaken for a room that
	// stopped.
	roomWaitCap = 2 * time.Minute
	// roomWaitMargin is what roomWait leaves of the test binary's deadline for the failed test's
	// cleanups, which hold the document service's Shutdown, bounded by ShutdownDrainBudget (9 s):
	// they took at most 85 ms after a wait that timed out, over every test that uses roomWait.
	roomWaitMargin = 30 * time.Second
)

// connectedBrowsers is how many browsers the room has registered (state.connected).
func connectedBrowsers(service *Service, artifactID string) int {
	state := service.lockExistingState(artifactID)
	if state == nil {
		return 0
	}
	defer service.unlockState(artifactID, state)
	return len(state.connected)
}

// Two connected peers' edits around an open version are each listed once: carol's edit, which the
// agent's version read and marks consumed, does not ride back in on dave's edit made while that
// version is still open. A browser edit's credit names the peers connected for it
// (state.connected), never another edit's authors.
func TestATwoPeerBrowserEditQueuedBehindAnOpenVersionIsNotCreditedAgainAfterAReopen(t *testing.T) {
	t.Parallel()
	// Nothing moves the fake, so the browsers' awarenessRelay.query send bound does not expire.
	service, artifactID := newTestServiceOnClock(t, clocktest.Held())
	// Each socket write ends at the test's give-up, not at ygo's ten seconds of the wall clock.
	service.srv.PeerWriteTimeout = socketWriteTimeout(clock.DeadlineAt(testwait.GiveUpAt(t)))
	service.settle = time.Hour // no settlement runs between the edits
	ctx := context.Background()
	seedServiceText(t, service, artifactID, "# Decision\n\nContext.\n")
	httpServer := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, httpServer.Close)

	dave := model.Actor{Kind: "user", ID: "dave", Proven: true}
	agent := model.Actor{Kind: "session", ID: "agent-session"}
	delta := model.Actor{Kind: "session", ID: "delta-session"}

	carol := connectBrowser(t, httpServer.URL, artifactID, "carol")
	editAsBrowser(t, service, artifactID, carol, "# Decision\n\nContext.\n\nCarol's paragraph.\n")

	// Hold the document's advisory lock for the whole agent transaction, as ApplyOps does for a
	// joined write, so a connected peer's durable append queues behind it.
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the agent's transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: "Agent's paragraph.\n"}}, agent, nil); err != nil {
		t.Fatalf("apply the agent's edit: %v", err)
	}
	result, err := service.SnapshotVersion(joined, artifactID, agent)
	if err != nil {
		t.Fatalf("snapshot the agent's version: %v", err)
	}
	if authors := result.Version.Authors; len(authors) < 2 {
		t.Fatalf("agent's version authors = %+v, want at least the agent and carol", authors)
	}

	// Dave connects, then carol leaves, so dave is the sole connected browser for his edit and
	// carol's leaving is not the room's last (which would settle at once, settleLastPeer). Dave
	// edits while the agent's transaction still holds the document's advisory lock, so his durable
	// append queues behind it too; he stays connected until the issue's close ends his connection.
	daveBrowser := connectBrowser(t, httpServer.URL, artifactID, "dave")
	carol.Close()
	testwait.Until(t, "the room to forget carol's connection", func() (int, bool) {
		connected := connectedBrowsers(service, artifactID)
		return connected, connected == 1
	})
	editAsBrowser(t, service, artifactID, daveBrowser, "# Decision\n\nContext.\n\nCarol's paragraph.\n\nDave's paragraph.\n")
	if !service.hasDurableAppend(artifactID) {
		t.Fatal("dave's durable append finished before the agent's transaction released the document lock")
	}

	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the agent's transaction: %v", err)
	}

	// Carol's and dave's queued appends can now take the lock the commit released.
	waitForPersistedUpdates(t, service, artifactID, 3)

	closeTestIssue(t, service)
	reopenTestIssue(t, service)
	writeThroughLedger(t, service, artifactID, delta, "Delta's paragraph.\n", withSnapshotVersion)

	// Dave's own edit was never captured by any version before the close, so delta's version
	// legitimately credits him too; the bug under test is carol riding back in, not dave's own
	// still-pending credit. The version's authors are sorted by actor key (actorSlice), so the
	// session delta sorts ahead of the user dave.
	want := []model.Actor{delta, dave}
	if authors := latestVersionAuthors(t, service, artifactID); !reflect.DeepEqual(authors, want) {
		t.Fatalf("the reopened document's next version credits %+v, want %+v (dave's own pending credit, not carol's)", authors, want)
	}
}

// A browser edit made after an open version read its authors, and before that version commits,
// stays owed: the version deletes the pending authors it read and marks the in-flight credits it
// read consumed, and carol's later edit is neither - its append, queued behind the version's lock,
// records her once the version has committed.
func TestABrowserEditAfterAVersionsCaptureStaysOwed(t *testing.T) {
	t.Parallel()
	// Nothing moves the fake, so the browser's awarenessRelay.query send bound does not expire.
	service, artifactID := newTestServiceOnClock(t, clocktest.Held())
	// Each socket write ends at the test's give-up, not at ygo's ten seconds of the wall clock.
	service.srv.PeerWriteTimeout = socketWriteTimeout(clock.DeadlineAt(testwait.GiveUpAt(t)))
	service.settle = time.Hour // no settlement runs between the edits
	ctx := context.Background()
	seedServiceText(t, service, artifactID, "# Decision\n\nContext.\n")
	httpServer := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, httpServer.Close)
	carol := model.Actor{Kind: "user", ID: "carol", Proven: true}
	agent := model.Actor{Kind: "session", ID: "agent-session"}

	browser := connectBrowser(t, httpServer.URL, artifactID, carol.ID)
	editAsBrowser(t, service, artifactID, browser, "# Decision\n\nContext.\n\nCarol's first paragraph.\n")

	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the agent's transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: "Agent's paragraph.\n"}}, agent, nil); err != nil {
		t.Fatalf("apply the agent's edit: %v", err)
	}
	if _, err := service.SnapshotVersion(joined, artifactID, agent); err != nil {
		t.Fatalf("snapshot the agent's version: %v", err)
	}
	editAsBrowser(t, service, artifactID, browser, "# Decision\n\nContext.\n\nCarol's first paragraph.\n\nCarol's second paragraph.\n")
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the agent's transaction: %v", err)
	}

	requireOwedAlone(t, service, artifactID, carol)
}

// An upload's version lists its uploader alone, but its write may have changed or removed any
// edit its read of the room held, so its commit clears every author owed before that read, not
// just the uploader: bob's landed edit owes nothing once the upload commits (LEGION-513).
func TestAnUploadsFullReleaseClearsTheDurableRowOfAPendingAuthorItWasNeverCreditedWith(t *testing.T) {
	t.Parallel()
	// Nothing moves the fake, so the browser's awarenessRelay.query send bound does not expire.
	service, artifactID := newTestServiceOnClock(t, clocktest.Held())
	// Each socket write ends at the test's give-up, not at ygo's ten seconds of the wall clock.
	service.srv.PeerWriteTimeout = socketWriteTimeout(clock.DeadlineAt(testwait.GiveUpAt(t)))
	service.settle = time.Hour // no settlement runs between the edit and the upload
	ctx := context.Background()
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	httpServer := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, httpServer.Close)
	bob := model.Actor{Kind: "user", ID: "bob", Proven: true}
	uploader := model.Actor{Kind: "session", ID: "uploader-session"}

	browser := connectBrowser(t, httpServer.URL, artifactID, bob.ID)
	editAsBrowser(t, service, artifactID, browser, "First.\n\nSecond, bob.\n")
	testcleanup.Add(t, browser.Close)
	if err := service.waitForDurableAppends(testwait.Context(t), artifactID); err != nil {
		t.Fatalf("wait for bob's edit to become durable: %v", err)
	}
	if owed := pendingAuthorRows(t, service.store, artifactID); !slices.Contains(owed, bob) {
		t.Fatalf("pending authors before the upload = %+v; the test's premise needs bob's edit durable first", owed)
	}

	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the upload transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if _, err := service.ReplaceText(joined, artifactID, "First.\n\nSecond, uploaded.\n", uploader, liveDocumentToken(t, service, artifactID)); err != nil {
		t.Fatalf("upload the replacement text: %v", err)
	}
	var nextNumber int
	if err := tx.QueryRow(ctx, `select coalesce(max(number), 0) + 1 from artifact_versions where artifact_id = $1`, artifactID).Scan(&nextNumber); err != nil {
		t.Fatalf("read the next version number: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, $2, $3, $4)
	`, artifactID, nextNumber, "First.\n\nSecond, uploaded.\n", []model.Actor{uploader}); err != nil {
		t.Fatalf("insert the upload's version row: %v", err)
	}
	ledger.WroteVersion(artifactID, model.Version{Number: nextNumber, Authors: []model.Actor{uploader}}, "First.\n\nSecond, uploaded.\n")
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the upload transaction: %v", err)
	}

	waitForLandedAppends(t, service, artifactID)
	if owed := pendingAuthors(t, service, artifactID); len(owed) != 0 {
		t.Fatalf("pending authors after the upload = %+v, want none: its read of the room held bob's edit", owed)
	}
}

// An upload's version clears only what its read of the room held (liveWrite.forkSeq): a browser
// edit the room observes after that read, while the upload's transaction is still open, stays
// owed once the upload commits. The upload holds the document's advisory lock from before that
// read, so the edit's append lands only after the commit and records bob then (LEGION-513).
func TestAnUploadsFullReleaseKeepsABrowserEditCreditedWhileItsTransactionWasOpen(t *testing.T) {
	t.Parallel()
	// Nothing moves the fake, so the browser's awarenessRelay.query send bound does not expire.
	service, artifactID := newTestServiceOnClock(t, clocktest.Held())
	// Each socket write ends at the test's give-up, not at ygo's ten seconds of the wall clock.
	service.srv.PeerWriteTimeout = socketWriteTimeout(clock.DeadlineAt(testwait.GiveUpAt(t)))
	service.settle = time.Hour // no settlement runs during the race window
	ctx := context.Background()
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	httpServer := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, httpServer.Close)
	bob := model.Actor{Kind: "user", ID: "bob", Proven: true}
	uploader := model.Actor{Kind: "session", ID: "uploader-session"}

	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the upload transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if _, err := service.ReplaceText(joined, artifactID, "First.\n\nSecond, uploaded.\n", uploader, liveDocumentToken(t, service, artifactID)); err != nil {
		t.Fatalf("upload the replacement text: %v", err)
	}

	// The upload's forkLive has already read a low forkSeq; its transaction is still open,
	// uncommitted. A real browser edit lands here: ygo applies it to the live room, which
	// credits it in-memory (creditContentChange) at a newer sequence the upload's forkSeq never
	// saw - editAsBrowser itself waits for that credit to land before it returns. Its durable
	// append cannot complete yet: it needs the document's advisory lock the
	// upload's own transaction already holds, so it queues behind this transaction's eventual
	// commit rather than racing it - waiting for it here would deadlock against the open
	// transaction below, so the only wait is the final one, after that commit.
	browser := connectBrowser(t, httpServer.URL, artifactID, bob.ID)
	testcleanup.Add(t, browser.Close)
	editAsBrowser(t, service, artifactID, browser, "First.\n\nSecond, bob.\n")

	var nextNumber int
	if err := tx.QueryRow(ctx, `select coalesce(max(number), 0) + 1 from artifact_versions where artifact_id = $1`, artifactID).Scan(&nextNumber); err != nil {
		t.Fatalf("read the next version number: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, $2, $3, $4)
	`, artifactID, nextNumber, "First.\n\nSecond, uploaded.\n", []model.Actor{uploader}); err != nil {
		t.Fatalf("insert the upload's version row: %v", err)
	}
	ledger.WroteVersion(artifactID, model.Version{Number: nextNumber, Authors: []model.Actor{uploader}}, "First.\n\nSecond, uploaded.\n")
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the upload transaction: %v", err)
	}

	waitForLandedAppends(t, service, artifactID)
	if owed := pendingAuthorRows(t, service.store, artifactID); !slices.Contains(owed, bob) {
		t.Fatalf("pending authors after the upload = %+v, want bob: the upload's read of the room never held his edit", owed)
	}
}

// newTestServiceInstance is one more *Service sharing database with whatever other instances a
// test already built: a second (or third) Dispatch task's own process, for tests that model a
// rolling deploy's overlap.
func newTestServiceInstance(t *testing.T, database *store.Store) (*Service, *httptest.Server) {
	t.Helper()
	return newTestServiceInstanceTo(t, database, nil)
}

// newTestServiceInstanceTo is newTestServiceInstanceOnClock on the real clock.
func newTestServiceInstanceTo(t *testing.T, database *store.Store, logger *slog.Logger) (*Service, *httptest.Server) {
	t.Helper()
	return newTestServiceInstanceOnClock(t, database, logger, nil)
}

// newTestServiceInstanceOnClock is newTestServiceInstance writing its lines to logger
// (Deps.Logger) and running on serviceClock (Deps.Clock): a nil logger writes them where the
// default logger points as each is written, and a nil clock is the real clock. Every bound and
// timer that runs on the service's clock runs on serviceClock. It shuts down through
// docstest.Shutdown, so a shutdown that never returns fails the test by name: on a fake nothing
// moves, Shutdown's drain budget never ends.
func newTestServiceInstanceOnClock(t *testing.T, database *store.Store, logger *slog.Logger, serviceClock clock.Clock) (*Service, *httptest.Server) {
	t.Helper()
	deps := testServiceDeps(database)
	deps.Settle, deps.Logger, deps.Clock = time.Hour, logger, serviceClock
	service := New(deps)
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), service); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	return service, newTestServer(t, service)
}

// newTestServer serves service's HTTP and document websocket for a test's browsers, until the
// test ends.
func newTestServer(t *testing.T, service *Service) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, server.Close)
	return server
}

// versionAuthors is the authors artifactID's version number credits.
func versionAuthors(t *testing.T, database *store.Store, artifactID string, number int) []model.Actor {
	t.Helper()
	var raw []byte
	if err := database.Pool.QueryRow(context.Background(), `
		select authors from artifact_versions where artifact_id = $1 and number = $2
	`, artifactID, number).Scan(&raw); err != nil {
		t.Fatalf("read version %d's authors: %v", number, err)
	}
	var authors []model.Actor
	if err := json.Unmarshal(raw, &authors); err != nil {
		t.Fatalf("decode version %d's authors: %v", number, err)
	}
	return authors
}

// nextVersionNumber is the number writeThroughLedger's next call on artifactID will take.
func nextVersionNumber(t *testing.T, database *store.Store, artifactID string) int {
	t.Helper()
	var number int
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(max(number), 0) + 1 from artifact_versions where artifact_id = $1
	`, artifactID).Scan(&number); err != nil {
		t.Fatalf("read the next version number: %v", err)
	}
	return number
}

// A browser edit made after its room reloads is owed like any other: the reloaded room starts its
// own in-flight credits afresh, and the edit's append records its author.
func TestABrowserEditAfterARoomReloadIsOwed(t *testing.T) {
	t.Parallel()
	// Nothing moves the fake, so the browser's awarenessRelay.query send bound does not expire.
	service, artifactID := newTestServiceOnClock(t, clocktest.Held())
	holdRoomsResident(t, service)
	// Each socket write ends at the test's give-up, not at ygo's ten seconds of the wall clock.
	service.srv.PeerWriteTimeout = socketWriteTimeout(clock.DeadlineAt(testwait.GiveUpAt(t)))
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	// The writes below publish into this room, which the test then reloads; a write to a document
	// no room holds publishes into none (publishLiveWrite).
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	httpServer := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, httpServer.Close)
	alice := model.Actor{Kind: "user", ID: "alice", Proven: true}

	// Several versioned writes before the reload, each taking its own author out of what the
	// document owes.
	for round := range 5 {
		agent := model.Actor{Kind: "session", ID: fmt.Sprintf("agent-%d", round)}
		writeThroughLedger(t, service, artifactID, agent, fmt.Sprintf("Round %d.\n", round), withSnapshotVersion)
	}
	ctx := testwait.Context(t)
	if err := service.waitForDurableAppends(ctx, artifactID); err != nil {
		t.Fatalf("wait for the setup rounds to become durable: %v", err)
	}

	var closeErr error
	testwait.Returns(t, "the room's forced close to return", func() {
		closeErr = service.srv.closeRoom(ctx, artifactID, true)
	})
	if closeErr != nil {
		t.Fatalf("close the room: %v", closeErr)
	}
	waitForNoLiveDocument(t, service, artifactID)

	browser := connectBrowser(t, httpServer.URL, artifactID, alice.ID)
	testcleanup.Add(t, browser.Close)
	editAsBrowser(t, service, artifactID, browser, "First.\n\nSecond, alice.\n")
	waitForLandedAppends(t, service, artifactID)
	if owed := pendingAuthorRows(t, service.store, artifactID); !slices.Contains(owed, alice) {
		t.Fatalf("pending authors after a post-reload edit = %+v, want alice", owed)
	}
}

// requireOwedAlone requires want to be the only author the document owes once every update the
// room has queued is durable.
func requireOwedAlone(t *testing.T, service *Service, artifactID string, want model.Actor) {
	t.Helper()
	waitForLandedAppends(t, service, artifactID)
	if owed := pendingAuthors(t, service, artifactID); !reflect.DeepEqual(owed, []model.Actor{want}) {
		t.Fatalf("pending authors = %+v, want %+v alone", owed, want)
	}
}

// Across repeated rounds of a browser's edit and an agent's versioned edit racing each other,
// every author is in exactly one place once each round's updates are durable: listed on one
// committed version, or owed. A version's commit and a browser's append can land in either order,
// and neither lists an author twice nor loses one (LEGION-513).
func TestConcurrentBrowserAndVersionedWritesListEveryAuthorOnceAfterEveryRound(t *testing.T) {
	t.Parallel()
	// Nothing moves the fake, so the browsers' awarenessRelay.query send bound does not expire.
	service, artifactID := newTestServiceOnClock(t, clocktest.Held())
	// Each socket write ends at the test's give-up, not at ygo's ten seconds of the wall clock.
	service.srv.PeerWriteTimeout = socketWriteTimeout(clock.DeadlineAt(testwait.GiveUpAt(t)))
	service.settle = time.Hour // no settlement runs between the edits
	seedServiceText(t, service, artifactID, "# Decision\n\nContext.\n")
	httpServer := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, httpServer.Close)

	var authors []model.Actor
	const rounds = 8
	ctx := testwait.Context(t)
	for round := range rounds {
		login := fmt.Sprintf("round%d-browser", round)
		browser := connectBrowser(t, httpServer.URL, artifactID, login)
		agent := model.Actor{Kind: "session", ID: fmt.Sprintf("round%d-agent", round)}
		authors = append(authors, model.Actor{Kind: "user", ID: login, Proven: true}, agent)

		// Only the test goroutine can end the test. Race the agent's write against the
		// browser's edit here and hand its error back through a buffered channel.
		agentWrote := make(chan error, 1)
		go func() {
			agentWrote <- ledgerWrite(ctx, service, artifactID, agent, fmt.Sprintf("Round %d agent.\n", round), withSnapshotVersion)
		}()
		editAsBrowser(t, service, artifactID, browser, fmt.Sprintf("# Decision\n\nContext.\n\nRound %d browser.\n", round))
		if err := testwait.Receive(t, "the agent's write through the ledger to return", agentWrote); err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
		browser.Close()
		testwait.Until(t, "the round's browser to disconnect", func() (int, bool) {
			connected := connectedBrowsers(service, artifactID)
			return connected, connected == 0
		})
		waitForLandedAppends(t, service, artifactID)

		owed := pendingAuthors(t, service, artifactID)
		versions := readRoundVersionAuthors(t, ctx, service.store, artifactID)
		for _, author := range authors {
			listed := 0
			for _, onVersion := range versions {
				if slices.Contains(onVersion, author) {
					listed++
				}
			}
			isOwed := slices.Contains(owed, author)
			if places := listed + map[bool]int{true: 1}[isOwed]; places != 1 {
				t.Fatalf("round %d: %s is listed on %d versions and owed %t, want exactly one of the two", round, author.ID, listed, isOwed)
			}
		}
	}
}

// readRoundVersionAuthors reads versions after the fixture's (number >= 2).
// It returns one author slice per version in order and fails the test on a gap.
func readRoundVersionAuthors(t *testing.T, ctx context.Context, database *store.Store, artifactID string) [][]model.Actor {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `
		select number, authors from artifact_versions where artifact_id = $1 and number >= 2 order by number
	`, artifactID)
	if err != nil {
		t.Fatalf("read the round's version authors: %v", err)
	}
	defer rows.Close()
	var versions [][]model.Actor
	for rows.Next() {
		var number int
		var raw []byte
		if err := rows.Scan(&number, &raw); err != nil {
			t.Fatalf("read a version's authors: %v", err)
		}
		if want := len(versions) + 2; number != want {
			t.Fatalf("read version %d while checking authors, want the next version %d", number, want)
		}
		var authors []model.Actor
		if err := json.Unmarshal(raw, &authors); err != nil {
			t.Fatalf("decode version %d's authors: %v", number, err)
		}
		versions = append(versions, authors)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the round's version authors: %v", err)
	}
	return versions
}

// A browser's edit is credited when another drainer of the room's update log reaches it first.
// ygo runs a transaction's update observers after it has released the document's lock, so the
// observers of a browser's edit and of an agent's write published beside it run in either order.
// Here the browser's observer is held before it classifies anything. A published write's observer
// running first used to catch the room's rendered replica up past both commits, count the browser's
// change in its own, and credit no one, as a published write is credited when it commits; the
// browser's own observer then found the rendering unchanged and credited no one either. The browser
// was on no version and in no pending row, which is how the concurrent rounds above lost
// round1-browser once in CI. The room's update log now hands the first drainer every commit in
// commit order, each measured against the room the commit before it left: the agent's write's own
// read when the browser's edit came before it, which stores the edit ahead of the write's own
// update and lists its author on the write's version, and the published write's observer when the
// edit came after the write committed.
//
// Each row is one shape of the browser's edit: a paragraph added before the agent's write forks
// the room, one added after the write commits and before it is published (the agent's version
// then lacks it), and a paragraph deleted, which no update's own inserts can show. The last row is
// an edit no rendering carries, a heading id the browser editor derives, which must credit nobody.
func TestABrowserEditAnotherTransactionsObserverReachesFirstIsCreditedExactly(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		seed string
		edit func(t *testing.T) func(*pmdoc.Node) *pmdoc.Node
		// afterCommit applies the browser's edit once the agent's write has committed and before
		// its publish reaches the room, rather than before the write forks the room.
		afterCommit bool
		// places is where bob must be once the updates are durable: listed on one version or
		// owed (1), or neither (0) for an edit that changes nothing a version records.
		places int
	}{
		{
			name:   "a paragraph added before the write forks the room",
			seed:   "# Decision\n\nContext.\n",
			edit:   func(t *testing.T) func(*pmdoc.Node) *pmdoc.Node { return appendBlocks(t, "Bob's paragraph.\n") },
			places: 1,
		},
		{
			name:        "a paragraph added after the write commits",
			seed:        "# Decision\n\nContext.\n",
			edit:        func(t *testing.T) func(*pmdoc.Node) *pmdoc.Node { return appendBlocks(t, "Bob's paragraph.\n") },
			afterCommit: true,
			places:      1,
		},
		{
			name:   "a paragraph deleted",
			seed:   "# Decision\n\nContext.\n\nGone soon.\n",
			edit:   func(*testing.T) func(*pmdoc.Node) *pmdoc.Node { return withoutTopLevelBlock("Gone soon.") },
			places: 1,
		},
		{
			name:   "a heading id the editor derives",
			seed:   "# Decision\n\nContext.\n",
			edit:   func(*testing.T) func(*pmdoc.Node) *pmdoc.Node { return setHeadingID("decision") },
			places: 0,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			holdRoomsResident(t, service)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, test.seed)
			settleCurrentGeneration(t, service, artifactID)
			bob := model.Actor{Kind: "user", ID: "bob"}
			agent := model.Actor{Kind: "session", ID: "agent"}
			service.addConnection(artifactID, 1, bob)

			var release func()
			hold := func() {
				release = holdPeerEdit(t, service, artifactID, &service.beforeObserveUpdate, test.edit(t))
			}
			if test.afterCommit {
				service.afterLiveCommit = func(room string) {
					if room == artifactID && release == nil {
						hold()
					}
				}
			} else {
				hold()
			}
			// The agent's write forks the room, versions it, commits and publishes; the
			// publish's own observer reaches the room's update log while bob's is held.
			writeThroughLedger(t, service, artifactID, agent, "Agent's paragraph.\n", withSnapshotVersion)
			service.afterLiveCommit = nil
			if release == nil {
				t.Fatal("bob's edit never reached the room, so nothing here is tested")
			}
			// Bob's own observer is still held, and so is the append his update's persistence
			// makes after it: whatever credits him by now - a version, or a pending credit - is
			// the drainer that reached the room's update log first.
			credited := countVersionAuthor(t, service.store, artifactID, bob) > 0 || slices.Contains(pendingAuthors(t, service, artifactID), bob)
			if credited != (test.places == 1) {
				t.Fatalf("with bob's own observer held, bob is credited = %t, want %t: the drainer that reached the room's update log first classifies his edit", credited, test.places == 1)
			}
			release()
			waitForLandedAppends(t, service, artifactID)

			listed := countVersionAuthor(t, service.store, artifactID, bob)
			owed := slices.Contains(pendingAuthors(t, service, artifactID), bob)
			if places := listed + map[bool]int{true: 1}[owed]; places != test.places {
				t.Fatalf("bob is listed on %d versions and owed %t, want %d place(s)", listed, owed, test.places)
			}
			if listed := countVersionAuthor(t, service.store, artifactID, agent); listed != 1 {
				t.Fatalf("the agent is listed on %d versions, want the one its write committed", listed)
			}
		})
	}
}

// Each browser append records its credit in the document's pending authors and pending-settlement
// row: authors accumulate, a later credit for the same actor replaces the earlier one, a credit
// naming authors sets the row's latest edit source to its own, none after an edit no one actor can
// be credited with, and an append no one is credited with keeps both.
func TestAnAppendRecordsItsCreditInThePendingAuthors(t *testing.T) {
	t.Parallel()
	alice := model.Actor{Kind: "session", ID: "alice"}
	bob := model.Actor{Kind: "user", ID: "bob"}
	bobFromLaptop := model.Actor{Kind: "user", ID: "bob", Origin: &model.ActorOrigin{Host: "laptop"}}
	carol := model.Actor{Kind: "session", ID: "carol"}
	cases := []struct {
		name           string
		existing, next *testCredit
		want           []model.Actor
		wantLastActor  *model.Actor
	}{
		{name: "uncredited then uncredited"},
		{name: "existing then uncredited", existing: creditOf(&alice, alice, bob), want: []model.Actor{alice, bob}, wantLastActor: &alice},
		{name: "uncredited then new", next: creditOf(&carol, carol), want: []model.Actor{carol}, wantLastActor: &carol},
		{
			name:          "existing then new with an overlapping actor",
			existing:      creditOf(&alice, alice, bob),
			next:          creditOf(&carol, bobFromLaptop, carol),
			want:          []model.Actor{alice, bobFromLaptop, carol},
			wantLastActor: &carol,
		},
		{
			name:     "existing then authors no one actor wrote",
			existing: creditOf(&alice, alice),
			next:     creditOf(nil, bob, carol),
			want:     []model.Actor{alice, bob, carol},
		},
	}
	database := storetest.Open(t)
	artifactIDs := createDocuments(t, database, len(cases))
	service, _ := newTestServiceInstance(t, database)
	for index, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			artifactID := artifactIDs[index]
			appendCredited(t, service, artifactID, test.existing)
			appendCredited(t, service, artifactID, test.next)

			owed, lastActor, err := readOwedSettlement(context.Background(), service.store.Pool, artifactID)
			if err != nil || !owed {
				t.Fatalf("the document owes a settlement = %t (%v) after two appends, want true", owed, err)
			}
			got := make(map[string]model.Actor)
			for _, author := range pendingAuthorRows(t, service.store, artifactID) {
				got[actorKey(author)] = author
			}
			want := make(map[string]model.Actor)
			for _, author := range test.want {
				want[actorKey(author)] = author
			}
			if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(lastActor, test.wantLastActor) {
				t.Fatalf("pending authors = %+v (last actor %+v), want %+v (last actor %+v)", got, lastActor, want, test.wantLastActor)
			}
		})
	}
}

// testCredit is the authors and latest edit source of one browser edit's in-flight credit.
type testCredit struct {
	lastActor *model.Actor
	authors   []model.Actor
}

func creditOf(lastActor *model.Actor, authors ...model.Actor) *testCredit {
	return &testCredit{lastActor: lastActor, authors: authors}
}

// appendCredited appends an update to artifactID through the store as a room's persistence does
// (AppendUpdatesWithCredit), with an in-flight credit for credited, or none when it is nil.
func appendCredited(t *testing.T, service *Service, artifactID string, credited *testCredit) {
	t.Helper()
	appendCreditedTo(t, service, artifactID, credited, nil)
}

// appendCreditedTo is appendCredited for an update instance's room takes: its credit records the
// stored version in that instance's hold (UpdateCredit.held), and the append carries the
// instance's cursor, as a room's own append does (withRoomCursor, BrowserAppend), so the room
// takes the version in and is not left behind the head. A nil instance is another process's
// append, which this room neither holds nor takes in.
func appendCreditedTo(t *testing.T, service *Service, artifactID string, credited *testCredit, instance *roomInstance) {
	t.Helper()
	var credit *UpdateCredit
	var hold *roomHold
	ctx := context.Background()
	if instance != nil {
		hold = &instance.hold
		ctx = withRoomCursor(ctx, &instance.cursor)
	}
	if credited != nil {
		state := service.lockState(artifactID)
		record := &inflightCredit{seq: state.creditSeq.Add(1), authors: make(map[string]model.Actor), lastActor: credited.lastActor}
		for _, author := range credited.authors {
			record.authors[actorKey(author)] = author
		}
		state.inflight[record.seq] = record
		service.unlockState(artifactID, state)
		credit = &UpdateCredit{service: service, room: artifactID, state: state, record: record, hold: hold}
	}
	doc := crdt.New()
	doc.GetXmlFragment(fragmentName)
	if _, err := service.persistence.AppendUpdatesWithCredit(ctx, artifactID, []BrowserUpdate{{Update: crdt.EncodeStateAsUpdateV1(doc, nil), ContentChanged: true, Credit: credit}}); err != nil {
		t.Fatalf("append the update: %v", err)
	}
}

type cancelAfterCommitTx struct {
	pgx.Tx
	cancel context.CancelFunc
}

func (tx cancelAfterCommitTx) Commit(ctx context.Context) error {
	err := tx.Tx.Commit(ctx)
	if err == nil {
		tx.cancel()
	}
	return err
}

// pausedCommitTx runs before and after on either side of its transaction's commit.
type pausedCommitTx struct {
	pgx.Tx
	before, after func()
}

func (tx pausedCommitTx) Commit(ctx context.Context) error {
	tx.before()
	err := tx.Tx.Commit(ctx)
	tx.after()
	return err
}

// A version's commit holds its room's state lock from before its transaction commits until it has
// marked the in-flight credits it listed consumed (commitConsuming), so a reader of those credits
// under that lock - as an append queued behind the document's advisory lock reads its credit
// (UpdateCredit.take) - sees a credit consumed exactly when the version that listed it is
// committed in Postgres: never consumed before the commit lands, never still pending once it has.
// A lock probe on each side of the Postgres commit verifies that no reader can enter then.
func TestAVersionsCreditIsConsumedExactlyWhenItsCommitLands(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n")
	bob := model.Actor{Kind: "user", ID: "bob"}
	state := service.lockState(artifactID)
	record := &inflightCredit{seq: state.creditSeq.Add(1), authors: map[string]model.Actor{actorKey(bob): bob}}
	state.inflight[record.seq] = record
	capture := captureAuthors(state, nil, nil, nil, nil, everyCredit)
	service.unlockState(artifactID, state)
	testcleanup.Add(t, func() {
		state.mu.Lock()
		delete(state.inflight, record.seq)
		service.unlockState(artifactID, state)
	})

	ctx := context.Background()
	number := nextVersionNumber(t, service.store, artifactID)
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the version: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, $2, $3, $4)
	`, artifactID, number, "First.\n", []model.Actor{bob}); err != nil {
		t.Fatalf("insert the version: %v", err)
	}

	// Take readings under the state lock with the credit and the version row, before the
	// commit starts (0) and after it returns (3).
	type reading struct {
		phase               int
		consumed, committed bool
	}
	var readings []reading
	take := func(at int) {
		read := reading{phase: at, consumed: record.consumed}
		err := service.store.Pool.QueryRow(ctx, `
			select exists(select 1 from artifact_versions where artifact_id = $1 and number = $2)
		`, artifactID, number).Scan(&read.committed)
		if err != nil {
			t.Errorf("phase %d: read whether the version committed: %v", at, err)
			return
		}
		readings = append(readings, read)
	}
	state.mu.Lock()
	take(0)
	state.mu.Unlock()

	probe := func(at int) {
		if state.mu.TryLock() {
			defer state.mu.Unlock()
			t.Errorf("phase %d: a reader could take the state lock while the commit was paused", at)
			take(at)
		}
	}
	paused := pausedCommitTx{
		Tx: tx,
		before: func() {
			probe(1)
			// This synthetic credit has no appender or other writer. The commit calls
			// this hook on the test goroutine, so we can also catch early consumption
			// under the lock, which a lock probe alone could not see.
			if record.consumed {
				t.Error("phase 1: the credit was consumed before its version reached Postgres")
			}
		},
		after: func() { probe(2) },
	}
	if err := service.commitConsuming(ctx, paused, []roomCapture{{room: artifactID, capture: capture}}, nil); err != nil {
		t.Fatalf("commit the version: %v", err)
	}
	testwait.Until(t, "the state lock to be free after the commit returns", func() (string, bool) {
		if !state.mu.TryLock() {
			return "state lock held", false
		}
		defer state.mu.Unlock()
		take(3)
		return "state lock acquired", true
	})

	if len(readings) == 0 {
		t.Fatal("no successful credit and version readings")
	}
	for _, read := range readings {
		switch {
		case read.consumed && !read.committed:
			t.Errorf("phase %d: the reader saw the credit consumed before the version that listed it reached Postgres", read.phase)
		case read.committed && !read.consumed:
			t.Errorf("phase %d: the reader saw the credit still pending after the version that listed it reached Postgres", read.phase)
		}
	}
	if last := readings[len(readings)-1]; last.phase != 3 || !last.consumed || !last.committed {
		t.Fatalf("last reading = %+v, want the credit consumed by the committed version", last)
	}
}

func writeAskBeforeClose(t *testing.T, service *Service, artifactID string, actor model.Actor) {
	t.Helper()
	writeThroughLedger(t, service, artifactID, actor, ":::ask{#closing-ask urgency=\"med\" multiple=\"false\"}\nWho is asking?\n:::\n", withoutVersion)
	service.ScheduleSettlement(artifactID)
}

// closeTestIssue closes DOC-1 in the database and hands this service the notification that commit
// sends, and waits until every room resident before the close has closed. It waits for those rooms
// alone, by instance, not for the service to hold none: a room's last browser leaving runs the
// settlement the document owes at once (settleLastPeer), on the closed issue as on an open one,
// and its warm-up can load the document into a new room, which stays resident until the departing
// browser's socket ends and retires it, or until it idles out (roomIdleTimeout) when something took
// it up (retireSettlementRoom).
func closeTestIssue(t *testing.T, service *Service) {
	t.Helper()
	ctx := context.Background()
	resident := map[string]*crdt.Doc{}
	for _, room := range service.srv.Rooms() {
		resident[room] = service.srv.GetDoc(room)
	}
	if _, err := service.store.Pool.Exec(ctx, `update issues set closed_at = now() where key = 'DOC-1'`); err != nil {
		t.Fatalf("close the issue: %v", err)
	}
	service.issueOpenChanged(ctx, "DOC-1")
	testwait.Until(t, "the closed issue's rooms to close", func() (string, bool) {
		for room, live := range resident {
			if live != nil && service.srv.GetDoc(room) == live {
				return "still resident: " + room, false
			}
		}
		return "all original rooms closed", true
	})
}

// reopenTestIssue reopens DOC-1 as the API's reopen does (api.prepareRestoration, recordRestoredAsksTx): in one
// transaction joined with Service.Join (joinedWrite), which holds the issue's row once it clears
// closed_at, it marks owing a settlement each document of the issue whose ask blocks a settlement
// after the reopen has to reconcile (MarkReopenOwedAskDocuments): one that holds an ask block no
// settlement has indexed, the block document of an open ask, or one holding the block of an ask
// a settlement retracted. It then follows the versions a settlement wrote while the issue was
// closed (ClosedIssueVersions, FollowClosedIssueVersions): it moves an open approval request to its
// document's latest version, carries a standing approval to that version, and forgets the editor a
// closed issue's settlement kept for each document that owes no settlement. It restores no ask: a
// test that wants an ask the close withdrew open again writes its row itself. The commit publishes
// the events the follow appended (Ledger.Commit), and the reopen is then recorded on this
// service's rooms, as room sync records it on the reopen's notification.
func reopenTestIssue(t *testing.T, service *Service) {
	t.Helper()
	if err := joinedWrite(service, func(ctx context.Context) error {
		tx, _ := txFromContext(ctx)
		if _, err := tx.Exec(ctx, `update issues set closed_at = null where key = 'DOC-1'`); err != nil {
			return fmt.Errorf("clear the issue's closed_at: %w", err)
		}
		if err := service.MarkReopenOwedAskDocuments(ctx, "DOC-1"); err != nil {
			return err
		}
		versions, err := service.ClosedIssueVersions(ctx, "DOC-1")
		if err != nil {
			return err
		}
		return service.FollowClosedIssueVersions(ctx, "DOC-1", versions)
	}); err != nil {
		t.Fatalf("reopen the issue, mark owed its documents whose ask blocks wait for the reopen and follow its closed versions: %v", err)
	}
	service.issueOpenChanged(context.Background(), "DOC-1")
}

func waitForAskAuthor(t *testing.T, service *Service, artifactID string, want model.Actor) {
	t.Helper()
	ctx := testwait.Context(t)
	var author model.Actor
	testwait.Until(t, "the reopened document's settlement to index the ask", func() (error, bool) {
		err := service.store.Pool.QueryRow(ctx, `select author from asks where block_artifact_id = $1 and block_id = 'closing-ask'`, artifactID).Scan(&author)
		return err, err == nil
	})
	if author != want {
		t.Fatalf("the ask block %s wrote just before its issue closed is indexed as %+v's after the reopen, want %+v's", want.ID, author, want)
	}
}
