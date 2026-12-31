//go:build testhooks

package docs

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func holdMarkWaits(service *Service) (arms <-chan armedMarkWait, misses <-chan struct{}) {
	armed := make(chan armedMarkWait, 1)
	service.markTimer = func(d time.Duration) (<-chan time.Time, func() bool) {
		fire := make(chan time.Time)
		armed <- armedMarkWait{d: d, fire: fire}
		return fire, func() bool { return true }
	}
	missed := make(chan struct{}, 1)
	service.afterMarkMiss = func(string) { signal(missed) }
	return armed, missed
}

func TestVerifyMarkWaitsForTheBrowserUpdate(t *testing.T) {
	t.Parallel()
	waits := testwait.Context(t)
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "")
	service := New(Deps{
		Store:    database,
		Events:   events.NewBroker(),
		Settle:   time.Hour,
		MarkWait: 300 * time.Millisecond,
	})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(context.Background())
	})
	seedServiceText(t, service, artifactID, "The quick brown fox")

	arms, misses := holdMarkWaits(service)
	var armed []armedMarkWait
	testcleanup.Add(t, func() {
		for _, wait := range armed {
			close(wait.fire)
		}
	})
	awaitArm := func(call string) armedMarkWait {
		t.Helper()
		arm := testwait.Receive(t, "VerifyMark of "+call+" to arm its wait", arms)
		armed = append(armed, arm)
		if arm.d != 300*time.Millisecond {
			t.Errorf("VerifyMark of %s armed its wait for %v, want MarkWait, 300ms", call, arm.d)
		}
		return arm
	}

	found := startVerifyMark(service, artifactID, "b1")
	awaitArm("the mark the browser writes")
	select {
	case <-misses:
	case got := <-found:
		t.Fatalf("VerifyMark of the mark the browser writes answered %q, %v before it had looked and missed it", got.anchored.Quote, got.err)
	case <-waits.Done():
		t.Fatal("VerifyMark of the mark the browser writes never looked and missed it")
	}
	browserMark(t, service, artifactID, "proofComment", "b1", "brown")
	got := testwait.Receive(t, "VerifyMark to answer the mark the browser wrote while it waited", found)
	if got.err != nil || got.anchored.Quote != "brown" {
		t.Fatalf("VerifyMark = %q, %v", got.anchored.Quote, got.err)
	}

	missing := make(chan error, 1)
	go func() {
		_, err := service.VerifyMark(context.Background(), artifactID, MarkComment, "never")
		missing <- err
	}()
	wait := awaitArm("a mark the document never takes")
	select {
	case wait.fire <- time.Now():
	case err := <-missing:
		t.Fatalf("VerifyMark of a mark the document never takes answered %v before its wait fired", err)
	case <-waits.Done():
		t.Fatal("VerifyMark of a mark the document never takes neither waited on its wait nor answered")
	}
	err := testwait.Receive(t, "VerifyMark to answer once its wait fired", missing)
	if !errors.Is(err, ErrAnchorMissing) {
		t.Fatalf("VerifyMark of a mark the document never takes = %v, want ErrAnchorMissing once its wait fired", err)
	}
}

func TestVerifyMarkReadsTheDocumentAgainWhenItsWaitEnds(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "")
	service := New(Deps{
		Store:    database,
		Events:   events.NewBroker(),
		Settle:   time.Hour,
		MarkWait: 300 * time.Millisecond,
	})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(context.Background())
	})
	seedServiceText(t, service, artifactID, "The quick brown fox")

	arms, misses := holdMarkWaits(service)
	var arm armedMarkWait
	testcleanup.Add(t, func() {
		if arm.fire != nil {
			close(arm.fire)
		}
	})
	var replaced atomic.Int32
	service.afterReadWarm = func(room string) {
		if room != artifactID || !replaced.CompareAndSwap(0, 1) {
			return
		}
		if err := service.Evict(context.Background(), room); err != nil {
			t.Errorf("evict the warm room: %v", err)
		}
	}

	found := startVerifyMark(service, artifactID, "b1")
	waits := testwait.Context(t)
	select {
	case arm = <-arms:
		if arm.d != 300*time.Millisecond {
			t.Errorf("VerifyMark armed its wait for %v, want MarkWait, 300ms", arm.d)
		}
	case got := <-found:
		t.Fatalf("VerifyMark answered %q, %v before it armed its wait", got.anchored.Quote, got.err)
	case <-waits.Done():
		t.Fatal("VerifyMark armed no wait")
	}
	select {
	case <-misses:
	case got := <-found:
		t.Fatalf("VerifyMark answered %q, %v before it had looked and missed the mark", got.anchored.Quote, got.err)
	case <-waits.Done():
		t.Fatal("VerifyMark never looked and missed the mark")
	}
	browserMark(t, service, artifactID, "proofComment", "b1", "brown")
	select {
	case arm.fire <- time.Now():
	case got := <-found:
		t.Fatalf("VerifyMark answered %q, %v before its wait fired: the mark reached the instance it subscribed to, so this run proves nothing", got.anchored.Quote, got.err)
	case <-waits.Done():
		t.Fatal("VerifyMark neither waited on its wait nor answered")
	}
	got := testwait.Receive(t, "VerifyMark to answer once its wait fired", found)
	if got.err != nil || got.anchored.Quote != "brown" {
		t.Fatalf("VerifyMark of a mark written into the room that replaced the subscribed one = %q, %v, want brown", got.anchored.Quote, got.err)
	}
}
