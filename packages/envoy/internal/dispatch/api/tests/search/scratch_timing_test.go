//go:build testhooks

package search_test

import (
	"fmt"
	"os"
	"slices"
	"sync"
	"time"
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
