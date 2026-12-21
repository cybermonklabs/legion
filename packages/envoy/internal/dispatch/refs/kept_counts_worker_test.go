package refs

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/lonecr"
)

// keptAskWithLoneCR is an ask id as a link row can hold it where the text it was parsed from met
// no refusal of a control character: its lone carriage return is the byte R4's whole-identifier
// display rule keeps out of every Dispatch log line, raw or escaped.
const keptAskWithLoneCR = "an-old-link\rto-an-ask"

// requireKeptAskShown fails t where text, which names the ask keptAskWithLoneCR by want, holds
// the ask's own bytes, raw or as an escape's spelling, or lacks want with the display rule's words.
func requireKeptAskShown(t *testing.T, what, text, want string) {
	t.Helper()
	if !strings.Contains(text, want+lonecr.LoneCRWords) {
		t.Errorf("%s does not name the ask as %q: %q", what, want+lonecr.LoneCRWords, text)
	}
	if strings.Contains(text, "an-old-link") || lonecr.HoldsALoneCR(text) {
		t.Errorf("%s names the ask's own id, which holds a lone carriage return: %q", what, text)
	}
}

// A link row whose ask id holds a lone carriage return marks that ask, and the unit that counts
// it meets the database's refusal of the ask's count row, which stands in for any error of the
// database at that ask. The line the worker logs for the failed unit names the ask by R4's
// whole-identifier display rule, through the Dispatch process's text handler.
func TestAUnitThatFailsOnAnAskIDWithALoneCRLogsItsDisplayForm(t *testing.T) {
	// Not parallel: it replaces the process's default logger (logtest.SetDefault), which the
	// worker's line for a failed unit writes to.
	w := newKeptWorld(t)
	w.write(`alter table backlink_counts add constraint a_count_names_no_lone_cr check (strpos(target_id, E'\r') = 0)`)
	w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('message', 'a-marking-writer', 'ask', $1, 'mentions')`, keptAskWithLoneCR)
	var marked bool
	if err := w.pools[0].QueryRow(w.ctx, `select exists (select 1 from backlink_marks where target_kind = 'ask' and target_id = $1)`, keptAskWithLoneCR).Scan(&marked); err != nil {
		t.Fatal(err)
	}
	if !marked {
		t.Fatal("the link row whose ask id holds a lone carriage return marked no ask")
	}
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
	clk := clocktest.New(time.Now())
	worker := &KeptCounts{Pool: w.pools[0], Clock: clk}
	ctx, cancel := context.WithCancel(w.ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		worker.Run(ctx, make(chan struct{}))
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	logtest.AwaitLogged(t, &logs, "the line of the unit that failed on the ask", "dispatch: a kept backlink count unit failed")
	cancel()
	<-done
	requireKeptAskShown(t, "the failed unit's line", logs.Lines("a kept backlink count unit failed"), "store the kept backlink count of ask ")
}

// A read of an ask's reader keys that fails at its query or at its scan, and a count of the ask
// that fails, name the ask by R4's whole-identifier display rule too.
func TestAFailedReadOfAnAskIDWithALoneCRNamesItsDisplayForm(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	statement, _ := backlinkCountSQL("ask", AskBacklinkExclusions, true)
	_, _, _, query := keptAskParts(ctx, failingQueryer{}, statement, keptAskWithLoneCR)
	_, _, _, scan := keptAskParts(ctx, failingScanQueryer{}, statement, keptAskWithLoneCR)
	_, count := keptAskCountAs(ctx, failingQueryer{}, statement, keptAskWithLoneCR, nil)
	for _, failed := range []struct {
		what, want string
		err        error
	}{
		{"the reader keys' failed query", "read the reader keys of ask ", query},
		{"the reader keys' failed scan", "read the reader keys of ask ", scan},
		{"the ask's failed count", "count the backlinks of ask ", count},
	} {
		if failed.err == nil {
			t.Errorf("%s answered no error", failed.what)
			continue
		}
		requireKeptAskShown(t, failed.what, failed.err.Error(), failed.want)
	}
}

// A worker that stores nothing, because the triggers are not the ones it trusts, while a mark
// stands and its next read of what is left to fill is already due, waits keptCountRetry after each
// such unit, and runs the next unit only when that wait ends: the units never reach the read of
// what is left to fill, which alone moves that read's moment. Once it trusts the storage again
// and has counted what was left, its idle wait is that read's moment again.
func TestTheWorkerWaitsAfterAUnitThatStoresNothing(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('message', 'a-marking-writer', 'ask', $1, 'mentions')`, w.ids.ask)
	clk := clocktest.New(time.Now())
	worker := &KeptCounts{Pool: w.pools[0], Clock: clk, manifest: "another build's", fillAfter: clk.Now().Add(-time.Minute)}
	ctx, cancel := context.WithCancel(w.ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		worker.Run(ctx, make(chan struct{}))
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	first := clk.Now().Add(keptCountRetry)
	clk.AwaitArmedAt(t, "the wait after a unit that stored nothing", first)
	clk.Advance(keptCountRetry)
	clk.AwaitArmedAt(t, "the wait after the next unit that stored nothing", first.Add(keptCountRetry))
	var marked bool
	if err := w.pools[0].QueryRow(w.ctx, `select exists (select 1 from backlink_marks where target_id = $1)`, w.ids.ask).Scan(&marked); err != nil {
		t.Fatal(err)
	}
	if !marked {
		t.Fatal("a worker that trusts no storage deleted the ask's mark")
	}
	cancel()
	<-done
	worker.manifest = ""
	for range 500 {
		worked, err := worker.Pass(w.ctx)
		if err != nil {
			t.Fatalf("a unit under trusted storage: %v", err)
		}
		if !worked {
			break
		}
	}
	if worker.fillAfter.IsZero() {
		t.Fatal("the worker counted what was left and set no moment for its next read of it")
	}
	idle, stop := context.WithCancel(w.ctx)
	waited := make(chan struct{})
	go func() {
		defer close(waited)
		worker.wait(idle, clk, make(chan struct{}))
	}()
	clk.AwaitArmedAt(t, "the idle wait once the storage is trusted again", worker.fillAfter)
	stop()
	<-waited
}
