package docs

import (
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
)

var (
	zzMu     sync.Mutex
	zzCounts = map[string]int{}
)

func zzSite() {
	pc := make([]uintptr, 7)
	frames := runtime.CallersFrames(pc[:runtime.Callers(2, pc)])
	var names []string
	for {
		frame, more := frames.Next()
		names = append(names, fmt.Sprintf("%s:%d", frame.Function[strings.LastIndex(frame.Function, ".")+1:], frame.Line))
		if !more {
			break
		}
	}
	zzMu.Lock()
	zzCounts[strings.Join(names, " < ")]++
	zzMu.Unlock()
}

func zzReport(edits int) []string {
	zzMu.Lock()
	defer zzMu.Unlock()
	var lines []string
	for site, count := range zzCounts {
		lines = append(lines, fmt.Sprintf("%6.2f %s", float64(count)/float64(edits), site))
	}
	clear(zzCounts)
	slices.Sort(lines)
	slices.Reverse(lines)
	return lines
}
