//go:build testhooks

package docs

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	ygws "github.com/reearth/ygo/provider/websocket"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// A deploy stops the server on a fixed budget, and a large document's settlement can take longer
// than it: a 1 MiB `a_b*` document's took 4.5 s at load 90, and a shutdown running it took 8.4 s
// against its 5 s budget. Shutdown abandoned the settlement its budget cut short, and the
// settlement lived only in memory, so the restarted server armed none: the document's ask blocks
// stayed out of the open asks, and an edit's version unwritten, until someone edited it again. The
// settlement a shutdown leaves runs on the document's next load instead, and Shutdown names it.
func TestShutdownThatCutsASettlementShortLeavesItToTheNextLoad(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID,
		":::ask{#ask-block urgency=\"high\" multiple=\"false\" state=\"open\"}\nWhich transport?\n:::\n")
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load live document: %v", err)
	}
	service.shutdownDrain = clock.DeadlineAt(testwait.GiveUpAt(t))
	budget := clocktest.New(time.Now())
	ctx, cancel := budget.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	entered := make(chan struct{})
	release := make(chan struct{})
	var enteredOnce sync.Once
	service.afterSettleLock = func(string) {
		enteredOnce.Do(func() {
			close(entered)
			budget.Advance(300 * time.Millisecond)
		})
		<-release
	}
	err := service.Shutdown(ctx)
	close(release)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("shutdown past its budget = %v, want deadline exceeded", err)
	}
	select {
	case <-entered:
	default:
		t.Fatal("shutdown never ran the document's settlement")
	}
	if asks := indexedAsks(t, service, artifactID); asks != 0 {
		t.Fatalf("the settlement shutdown cut short indexed %d asks", asks)
	}

	restarted := New(Deps{
		Store: service.store, Events: events.NewBroker(), Settle: 10 * time.Millisecond,
		ShutdownDrainDeadline: clock.DeadlineAt(testwait.GiveUpAt(t)),
	})
	testcleanup.Add(t, func() {
		if err := restarted.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown restarted document service: %v", err)
		}
	})
	if err := restarted.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the document on the restarted server: %v", err)
	}
	reading := testwait.ReadingContext(t)
	testwait.Until(t, "the restarted server to run the settlement the shutdown left and index its ask block", func() (readOrError[int], bool) {
		asks, err := readIndexedAsks(reading, restarted, artifactID)
		return readOrError[int]{Read: asks, Err: err}, err == nil && asks > 0
	})
	if !strings.Contains(err.Error(), artifactID) {
		t.Fatalf("shutdown error %q does not name the document whose settlement it left", err)
	}
}

// Quiesce is what lets the browser-test harness truncate its database between scenarios: it
// leaves the server with no live document and no settlement of its own to run. It has to flush
// each room before it closes it, or an edit that had only reached the room would be lost, and
// it has to leave the service able to load the document again afterwards. The record of a room it
// closes goes with the settlement it cancels, unless a browser that joined while it ran still
// holds it (evictRoom).
func TestQuiesceFlushesEveryLiveDocumentAndLeavesTheServiceUsable(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	editLiveTree(t, service, artifactID, replaceRun("before", "after"))

	if err := service.Quiesce(context.Background()); err != nil {
		t.Fatalf("quiesce document service: %v", err)
	}
	if _, live := service.rooms.Load(artifactID); live {
		t.Fatal("a document room outlived the quiesce")
	}

	text, err := service.Text(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read document after quiesce: %v", err)
	}
	if !strings.Contains(text, "after") {
		t.Fatalf("document text after quiesce = %q, want the edit", text)
	}

	editLiveTree(t, service, artifactID, replaceRun("after", "later"))
	state := service.room(artifactID)
	state.mu.Lock()
	armed := service.isSettleTimerArmed(state.settle)
	state.mu.Unlock()
	if !armed {
		t.Fatal("no settlement was scheduled for the edit after the quiesce")
	}
	settleCurrentGeneration(t, service, artifactID)
	waitForDocumentVersion(t, service.store, artifactID, 2)
}

// A document whose delete lands after the backfill has listed it is reported as skipped, not as a
// failure: the delete asked for the document as it is, and a failure would fail the command that
// runs the backfill (backfill-block-ids exits 1 on a document's error). The delete lands at each
// seam the document's stamp has: before its room loads, which the delete refuses
// (issueOpen), and after the stamp is made in a room that loaded before the delete, which the
// gate refuses to store because the room's instance is behind the document's count of deletes
// (gateAppend, ErrDocumentDeleted). Either way the document's history is as the delete left it.
func TestBackfillReportsADocumentDeletedAfterTheListAsSkipped(t *testing.T) {
	t.Parallel()
	seams := []struct {
		name string
		arm  func(t *testing.T, service *Service, database *store.Store, artifactID string, backfill func() ([]BlockIDBackfill, error)) ([]BlockIDBackfill, error)
	}{
		{name: "before its room loads", arm: func(t *testing.T, service *Service, database *store.Store, artifactID string, backfill func() ([]BlockIDBackfill, error)) ([]BlockIDBackfill, error) {
			entered, release := make(chan struct{}), make(chan struct{})
			var blocked atomic.Bool
			let := sync.OnceFunc(func() { close(release) })
			testcleanup.Add(t, let)
			service.srv.OnInject = func(ctx context.Context, info ygws.InjectInfo) error {
				if blocked.CompareAndSwap(false, true) {
					close(entered)
					<-release
				}
				return service.allowInject(ctx, info)
			}
			type result struct {
				reports []BlockIDBackfill
				err     error
			}
			done := make(chan result, 1)
			go func() {
				reports, err := backfill()
				done <- result{reports: reports, err: err}
			}()
			testwait.Receive(t, "the backfill to reach its room", entered)
			markDocumentDeleted(t, database, "DOC-1", artifactID)
			let()
			got := testwait.Receive(t, "the backfill to return", done)
			return got.reports, got.err
		}},
		{name: "after its stamp is made in its room", arm: func(t *testing.T, service *Service, database *store.Store, artifactID string, backfill func() ([]BlockIDBackfill, error)) ([]BlockIDBackfill, error) {
			service.afterBackfillRead = func(room string) {
				if room == artifactID {
					markDocumentDeleted(t, database, "DOC-1", artifactID)
				}
			}
			return backfill()
		}},
	}
	for _, seam := range seams {
		t.Run(seam.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "before")
			seedUnidentifiedProofDocument(t, database, artifactID, "before")
			service := New(Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour})
			testcleanup.Add(t, func() {
				drainToGiveUp(t, service)
				if err := service.Shutdown(context.Background()); err != nil {
					t.Errorf("shutdown document service: %v", err)
				}
			})

			reports, err := seam.arm(t, service, database, artifactID, func() ([]BlockIDBackfill, error) {
				return service.BackfillBlockIDs(context.Background())
			})
			if err != nil {
				t.Fatalf("backfill documents: %v", err)
			}
			if len(reports) != 1 || reports[0].ArtifactID != artifactID || reports[0].Err != nil ||
				reports[0].Skipped != "document deleted" || reports[0].Stamped != 0 {
				t.Fatalf("backfill reports = %#v, want the one document skipped as deleted, with no error and nothing stamped", reports)
			}
			var updates int
			if err := database.Pool.QueryRow(context.Background(), `select count(*) from doc_updates where artifact_id = $1`, artifactID).Scan(&updates); err != nil {
				t.Fatalf("count the document's updates: %v", err)
			}
			if updates != 1 {
				t.Fatalf("the document holds %d updates after the backfill, want the 1 it was seeded with: the stamp of a deleted document was stored", updates)
			}
		})
	}
}

// The settlement an eviction cut short is owed, and the next write's load of the room arms it
// (onLoadDocument), the settle delay out: it can run before that write commits. Here the write's
// commit is held until the owed settlement has versioned the document. No edit is lost, and the
// versions come in that order: the owed settlement's version holds the evicted room's edit, "after",
// and the next version, the write's own settlement's, holds the write, "later".
func TestAnEvictionsOwedSettlementBeforeTheNextWritesCommitLosesNoEdit(t *testing.T) {
	t.Parallel()
	service, artifactID := evictMidSettle(t)
	var owed int
	err := service.srv.Apply(context.Background(), artifactID, func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
		testwait.Until(t, `the owed settlement's version to read "after\n"`, func() (string, bool) {
			markdown := latestVersionMarkdown(t, service, artifactID)
			return markdown, markdown == "after\n"
		})
		owed = latestVersionNumber(t, service, artifactID)
		fragment := doc.GetXmlFragment(fragmentName)
		tree, err := pmdoc.Read(fragment)
		if err != nil {
			t.Fatalf("read live tree: %v", err)
		}
		want := replaceRun("after", "later")(tree)
		transact(func(txn *crdt.Transaction) {
			if err := pmdoc.Update(txn, fragment, want); err != nil {
				t.Errorf("update live tree: %v", err)
			}
		})
	})
	if err != nil {
		t.Fatalf("apply the write after the owed settlement: %v", err)
	}
	testwait.Until(t, `the document's latest version to read "later\n"`, func() (string, bool) {
		markdown := latestVersionMarkdown(t, service, artifactID)
		return markdown, markdown == "later\n"
	})
	if latest := latestVersionNumber(t, service, artifactID); latest != owed+1 {
		t.Errorf("the write's version is version %d, want %d, the one after the owed settlement's version %d", latest, owed+1, owed)
	}
	if text, err := service.Text(context.Background(), artifactID); err != nil || text != "later\n" {
		t.Errorf("the document reads %q (%v), want the write, %q", text, err, "later\n")
	}
}

func evictMidSettle(t *testing.T) (*Service, string) {
	t.Helper()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "before")
	ctx := context.Background()
	var evicted atomic.Int32
	reached := make(chan struct{})
	service.afterSettleWarm = func(room string) {
		if room != artifactID || !evicted.CompareAndSwap(0, 1) {
			return
		}
		if err := service.Evict(ctx, room); err != nil {
			t.Errorf("evict mid-settle: %v", err)
		}
		close(reached)
	}
	editLiveTree(t, service, artifactID, replaceRun("before", "after"))
	testwait.Receive(t, "the settlement to reach the hook", reached)
	waitForNoLiveDocument(t, service, artifactID)
	if got, err := service.Text(ctx, artifactID); err != nil || got != "after\n" {
		t.Fatalf("text after mid-settle eviction = %q (%v), want the persisted live text", got, err)
	}
	return service, artifactID
}

// A settlement whose room a close retires between its warm-up and its read of the room, a close
// that moves no room generation - ygo's idle sweep, the close of the room at its issue's reopen, a
// repeated close of a record that already reads closed; the test closes the room through ygo
// (CloseRoom), which moves none - has no room to settle from, and no load of the document follows
// to arm its settlement again: the timer that ran it was its only arming. It stops short
// (errRoomReplaced), and its retry warms the room again and settles the document. It counts as no
// failure of the document, so its room does not fail though two settlements failed before. An eviction
// moves the generation, so its settlement is not retried and the document is left to the reload
// (TestAnEvictionsOwedSettlementBeforeTheNextWritesCommitLosesNoEdit).
// If this test fails because it is brittle, delete it.
func TestASettlementWhoseRoomACloseRetiredBeforeItsReadIsArmedAgain(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	settleCurrentGeneration(t, service, artifactID)
	versions := latestVersionNumber(t, service, artifactID)
	editLiveTree(t, service, artifactID, replaceRun("before", "after"))
	waitForLandedAppends(t, service, artifactID)
	var closed atomic.Bool
	service.afterSettleWarm = func(room string) {
		if room != artifactID || !closed.CompareAndSwap(false, true) {
			return
		}
		setSettleFailures(service, room, maxSettleFailures-1)
		if err := service.srv.closeRoom(context.Background(), room, true); err != nil {
			t.Errorf("close the room between the settlement's warm-up and its read: %v", err)
		}
	}
	service.settle = 20 * time.Millisecond
	service.scheduleSettle(artifactID)
	waitFor(t, roomWait(t), "the document whose room closed under its settlement to settle", func() bool {
		owed, err := settlementPending(context.Background(), service.store.Pool, artifactID)
		return err == nil && !owed
	})
	if !closed.Load() {
		t.Fatal("no settlement reached the window between its warm-up and its read of the room")
	}
	if latest := latestVersionNumber(t, service, artifactID); latest != versions+1 {
		t.Fatalf("latest version = %d, want %d: the retried settlement wrote no version", latest, versions+1)
	}
	requireLatestVersionMarkdown(t, service, artifactID, "after\n")
	if err := service.roomFailure(artifactID); err != nil {
		t.Fatalf("the document's room failed: %v", err)
	}
}

// A read that loads its room and then reads it takes what it reads from the room it holds: a
// version's capture (POST /versions, captureLiveTextAndAuthors) and a mark's verification
// (VerifyMark) read inside the Apply that holds the room, so an eviction once the room is warm
// - the last peer leaving, a settlement's forced eviction - does not leave them a room that is no
// longer there, which they answered `warm live document did not retain room`, a 500.
func TestAWarmedReadSurvivesItsRoomsEviction(t *testing.T) {
	t.Parallel()
	alice := model.Actor{Kind: "user", ID: "alice"}
	for _, test := range []struct {
		name string
		read func(t *testing.T, service *Service, artifactID string)
	}{
		{"a version's capture", func(t *testing.T, service *Service, artifactID string) {
			ctx := context.Background()
			tx, err := service.store.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			joined, ledger := service.Join(ctx, tx)
			defer ledger.Discard()
			result, err := service.NamedVersion(joined, artifactID, "named", alice)
			if err != nil {
				t.Fatalf("name a version of a room evicted once warm: %v", err)
			}
			if err := ledger.Commit(ctx); err != nil {
				t.Fatalf("commit the named version: %v", err)
			}
			var markdown string
			if err := service.store.Pool.QueryRow(ctx, `select markdown from artifact_versions where artifact_id = $1 and number = $2`, artifactID, result.Version.Number).Scan(&markdown); err != nil {
				t.Fatal(err)
			}
			if markdown != "The quick brown fox\n" {
				t.Fatalf("named version markdown = %q, want the document's text", markdown)
			}
		}},
		{"a mark's verification", func(t *testing.T, service *Service, artifactID string) {
			anchored, err := service.VerifyMark(context.Background(), artifactID, MarkComment, "b1")
			if err != nil || anchored.Quote != "brown" {
				t.Fatalf("verify a mark in a room evicted once warm = %q, %v, want brown", anchored.Quote, err)
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "The quick brown fox")
			browserMark(t, service, artifactID, "proofComment", "b1", "brown")
			var evicted atomic.Int32
			service.afterReadWarm = func(room string) {
				if room != artifactID || !evicted.CompareAndSwap(0, 1) {
					return
				}
				if err := service.Evict(context.Background(), room); err != nil {
					t.Errorf("evict the warm room: %v", err)
				}
			}
			test.read(t, service, artifactID)
			if evicted.Load() == 0 {
				t.Fatal("the read never reached the hook")
			}
		})
	}
}
