package delivery

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/testwait"
)

const readinessRepairLogMessage = "dispatch: merge window readiness repair"

func invalidateReadinessTest(t *testing.T, r *WindowReconcile) {
	t.Helper()
	if _, err := r.pool.Exec(t.Context(), `update pull_request_window_facts set github_readiness_invalidated_at = clock_timestamp()
		where repo = 'acme/widgets' and number = 7`); err != nil {
		t.Fatal(err)
	}
}

func readinessOwedTest(t *testing.T, r *WindowReconcile) bool {
	t.Helper()
	var owed bool
	if err := r.pool.QueryRow(t.Context(), `select github_readiness_invalidated_at >= (github_readiness->>'read_at')::timestamptz
		from pull_request_window_facts where repo = 'acme/widgets' and number = 7`).Scan(&owed); err != nil {
		t.Fatal(err)
	}
	return owed
}

func recordsAtLevel(buffer *lockedBuffer, level string) []map[string]any {
	return slices.DeleteFunc(loggedRecords(buffer), func(record map[string]any) bool { return record["level"] != level })
}

// TestAReadinessRepairWaitsForTheWindowsFirstRead makes #7's facts due before the window's first
// complete read has stored the repository's default branch, as at a start: no pull request is a
// candidate then, so no read could cover #7. The repair reads nothing from GitHub, fails nothing,
// warns once, and asks to run again after windowReadinessRetryAfter. Once the window's read has
// stored the branch, the next run covers #7.
func TestAReadinessRepairWaitsForTheWindowsFirstRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.direct[7] = readinessTestPull("MERGEABLE", "base")
	primeReadiness(t, r)
	var stored []byte
	if err := r.pool.QueryRow(ctx, `delete from merge_window_repositories w where repo = 'acme/widgets'
		returning to_jsonb(w)`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	invalidateReadinessTest(t, r)
	var queries atomic.Int32
	fake.mu.Lock()
	fake.readinessQueryTime = func(string, string) { queries.Add(1) }
	fake.mu.Unlock()
	var buffer lockedBuffer
	r.logger = slog.New(slog.NewJSONHandler(&buffer, nil))

	before := r.clock.Now()
	next, err := r.refreshGitHubReadiness(ctx)
	after := r.clock.Now()
	if err != nil || queries.Load() != 0 {
		t.Fatalf("before the window's first read, the repair made %d GitHub queries and answered %v, want none and no error",
			queries.Load(), err)
	}
	if next.Before(before.Add(windowReadinessRetryAfter)) || next.After(after.Add(windowReadinessRetryAfter)) {
		t.Errorf("the repair asked to run again at %v, want %v after the run", next, windowReadinessRetryAfter)
	}
	warnings := recordsAtLevel(&buffer, "WARN")
	if len(warnings) != 1 || warnings[0]["repo"] != "acme/widgets" ||
		!strings.Contains(fmt.Sprint(warnings[0]["msg"]), "waits for the window's first read") {
		t.Errorf("the repair warned %v, want one warning that acme/widgets waits for the window's first read", warnings)
	}
	if errs := recordsAtLevel(&buffer, "ERROR"); len(errs) != 0 {
		t.Errorf("the repair logged errors while it waited: %v", errs)
	}
	if !readinessOwedTest(t, r) {
		t.Fatal("the facts stopped being owed although the repair read nothing")
	}

	if _, err := r.pool.Exec(ctx, `insert into merge_window_repositories
		select * from jsonb_populate_record(null::merge_window_repositories, $1)`, stored); err != nil {
		t.Fatal(err)
	}
	next, err = r.refreshGitHubReadiness(ctx)
	if err != nil || queries.Load() == 0 || readinessOwedTest(t, r) || !next.IsZero() {
		t.Fatalf("after the window's read, the repair made %d GitHub queries, answered %v, left the facts owed %t and asked to run again at %v; want a read that covers #7",
			queries.Load(), err, readinessOwedTest(t, r), next)
	}
}

// TestAReadinessRepairLogsAnIncompleteReadAtWarn runs the repair loop over a read of #7 that GitHub's
// batch does not answer. The facts stay owed, so a later run or the sweep reads them again: the loop
// logs that at WARN, and at ERROR only when the same run also failed another way.
func TestAReadinessRepairLogsAnIncompleteReadAtWarn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		failure bool
		level   string
	}{
		{"incomplete read", false, "WARN"},
		{"incomplete read beside a failure", true, "ERROR"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, fake, _ := newPrimedReadinessIntake(t)
			invalidateReadinessTest(t, r)
			fake.mu.Lock()
			fake.omitDirect = map[int]bool{7: true}
			fake.mu.Unlock()
			if tc.failure {
				r.readiness = append(r.readiness, "not a repository")
			}
			var buffer lockedBuffer
			r.logger = slog.New(slog.NewJSONHandler(&buffer, nil))
			startReadinessLoop(t, r, windowReadinessRepairLease, func(ctx context.Context, leases duty.Leases) {
				r.splitReadinessWake(ctx, leases, make(chan struct{}))
			})
			awaitLeaseLine(t, &buffer, "dispatch duty: leased pass ran", windowReadinessRepairLease)
			lines := testwait.Until(t, "the repair's log line", func() ([]map[string]any, bool) {
				lines := slices.DeleteFunc(loggedRecords(&buffer), func(record map[string]any) bool {
					return record["msg"] != readinessRepairLogMessage
				})
				return lines, len(lines) != 0
			})
			if len(lines) != 1 || lines[0]["level"] != tc.level ||
				!strings.Contains(fmt.Sprint(lines[0]["error"]), "readiness sweep incomplete: the batch did not answer #7") {
				t.Fatalf("the repair logged %v, want one line at %s for the unanswered read of #7", lines, tc.level)
			}
			if errs := recordsAtLevel(&buffer, "ERROR"); !tc.failure && len(errs) != 0 {
				t.Errorf("an incomplete read alone logged errors: %v", errs)
			}
		})
	}
}
