//go:build natslive

package scan_test

import (
	"context"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The ends frontier is owned by the partition's goroutine: while the reconcile's goroutine and the
// ends step post holds through the views hand-off, the partition's run drains them, observes the
// frontier and commits it, and another goroutine reads the series, with no race the race detector
// reports (run with -race).
func TestTheFrontierIsOwnedByThePartitionGoroutine(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	cfg := w.marksConfig("fanout-a", marksOn())
	cfg.CheckpointEvery = 50 * time.Millisecond
	p := w.startMarked(t, cfg)
	watch := w.watchCheckpoints(t, 0)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := 0; ctx.Err() == nil; i++ {
			sid := "ses_race_" + strconv.Itoa(i%4)
			p.PostRestore(sid, scan.RestoreChange{Hold: i%2 == 0, Unhold: i%2 == 1})
			p.NoteEndCWait(sid, i%3 == 0)
			time.Sleep(5 * time.Millisecond)
		}
	})
	wg.Go(func() {
		for ctx.Err() == nil {
			_ = p.MarkStats()
			time.Sleep(time.Millisecond)
		}
	})
	sid := w.sessionIn(t, "ses_race_mail", 0)
	for ctx.Err() == nil {
		w.directMail(t, sid)
		time.Sleep(50 * time.Millisecond)
	}
	wg.Wait()
	carried := false
	for _, checkpoint := range watch.all() {
		carried = carried || !checkpoint.EndsFrontierAt.IsZero()
	}
	if !carried {
		t.Fatal("no commit carried the frontier while holds were posted")
	}
	for i := range 4 {
		p.PostRestore("ses_race_"+strconv.Itoa(i), scan.RestoreChange{Unhold: true})
		p.NoteEndCWait("ses_race_"+strconv.Itoa(i), false)
	}
	w.awaitCommittedFrontier(t, 0, "the frontier to clear once every posted hold ended", clearedFrontier)
	testwait.Until(t, "the ends lag series to read 0", func() (float64, bool) {
		stats := p.MarkStats()
		return stats.EndsLagSeconds, stats.EndsLagExported && stats.EndsLagSeconds == 0
	})
}
