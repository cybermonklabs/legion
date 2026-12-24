//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func stopSettlementShort(service *Service, room string, stop func() bool) {
	service.settleSeams.afterSettleVersionWrite = func(settled string) error {
		if settled == room && stop() {
			return errors.New("injected settlement stop")
		}
		return nil
	}
}

func newSettleRetryService(t *testing.T, fake *clocktest.Fake) (*Service, string) {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	deps := testServiceDeps(database)
	deps.Settle, deps.Clock = time.Hour, fake
	service := newSeamService(t, deps)
	service.SetFormGate(formKept)
	service.compactions.hold(context.Background())
	return service, artifactID
}

func settleInBackground(t *testing.T, service *Service) <-chan error {
	settled := make(chan error, 1)
	ctx := poolguard.WithTransactionTracking(testwait.Context(t))
	go func() {
		settled <- service.SettleIssueDocuments(ctx, "DOC-1")
	}()
	return settled
}

func passRetryPause(t *testing.T, fake *clocktest.Fake, attempt int, settled <-chan error) {
	t.Helper()
	due := fake.Now().Add(issueSettleRetryPause)
	testwait.Until(t, fmt.Sprintf("the pause after attempt %d, and nothing else, to be armed on the service's clock at %v", attempt, due), func() ([]time.Time, bool) {
		select {
		case err := <-settled:
			t.Fatalf("SettleIssueDocuments returned (%v) before its pause after attempt %d was armed", err, attempt)
		default:
		}
		armed := fake.Armed()
		return armed, len(armed) == 1 && armed[0].Equal(due)
	})
	fake.Advance(issueSettleRetryPause)
}

func TestSettlingAnIssuesDocumentsRetriesASettlementThatStoppedShort(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	service, artifactID := newSettleRetryService(t, fake)
	seedServiceText(t, service, artifactID, "# Decision\n\nContext.\n")
	actor := model.Actor{Kind: "session", ID: "retried-asking-session"}
	writeThroughLedger(t, service, artifactID, actor, freshBlock, withoutVersion)

	var attempts atomic.Int32
	service.afterSettleWarm = func(room string) {
		if room == artifactID {
			attempts.Add(1)
		}
	}
	stopSettlementShort(service, artifactID, func() bool { return attempts.Load() == 1 })
	settled := settleInBackground(t, service)
	passRetryPause(t, fake, 1, settled)
	err := testwait.Receive(t, "settling the issue's documents to return after its second attempt", settled)
	service.settleSeams.afterSettleVersionWrite, service.afterSettleWarm = nil, nil
	if err != nil {
		t.Fatalf("settle the issue's documents: %v", err)
	}
	if got := attempts.Load(); got != 2 {
		t.Fatalf("the document's settlement ran %d times, want 2: the one that stopped short and the one after it", got)
	}
	ask := blockAskOn(t, service, artifactID, "fresh")
	if ask.State != "open" || ask.Author != actor {
		t.Fatalf("the settled block's ask is %s by %+v, want open by %+v", ask.State, ask.Author, actor)
	}
	requireSettledAtLatestVersion(t, service, artifactID)
}

// If this test fails because it is brittle, delete it.
func TestSettlingAnIssuesDocumentsGivesUpOnASettlementThatNeverLands(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	service, artifactID := newSettleRetryService(t, fake)
	seedServiceText(t, service, artifactID, "# Decision\n\nContext.\n")
	writeThroughLedger(t, service, artifactID, model.Actor{Kind: "session", ID: "stalled-session"}, freshBlock, withoutVersion)

	var attempts atomic.Int32
	service.afterSettleWarm = func(room string) {
		if room == artifactID {
			attempts.Add(1)
		}
	}
	stopSettlementShort(service, artifactID, func() bool { return true })
	settled := settleInBackground(t, service)
	for attempt := 1; attempt < issueSettleAttempts; attempt++ {
		passRetryPause(t, fake, attempt, settled)
	}
	err := testwait.Receive(t, "settling the issue's documents to give up after its last attempt", settled)
	service.settleSeams.afterSettleVersionWrite, service.afterSettleWarm = nil, nil
	if err == nil {
		t.Fatal("settling a document whose settlement never lands succeeded")
	}
	if got := attempts.Load(); got != issueSettleAttempts {
		t.Fatalf("the document's settlement ran %d times, want %d", got, issueSettleAttempts)
	}
	if armed := fake.Armed(); len(armed) != 0 {
		t.Fatalf("settling the issue's documents returned leaving %v armed on the service's clock", armed)
	}
	owed, pendingErr := settlementPending(context.Background(), service.store.Pool, artifactID)
	if pendingErr != nil || !owed {
		t.Fatalf("the document owes a settlement = %t (%v), want true", owed, pendingErr)
	}
	if count := asksOn(t, service, artifactID); count != 0 {
		t.Fatalf("a settlement that never landed indexed %d asks", count)
	}
}
