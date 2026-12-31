//go:build testhooks

package docs

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func openOwedDocument(t *testing.T) (*Service, *clocktest.Fake, string) {
	t.Helper()
	fake := clocktest.New(time.Now())
	service := newSlotService(t, storetest.Open(t), fake)
	holdRoomsResident(t, service)
	document := oweDocument(t, service, 1)
	if err := service.warmLiveDocument(context.Background(), document); err != nil {
		t.Fatalf("open the document: %v", err)
	}
	waitForLandedAppends(t, service, document)
	return service, fake, document
}

func awaitSettlementInMemory(t *testing.T, service *Service) {
	t.Helper()
	testwait.Until(t, "the settlement to wait in memory for its issue", func() (int, bool) {
		waiting := service.store.Pool.WritersInMemoryForTest()
		return waiting, waiting == 1
	})
}

func TestTheVersionOfASettlementThatWaitedCarriesTheNameThatItsDocumentHasThen(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, _, document := openOwedDocument(t)
	rename, err := beginIssueWrite(ctx, service.store, "DOC-1")
	if err != nil {
		t.Fatalf("begin the rename: %v", err)
	}
	testcleanup.Add(t, func() { _ = rename.Rollback(ctx) })
	if _, err := rename.Exec(ctx, `update artifacts set name = 'renamed.md' where id = $1`, document); err != nil {
		t.Fatalf("rename the document: %v", err)
	}
	settled := settleInBackground(t, service)
	awaitSettlementInMemory(t, service)
	if err := rename.Commit(ctx); err != nil {
		t.Fatalf("commit the rename: %v", err)
	}
	if err := testwait.Receive(t, "the settlement to end", settled); err != nil {
		t.Fatalf("settle the renamed document: %v", err)
	}
	var name string
	if err := service.store.Pool.QueryRow(ctx, `select payload->>'name' from events where type = 'artifact.version' and issue_key = 'DOC-1'`).Scan(&name); err != nil {
		t.Fatalf("read the event of the settlement's version: %v", err)
	}
	if name != "renamed.md" {
		t.Errorf("the event of the settlement's version names the document %q, want renamed.md", name)
	}
}

func TestASettlementThatChangedItsDocumentEndsAlsoWhenTheCallerOfTheCloseLeaves(t *testing.T) {
	t.Parallel()
	service, _, document := openOwedDocument(t)
	editLiveTree(t, service, document, appendUnidentifiedBlocks(t, "Typed."))
	waitForLandedAppends(t, service, document)
	live := service.srv.GetDoc(document)
	before, _, _ := latestDocumentVersion(t, service.store, document)
	ctx, leave := context.WithCancel(poolguard.WithTransactionTracking(testwait.Context(t)))
	defer leave()
	service.afterSettleReconcile = func(string) { leave() }
	if err := service.SettleIssueDocuments(ctx, "DOC-1"); !errors.Is(err, context.Canceled) {
		t.Errorf("the close whose caller left answers %v, want %v", err, context.Canceled)
	}
	if after, _, _ := latestDocumentVersion(t, service.store, document); after != before+1 {
		t.Errorf("the document's latest version is %d once the caller left, want %d", after, before+1)
	}
	if service.roomFailed(document) || service.srv.GetDoc(document) != live {
		t.Error("the document failed or closed when the caller left")
	}
}

func TestADocumentThatFailedWhileItsSettlementWaitedIsSettledAgain(t *testing.T) {
	t.Parallel()
	service, fake, document := openOwedDocument(t)
	settleCurrentGeneration(t, service, document)
	if owed := stillOwed(t, service.store, []string{document}); len(owed) != 0 {
		t.Fatalf("the settled document owes %v", owed)
	}
	service.settlementLimits.giveWay, service.settlementLimits.perBlock = time.Millisecond, 0
	release := holdIssuesElsewhere(t, service.store, "DOC-1")
	settled := make(chan struct{})
	go func() {
		defer close(settled)
		settleNow(service, document)
	}()
	testwait.Until(t, "the settlement to stand in line for its issue", func() (int, bool) {
		waiting, _ := storetest.OwnerLockWaiters(t, service.store)
		return waiting, waiting == 1
	})
	service.failRoom(document, errors.New("test: the document failed"))
	awaitRecovered(t, service, document)
	fake.Advance(time.Minute)
	release()
	testwait.Receive(t, "the settlement to end", settled)
	if owed := stillOwed(t, service.store, []string{document}); len(owed) != 1 {
		t.Fatalf("%d settlements are owed for the document that failed, want one", len(owed))
	}
	fake.AwaitArmedAt(t, "the next settlement", fake.Now().Add(time.Minute))
	fake.Advance(time.Minute)
	awaitNoneOwed(t, service.store, []string{document})
}

func TestTheDocumentOfAClosedIssueStaysOpenThreeSecondsForASettlementThatWaits(t *testing.T) {
	t.Parallel()
	service, fake, document := openOwedDocument(t)
	commit := holdIssue(t, service.store, "DOC-1")
	service.settleAfter(document, 0)
	awaitSettlementInMemory(t, service)
	var waits atomic.Bool
	service.awaitingSettlement = func(string) { waits.Store(true) }
	writeIssueClosed(t, service.store, "DOC-1", true)
	service.issueOpenChanged(poolguard.WithTransactionTracking(context.Background()), "DOC-1")
	testwait.Until(t, "the document to close, or to wait for its settlement", func() (string, bool) {
		if !roomResident(service, document) {
			return "closed", true
		}
		return "open", waits.Load()
	})
	for _, passes := range []time.Duration{0, issueSettleBudget - time.Nanosecond} {
		fake.Advance(passes)
		if !roomResident(service, document) {
			t.Fatalf("the document closed %v after its issue, while its settlement waited", passes)
		}
	}
	fake.Advance(time.Nanosecond)
	testwait.Until(t, "the document to close after its three seconds", func() (bool, bool) {
		open := roomResident(service, document)
		return open, !open
	})
	if owed := stillOwed(t, service.store, []string{document}); len(owed) != 1 {
		t.Errorf("%d settlements are owed for the closed document, want the one that waits", len(owed))
	}
	commit()
}
