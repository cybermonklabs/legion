//go:build testhooks

package advisorystore

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore/lockrecords"
)

// The lock-order recorder. With DISPATCH_LOCK_ORDER_RECORD
// (RecordEnv) naming a directory, each take that a traced connection is granted writes one JSON
// line to <dir>/<test binary's base name>-<pid>.jsonl: the classes the statement took, with the
// call site that took them, and each class the connection held at that moment, with the call site
// that took it. The registry reads no environment, as no part of the server but its settings table
// does: a test binary hands it the variable's value before its tests (RecordTo).
//
// A class is a row's name. A take of a key that the transaction creates, marked by CreatedOwner or
// CreatedRoom, has the row's name with " (created)" after it, which says where the key came from
// and nothing more: the graph counts the take as its row's (NewGraph), and its timers keep the
// row's name.
//
// The holds are the tracer's: a savepoint's rollback removes the holds taken after it, and a
// connection without the tracer records nothing. The recorder sees one connection's holds, so it
// records no edge between two connections: a wait through a row lock or a pool is not in it.
//
// The takes of a line follow the timers' skip rule (timers.go). On a traced connection, a
// transaction-scope take skips each key whose transaction lock the connection already holds in the
// same mode, or exclusive when the take is shared, where a try counts in the mode in which its
// statement takes the key, shared for a try that takes its key shared and else exclusive: a skipped
// key observes no wait, starts no hold and is not among the line's takes, although the line's held
// classes still list the earlier hold. Each row of the statement with an unheld key observes one
// wait, except where a batched owner try or a try of keys (TryKeys) answers no row, which observes
// none (a try that answers false keeps its wait); it starts one hold for its unheld keys and adds
// one take to the line only when the statement succeeded and, for a try, the key was granted. So a
// statement that failed, a try that answered false, a polled try that answered false and a batched
// take that its context cancelled add no take, and a statement whose every key is held writes no
// line. An exclusive take under a shared hold is a new grant, timed, held and recorded.
const RecordEnv = "DISPATCH_LOCK_ORDER_RECORD"

const createdSuffix = " (created)"

// Taken is one class in a record and the call site that took it: the first frame outside this
// package's non-test files.
type Taken struct {
	Class string `json:"class"`
	Site  string `json:"site"`
}

// Record is one line of a record file: what one statement took, and what its connection held.
// Tried says the statement was a try, which never waits: it orders nothing before what it took.
type Record struct {
	Takes []Taken `json:"takes"`
	Held  []Taken `json:"held"`
	Tried bool    `json:"tried,omitempty"`
}

var recorder struct {
	on   atomic.Bool
	mu   sync.Mutex
	dir  string
	file *os.File
}

// RecordTo turns the recorder on, writing record files into dir; an empty dir leaves it as it is.
// A test binary calls it once, before its tests, with RecordEnv's value.
func RecordTo(dir string) {
	if dir != "" {
		startRecording(dir)
	}
}

func recording() bool {
	return recorder.on.Load()
}

func startRecording(dir string) {
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	if recorder.file != nil {
		_ = recorder.file.Close()
		recorder.file = nil
	}
	recorder.dir = dir
	recorder.on.Store(true)
}

func stopRecording() {
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	recorder.on.Store(false)
	if recorder.file != nil {
		_ = recorder.file.Close()
		recorder.file = nil
	}
}

func recordFile(dir string) string {
	return filepath.Join(dir, fmt.Sprintf("%s-%d.jsonl", filepath.Base(os.Args[0]), os.Getpid()))
}

func write(r Record) {
	line, err := json.Marshal(r)
	if err != nil {
		slog.Error("advisorystore: encode a lock-order record", "error", err)
		return
	}
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	if !recorder.on.Load() {
		return
	}
	if recorder.file == nil {
		if err := os.MkdirAll(recorder.dir, 0o755); err != nil {
			slog.Error("advisorystore: make the lock-order record directory", "dir", recorder.dir, "error", err)
			recorder.on.Store(false)
			return
		}
		f, err := os.OpenFile(recordFile(recorder.dir), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			slog.Error("advisorystore: open the lock-order record", "dir", recorder.dir, "error", err)
			recorder.on.Store(false)
			return
		}
		recorder.file = f
	}
	if _, err := recorder.file.Write(append(line, '\n')); err != nil {
		slog.Error("advisorystore: write a lock-order record", "error", err)
	}
}

type createdKey struct{}

type createdTake struct {
	row *Row
	key string
}

// CreatedOwner returns ctx marking lockKey (an owner's LockKey, such as "issue:ACME-7") as the key
// of an owner that the transaction run under ctx creates. The recorder writes a take of it with
// the created class, which says where the key came from and nothing more: the graph counts the
// take as a take of its row (NewGraph), and the take waits as any take of the row does. It is ctx
// itself when nothing records.
func CreatedOwner(ctx context.Context, lockKey string) context.Context {
	return created(ctx, ownerOf(lockKey), lockKey)
}

// CreatedRoom returns ctx marking the room of the document artifactID as the room of a document
// that the transaction run under ctx creates. The recorder writes a take of it with the created
// class, which, as CreatedOwner's, says where the key came from and nothing more. It is ctx itself
// when nothing records.
func CreatedRoom(ctx context.Context, artifactID string) context.Context {
	return created(ctx, &DocumentRoom, artifactID)
}

func created(ctx context.Context, row *Row, key string) context.Context {
	if !recording() {
		return ctx
	}
	marked := map[createdTake]bool{{row, key}: true}
	if parent, _ := ctx.Value(createdKey{}).(map[createdTake]bool); parent != nil {
		maps.Copy(marked, parent)
	}
	return context.WithValue(ctx, createdKey{}, marked)
}

func classOf(ctx context.Context, row *Row, key string) string {
	if ctx != nil {
		if marked, _ := ctx.Value(createdKey{}).(map[createdTake]bool); marked[createdTake{row, key}] {
			return row.Name + createdSuffix
		}
	}
	return row.Name
}

type (
	takeSite     = string
	recordedTake = Taken
)

func siteOfTake() takeSite {
	if !recording() {
		return ""
	}
	return callSite()
}

type takeRecord struct {
	on   bool
	site takeSite
	line Record
}

func newTakeRecord(a *attempt, state *connection) takeRecord {
	if state == nil || !recording() {
		return takeRecord{}
	}
	return takeRecord{on: true, site: a.site, line: Record{Held: state.heldClasses(), Tried: a.take.statement.Mode == Tried}}
}

func (r *takeRecord) take(ctx context.Context, row *Row, key string) recordedTake {
	if !r.on {
		return recordedTake{}
	}
	took := Taken{classOf(ctx, row, key), r.site}
	r.line.Takes = append(r.line.Takes, took)
	return took
}

func (r *takeRecord) end() {
	if len(r.line.Takes) != 0 {
		write(r.line)
	}
}

func callSite() string {
	pcs := make([]uintptr, 32)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(3, pcs)])
	for {
		frame, more := frames.Next()
		file := filepath.ToSlash(frame.File)
		wrapper := strings.Contains(file, "/store/advisorystore/") && !strings.HasSuffix(file, "_test.go")
		if !wrapper {
			if i := strings.LastIndex(file, "/internal/"); i >= 0 {
				file = file[i+1:]
			} else if i := strings.LastIndex(file, "/cmd/"); i >= 0 {
				file = file[i+1:]
			}
			return fmt.Sprintf("%s:%d %s", file, frame.Line, frame.Function)
		}
		if !more {
			return ""
		}
	}
}

func (s *connection) heldClasses() []Taken {
	held := map[Taken]bool{}
	for _, h := range s.tx {
		held[h.recorded] = true
	}
	for _, h := range s.session {
		held[h.recorded] = true
	}
	return slices.SortedFunc(maps.Keys(held), func(a, b Taken) int {
		return cmp.Or(strings.Compare(a.Class, b.Class), strings.Compare(a.Site, b.Site))
	})
}

func recordInto(t testing.TB) string {
	t.Helper()
	dir := t.TempDir()
	recorder.mu.Lock()
	wasOn, wasDir := recorder.on.Load(), recorder.dir
	recorder.mu.Unlock()
	startRecording(dir)
	t.Cleanup(func() {
		stopRecording()
		if wasOn {
			startRecording(wasDir)
		}
	})
	return dir
}

func recordTakes(t testing.TB) func() []Taken {
	t.Helper()
	dir := recordInto(t)
	return func() []Taken {
		t.Helper()
		records, _, err := lockrecords.Read[Record](dir)
		if err != nil {
			t.Fatalf("read the lock-order records: %v", err)
		}
		var takes []Taken
		for _, record := range records {
			takes = append(takes, record.Takes...)
		}
		return takes
	}
}

// RecordTakesForTest turns the process's lock-order recorder on for t alone, into a directory of
// its own, and answers a function that reads every take recorded since. The recorder writes the
// takes of the whole test binary, so a test that reads it runs alone. At t's end the recorder writes
// where it wrote before, or stops.
var RecordTakesForTest = recordTakes
