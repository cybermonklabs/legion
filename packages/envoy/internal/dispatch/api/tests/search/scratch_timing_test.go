//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

var (
	scratchStart  = time.Now()
	scratchMu     sync.Mutex
	scratchTotals = map[string]time.Duration{}
	scratchCounts = map[string]int{}
)

func scratchTime(name string) func() {
	start := time.Now()
	return func() {
		took := time.Since(start)
		scratchMu.Lock()
		scratchTotals[name] += took
		scratchCounts[name]++
		scratchMu.Unlock()
	}
}

func scratchLog(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "SCRATCH +%.3fs %s\n", time.Since(scratchStart).Seconds(), fmt.Sprintf(format, args...))
}

func scratchReport(who string) {
	scratchMu.Lock()
	defer scratchMu.Unlock()
	var names []string
	for name := range scratchTotals {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		scratchLog("%s total %-28s n=%4d sum=%8.3fs", who, name, scratchCounts[name], scratchTotals[name].Seconds())
	}
}

func scratchExplain(t *testing.T, ctx context.Context, tx pgx.Tx, statement string, arguments []any, settings []string) {
	t.Helper()
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		scratchLog("EXPLAIN begin: %v", err)
		return
	}
	defer func() { _ = savepoint.Rollback(ctx) }()
	for _, setting := range settings {
		if _, err := savepoint.Exec(ctx, setting); err != nil {
			scratchLog("EXPLAIN setting %s: %v", setting, err)
			return
		}
	}
	rows, err := savepoint.Query(ctx, "explain (analyze, buffers, timing, format text) "+statement, arguments...)
	if err != nil {
		scratchLog("EXPLAIN query: %v", err)
		return
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			scratchLog("EXPLAIN scan: %v", err)
			return
		}
		lines = append(lines, line)
	}
	fmt.Fprintf(os.Stderr, "EXPLAINBEGIN %s\n%s\nEXPLAINEND\n", t.Name(), strings.Join(lines, "\n"))
}
