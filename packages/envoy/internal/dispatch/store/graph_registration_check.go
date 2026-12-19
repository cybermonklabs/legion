package store

import (
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
)

// INFRA-8072 R1 and R2 ask that every graph write be registered: a transaction that writes
// graph_nodes or graph_tuples is a graph transaction (EnableGraphTransaction). The lock-step drivers
// hold that of a writer they stop at a node row or a tuple append (lockstep.RequireStoppedAt); this
// holds it of every writer any test runs. With the check on (RequireGraphTransactionsForTest), each
// transaction the pool or BeginOn begins records where it was begun, and a write batch that
// registers graph nodes or documents in one that no writer enabled is refused before anything is
// sent (ErrGraphWriteUnregistered), naming where the transaction was begun and who wrote. A
// transaction test code begins - in a _test.go file or a test-support package - is a fixture's,
// whose seed rows need no graph transaction, and is left as it is. Production never turns it on:
// a begin then pays one atomic load and records nothing.

// ErrGraphWriteUnregistered refuses, under the check alone, a graph write in a transaction no
// writer enabled.
var ErrGraphWriteUnregistered = errors.New("store: a graph write in a transaction no writer enabled as a graph transaction (INFRA-8072 R1)")

var requireGraphTransactions atomic.Bool

// graphRegistrationBegun is where a transaction is being begun, for the check alone: nil while the
// check is off. skip is the frames between the caller and the begin, as runtime.Callers counts.
func graphRegistrationBegun(skip int) []uintptr {
	if !requireGraphTransactions.Load() {
		return nil
	}
	pcs := make([]uintptr, 32)
	return pcs[:runtime.Callers(skip+1, pcs)]
}

// unregisteredGraphWrite is the check's refusal of a write batch that registers graph nodes in
// tracked, a transaction no writer enabled, and nil where the check is off or test code began it.
func unregisteredGraphWrite(tracked *trackedTx) error {
	if tracked.begunAt == nil {
		return nil
	}
	begun, fixture := framesOutsideTheStore(tracked.begunAt, false)
	if fixture {
		return nil
	}
	pcs := make([]uintptr, 32)
	wrote, _ := framesOutsideTheStore(pcs[:runtime.Callers(2, pcs)], true)
	return fmt.Errorf("%w: the transaction was begun at %s, and written by %s", ErrGraphWriteUnregistered, begun, wrote)
}

// framesOutsideTheStore names the first three frames of pcs outside pgx, the runtime, this package
// and, for a writer, graphstore, which every graph write goes through; fixture is whether the first
// of them is test code.
func framesOutsideTheStore(pcs []uintptr, writer bool) (named string, fixture bool) {
	frames := runtime.CallersFrames(pcs)
	var names []string
	for {
		frame, more := frames.Next()
		dir := filepath.Dir(frame.File)
		inside := frame.File == "" || strings.Contains(frame.File, "/jackc/pgx/") ||
			strings.HasPrefix(frame.Function, "runtime.") || strings.HasSuffix(dir, "/internal/dispatch/store") ||
			writer && strings.HasSuffix(dir, "/internal/dispatch/graphstore")
		if !inside {
			test := testCode(frame.File)
			if len(names) == 0 && test {
				return "", true
			}
			file := frame.File
			if at := strings.Index(file, "/internal/dispatch/"); at >= 0 {
				file = file[at+len("/internal/dispatch/"):]
			} else if at := strings.Index(file, "/cmd/"); at >= 0 {
				file = file[at+1:]
			}
			names = append(names, fmt.Sprintf("%s (%s:%d)", frame.Function[strings.LastIndex(frame.Function, "/")+1:], file, frame.Line))
			if len(names) == 3 || test {
				break
			}
		}
		if !more {
			break
		}
	}
	return strings.Join(names, " <- "), false
}

// testCode is whether file is a test's: a _test.go file, a test-support package of the store, or
// the testing package.
func testCode(file string) bool {
	return strings.HasSuffix(file, "_test.go") || strings.Contains(file, "/storetest/") ||
		strings.Contains(file, "/graphstoretest/") || strings.Contains(file, "/graphseedtest/") ||
		strings.Contains(file, "/commitfaulttest/") || strings.Contains(file, "/searchtest/") ||
		strings.Contains(file, "/src/testing/")
}
