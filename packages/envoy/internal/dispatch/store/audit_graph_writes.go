package store

// A throwaway audit of INFRA-8072 R1/R2 (every graph write is registered), never shipped: with
// DISPATCH_AUDIT_GRAPH_WRITES naming a file, every transaction this pool begins records where it
// was begun, and every write batch that registers graph nodes in a transaction that is not a graph
// transaction appends one line to that file naming the production code that began the
// transaction and the code that wrote, once per distinct pair in a process. A transaction begun by
// test code (a _test.go file, or a test-support package) is a fixture, and is left out.

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

var (
	auditFile = os.Getenv("DISPATCH_AUDIT_GRAPH_WRITES")
	auditSeen sync.Map
	auditMu   sync.Mutex
)

func auditBeginFrames() []uintptr {
	if auditFile == "" {
		return nil
	}
	pcs := make([]uintptr, 40)
	return pcs[:runtime.Callers(3, pcs)]
}

func auditTestCode(file string) bool {
	return strings.HasSuffix(file, "_test.go") ||
		strings.Contains(file, "/storetest/") || strings.Contains(file, "/graphstoretest/") ||
		strings.Contains(file, "/graphseedtest/") || strings.Contains(file, "/commitfaulttest/") ||
		strings.Contains(file, "/searchtest/") || strings.Contains(file, "/testing/")
}

// auditFrames names up to want frames of pcs outside pgx, the runtime, this package and, for a
// writer, graphstore; fixture is whether the first of them is test code.
func auditFrames(pcs []uintptr, writer bool, want int) (named string, fixture bool) {
	frames := runtime.CallersFrames(pcs)
	var out []string
	for {
		frame, more := frames.Next()
		dir := filepath.Dir(frame.File)
		skip := strings.Contains(frame.File, "/jackc/pgx/") || strings.HasPrefix(frame.Function, "runtime.") ||
			strings.HasSuffix(dir, "/internal/dispatch/store") ||
			(writer && strings.HasSuffix(dir, "/internal/dispatch/graphstore"))
		if !skip && frame.File != "" {
			if len(out) == 0 && auditTestCode(frame.File) {
				return "", true
			}
			name := frame.Function[strings.LastIndex(frame.Function, "/")+1:]
			short := frame.File
			if at := strings.Index(short, "/internal/dispatch/"); at >= 0 {
				short = short[at+len("/internal/dispatch/"):]
			}
			out = append(out, fmt.Sprintf("%s (%s:%d)", name, short, frame.Line))
			if len(out) == want || auditTestCode(frame.File) {
				break
			}
		}
		if !more {
			break
		}
	}
	return strings.Join(out, " <- "), false
}

func auditUnregisteredGraphWrite(tracked *trackedTx) {
	if auditFile == "" || tracked.auditBegun == nil {
		return
	}
	begun, fixture := auditFrames(tracked.auditBegun, false, 4)
	if fixture {
		return
	}
	pcs := make([]uintptr, 40)
	wrote, _ := auditFrames(pcs[:runtime.Callers(2, pcs)], true, 2)
	line := "UNREGISTERED begun at " + begun + " ; written by " + wrote
	if _, seen := auditSeen.LoadOrStore(line, true); seen {
		return
	}
	auditMu.Lock()
	defer auditMu.Unlock()
	f, err := os.OpenFile(auditFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintln(f, line)
}
