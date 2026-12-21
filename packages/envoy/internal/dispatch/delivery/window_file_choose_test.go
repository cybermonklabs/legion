package delivery

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
)

// Choosing the pull requests whose files a pass reads takes time on the real clock (ReadWindow and
// the failures of legion's ~970 open pull requests), and it must not come out of the file reads'
// least time: their end is set once the choosing is done, so the first read still meets its own
// bound (windowFileReadTimeout) before it. The repository's read takes 238 s, 119 s for each of two
// pull requests' checks; choosing takes 8 s, under its own bound; #7 lists 30 pages of 1.7 s, 51 s,
// and #8 lists at once. Fails where the end is set before choosing, as Review11175Deep found at
// d21f9d73: the end of the file reads then cuts #7 before its own bound, records nothing, and #8 is
// never read.
func TestChoosingTheFileReadsLeavesThemTheirLeastTime(t *testing.T) {
	t.Parallel()
	r, g := newSlowFilesReconcile(t, []string{"acme/widgets"}, 8, 0, 7)
	clock := r.clock.(*clocktest.Fake)
	r.ci = windowPerHeadCI{clock: clock, per: 119 * time.Second}
	r.fileChoosing = func() { clock.Advance(8 * time.Second) }
	g.mu.Lock()
	g.slowFiles = func(number int) {
		if number == 7 {
			clock.Advance(1700 * time.Millisecond)
		}
	}
	g.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("the pass failed: %v", err)
	}
	requireSlowFilesRead(t, r, "the pass whose choosing took 8 s", "acme/widgets", []int{8}, []int{7})
	var failed []int
	if err := r.pool.QueryRow(t.Context(), `select coalesce(array_agg(number order by number), '{}') from merge_window_file_failures where repo = 'acme/widgets'`).Scan(&failed); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(failed, []int{7}) {
		t.Fatalf("the failed reads recorded are %v; want #7's, cut by its own bound", failed)
	}
}

// The choosing of the pull requests whose files a pass reads is bound to windowFileChooseTimeout,
// so a pass ends within windowPassMost, before the next pass is due, and a choosing the bound cuts
// says so in a WARN line. Here the repository's read takes 238 s, the choosing takes 30 s on the
// reconcile's clock, #7 lists 30 pages of 1.7 s (51 s, cut by its own bound) and #8 lists at once.
// With the bound, the choosing is cut at 10 s and the pass ends at 268 s; without it
// (Review11175Deep's control, run 20261220T152831Z-ba9ecabcdb1c-7848), the pass also reads #7 until
// its own bound and ends past windowPassMost.
func TestTheChoosingBoundKeepsThePassInsideItsInterval(t *testing.T) {
	t.Parallel()
	r, g := newSlowFilesReconcile(t, []string{"acme/widgets"}, 8, 0, 7)
	clock := r.clock.(*clocktest.Fake)
	var logs bytes.Buffer
	r.logger = slog.New(slog.NewTextHandler(&logs, nil))
	r.ci = windowPerHeadCI{clock: clock, per: 119 * time.Second}
	r.fileChoosing = func() { clock.Advance(30 * time.Second) }
	g.mu.Lock()
	g.slowFiles = func(number int) {
		if number == 7 {
			clock.Advance(1700 * time.Millisecond)
		}
	}
	g.mu.Unlock()
	begin := clock.Now()
	passErr := r.Pass(t.Context())
	took := clock.Now().Sub(begin)
	if passErr != nil {
		t.Fatalf("the pass whose choosing ran out of its time failed: %v; want the cut choosing to be no failure", passErr)
	}
	if took > windowPassMost {
		t.Fatalf("the pass took %s on the reconcile's clock; want at most %s (windowPassMost)", took, windowPassMost)
	}
	if line := windowLogLine(logs.String(), "the choosing of the file reads ran out of its time"); !strings.Contains(line, "repositories=[acme/widgets]") {
		t.Fatalf("the WARN of the cut choosing is %q; want it to name acme/widgets among the repositories it left unchosen; logs:\n%s", line, logs.String())
	}
}

// A choosing that the pass's own end cuts, a process shutting down, logs no WARN that the choosing
// ran out of its time: that WARN is for the choosing's bound alone. Here the pass's context ends
// while it chooses. Fails where the WARN follows any end of the choosing's context.
func TestAChoosingCutByShutdownLogsNoWARN(t *testing.T) {
	t.Parallel()
	r, _ := newSlowFilesReconcile(t, []string{"acme/widgets"}, 8, 0)
	var logs bytes.Buffer
	r.logger = slog.New(slog.NewTextHandler(&logs, nil))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r.fileChoosing = cancel
	_ = r.Pass(ctx)
	if line := windowLogLine(logs.String(), "the choosing of the file reads ran out of its time"); line != "" {
		t.Fatalf("a choosing the pass's end cut logged %q; want no WARN that it ran out of its time", line)
	}
}

// windowLogLine is the first line of logs that holds msg, or "" where none does.
func windowLogLine(logs, msg string) string {
	for line := range strings.Lines(logs) {
		if strings.Contains(line, msg) {
			return line
		}
	}
	return ""
}
