//go:build testhooks

package delivery

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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

func windowLogLine(logs, msg string) string {
	for line := range strings.Lines(logs) {
		if strings.Contains(line, msg) {
			return line
		}
	}
	return ""
}
