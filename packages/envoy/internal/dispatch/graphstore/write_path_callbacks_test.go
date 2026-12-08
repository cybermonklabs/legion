package graphstore

import (
	"go/ast"
	"strings"
	"testing"
)

func TestWritePathMapDiscardedCallbackDoesNotCreateDrain(t *testing.T) {
	const path = "packages/envoy/internal/dispatch/example/discard.go"
	graph := plantedWritePathGraph(t, map[string]string{
		path: `package example

import "github.com/sjawhar/envoy/internal/dispatch/graphstore"

func discard(func()) {}

func ignored(q DB) {
	for _, row := range q.Query(ctx, "select id from discarded_work where owed_at is not null") {
		discard(func() { graphstore.Write(ctx, tx, row) })
	}
}
`,
		"packages/envoy/internal/dispatch/example/db.go": plantedDatabase("example"),
	})
	ignored := plantedFunction(t, graph, path, "ignored")
	if ignored.graph {
		t.Errorf("ignored became graph-reaching although discard never calls its callback (typed mark %v)", graph.typed.graph[ignored.syntax])
	}
	ast.Inspect(ignored.body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		name, ok := call.Fun.(*ast.Ident)
		if ok && name.Name == "discard" && graph.typed.graphAt[call] {
			t.Error("the discard call site became graph-reaching although its callee never invokes the callback")
		}
		return true
	})
	writes, queues, failures := discoverMapWrites(writePathFixtureRoot(t), graph)
	if len(failures) != 0 {
		t.Errorf("source discovery failed: %v", failures)
	}
	if queues["discarded_work"] != nil {
		t.Errorf("a discarded callback invented a graph-writing drain for discarded_work: %v", queues)
	}
	// Source coverage still requires the writer call in the uninvoked closure;
	// it does not prove that the surrounding function invokes that closure.
	requireUnmappedWrite(t, writes, "example/discard.go", "ignored", "graphstore.Write#1")
}

func TestWritePathMapDependencyRegistrationsStaySeparate(t *testing.T) {
	const path = "packages/envoy/internal/dispatch/example/registrations.go"
	graph := plantedWritePathGraphWithBodies(t, map[string]string{
		path: `package example

import (
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

func write() { graphstore.Write(ctx, tx, nil, nil) }
func quiet() {}

func writingRegistration(q DB) {
	for range q.Query(ctx, "select id from dependency_writer_work where owed_at is not null") {
		sync.OnceFunc(write)()
	}
}

func quietRegistration(q DB) {
	for range q.Query(ctx, "select id from dependency_quiet_work where owed_at is not null") {
		sync.OnceFunc(quiet)()
	}
}

// Returning a value is not invoking it, even if a dependency invokes the same
// function value elsewhere.
func merelyStore() func() { return write }
`,
		"packages/envoy/internal/dispatch/example/db.go": plantedDatabase("example"),
	}, true)
	writing := plantedFunction(t, graph, path, "writingRegistration")
	if !writing.graph {
		t.Error("the actual dependency writer registration lost its graph-reaching callback")
	}
	quiet := plantedFunction(t, graph, path, "quietRegistration")
	if quiet.graph {
		t.Errorf("the quiet registration borrowed the dependency's writer callback (typed mark %v)", graph.typed.graph[quiet.syntax])
	}
	stored := plantedFunction(t, graph, path, "merelyStore")
	if graph.typed.graph[stored.syntax] || stored.graph {
		t.Errorf("merely returning a callback invoked by a dependency elsewhere became graph-reaching (typed mark %v)", graph.typed.graph[stored.syntax])
	}
	ast.Inspect(quiet.body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if ok && selector.Sel.Name == "OnceFunc" && graph.typed.graphAt[call] {
			t.Error("the quiet OnceFunc call site borrowed the writing registration's callback")
		}
		return true
	})
	writes, queues, failures := discoverMapWrites(writePathFixtureRoot(t), graph)
	if len(failures) != 0 {
		t.Errorf("source discovery failed: %v", failures)
	}
	if !queues["dependency_writer_work"]["owed_at"] {
		t.Errorf("the real dependency callback lost its graph-writing queue: %v", queues)
	}
	if queues["dependency_quiet_work"] != nil {
		t.Errorf("the quiet registration invented a graph-writing queue: %v", queues)
	}
	requireUnmappedWrite(t, writes, "example/registrations.go", "write", "graphstore.Write#1")
}

func requireRepositoryInvocationFailure(t *testing.T, failures []error, file, function string) {
	t.Helper()
	for _, failure := range failures {
		shown := failure.Error()
		if strings.HasPrefix(shown, file+":") && strings.Contains(shown, function) &&
			strings.Contains(shown, "unresolved graph-relevant") && strings.Contains(shown, "(inner ") {
			return
		}
	}
	t.Fatalf("dependency failure did not name repository invocation %s %s and its inner site: %v", file, function, failures)
}

func TestWritePathMapMapCallbackCannotDisappear(t *testing.T) {
	const path = "packages/envoy/internal/dispatch/example/map_callback.go"
	graph := plantedWritePathGraphWithBodies(t, map[string]string{
		path: `package example

import (
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

func write() { graphstore.Write() }

func mapCallback() {
	m := map[string]func(){"k": write}
	sync.OnceFunc(m["k"])()
}
`,
	}, true)
	writes, _, failures := discoverMapWrites(writePathFixtureRoot(t), graph)
	if !plantedFunction(t, graph, path, "mapCallback").graph {
		// An unsupported callback producer must be refused at its registration,
		// not silently treated as a complete empty set of callees.
		requireRepositoryInvocationFailure(t, failures, path, "mapCallback")
	}
	requireUnmappedWrite(t, writes, "example/map_callback.go", "write", "graphstore.Write#1")
}

func TestWritePathMapClosureStoreRetainsWriterCallback(t *testing.T) {
	const path = "packages/envoy/internal/dispatch/example/closure_store.go"
	graph := plantedWritePathGraphWithBodies(t, map[string]string{
		path: `package example

import (
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

func write() { graphstore.Write() }
func quiet() {}

func mutating() {
	cb := quiet
	set := func() { cb = write }
	set()
	sync.OnceFunc(cb)()
}
`,
	}, true)
	if !plantedFunction(t, graph, path, "mutating").graph {
		t.Error("the closure store's writer callback was lost")
	}
	writes, _, failures := discoverMapWrites(writePathFixtureRoot(t), graph)
	if len(failures) != 0 {
		t.Errorf("known closure stores, including OnceFunc's clearing store, were incomplete: %v", failures)
	}
	requireUnmappedWrite(t, writes, "example/closure_store.go", "write", "graphstore.Write#1")
}

func TestWritePathMapRepositoryAdaptersKeepDependencyClosuresSeparate(t *testing.T) {
	const path = "packages/envoy/internal/dispatch/example/bound_registration.go"
	graph := plantedWritePathGraphWithBodies(t, map[string]string{
		path: `package example

import (
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

func write() { graphstore.Write() }
func quiet() {}
func invoke(cb func()) { cb() }
func wire() { invoke(sync.OnceFunc(write)) }
func quietWire() { invoke(sync.OnceFunc(quiet)) }
`,
	}, true)
	if !plantedFunction(t, graph, path, "wire").graph {
		t.Error("the repository adapter lost its bound dependency writer closure")
	}
	if plantedFunction(t, graph, path, "quietWire").graph {
		t.Error("the repository adapter borrowed another registration's writer closure")
	}
	writes, _, failures := discoverMapWrites(writePathFixtureRoot(t), graph)
	if len(failures) != 0 {
		t.Errorf("bound dependency closures were not resolved: %v", failures)
	}
	requireUnmappedWrite(t, writes, "example/bound_registration.go", "write", "graphstore.Write#1")
}

func TestWritePathMapCapturedRuntimeCallbacksKeepBindings(t *testing.T) {
	const path = "packages/envoy/internal/dispatch/example/captured_runtime.go"
	graph := plantedWritePathGraphWithBodies(t, map[string]string{
		path: `package example

import (
	"context"
	"runtime"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

func write() { graphstore.Write() }

func capturedCancel() {
	_, cancel := context.WithCancel(context.Background())
	outer := func() {
		inner := func() { time.AfterFunc(time.Hour, cancel) }
		inner()
	}
	outer()
}

func capturedWriter() {
	cb := write
	outer := func() {
		inner := func() { time.AfterFunc(time.Hour, cb) }
		inner()
	}
	outer()
}

func cleanupQuiet() {
	object := new(int)
	runtime.AddCleanup(object, func(int) {}, 0)
	runtime.KeepAlive(object)
}

func cleanupWriter() {
	object := new(int)
	runtime.AddCleanup(object, func(int) { write() }, 0)
	runtime.KeepAlive(object)
}
`,
	}, true)
	for _, name := range []string{"capturedCancel", "cleanupQuiet"} {
		if plantedFunction(t, graph, path, name).graph {
			t.Errorf("non-writing runtime callback %s became graph-reaching", name)
		}
	}
	for _, name := range []string{"capturedWriter", "cleanupWriter"} {
		if !plantedFunction(t, graph, path, name).graph {
			t.Errorf("the runtime registration lost %s's writing callback", name)
		}
	}
	writes, _, failures := discoverMapWrites(writePathFixtureRoot(t), graph)
	if len(failures) != 0 {
		t.Errorf("captured runtime callbacks produced unresolved failures: %v", failures)
	}
	requireUnmappedWrite(t, writes, "example/captured_runtime.go", "write", "graphstore.Write#1")
}

func TestWritePathMapDefaultingTimerForwarderKeepsBindings(t *testing.T) {
	const path = "packages/envoy/internal/dispatch/example/defaulting_timer.go"
	graph := plantedWritePathGraphWithBodies(t, map[string]string{
		path: `package example

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

func write() { graphstore.Write() }
func noop() {}

func after(f func()) {
	if f == nil {
		f = noop
	}
	time.AfterFunc(time.Hour, f)
}

func quiet() { after(nil) }
func writing() { after(write) }
`,
	}, true)
	if plantedFunction(t, graph, path, "quiet").graph {
		t.Error("a defaulting timer forwarder made the quiet caller graph-reaching")
	}
	if !plantedFunction(t, graph, path, "writing").graph {
		t.Error("a defaulting timer forwarder lost the caller's writing callback")
	}
	writes, _, failures := discoverMapWrites(writePathFixtureRoot(t), graph)
	if len(failures) != 0 {
		t.Errorf("a defaulting timer forwarder produced unresolved failures: %v", failures)
	}
	requireUnmappedWrite(t, writes, "example/defaulting_timer.go", "write", "graphstore.Write#1")
}

func TestWritePathMapReturnedRuntimeCallbacksCannotDisappear(t *testing.T) {
	const path = "packages/envoy/internal/dispatch/example/returned_timer.go"
	graph := plantedWritePathGraphWithBodies(t, map[string]string{
		path: `package example

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

func write() { graphstore.Write(ctx, tx, nil, nil) }
func quiet() {}

func pick() func() {
	m := map[string]func(){"k": write}
	return m["k"]
}

func pickFrom(cb func()) func() {
	m := map[string]func(){"k": cb}
	return m["k"]
}

func pair() (func(), func()) { return pickFrom(write), pickFrom(quiet) }
func quietFactory(unused func()) func() { return pickFrom(quiet) }

func scheduled(q DB) {
	for range q.Query(ctx, "select id from returned_writer_work where owed_at is not null") {
		time.AfterFunc(time.Hour, pick())
	}
}

func boundScheduled(q DB) {
	for range q.Query(ctx, "select id from bound_returned_writer_work where owed_at is not null") {
		time.AfterFunc(time.Hour, pickFrom(write))
	}
}

func tupleScheduled(q DB) {
	cb, _ := pair()
	for range q.Query(ctx, "select id from tuple_returned_writer_work where owed_at is not null") {
		time.AfterFunc(time.Hour, cb)
	}
}

func quietScheduled(q DB) {
	for range q.Query(ctx, "select id from returned_quiet_work where owed_at is not null") {
		time.AfterFunc(time.Hour, pickFrom(quiet))
	}
}

func quietTupleScheduled(q DB) {
	_, cb := pair()
	for range q.Query(ctx, "select id from tuple_returned_quiet_work where owed_at is not null") {
		time.AfterFunc(time.Hour, cb)
	}
}

func quietDiscardedArgument(q DB) {
	for range q.Query(ctx, "select id from discarded_argument_quiet_work where owed_at is not null") {
		time.AfterFunc(time.Hour, quietFactory(write))
	}
}
`,
		"packages/envoy/internal/dispatch/example/database.go": plantedDatabase("example"),
	}, true)
	writes, queues, failures := discoverMapWrites(writePathFixtureRoot(t), graph)
	for _, writing := range []struct{ function, table string }{
		{"scheduled", "returned_writer_work"},
		{"boundScheduled", "bound_returned_writer_work"},
		{"tupleScheduled", "tuple_returned_writer_work"},
	} {
		if !plantedFunction(t, graph, path, writing.function).graph || !queues[writing.table]["owed_at"] {
			// An unsupported producer can be refused, but neither the factory
			// return nor its selected queue may disappear without a root finding.
			requireRepositoryInvocationFailure(t, failures, path, writing.function)
		}
	}
	for _, quiet := range []struct{ function, table string }{
		{"quietScheduled", "returned_quiet_work"},
		{"quietTupleScheduled", "tuple_returned_quiet_work"},
		{"quietDiscardedArgument", "discarded_argument_quiet_work"},
	} {
		if plantedFunction(t, graph, path, quiet.function).graph || queues[quiet.table] != nil {
			t.Errorf("%s borrowed another call or return component's writer: %v", quiet.function, queues)
		}
		for _, failure := range failures {
			root, _, _ := strings.Cut(failure.Error(), " (inner ")
			if strings.HasPrefix(root, path+":") && strings.Contains(root, "."+quiet.function) {
				t.Errorf("non-writing return in %s was classified as graph-relevant: %v", quiet.function, failure)
			}
		}
	}
	requireUnmappedWrite(t, writes, "example/returned_timer.go", "write", "graphstore.Write#1")
}

func TestWritePathMapCalledParametersKeepRegistrationsSeparate(t *testing.T) {
	const path = "packages/envoy/internal/dispatch/example/called_parameters.go"
	graph := plantedWritePathGraphWithBodies(t, map[string]string{
		path: `package example

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

func write() { graphstore.Write() }
func quiet() {}
func reg(f func()) { f() }
func later(f func()) { time.AfterFunc(time.Hour, func() { f() }) }
func writing() { reg(write); later(write) }
func nonwriting() { reg(quiet); later(quiet) }
func discarded(f func()) { _ = func() { f() } }
func storedOnly() { discarded(write) }
`,
	}, true)
	if !plantedFunction(t, graph, path, "writing").graph {
		t.Error("real direct and nested parameter invocations lost their writer")
	}
	for _, function := range []string{"nonwriting", "storedOnly", "discarded"} {
		if plantedFunction(t, graph, path, function).graph {
			t.Errorf("%s borrowed a callback it does not invoke", function)
		}
	}
	writes, _, failures := discoverMapWrites(writePathFixtureRoot(t), graph)
	if len(failures) != 0 {
		t.Errorf("called-parameter registrations were incomplete: %v", failures)
	}
	requireUnmappedWrite(t, writes, "example/called_parameters.go", "write", "graphstore.Write#1")
}

func TestWritePathMapStoredTimerCallbacksKeepReceiverBindings(t *testing.T) {
	const path = "packages/envoy/internal/dispatch/example/stored_timer.go"
	graph := plantedWritePathGraphWithBodies(t, map[string]string{
		path: `package example

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

type timer struct { cb func() }
func newTimer(cb func()) *timer { return &timer{cb: cb} }
func (t *timer) arm() { time.AfterFunc(time.Hour, t.cb) }
func write() { graphstore.Write(ctx, tx, nil, nil) }
func quiet() {}
func writing(q DB) {
	t := newTimer(write)
	for range q.Query(ctx, "select id from stored_timer_work where owed_at is not null") { t.arm() }
}
func nonwriting(q DB) {
	t := newTimer(quiet)
	for range q.Query(ctx, "select id from stored_timer_quiet where owed_at is not null") { t.arm() }
}
`,
		"packages/envoy/internal/dispatch/example/database.go": plantedDatabase("example"),
	}, true)
	writes, queues, failures := discoverMapWrites(writePathFixtureRoot(t), graph)
	if !plantedFunction(t, graph, path, "writing").graph || !queues["stored_timer_work"]["owed_at"] {
		requireRepositoryInvocationFailure(t, failures, path, "writing")
	}
	if plantedFunction(t, graph, path, "nonwriting").graph || queues["stored_timer_quiet"] != nil {
		t.Errorf("a stored timer borrowed another instance's callback: %v", queues)
	}
	for _, failure := range failures {
		root, _, _ := strings.Cut(failure.Error(), " (inner ")
		if strings.HasPrefix(root, path+":") && strings.Contains(root, ".nonwriting") {
			t.Errorf("a known quiet timer was unresolved: %v", failure)
		}
	}
	requireUnmappedWrite(t, writes, "example/stored_timer.go", "write", "graphstore.Write#1")
}

func TestWritePathMapDependencyTimerHandoffsRemainVisible(t *testing.T) {
	const path = "packages/envoy/internal/dispatch/example/dependency_timer.go"
	graph := plantedWritePathGraphWithBodies(t, map[string]string{
		"packages/envoy/go.mod": `module github.com/sjawhar/envoy

go 1.27.3

require (
	example.com/callbackdep v0.0.0
	github.com/jackc/pgx/v5 v5.13.0
)

replace example.com/callbackdep => ../../dependency
`,
		"dependency/go.mod": "module example.com/callbackdep\n\ngo 1.27.3\n",
		"dependency/timer.go": `package callbackdep

import "time"

type D struct { fn func() }
func NewD(fn func()) *D { return &D{fn: fn} }
func (d *D) Trigger() { time.AfterFunc(time.Hour, d.fn) }
`,
		path: `package example

import (
	"example.com/callbackdep"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

func write() { graphstore.Write(ctx, tx, nil, nil) }
func quiet() {}
func writing(q DB) {
	d := callbackdep.NewD(write)
	for range q.Query(ctx, "select id from dependency_timer_work where owed_at is not null") { d.Trigger() }
}
func nonwriting(q DB) {
	d := callbackdep.NewD(quiet)
	for range q.Query(ctx, "select id from dependency_timer_quiet where owed_at is not null") { d.Trigger() }
}
`,
		"packages/envoy/internal/dispatch/example/database.go": plantedDatabase("example"),
	}, true)
	writes, queues, failures := discoverMapWrites(writePathFixtureRoot(t), graph)
	if !plantedFunction(t, graph, path, "writing").graph || !queues["dependency_timer_work"]["owed_at"] {
		requireRepositoryInvocationFailure(t, failures, path, "writing")
	}
	if plantedFunction(t, graph, path, "nonwriting").graph || queues["dependency_timer_quiet"] != nil {
		t.Errorf("a dependency timer borrowed another instance's callback: %v", queues)
	}
	for _, failure := range failures {
		root, _, _ := strings.Cut(failure.Error(), " (inner ")
		if strings.HasPrefix(root, path+":") && strings.Contains(root, ".nonwriting") {
			t.Errorf("a quiet dependency timer was unresolved: %v", failure)
		}
	}
	requireUnmappedWrite(t, writes, "example/dependency_timer.go", "write", "graphstore.Write#1")
}

func TestWritePathMapDefaultPhiChecksEveryCallbackLeaf(t *testing.T) {
	const path = "packages/envoy/internal/dispatch/example/map_default.go"
	graph := plantedWritePathGraphWithBodies(t, map[string]string{
		path: `package example

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

func write() { graphstore.Write() }
func quiet() {}
func install(m map[string]func()) { m["k"] = write }
func defaults(f func()) {
	m := map[string]func(){"k": quiet}
	install(m)
	if f == nil { f = m["k"] }
	time.AfterFunc(time.Hour, f)
}
func writing() { defaults(write) }
`,
	}, true)
	writes, _, failures := discoverMapWrites(writePathFixtureRoot(t), graph)
	// The f leaf can be forwarded, but the default map's external mutation
	// cannot disappear merely because that same Phi also contains f.
	requireRepositoryInvocationFailure(t, failures, path, "writing")
	requireUnmappedWrite(t, writes, "example/map_default.go", "write", "graphstore.Write#1")
}

func TestWritePathMapGlobalCallbackMapsRemainVisible(t *testing.T) {
	const path = "packages/envoy/internal/dispatch/example/global_callbacks.go"
	graph := plantedWritePathGraphWithBodies(t, map[string]string{
		path: `package example

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

func write() { graphstore.Write(ctx, tx, nil, nil) }
func quiet() {}
var writingCallbacks = map[string]func(){"k": write}
var quietCallbacks = map[string]func(){"k": quiet}
func writing(q DB) {
	for range q.Query(ctx, "select id from global_callback_work where owed_at is not null") {
		time.AfterFunc(time.Hour, writingCallbacks["k"])
	}
}
func nonwriting(q DB) {
	for range q.Query(ctx, "select id from global_callback_quiet where owed_at is not null") {
		time.AfterFunc(time.Hour, quietCallbacks["k"])
	}
}
`,
		"packages/envoy/internal/dispatch/example/database.go": plantedDatabase("example"),
	}, true)
	writes, queues, failures := discoverMapWrites(writePathFixtureRoot(t), graph)
	if !plantedFunction(t, graph, path, "writing").graph || !queues["global_callback_work"]["owed_at"] {
		requireRepositoryInvocationFailure(t, failures, path, "writing")
	}
	if plantedFunction(t, graph, path, "nonwriting").graph || queues["global_callback_quiet"] != nil {
		t.Errorf("global map registrations were conflated: %v", queues)
	}
	for _, failure := range failures {
		root, _, _ := strings.Cut(failure.Error(), " (inner ")
		if strings.HasPrefix(root, path+":") && strings.Contains(root, ".nonwriting") {
			t.Errorf("the quiet global map was unresolved: %v", failure)
		}
	}
	requireUnmappedWrite(t, writes, "example/global_callbacks.go", "write", "graphstore.Write#1")
}

func TestWritePathMapSQLAndCallbackBindingsStayTogether(t *testing.T) {
	for _, child := range []bool{false, true} {
		name, pkg, path := "compiled", "example", "packages/envoy/internal/dispatch/example/shared_loop.go"
		if child {
			name, pkg, path = "child", "probe", "packages/envoy/infra/probe/shared_loop.go"
		}
		t.Run(name, func(t *testing.T) {
			sources := map[string]string{
				"packages/envoy/internal/dispatch/store/database.go": "package store\n\ntype Database struct{}\n",
				path: "package " + pkg + `

import (
	"fmt"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var database store.Database
func write() { graphstore.Write(ctx, tx, nil, nil) }
func quiet() {}
func loop(q DB, table string, cb func()) {
	for range q.Query(ctx, fmt.Sprintf("select id from %s where owed_at is not null", table)) { cb() }
}
func writing(q DB) { loop(q, "writer_work", write) }
func nonwriting(q DB) { loop(q, "quiet_work", quiet) }
func seedWriter(q DB) { q.Exec(ctx, "insert into writer_work (owed_at) values (now())") }
func seedQuiet(q DB) { q.Exec(ctx, "insert into quiet_work (owed_at) values (now())") }
`,
			}
			directory := strings.TrimSuffix(path, "shared_loop.go")
			sources[directory+"database.go"] = plantedDatabase(pkg)
			if child {
				sources["packages/envoy/infra/go.mod"] = "module github.com/sjawhar/envoy/infra\n\ngo 1.27.3\n\nrequire github.com/sjawhar/envoy v0.0.0\n\nreplace github.com/sjawhar/envoy => ..\n"
			}
			graph := plantedWritePathGraph(t, sources)
			if (plantedFunction(t, graph, path, "loop").file.info == nil) != child {
				t.Fatal("fixture used the wrong typed/source fallback layer")
			}
			writes, queues, failures := discoverMapWrites(writePathFixtureRoot(t), graph)
			if len(failures) != 0 {
				t.Fatal(failures)
			}
			if !queues["writer_work"]["owed_at"] {
				t.Errorf("the writing registration lost its SQL binding: %v", queues)
			}
			if queues["quiet_work"] != nil || plantedFunction(t, graph, path, "nonwriting").graph {
				t.Errorf("the quiet registration borrowed another call's writer or SQL table: %v", queues)
			}
			file := mapSourcePath(path)
			requireUnmappedWrite(t, writes, file, "write", "graphstore.Write#1")
			requireUnmappedWrite(t, writes, file, "seedWriter", "insert into writer_work#1")
			for _, write := range writes {
				if write.file == file && write.function == "seedQuiet" {
					t.Errorf("a non-queue producer acquired a write-path row: %v", write)
				}
			}
		})
	}
}

func TestWritePathMapInterfaceHandoffsKeepReceiverAndArguments(t *testing.T) {
	const path = "packages/envoy/internal/dispatch/example/interface_timer.go"
	graph := plantedWritePathGraphWithBodies(t, map[string]string{
		path: `package example

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

type clock interface { AfterFunc(time.Duration, func()) }
type realClock struct{}
type quietClock struct{}
func (realClock) AfterFunc(d time.Duration, f func()) { time.AfterFunc(d, f) }
func (quietClock) AfterFunc(time.Duration, func()) {}
func write() { graphstore.Write(ctx, tx, nil, nil) }
func quiet() {}
func loop(q DB, c clock, table string, f func()) {
	for range q.Query(ctx, "select id from " + table + " where owed_at is not null") {
		c.AfterFunc(time.Hour, f)
	}
}
func writing(q DB) { loop(q, realClock{}, "interface_timer_work", write) }
func quietCallback(q DB) { loop(q, realClock{}, "interface_timer_quiet_callback", quiet) }
func quietReceiver(q DB) { loop(q, quietClock{}, "interface_timer_quiet_receiver", write) }
`,
		"packages/envoy/internal/dispatch/example/database.go": plantedDatabase("example"),
	}, true)
	writes, queues, failures := discoverMapWrites(writePathFixtureRoot(t), graph)
	if len(failures) != 0 {
		t.Fatal(failures)
	}
	if !plantedFunction(t, graph, path, "writing").graph || !queues["interface_timer_work"]["owed_at"] {
		t.Errorf("the interface handoff lost its receiver/argument binding: %v", queues)
	}
	for _, quiet := range []struct{ function, table string }{
		{"quietCallback", "interface_timer_quiet_callback"},
		{"quietReceiver", "interface_timer_quiet_receiver"},
	} {
		if plantedFunction(t, graph, path, quiet.function).graph || queues[quiet.table] != nil {
			t.Errorf("%s borrowed another interface registration: %v", quiet.function, queues)
		}
	}
	requireUnmappedWrite(t, writes, "example/interface_timer.go", "write", "graphstore.Write#1")
}

func TestWritePathMapCalledCallbackArgumentsKeepBindings(t *testing.T) {
	const path = "packages/envoy/internal/dispatch/example/callback_arguments.go"
	graph := plantedWritePathGraphWithBodies(t, map[string]string{
		path: `package example

import (
	"runtime"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

func write() { graphstore.Write(ctx, tx, nil, nil) }
func quiet() {}
func invoke(cb func()) { cb() }
func register(caller func(func()), cb func()) { caller(cb) }
func cleanup(caller func(func()), cb func()) {
	object := new(int)
	runtime.AddCleanup(object, caller, cb)
	runtime.KeepAlive(object)
}
func loop(q DB, table string, cb func()) {
	for range q.Query(ctx, "select id from " + table + " where owed_at is not null") {
		register(invoke, cb)
		cleanup(invoke, cb)
	}
}
func writing(q DB) { loop(q, "argument_callback_work", write) }
func nonwriting(q DB) { loop(q, "argument_callback_quiet", quiet) }
func knownNil() { time.AfterFunc(time.Hour, nil) }
`,
		"packages/envoy/internal/dispatch/example/database.go": plantedDatabase("example"),
	}, true)
	writes, queues, failures := discoverMapWrites(writePathFixtureRoot(t), graph)
	if len(failures) != 0 {
		t.Fatal(failures)
	}
	if !plantedFunction(t, graph, path, "writing").graph || !queues["argument_callback_work"]["owed_at"] {
		t.Errorf("the callback invocation lost its argument: %v", queues)
	}
	if plantedFunction(t, graph, path, "nonwriting").graph || queues["argument_callback_quiet"] != nil {
		t.Errorf("the quiet callback borrowed another call's argument: %v", queues)
	}
	if plantedFunction(t, graph, path, "knownNil").graph {
		t.Error("a nil callback became graph-writing")
	}
	requireUnmappedWrite(t, writes, "example/callback_arguments.go", "write", "graphstore.Write#1")
}
