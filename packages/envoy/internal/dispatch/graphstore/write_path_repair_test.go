package graphstore

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/callgraph"
	"golang.org/x/tools/go/ssa"
)

// These fixtures use the same replaced-module boundary as the dependency timer
// fixture: dependency bodies participate in SSA, but have no repository AST call.
func repairDependencySources(t *testing.T, module string, sources map[string]string) map[string]string {
	t.Helper()
	goMod, err := os.ReadFile(filepath.Join(moduleRoot, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	sources["packages/envoy/go.mod"] = string(goMod) + "\nrequire " + module + " v0.0.0\n\nreplace " + module + " => ../../dependency\n"
	sources["dependency/go.mod"] = "module " + module + "\n\ngo 1.27.3\n"
	return sources
}

func requireRepairQueues(t *testing.T, graph *mapSourceGraph, path, writerTable, quietTable string) {
	t.Helper()
	writes, queues, failures := discoverMapWrites(writePathFixtureRoot(t), graph)
	if len(failures) != 0 {
		t.Fatalf("known repair fixture was unresolved: %v", failures)
	}
	writing := plantedFunction(t, graph, path, "writing")
	if !writing.graph || !graph.typed.graph[writing.syntax] || !queues[writerTable]["owed_at"] {
		t.Errorf("known writer or its owed_at queue disappeared: %v", queues)
	}
	quiet := plantedFunction(t, graph, path, "nonwriting")
	if quiet.graph || graph.typed.graph[quiet.syntax] || queues[quietTable] != nil {
		t.Errorf("quiet state borrowed a writer: %v", queues)
	}
	requireUnmappedWrite(t, writes, mapSourcePath(path), "write", "graphstore.Write#1")
}

// Prediction: exact writer/nonwriter and queue/owed_at separation. Each imported
// initializer owns its registry; copying the alias never creates another heap.
func TestWritePathMapDependencyInitializerAliasesKeepRegistriesSeparate(t *testing.T) {
	const path = "packages/envoy/internal/dispatch/example/initializer_alias.go"
	sources := repairDependencySources(t, "example.com/initdep", map[string]string{
		"dependency/base/base.go": `package base

type Registry struct { CB func() }
var Writers = &Registry{}
var Quiet = &Registry{}
var RunWriter = func() { Writers.CB() }
var RunQuiet = func() { Quiet.CB() }
`,
		"dependency/mid/mid.go": `package mid
import "example.com/initdep/base"
var Default = base.Writers
`,
		"dependency/top/top.go": `package top
import "example.com/initdep/mid"
var Default = mid.Default
`,
		path: `package example
import (
 "example.com/initdep/base"
 "example.com/initdep/top"
 "github.com/sjawhar/envoy/internal/dispatch/graphstore"
)
func write() { graphstore.Write(ctx, tx, nil, nil) }
func quiet() {}
func init() { top.Default.CB = write; base.Quiet.CB = quiet }
func writing(q DB) {
 for range q.Query(ctx, "select id from initializer_writer_work where owed_at is not null") { base.RunWriter() }
}
func nonwriting(q DB) {
 for range q.Query(ctx, "select id from initializer_quiet_work where owed_at is not null") { base.RunQuiet() }
}
`,
		"packages/envoy/internal/dispatch/example/db.go": plantedDatabase("example"),
	})
	graph := plantedWritePathGraphWithBodies(t, sources, true)
	requireRepairQueues(t, graph, path, "initializer_writer_work", "initializer_quiet_work")
}

// Prediction: direct invocation and runtime handoff both execute the known
// repository writer; the recovered callback fails with initialization attribution.
// a imports hub, not late. Once hub is ready, a's import path precedes late's,
// so Go can initialize the repository registration before the dependency call.
// queue, queue-rows, captured-rows, adapter, bound-method and
// bound-method-handoff: the dependency initializer writes, and its reach on
// the whole-program call graph holds a repository function that selects work:
// drain, drain, makeDrain$1, makeDrain$1 (through adapter), and (*drain).Run
// through the bound-method wrapper, called directly or handed to
// time.AfterFunc. No source context holds an initializer's application, so
// each fails closed with a failure naming the initialization and that
// function; init_work is not claimed. quietCaller's query over its own
// quiet_work rows stays quiet: no initializer evidence reaches the source
// layer, so quietCaller is not graph-reaching and quiet_work is no queue.
// direct and handoff reach only write, which selects no work, so they stay
// exact.
func TestWritePathMapDependencyInitializerInvocationsRemainVisible(t *testing.T) {
	for _, mode := range []string{"direct", "handoff", "unknown"} {
		t.Run(mode, func(t *testing.T) {
			registration := "func init() { hub.Callback = write }"
			late := "import \"zzz.example/initdep/hub\"\nfunc init() { hub.Run() }\n"
			if mode == "handoff" {
				late = "import (\"time\"; \"zzz.example/initdep/hub\")\nfunc init() { time.AfterFunc(time.Hour, hub.Callback) }\n"
			}
			if mode == "unknown" {
				registration = "func init() { defer func() { hub.Callback = recover().(func()) }(); panic(write) }"
			}
			const path = "packages/envoy/a/register.go"
			sources := repairDependencySources(t, "zzz.example/initdep", map[string]string{
				"dependency/hub/hub.go":   "package hub\nvar Callback func()\nfunc Run() { Callback() }\n",
				"dependency/late/late.go": "package late\n" + late,
				path: `package a
import (
 "zzz.example/initdep/hub"
 "github.com/sjawhar/envoy/internal/dispatch/graphstore"
)
func write() { graphstore.Write() }
` + registration + "\n",
				"packages/envoy/boot/boot.go": `package boot
import (
 _ "github.com/sjawhar/envoy/a"
 _ "zzz.example/initdep/late"
)
`,
			})
			graph := plantedWritePathGraphWithBodies(t, sources, true)
			writes, _, failures := discoverMapWrites(writePathFixtureRoot(t), graph)
			record := graph.typed.initializations["zzz.example/initdep/late"]
			if record == nil {
				t.Fatal("dependency initialization execution was not settled")
			}
			if mode == "unknown" {
				if record.closed {
					t.Error("unknown initializer callback became a closed proof")
				}
				shown := fmt.Sprint(failures)
				for _, want := range []string{"initialization of zzz.example/initdep/late.init", "unresolved graph-relevant", "inner ", "called value"} {
					if !strings.Contains(shown, want) {
						t.Errorf("initializer failure lost %q: %v", want, failures)
					}
				}
			} else {
				if len(failures) != 0 {
					t.Fatalf("known initializer execution was unresolved: %v", failures)
				}
				writer := plantedFunction(t, graph, path, "write")
				if !record.closed || !record.writes || !slices.Contains(record.invoked, writer.syntax) {
					t.Errorf("initializer lost its actual writer invocation: %+v", record)
				}
			}
			requireUnmappedWrite(t, writes, mapSourcePath(path), "write", "graphstore.Write#1")
		})
	}
	const makeDrain = `func makeDrain(rows hub.Rows, cb func()) func() {
 return func() { for range rows { cb() } }
}
func quietCaller(q DB) {
 makeDrain(q.Query(ctx, "select id from quiet_work where owed_at is not null"), quiet)()
}
`
	const boundDrain = `type drain struct { CB func() }
func (d *drain) Run() {
 for range db.Query(ctx, "select id from init_work where owed_at is not null") { d.CB() }
}
func quietCaller(q DB) {
 for range q.Query(ctx, "select id from quiet_work where owed_at is not null") { (&drain{CB: quiet}).Run() }
}
`
	for name, variant := range map[string]struct{ hub, late, source, function string }{
		"queue": {
			hub: "var Drain func(func())\nvar Writer func()\n", late: "hub.Drain(hub.Writer)", function: "drain",
			source: `func drain(cb func()) {
 for range db.Query(ctx, "select id from init_work where owed_at is not null") { cb() }
}
func quietCaller(q DB) {
 for range q.Query(ctx, "select id from quiet_work where owed_at is not null") { drain(quiet) }
}
func init() { hub.Drain = drain; hub.Writer = write }
`,
		},
		"queue-rows": {
			hub: "var Drain func(Rows, func())\nvar Work Rows\nvar Writer func()\n", late: "hub.Drain(hub.Work, hub.Writer)", function: "drain",
			source: `func drain(rows hub.Rows, cb func()) {
 for range rows { cb() }
}
func quietCaller(q DB) {
 drain(q.Query(ctx, "select id from quiet_work where owed_at is not null"), quiet)
}
func init() {
 hub.Work = db.Query(ctx, "select id from init_work where owed_at is not null")
 hub.Drain = drain
 hub.Writer = write
}
`,
		},
		"captured-rows": {
			hub: "var Run func()\n", late: "hub.Run()", function: "makeDrain$1",
			source: makeDrain + `func init() { hub.Run = makeDrain(db.Query(ctx, "select id from init_work where owed_at is not null"), write) }
`,
		},
		"adapter": {
			hub: "var Run func()\nvar Adapt func(func())\n", late: "hub.Adapt(hub.Run)", function: "makeDrain$1",
			source: makeDrain + `func adapter(f func()) { f() }
func init() {
 hub.Run = makeDrain(db.Query(ctx, "select id from init_work where owed_at is not null"), write)
 hub.Adapt = adapter
}
`,
		},
		"bound-method": {
			hub: "var Run func()\n", late: "hub.Run()", function: "drain).Run",
			source: boundDrain + "func init() { hub.Run = (&drain{CB: write}).Run }\n",
		},
		"bound-method-handoff": {
			hub: "var Run func()\n", late: "time.AfterFunc(time.Hour, hub.Run)", function: "drain).Run",
			source: boundDrain + "func init() { hub.Run = (&drain{CB: write}).Run }\n",
		},
	} {
		t.Run(name, func(t *testing.T) {
			const path = "packages/envoy/a/register.go"
			sources := repairDependencySources(t, "zzz.example/initdep", map[string]string{
				"dependency/hub/hub.go":   "package hub\ntype Rows []struct{}\n" + variant.hub,
				"dependency/late/late.go": "package late\nimport (\"time\"; \"zzz.example/initdep/hub\")\nvar _ = time.Hour\nfunc init() { " + variant.late + " }\n",
				path: `package a
import (
 "context"
 "zzz.example/initdep/hub"
 "github.com/sjawhar/envoy/internal/dispatch/graphstore"
)
var ctx context.Context
type DB interface { Query(context.Context, string, ...any) hub.Rows }
var db DB
func write() { graphstore.Write() }
func quiet() {}
` + variant.source,
				"packages/envoy/boot/boot.go": `package boot
import (
 _ "github.com/sjawhar/envoy/a"
 _ "zzz.example/initdep/late"
)
`,
			})
			graph := plantedWritePathGraphWithBodies(t, sources, true)
			writes, queues, failures := discoverMapWrites(writePathFixtureRoot(t), graph)
			shown := fmt.Sprint(failures)
			for _, want := range []string{"initialization of zzz.example/initdep/late.init", variant.function + " selects work that only a source context can bind"} {
				if !strings.Contains(shown, want) {
					t.Errorf("the initializer's work selection did not fail closed with %q: %v", want, failures)
				}
			}
			if queues["init_work"] != nil {
				t.Errorf("init_work was claimed with no source context for the initializer: %v", queues)
			}
			if plantedFunction(t, graph, path, "quietCaller").graph || queues["quiet_work"] != nil {
				t.Errorf("the quiet caller borrowed the initializer's writer: %v", queues)
			}
			requireUnmappedWrite(t, writes, mapSourcePath(path), "write", "graphstore.Write#1")
		})
	}
}

// Prediction: every variant but opaque-handoff has an exact writer and a
// quiet twin, with no unknown. The callbacks sit in fields of the Mux cells,
// never in a map. The unapplied mutators read no global but the getter, a
// function or a captured closure, and store the callback the getter's result
// holds: only their summaries, as readers of the getter, show the store. The
// other mutators have neither a code-bearing signature nor a direct global
// operand, and forwarding/dynamic calls must keep their stores.
// opaque-handoff hands the signature-free mutators to Hand, a body Go cannot
// read, which may run them: it fails at each Hand call in init with "function
// that may store code given to a body Go cannot read", and makes no claim
// about the queues.
func TestWritePathMapGetterResultStoresRemainVisible(t *testing.T) {
	for _, mode := range []string{"unapplied-function", "unapplied-closure", "signature-free", "forwarded", "dynamic", "opaque-handoff"} {
		t.Run(mode, func(t *testing.T) {
			getters := `var WriterGet = func() *Mux { return Writers }
var QuietGet = func() *Mux { return Quiet }
`
			if mode == "unapplied-closure" {
				getters = `func capture(m *Mux) func() *Mux { return func() *Mux { return m } }
var WriterGet = capture(Writers)
var QuietGet = capture(Quiet)
`
			}
			mutators := `func CommitWriter() { m := WriterGet(); m.CB = m.Pending }
func CommitQuiet() { m := QuietGet(); m.CB = m.Pending }
`
			setup := "dep.Arm(write, quiet)"
			if !strings.HasPrefix(mode, "unapplied-") {
				mutators = `func getWriter() *Mux { return WriterGet() }
func getQuiet() *Mux { return QuietGet() }
func writerCallback() func() { return pendingWriter }
func quietCallback() func() { return pendingQuiet }
func CommitWriter() { getWriter().CB = writerCallback() }
func CommitQuiet() { getQuiet().CB = quietCallback() }
`
				setup += "; dep.CommitWriter(); dep.CommitQuiet()"
			}
			switch mode {
			case "forwarded":
				setup = "dep.Arm(write, quiet); dep.Forward()"
				mutators += "func Forward() { CommitWriter(); CommitQuiet() }\n"
			case "dynamic":
				setup = "dep.Arm(write, quiet); dep.Forward()"
				mutators += "var mutateWriter = CommitWriter\nvar mutateQuiet = CommitQuiet\nfunc Forward() { mutateWriter(); mutateQuiet() }\n"
			case "opaque-handoff":
				setup = "dep.Arm(write, quiet); dep.Hand(dep.CommitWriter); dep.Hand(dep.CommitQuiet)"
				mutators += "func Hand(func())\n"
			}
			const path = "packages/envoy/internal/dispatch/example/getter_store.go"
			sources := repairDependencySources(t, "example.com/getterdep", map[string]string{
				"dependency/registry.go": `package getterdep

type Mux struct { CB, Pending func() }
var Writers = &Mux{}
var Quiet = &Mux{}
var pendingWriter, pendingQuiet func()
func Arm(w, q func()) { pendingWriter = w; pendingQuiet = q; Writers.Pending = w; Quiet.Pending = q }
` + getters + mutators + `
func ServeWriter() { Writers.CB() }
func ServeQuiet() { Quiet.CB() }
`,
				// Hand's body is assembly, which no build here assembles.
				"dependency/hand.s": "",
				path: `package example
import (
 dep "example.com/getterdep"
 "github.com/sjawhar/envoy/internal/dispatch/graphstore"
)
func write() { graphstore.Write(ctx, tx, nil, nil) }
func quiet() {}
func init() { ` + setup + ` }
func writing(q DB) {
 for range q.Query(ctx, "select id from getter_writer_work where owed_at is not null") { dep.ServeWriter() }
}
func nonwriting(q DB) {
 for range q.Query(ctx, "select id from getter_quiet_work where owed_at is not null") { dep.ServeQuiet() }
}
`,
				"packages/envoy/internal/dispatch/example/db.go": plantedDatabase("example"),
			})
			graph := plantedWritePathGraphWithBodies(t, sources, true)
			if mode == "opaque-handoff" {
				writes, _, failures := discoverMapWrites(writePathFixtureRoot(t), graph)
				requireFailureNaming(t, failures, path, "function that may store code given to a body Go cannot read", "(inner ")
				requireUnmappedWrite(t, writes, mapSourcePath(path), "write", "graphstore.Write#1")
				return
			}
			requireRepairQueues(t, graph, path, "getter_writer_work", "getter_quiet_work")
		})
	}
}

// Prediction: exact writer and quiet twin, with no unknown. The sentinel's
// uncalled reader is proved irrelevant, but Commit, which no one calls and
// which reads no global but the registries, is still summarised as their
// reader: a registry holds a cell whose type can hold code. Its mutation of
// Writers.CB reaches the writer; the quiet registry remains exact.
func TestWritePathMapPlainDataGlobalDoesNotHideCallbackMutation(t *testing.T) {
	const path = "packages/envoy/internal/dispatch/example/sentinel_state.go"
	sources := repairDependencySources(t, "example.com/sentineldep", map[string]string{
		"dependency/state.go": `package sentineldep

type sentinel struct { message string }
func (*sentinel) Error() string { return "quiet" }
var Sentinel error = &sentinel{message: "quiet"}
func ReadSentinel() error { return Sentinel }
type Registry struct { CB, Pending func() }
var Writers = &Registry{}
var Quiet = &Registry{}
func Arm(w, q func()) { Writers.Pending = w; Quiet.Pending = q }
func Commit() { Writers.CB = Writers.Pending; Quiet.CB = Quiet.Pending }
func ServeWriter() { Writers.CB() }
func ServeQuiet() { Quiet.CB() }
`,
		path: `package example
import (
 dep "example.com/sentineldep"
 "github.com/sjawhar/envoy/internal/dispatch/graphstore"
)
func write() { graphstore.Write(ctx, tx, nil, nil) }
func quiet() {}
func init() { dep.Arm(write, quiet) }
func writing(q DB) {
 for range q.Query(ctx, "select id from sentinel_writer_work where owed_at is not null") { dep.ServeWriter() }
}
func nonwriting(q DB) {
 for range q.Query(ctx, "select id from sentinel_quiet_work where owed_at is not null") { dep.ServeQuiet() }
}
`,
		"packages/envoy/internal/dispatch/example/db.go": plantedDatabase("example"),
	})
	graph := plantedWritePathGraphWithBodies(t, sources, true)
	requireRepairQueues(t, graph, path, "sentinel_writer_work", "sentinel_quiet_work")
}

// Prediction: in both variants writing reaches the writer and nonwriting stays
// quiet, with no unknown. global-alias reads the self-link and the aliased
// global, which reach the store into second.CB through each other's contents.
// swapped-fields copies first.Prev into first.Next and first.Next into
// first.Prev, and seeds first.Prev with fourth, the one cell whose CB is
// write. Reading first.Next reads first.Prev, which reads first.Next again: a
// read that re-enters itself through a different field, so no load repeats
// its own path. Its least fixed point holds fourth, and writing reaches write;
// the quiet twin's holds quietFourth, whose CB is quiet.
func TestWritePathMapCyclicGlobalReadsReachTheirWriter(t *testing.T) {
	for name, source := range map[string]string{
		"global-alias": `type registry struct { Next *registry; CB func() }
var first = &registry{}
var second *registry
var quietState = &registry{CB: quiet}
func link() { first.Next = first }
func alias() { second = first.Next; first = second }
func install() { second.CB = write }
func writing(q DB) {
 for range q.Query(ctx, "select id from cyclic_global_work where owed_at is not null") { first.CB() }
}
func nonwriting(q DB) {
 for range q.Query(ctx, "select id from cyclic_global_quiet where owed_at is not null") { quietState.CB() }
}
`,
		"swapped-fields": `type registry struct { Next, Prev *registry; CB func() }
var fourth = &registry{CB: write}
var first = &registry{}
var quietFourth = &registry{CB: quiet}
var quietFirst = &registry{}
func forward() { first.Next = first.Prev }
func backward() { first.Prev = first.Next }
func seed() { first.Prev = fourth }
func forwardQuiet() { quietFirst.Next = quietFirst.Prev }
func backwardQuiet() { quietFirst.Prev = quietFirst.Next }
func seedQuiet() { quietFirst.Prev = quietFourth }
func writing(q DB) {
 for range q.Query(ctx, "select id from cyclic_global_work where owed_at is not null") { first.Next.CB() }
}
func nonwriting(q DB) {
 for range q.Query(ctx, "select id from cyclic_global_quiet where owed_at is not null") { quietFirst.Next.CB() }
}
`,
	} {
		t.Run(name, func(t *testing.T) {
			const path = "packages/envoy/internal/dispatch/example/cyclic_globals.go"
			graph := plantedWritePathGraph(t, map[string]string{
				path: `package example
import "github.com/sjawhar/envoy/internal/dispatch/graphstore"
func write() { graphstore.Write(ctx, tx, nil, nil) }
func quiet() {}
` + source,
				"packages/envoy/internal/dispatch/example/db.go": plantedDatabase("example"),
			})
			requireRepairQueues(t, graph, path, "cyclic_global_work", "cyclic_global_quiet")
		})
	}
}

// Prediction: fails closed at both roots, with "memory path that reads
// itself". shift stores first.Next.Next into first.Next: the second .Next
// reads the path its own base already read, which the repeated-field rule
// (loadToken) makes unknown while shift is summarised. That unknown is stored
// into first.Next, so writing's first.Next.CB() and nonwriting's
// quietFirst.Next.CB() each call it, and each fails naming its function.
func TestWritePathMapReadOfItsOwnFieldFailsClosed(t *testing.T) {
	const path = "packages/envoy/internal/dispatch/example/cyclic_globals.go"
	graph := plantedWritePathGraph(t, map[string]string{
		path: `package example
import "github.com/sjawhar/envoy/internal/dispatch/graphstore"
func write() { graphstore.Write(ctx, tx, nil, nil) }
func quiet() {}
type registry struct { Next *registry; CB func() }
var fourth = &registry{CB: write}
var third = &registry{Next: fourth}
var second = &registry{Next: third}
var first = &registry{Next: second}
var quietFourth = &registry{CB: quiet}
var quietThird = &registry{Next: quietFourth}
var quietSecond = &registry{Next: quietThird}
var quietFirst = &registry{Next: quietSecond}
func shift() { first.Next = first.Next.Next }
func shiftQuiet() { quietFirst.Next = quietFirst.Next.Next }
func writing(q DB) {
 for range q.Query(ctx, "select id from cyclic_global_work where owed_at is not null") { first.Next.CB() }
}
func nonwriting(q DB) {
 for range q.Query(ctx, "select id from cyclic_global_quiet where owed_at is not null") { quietFirst.Next.CB() }
}
`,
		"packages/envoy/internal/dispatch/example/db.go": plantedDatabase("example"),
	})
	_, _, failures := discoverMapWrites(writePathFixtureRoot(t), graph)
	requireFailureNaming(t, failures, path, "example.writing", "memory path that reads itself", "(inner ")
	requireFailureNaming(t, failures, path, "example.nonwriting", "memory path that reads itself", "(inner ")
}

// Prediction: quiet head plus a writer in next.cb is a known writer, not an
// arbitrary unknown. The same finite shape containing only quiet stays quiet.
func TestWritePathMapRecursiveProofKeepsWriterBelowItsInput(t *testing.T) {
	const path = "packages/envoy/internal/dispatch/example/finite_recursive.go"
	graph := plantedWritePathGraph(t, map[string]string{
		path: `package example
import "github.com/sjawhar/envoy/internal/dispatch/graphstore"
type node struct { next *node; cb func() }
func write() { graphstore.Write(ctx, tx, nil, nil) }
func quiet() {}
func visit(n *node) {
 if n == nil { return }
 n.cb()
 visit(n.next)
}
func writing(q DB) {
 head := &node{cb: quiet, next: &node{cb: write}}
 for range q.Query(ctx, "select id from recursive_writer_work where owed_at is not null") { visit(head) }
}
func nonwriting(q DB) {
 head := &node{cb: quiet, next: &node{cb: quiet}}
 for range q.Query(ctx, "select id from recursive_quiet_work where owed_at is not null") { visit(head) }
}
`,
		"packages/envoy/internal/dispatch/example/db.go": plantedDatabase("example"),
	})
	requireRepairQueues(t, graph, path, "recursive_writer_work", "recursive_quiet_work")
}

// Prediction: all three consumers of A/B/C reach R's late callback effect, and
// their quiet twins are closed nonwriters. The program-phase seam forces R's
// discovery first; assertions concern root results, never low links or work counts.
// Two mechanisms each keep A, B and C in R's component here: the caller of a
// summary is the one whose pass reads it, and a component's root rechecks its
// members' low links after its rounds. Either alone suffices in this shape, so
// only a control that undoes both fails it.
func TestWritePathMapComponentRoundsKeepTheirActualCaller(t *testing.T) {
	const path = "packages/envoy/internal/dispatch/example/component.go"
	root := t.TempDir()
	sources := map[string]string{
		"packages/envoy/go.mod":                                  "module github.com/sjawhar/envoy\n\ngo 1.27.3\n",
		"packages/envoy/internal/dispatch/graphstore/writers.go": "package graphstore\nfunc Write(...any) {}\n",
		path: `package example
import "github.com/sjawhar/envoy/internal/dispatch/graphstore"
var stop bool
func write() { graphstore.Write() }
func quiet() {}
func R(cb func()) { if stop { return }; A(cb); cb() }
func A(cb func()) { if stop { return }; B(cb); C(cb) }
func B(cb func()) { if stop { return }; A(cb) }
func C(cb func()) { if stop { return }; R(cb) }
func seed() { R(write) }
func writingA() { A(write) }
func writingB() { B(write) }
func writingC() { C(write) }
func quietA() { A(quiet) }
func quietB() { B(quiet) }
func quietC() { C(quiet) }
`,
	}
	for name, source := range sources {
		filename := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(filename), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filename, []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	graph, err := readMapSourcesInPhases(root, false, func(phase string, values ...any) {
		if phase != "program" {
			return
		}
		program, calls := values[0].(*ssa.Program), values[1].(*callgraph.Graph)
		resolver := newMapDependencyInvocations(program, calls, func(*ssa.Function) bool { return false }, func(fn *ssa.Function) bool {
			return fn.Pkg != nil && fn.Pkg.Pkg.Path() == graphstoreImportPath && fn.Name() == "Write"
		})
		functions := map[string]*ssa.Function{}
		for fn := range calls.Nodes {
			if fn != nil && fn.Pkg != nil && fn.Pkg.Pkg.Path() == "github.com/sjawhar/envoy/internal/dispatch/example" && fn.Parent() == nil {
				functions[fn.Name()] = fn
			}
		}
		resolver.summary(functions["R"])
		for _, name := range []string{"writingA", "writingB", "writingC", "quietA", "quietB", "quietC"} {
			fn := functions[name]
			if fn == nil {
				t.Fatalf("no forced-order consumer %s", name)
			}
			for _, block := range fn.Blocks {
				for _, instruction := range block.Instrs {
					if site, ok := instruction.(ssa.CallInstruction); ok {
						result := resolver.root(site)
						if !result.closed || result.writes != strings.HasPrefix(name, "writing") {
							t.Errorf("forced-order %s lost its exact callback result: %+v; failures %v", name, result, resolver.failures)
						}
					}
				}
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	writes, _, failures := discoverMapWrites(writePathFixtureRoot(t), graph)
	if len(failures) != 0 {
		t.Fatalf("component fixture was unresolved: %v", failures)
	}
	for _, name := range []string{"writingA", "writingB", "writingC", "quietA", "quietB", "quietC"} {
		if plantedFunction(t, graph, path, name).graph != strings.HasPrefix(name, "writing") {
			t.Errorf("source consumer %s has the wrong writer classification", name)
		}
	}
	requireUnmappedWrite(t, writes, mapSourcePath(path), "write", "graphstore.Write#1")
}

// Prediction: plain-data Marshal/Unmarshal calls stay quiet; only the explicit
// writer writes. This dependency-body measurement fixture imports no pgx code.
func TestWritePathMapJSONDependencyBodiesKeepPlainDataSeparate(t *testing.T) {
	const path = "packages/envoy/internal/dispatch/example/json_only.go"
	graph := plantedWritePathGraphWithBodies(t, map[string]string{
		path: `package example
import (
 "encoding/json"
 "github.com/sjawhar/envoy/internal/dispatch/graphstore"
)
type payload struct { Name string; Ready bool }
func write() { graphstore.Write() }
func roundTrip() {
 var v payload
 json.Unmarshal([]byte("{\"Name\":\"quiet\",\"Ready\":true}"), &v)
 json.Marshal(v)
}
func writing() { roundTrip(); write() }
func nonwriting() { roundTrip() }
`,
	}, true)
	writes, _, failures := discoverMapWrites(writePathFixtureRoot(t), graph)
	if len(failures) != 0 {
		t.Fatalf("plain-data JSON calls were unresolved: %v", failures)
	}
	if !plantedFunction(t, graph, path, "writing").graph {
		t.Error("the JSON fixture lost its explicit known writer")
	}
	if plantedFunction(t, graph, path, "nonwriting").graph {
		t.Error("plain-data JSON calls borrowed the explicit writer")
	}
	requireUnmappedWrite(t, writes, mapSourcePath(path), "write", "graphstore.Write#1")
}

// Prediction: a failure at the deferred call in run, naming it as an
// "unresolved graph-relevant called value"; not an exact writer. The callee is
// the recovered value, an unknown fact, and the call graph's panic/recover
// flow gives the call one candidate, Commit. Commit reaches no writer, but it
// stores the writer callback into Writers.CB, which ServeWriter calls from
// writing's root. Commit names no global, has no code-bearing signature and
// is called nowhere else, so only this call could apply its store. An unknown
// callee cannot be applied, so the call fails closed instead of being dropped.
func TestWritePathMapUnknownCallThatMayRunAMutatorFailsClosed(t *testing.T) {
	const path = "packages/envoy/internal/dispatch/example/unknown_mutator.go"
	sources := repairDependencySources(t, "example.com/unknowndep", map[string]string{
		"dependency/registry.go": `package unknowndep

type Registry struct { CB func() }
var Writers = &Registry{}
var pending func()
func Arm(w func()) { pending = w }
func writers() *Registry { return Writers }
func callback() func() { return pending }
func Commit() { writers().CB = callback() }
func ServeWriter() { Writers.CB() }
`,
		path: `package example
import (
 dep "example.com/unknowndep"
 "github.com/sjawhar/envoy/internal/dispatch/graphstore"
)
func write() { graphstore.Write(ctx, tx, nil, nil) }
func init() { dep.Arm(write) }
func run() {
 defer func() { recover().(func())() }()
 panic(dep.Commit)
}
func writing(q DB) {
 for range q.Query(ctx, "select id from unknown_mutator_work where owed_at is not null") { dep.ServeWriter() }
}
`,
		"packages/envoy/internal/dispatch/example/db.go": plantedDatabase("example"),
	})
	graph := plantedWritePathGraphWithBodies(t, sources, true)
	writes, _, failures := discoverMapWrites(writePathFixtureRoot(t), graph)
	requireFailureNaming(t, failures, path, "unresolved graph-relevant called value", "run")
	requireUnmappedWrite(t, writes, mapSourcePath(path), "write", "graphstore.Write#1")
}

// Prediction: writer_work is a queue with owed_at and quiet_work is no queue.
// walk is recursive and holds the loop the source layer reads as the queue
// selection, but its rows come from each caller's own query, through walk's
// parameters. Its parameter projections and bindings stay, so each caller's
// query is read with that caller's callback. The source layer still refuses
// walk's recursive binding of itself ("recursive queue registration
// binding"), which fails closed; this test asserts only the queues.
func TestWritePathMapRecursiveLoopKeepsItsCallersQueues(t *testing.T) {
	const path = "packages/envoy/internal/dispatch/example/recursive_rows.go"
	graph := plantedWritePathGraph(t, map[string]string{
		path: `package example
import "github.com/sjawhar/envoy/internal/dispatch/graphstore"
func write() { graphstore.Write(ctx, tx, nil, nil) }
func quiet() {}
func walk(rows Rows, cb func(), again bool) {
 for range rows { cb() }
 if again { walk(rows, cb, false) }
}
func writing(q DB) { walk(q.Query(ctx, "select id from writer_work where owed_at is not null"), write, false) }
func nonwriting(q DB) { walk(q.Query(ctx, "select id from quiet_work where owed_at is not null"), quiet, false) }
`,
		"packages/envoy/internal/dispatch/example/db.go": plantedDatabase("example"),
	})
	writes, queues, _ := discoverMapWrites(writePathFixtureRoot(t), graph)
	if !queues["writer_work"]["owed_at"] {
		t.Errorf("the recursive loop lost the queue its writing caller selects: %v", queues)
	}
	if queues["quiet_work"] != nil {
		t.Errorf("the quiet caller's rows borrowed the writer: %v", queues)
	}
	requireUnmappedWrite(t, writes, mapSourcePath(path), "write", "graphstore.Write#1")
}
