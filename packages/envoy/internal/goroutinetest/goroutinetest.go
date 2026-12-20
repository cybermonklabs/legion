// Package goroutinetest reads the goroutine dump, for a test that waits on what another goroutine
// is doing at a point the code under test neither logs nor signals.
package goroutinetest

import (
	"fmt"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

// Traces returns the trace of every goroutine in the process, read from one dump of them all. Each
// trace opens with its header line, "goroutine <id> [<state>]:".
func Traces() []string {
	dump := make([]byte, 1<<20)
	for {
		n := runtime.Stack(dump, true)
		if n < len(dump) {
			return strings.Split(string(dump[:n]), "\n\n")
		}
		dump = make([]byte, 2*len(dump))
	}
}

// ID returns the calling goroutine's id, which the runtime gives no other goroutine.
func ID() uint64 {
	buf := make([]byte, 64)
	header := string(buf[:runtime.Stack(buf, false)])
	// The trace opens with "goroutine <id> ".
	return parseID(strings.Fields(header)[1], header)
}

// parseID reads token, the id field of trace's header line, and panics naming trace when it is no
// goroutine id.
func parseID(token, trace string) uint64 {
	id, err := strconv.ParseUint(token, 10, 64)
	if err != nil {
		panic(fmt.Sprintf("read the goroutine id from %q: %v", trace, err))
	}
	return id
}

// Live reports whether the goroutine with the id ID returned has yet to return.
func Live(id uint64) bool {
	_, live := Trace(id)
	return live
}

// Trace returns the trace of the goroutine with the id ID returned, and whether it has yet to
// return; once it has returned, the trace is a line that says so, for a wait's failure to print.
func Trace(id uint64) (string, bool) {
	header := fmt.Sprintf("goroutine %d ", id)
	traces := Traces()
	if index := slices.IndexFunc(traces, func(trace string) bool { return strings.HasPrefix(trace, header) }); index >= 0 {
		return traces[index], true
	}
	return header + "has returned", false
}

// StartedBy returns the trace of every goroutine still running that the function fn started from
// the goroutine with the id creator: the trace's "created by" line names both.
func StartedBy(fn any, creator uint64) []string {
	createdBy := fmt.Sprintf("created by %s in goroutine %d\n", runtime.FuncForPC(reflect.ValueOf(fn).Pointer()).Name(), creator)
	var started []string
	for _, trace := range Traces() {
		if strings.Contains(trace, createdBy) {
			started = append(started, trace)
		}
	}
	return started
}

// Running returns the id of every goroutine whose trace holds frame, a function's call as it opens a
// stack frame (`<import path>.<func>(`), so a test can wait for each goroutine running a given
// function to return (Live).
func Running(frame string) []uint64 {
	var ids []uint64
	for _, trace := range Traces() {
		if !strings.Contains(trace, frame) {
			continue
		}
		fields := strings.Fields(trace)
		if len(fields) < 2 {
			continue
		}
		ids = append(ids, parseID(fields[1], trace))
	}
	return ids
}
