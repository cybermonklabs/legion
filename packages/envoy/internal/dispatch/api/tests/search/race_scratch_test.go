//go:build testhooks

package search_test

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var scratchNoFullScan bool

// scratchCPU is the CPU time, in seconds, of the cgroup and of every process that /proc shows.
func scratchCPU() (cgroup, processes float64) {
	if text, err := os.ReadFile("/sys/fs/cgroup/cpu.stat"); err == nil {
		for line := range strings.Lines(string(text)) {
			if value, found := strings.CutPrefix(line, "usage_usec "); found {
				used, _ := strconv.ParseFloat(strings.TrimSpace(value), 64)
				cgroup = used / 1e6
			}
		}
	}
	entries, _ := os.ReadDir("/proc")
	for _, entry := range entries {
		if _, err := strconv.Atoi(entry.Name()); err != nil {
			continue
		}
		text, err := os.ReadFile("/proc/" + entry.Name() + "/stat")
		if err != nil || strings.Contains(string(text), "stress-ng") {
			continue
		}
		fields := strings.Fields(string(text[strings.LastIndexByte(string(text), ')')+1:]))
		for _, field := range fields[11:15] {
			ticks, _ := strconv.ParseFloat(field, 64)
			processes += ticks / 100
		}
	}
	return cgroup, processes
}

func scratchRace(t *testing.T) bool {
	for round := range 3 {
		for _, version := range []string{"main", "change", "change, no full scan"} {
			t.Run(fmt.Sprintf("%s, round %d", version, round), func(t *testing.T) {
				database := storetest.Open(t)
				scratchNoFullScan = version == "change, no full scan"
				fill := writeSearchResultsCorpus
				if version == "main" {
					fill = writeSearchResultsCorpusBefore
				}
				cgroup, processes := scratchCPU()
				started := time.Now()
				fill(t, database, searchResultsEmbedder())
				took := time.Since(started)
				cgroupAfter, processesAfter := scratchCPU()
				fmt.Fprintf(os.Stderr, "RACE %d | %-21s | took %.2f s | CPU cgroup %.2f s, processes %.2f s\n",
					round, version, took.Seconds(), cgroupAfter-cgroup, processesAfter-processes)
			})
		}
	}
	return true
}
