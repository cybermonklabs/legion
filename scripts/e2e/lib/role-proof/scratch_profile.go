//go:build ignore

package main

import (
	"fmt"
	"os"
	"runtime/pprof"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

var scratchMu sync.Mutex

func scratchStart() func() {
	path := os.Getenv("ROLE_PROOF_CPUPROFILE")
	if path == "" {
		return func() {}
	}
	f, err := os.Create(path)
	if err != nil {
		return func() {}
	}
	if err := pprof.StartCPUProfile(f); err != nil {
		f.Close()
		return func() {}
	}
	return func() { pprof.StopCPUProfile(); f.Close() }
}

func scratchWanted(importPath string) bool {
	only := os.Getenv("ROLE_PROOF_ONLY")
	if only == "" {
		return true
	}
	return slices.Contains(strings.Split(only, ","), importPath)
}

func scratchMaxRefine() int {
	n, err := strconv.Atoi(os.Getenv("ROLE_PROOF_MAX_REFINE"))
	if err != nil {
		return 0
	}
	return n
}

func scratchLog(format string, args ...any) {
	path := os.Getenv("ROLE_PROOF_SCRATCH_LOG")
	if path == "" {
		return
	}
	scratchMu.Lock()
	defer scratchMu.Unlock()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, format+"\n", args...)
}

// testFixpointTimed is testFixpoint with its solve and its read timed apart.
func (b *binary) testFixpointTimed(test *funcNode) (reached, time.Duration, time.Duration, int, int) {
	started := time.Now()
	s := newState(b.p, b.seed())
	s.candidates = true
	s.activate(test)
	s.settle()
	solved := time.Since(started)
	started = time.Now()
	read := newReader(s)
	read.bin = b
	bodies := s.reachable()
	found := read.reachOf(test, bodies)
	return found, solved, time.Since(started), len(b.seed().reachable()), len(s.order)
}

func scratchGroups(groups []evidenceGroup) string {
	var out []string
	for _, g := range groups {
		out = append(out, g.row+":"+strings.Join(g.items, "|"))
	}
	slices.Sort(out)
	return strings.Join(out, " ; ")
}

func scratchLists(e testEntry) string {
	return fmt.Sprint(e.RealNATS, e.Socket, e.SynctestSocket, e.Synctest, e.ClocktestFake, e.SynctestUnresolved, e.LogicUnresolved)
}
