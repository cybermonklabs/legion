//go:build natslive

package scan_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestProductionNoncePressureCommitsAnUnfinishedSource(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	fanouttest.RequireStoresInMemory(t, w.rig)
	const batch = 2
	var sessions []string
	var registration uint64
	for i := range 7 {
		sid := w.sessionIn(t, fmt.Sprintf("ses_capacity_%d", i), 0)
		sessions = append(sessions, sid)
		registration = w.register(t, sid, ctxN(1), alpha)
	}
	conn, proxy := w.rig.ConnectFanout(t, 0)
	cfg := w.config("capacity-owner")
	cfg.Batch, cfg.RecipientCursor = batch, true
	cfg.CheckpointEvery, cfg.FenceRefreshEvery, cfg.Authority.PassEvery = time.Hour, time.Hour, time.Hour
	owner, err := scan.Activate(testnats.Context(t), conn, w.pinnedThrough(t, proxy, cfg), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	copyMailboxThrough(t, owner, registration)
	source := w.topic(t, alpha)
	for _, sid := range sessions {
		cursorForeignDuplicate(t, w, source, mailboxOf(t, sid, ctxN(1)))
	}
	ctx := testnats.Context(t)
	testwait.Until(t, "nonce pressure to commit and finish the source without the interval", func() (uint64, bool) {
		if owner.Seen() < source {
			copyStep(t, owner)
		} else if err := owner.Turn(ctx); err != nil {
			t.Fatal(err)
		}
		if keys := cursorNonces(t, w); len(keys) > 2*batch {
			t.Fatalf("live nonce keys reached %d, want at most %d", len(keys), 2*batch)
		}
		if err := owner.CommitIfFull(ctx); err != nil {
			t.Fatal(err)
		}
		for _, sid := range sessions {
			if len(w.copiedSources(t, sid, ctxN(1))) != 1 {
				return owner.Seen(), false
			}
		}
		return owner.Seen(), true
	})
	for _, sid := range sessions {
		w.requireCopies(t, "after recipient-pressure commits", sid, ctxN(1), source)
	}
	if err := owner.CommitStep(ctx); err != nil {
		t.Fatal(err)
	}
	w.requireCheckpoint(t, "the finished source", 0, source)
}
