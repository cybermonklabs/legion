package session

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAKnownSessionRepairAttemptLeavesNoStopAdapterWhileTheStoreRuns(t *testing.T) {
	t.Parallel()
	known := openKnown(t, time.Now)
	var result repairResult
	var err error
	var stranded []string
	testwait.Returns(t, "the current store's repair attempt to return", func() {
		owner := goroutinetest.ID()
		result, err = known.retryRepair()
		stranded = goroutinetest.StartedBy(serviceboot.FromStop, owner)
	})
	requireNoStopAdapterLeft(t, known, stranded)
	if err != nil || result != repairNothing {
		t.Fatalf("the current store's repair attempt returned %v, %v; want repairNothing and no error", result, err)
	}
}

func TestAKnownSessionOpenWaitLeavesNoStopAdapterWhileTheStoreRuns(t *testing.T) {
	t.Parallel()
	known := openKnown(t, time.Now)
	var stranded []string
	testwait.Returns(t, "the ready store's first-read wait to return", func() {
		owner := goroutinetest.ID()
		known.awaitOpened()
		stranded = goroutinetest.StartedBy(serviceboot.FromStop, owner)
	})
	requireNoStopAdapterLeft(t, known, stranded)
	if !known.Opened() {
		t.Fatal("the store's first-read wait returned without a completed cache")
	}
}

func requireNoStopAdapterLeft(t *testing.T, known *KnownSessions, stranded []string) {
	t.Helper()
	select {
	case <-known.stopped:
		t.Fatal("the store's stop closed before its caller's adapter was checked")
	default:
	}
	if len(stranded) != 0 {
		t.Fatalf("the call returned with a stranded stop adapter:\n%s", strings.Join(stranded, "\n\n"))
	}
}
