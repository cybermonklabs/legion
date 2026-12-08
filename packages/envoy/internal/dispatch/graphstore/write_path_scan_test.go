package graphstore

import (
	"errors"
	"fmt"
	"go/ast"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestWritePathMapSQLDiscovery(t *testing.T) {
	t.Parallel()
	t.Run("every data modifying clause, not comments or string contents", func(t *testing.T) {
		writes := mapSQLWrites(`
			-- insert into graph_hidden values (1);
			with a as (insert into public.graph_tuples values (1) on conflict do update set at = now()),
			b as (update "graph_nodes" n set (state, attributes) = ('live', '{}') returning *)
			delete from graph_history where words = 'update graph_not_sql set state = 1';`)
		var got []string
		for _, write := range writes {
			got = append(got, write.verb+" "+write.table)
		}
		want := []string{"insert into graph_tuples", "update graph_nodes", "delete from graph_history"}
		if !slices.Equal(got, want) {
			t.Fatalf("writes = %q, want %q", got, want)
		}
		if !writes[1].columns["state"] || !writes[1].columns["attributes"] {
			t.Fatalf("tuple assignment lost its columns: %v", writes[1].columns)
		}
	})
	t.Run("work source and eligibility columns, not a projected lookup", func(t *testing.T) {
		queues, err := mapWorkSelections(`select q.id, (select name from people where id = q.person)
			from public.work_rows q where q.owed_at is not null and q.rule <= $1
			order by q.id limit 20`)
		if err != nil {
			t.Fatal(err)
		}
		if queues["work_rows"] == nil || !queues["work_rows"]["owed_at"] || !queues["work_rows"]["rule"] {
			t.Fatalf("lost queue or predicate columns: %v", queues)
		}
		if queues["people"] != nil {
			t.Fatalf("a projected lookup became a work queue: %v", queues)
		}
	})
	t.Run("an update of a selector column counts even when it claims or settles", func(t *testing.T) {
		queues := map[string]map[string]bool{"work_rows": {"owed_at": true}}
		for _, sql := range []string{
			"insert into work_rows (owed_at) values (null)",
			"update work_rows set owed_at = null",
			"update work_rows set owed_at = now() + interval '1 hour'",
		} {
			write := mapSQLWrites(sql)[0]
			write.sameDatabase = true
			if !write.selected(queues) {
				t.Errorf("excluded %s", sql)
			}
		}
		write := mapSQLWrites("update work_rows set unrelated = 1")[0]
		write.sameDatabase = true
		if write.selected(queues) {
			t.Fatal("an unrelated column became a work-selecting column")
		}
		write = mapSQLWrites("insert into work_rows values (1)")[0]
		if write.selected(queues) {
			t.Fatal("a same-named table in another database became this queue")
		}
	})
}

// plantedWritePathGraph reads planted sources as a repository of their own, the
// way the repository scan reads the real one. packages/envoy holds this module's
// go.mod, go.sum and go.work, so go/packages type-checks the planted packages and
// takes their dependencies from export data. Unless the sources plant graphstore,
// it holds a stub of each writer that graphstoretest.WriteFunctions names.
func plantedWritePathGraph(t *testing.T, sources map[string]string) *mapSourceGraph {
	t.Helper()
	return plantedWritePathGraphWithBodies(t, sources, false)
}

// Dependency invocation fixtures use real dependency bodies; the other planted
// fixtures need only dependency export data.
func plantedWritePathGraphWithBodies(t *testing.T, sources map[string]string, dependencyBodies bool) *mapSourceGraph {
	t.Helper()
	root := t.TempDir()
	const module = "packages/envoy/"
	stub := module + graphstoreDirectory + "/writers.go"
	planted := map[string]string{stub: "package graphstore\n"}
	for _, name := range storeWriteFunctions {
		planted[stub] += "\nfunc " + name + "(...any) error { return nil }\n"
	}
	for _, name := range []string{"go.mod", "go.sum", "go.work", "go.work.sum"} {
		source, err := os.ReadFile(filepath.Join(moduleRoot, name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		planted[module+name] = string(source)
	}
	for name := range sources {
		if strings.HasPrefix(name, module+graphstoreDirectory+"/") {
			delete(planted, stub)
		}
	}
	for name, source := range sources {
		planted[name] = source
	}
	for name, source := range planted {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	graph, err := readMapSources(root, dependencyBodies)
	if err != nil {
		t.Fatalf("read planted sources: %v", err)
	}
	return graph
}

// plantedDatabase declares, in package name, the context, transaction, rows and
// database handle type that the fixtures pass to SQL calls and graph writers.
func plantedDatabase(name string) string {
	return "package " + name + `

import (
	"context"

	"github.com/jackc/pgx/v5"
)

var (
	ctx context.Context
	tx  pgx.Tx
)

type Row struct{}

func (Row) Scan(...any) error { return nil }

type Rows []Row

type DB interface {
	Query(context.Context, string, ...any) Rows
	QueryRow(context.Context, string, ...any) Row
	Exec(context.Context, string, ...any) error
	CopyFrom(context.Context, pgx.Identifier, []string, pgx.CopyFromSource) (int64, error)
	Begin(context.Context) (pgx.Tx, error)
}
`
}

// plantedFunction is the planted function of that name, in the file of that path.
func plantedFunction(t *testing.T, graph *mapSourceGraph, path, name string) *mapSourceFunction {
	t.Helper()
	for _, fn := range graph.functions {
		if fn.file.path == path && fn.name == name && fn.syntax == ast.Node(fn.decl) {
			return fn
		}
	}
	t.Fatalf("no function %s in %s", name, path)
	return nil
}

// calleeNames are the sorted, distinct names of the source functions fn calls.
func calleeNames(fn *mapSourceFunction) []string {
	var names []string
	for _, callee := range fn.calls {
		names = append(names, callee.name)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func TestWritePathMapCallGraphCycleKeepsConcreteTargets(t *testing.T) {
	t.Parallel()
	const path = "packages/envoy/internal/dispatch/example/cycle.go"
	graph := plantedWritePathGraph(t, map[string]string{
		path: `package example

import "github.com/sjawhar/envoy/internal/dispatch/graphstore"

type step func() step

var retry bool

var selected step

func init() { selected = choose() }

func choose() step {
	if retry {
		return selected()
	}
	return write
}

func write() step {
	graphstore.Write(ctx, tx, nil, nil)
	return nil
}

func drain() { selected() }
`,
		"packages/envoy/internal/dispatch/example/db.go": plantedDatabase("example"),
	})
	if !plantedFunction(t, graph, path, "drain").graph {
		t.Fatal("the recursive factory lost its concrete graph-writing target")
	}
}

func TestWritePathMapCallGraphReconvergesWithoutMergingBindings(t *testing.T) {
	t.Parallel()
	const path = "packages/envoy/internal/dispatch/example/reconvergent.go"
	var source strings.Builder
	source.WriteString(`package example

type callback func() string

type chooser interface{ Choose() callback }

type left struct{}

type right struct{}

type leftAlias = left

func (left) Choose() callback  { return firstQuery }
func (right) Choose() callback { return secondQuery }
func firstQuery() string       { return "graph_first" }
func secondQuery() string      { return "graph_second" }

var retry bool

func pick() chooser {
	if retry {
		return leftAlias{}
	}
	return right{}
}

var selected = pick()
var chosen = selected.Choose()
var alias = chosen
var joined callback

func init() { joined = reconverge(alias) }

func reconverge(fn callback) callback {
	if retry {
		return joined
	}
	return fn
}

func identity(fn callback) callback { return fn }
func forward(fn callback) callback  { return identity(fn) }
func invoke(fn callback) string     { return fn() }

var first = invoke(forward(firstQuery))
var second = invoke(forward(secondQuery))

func runChosen() string  { return chosen() }
func runAlias() string   { return alias() }
func runJoined() string  { return joined() }
func runDiamond() string { return diamond0()() }
`)
	// Each level has two paths to the same successor. Enumerating paths instead
	// of propagating new facts revisits the final targets exponentially often.
	const levels = 48
	for i := 0; i < levels; i++ {
		fmt.Fprintf(&source, "func diamond%d() callback {\n\tif retry {\n\t\treturn diamond%d()\n\t}\n\treturn diamond%d()\n}\n", i, i+1, i+1)
	}
	fmt.Fprintf(&source, "func diamond%d() callback { return joined }\n", levels)
	graph := plantedWritePathGraph(t, map[string]string{path: source.String()})
	for _, name := range []string{"runChosen", "runAlias", "runJoined", "runDiamond"} {
		names := calleeNames(plantedFunction(t, graph, path, name))
		if !slices.Contains(names, "firstQuery") || !slices.Contains(names, "secondQuery") {
			t.Errorf("%s calls %v; want both concrete callbacks", name, names)
		}
	}
	file := plantedFunction(t, graph, path, "invoke").file
	for name, want := range map[string]string{"first": "graph_first", "second": "graph_second"} {
		var values []string
		for _, ref := range graph.globals[file.pkg+"."+name] {
			for _, value := range graph.strings(ref, map[ast.Expr]bool{}) {
				values = append(values, value.text())
			}
		}
		if !slices.Equal(values, []string{want}) {
			t.Errorf("%s values = %v; want only %s from its own callback binding", name, values, want)
		}
	}
}

func TestWritePathMapCallGraphFollowsVariablesAndFields(t *testing.T) {
	t.Parallel()
	// Each variable of a ring takes the next variable and its own callback, so
	// every variable comes to hold every callback, one arrival at a time.
	const path = "packages/envoy/internal/dispatch/example/ring.go"
	const ring = 32
	var source strings.Builder
	source.WriteString(`package example

type callback func()

type holder struct{ run callback }

func wrap(fn callback) holder { return holder{run: fn} }

var held = wrap(f0)

func runHeld() { held.run() }
func drain()   { v0() }

func wire() {
`)
	for i := 0; i < ring; i++ {
		fmt.Fprintf(&source, "\tv%d = v%d\n\tv%d = f%d\n", i, (i+1)%ring, i, i)
	}
	source.WriteString("}\n")
	var want []string
	for i := 0; i < ring; i++ {
		fmt.Fprintf(&source, "\nvar v%d callback\n\nfunc f%d() {}\n", i, i)
		want = append(want, fmt.Sprintf("f%d", i))
	}
	graph := plantedWritePathGraph(t, map[string]string{path: source.String()})
	slices.Sort(want)
	if got := calleeNames(plantedFunction(t, graph, path, "drain")); !slices.Equal(got, want) {
		t.Errorf("the ring's call reaches %v; want every callback %v", got, want)
	}
	if got := calleeNames(plantedFunction(t, graph, path, "runHeld")); !slices.Equal(got, []string{"f0"}) {
		t.Errorf("the field of a returned composite calls %v; want only the callback its parameter received", got)
	}
}

// Two values of different static types pass through one helper, and each has a
// field named run. A call through one type's field must not reach the other's
// graph writer, as it did when fields were selected by bare name.
func TestWritePathMapCallGraphKeepsUnrelatedTypesApart(t *testing.T) {
	t.Parallel()
	const path = "packages/envoy/internal/dispatch/example/precision.go"
	graph := plantedWritePathGraph(t, map[string]string{
		path: `package example

import "github.com/sjawhar/envoy/internal/dispatch/graphstore"

type callHolder struct{ run func() }

type dataHolder struct{ run func() }

func actual() { graphstore.Write(ctx, tx, nil, nil) }
func quiet()  {}

// keep is the one helper both values pass through.
func keep(v any) any { return v }

func first(v callHolder)  { v.run() }
func second(v dataHolder) { v.run() }

func wire() {
	first(keep(callHolder{run: actual}).(callHolder))
	second(keep(dataHolder{run: quiet}).(dataHolder))
}
`,
		"packages/envoy/internal/dispatch/example/db.go": plantedDatabase("example"),
	})
	if !plantedFunction(t, graph, path, "first").graph {
		t.Fatal("the writer's own holder lost its graph-writing callback")
	}
	second := plantedFunction(t, graph, path, "second")
	if names := calleeNames(second); second.graph || !slices.Equal(names, []string{"quiet"}) {
		t.Fatalf("the unrelated holder's call reaches %v (graph %v); want only quiet", names, second.graph)
	}
	writes, _, failures := discoverMapWrites(writePathFixtureRoot(t), graph)
	if len(failures) != 0 {
		t.Fatal(failures)
	}
	for _, write := range writes {
		if write.function == "second" {
			t.Errorf("the unrelated holder's call became a graph write: %v", write)
		}
	}
	requireUnmappedWrite(t, writes, "example/precision.go", "actual", "graphstore.Write#1")
}

func TestWritePathMapFollowsSourceValuesAndRegisteredDrains(t *testing.T) {
	t.Parallel()
	graph := plantedWritePathGraph(t, map[string]string{
		"packages/envoy/internal/dispatch/store/queue.go": "package store\n\ntype Pool struct{}\n",
		"packages/envoy/internal/dispatch/refs/queue.go": `package refs

import "fmt"

type OwedQueue struct{ table string }

var Forms = OwedQueue{table: "forms_work"}
var Renamed = OwedQueue{table: "unusually_named_work"}
var NotGraph = OwedQueue{table: "non_graph_work"}

func (q OwedQueue) query() string {
	return fmt.Sprintf("select id from %s where owed_at is not null order by id limit 10", q.table)
}

func List(db DB, queue OwedQueue) Rows { return db.Query(ctx, queue.query()) }
`,
		"packages/envoy/internal/dispatch/refs/db.go": plantedDatabase("refs"),
		"packages/envoy/internal/dispatch/docs/drain.go": `package docs

import (
	gs "github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var pool store.Pool

var db refs.DB

type registration struct{ queue refs.OwedQueue }

func register(q refs.OwedQueue) registration { return registration{queue: q} }

func registrations() []registration {
	return []registration{register(refs.Forms), register(refs.Renamed)}
}

func Run() {
	for _, drain := range registrations() {
		drainGraph(drain.queue)
	}
}

func drainGraph(queue refs.OwedQueue) {
	for _, row := range refs.List(db, queue) {
		writeRow(row)
	}
}

func writeRow(row refs.Row) { gs.Write(ctx, tx, row) }

func unrelated() {
	for _, row := range refs.List(db, refs.NotGraph) {
		display(row)
	}
}

func display(refs.Row) {}
`,
		"packages/envoy/internal/dispatch/docs/db.go": plantedDatabase("docs"),
	})
	queues, failures := graph.queues()
	if len(failures) != 0 {
		t.Fatalf("queue scan failed: %v", failures)
	}
	for _, table := range []string{"forms_work", "unusually_named_work"} {
		if !queues[table]["owed_at"] {
			t.Errorf("registered graph drain lost %s: %v", table, queues)
		}
	}
	if queues["non_graph_work"] != nil {
		t.Fatalf("a non-graph drain became a graph queue: %v", queues)
	}
}

func TestWritePathMapReadsComposedSQLAndPackageDeclarations(t *testing.T) {
	t.Parallel()
	graph := plantedWritePathGraph(t, map[string]string{
		"packages/envoy/internal/dispatch/constants/table.go": "package constants\n\nconst Table = \"graph_added\"\n",
		"packages/envoy/internal/dispatch/example/write.go": `package example

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/constants"
)

var first, second = "insert into graph_one values (1)", "update graph_two set state = 'live'"

func table() string { return constants.Table }

func write() {
	query := fmt.Sprintf("insert into %s values (1)", table())
	use(query)
}

func use(...any) {}
`,
	})
	writes, failures := graph.candidates()
	if len(failures) != 0 {
		t.Fatal(failures)
	}
	var got []string
	for _, write := range writes {
		got = append(got, write.function+":"+write.verb+" "+write.table)
	}
	for _, want := range []string{
		"first, second:insert into graph_one",
		"first, second:update graph_two",
		"write:insert into graph_added",
	} {
		if !slices.Contains(got, want) {
			t.Errorf("missing %s from %v", want, got)
		}
	}
}

func TestWritePathMapMigrationAndTriggerDiscovery(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	directory := filepath.Join(root, filepath.FromSlash(storeMigrations))
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	migration := `insert into graph_added values (1);
	create function public.owe_renamed() returns trigger language plpgsql as $work$
	begin insert into unusually_named_work (owed_at) values (now()); return new; end;
	$work$;`
	if err := os.WriteFile(filepath.Join(directory, "20261208000000_work.up.sql"), []byte(migration), 0600); err != nil {
		t.Fatal(err)
	}
	writes, err := mapMigrationWrites(root, map[string]map[string]bool{"unusually_named_work": {"owed_at": true}})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, write := range writes {
		got = append(got, write.kind+":"+write.function+":"+write.table)
	}
	if !slices.Contains(got, "migration:-:") || !slices.Contains(got, "trigger:owe_renamed:unusually_named_work") {
		t.Fatalf("lost a migration or qualified, tagged trigger: %v", got)
	}
}

func TestWritePathMapIndexRejectsItsNegativeControls(t *testing.T) {
	t.Parallel()
	write := mappedGraphWrite{kind: "call", file: "api/example.go", function: "server.writeExample", write: "graphstore.Write#1", line: 12}
	quote := "`writeExample` (`api/example.go:12`)"
	text := []byte("| W1 | " + quote + " | Writes graph facts. | Takes the owner lock. |\n" +
		"| W2 | `elsewhere` (`api/elsewhere.go:4`) | Writes graph facts. | Takes the owner lock. |\n" +
		"| W3 | `writeExample` (`api/example.go:12`) | No database write; an explicit non-writer. | Read only. |\n")
	line := func(row, quote string) []byte {
		return []byte(strings.Join([]string{write.kind, write.file, write.function, write.write, row, quote}, "\t") + "\n")
	}
	if _, failures := validateWritePathMap([]mappedGraphWrite{write}, text, line("W1", quote)); len(failures) != 0 {
		t.Fatalf("valid evidence was refused: %v", failures)
	}
	for _, control := range []struct {
		name   string
		writes []mappedGraphWrite
		index  []byte
		want   string
	}{
		{"unmapped call", []mappedGraphWrite{write}, nil, "api/example.go:12 server.writeExample"},
		{"stale line", nil, line("W1", quote), "write-path-map-index.txt:1: stale index line"},
		{"unrelated row", []mappedGraphWrite{write}, line("W2", "`elsewhere` (`api/elsewhere.go:4`)"), "quote must name its writer's file api/example.go and function/migration server.writeExample"},
		{"invented quote", []mappedGraphWrite{write}, line("W1", quote+" invented words"), "quote does not occur byte-for-byte in row W1"},
		{"non-writing row", []mappedGraphWrite{write}, line("W3", quote), "row W3 says its path writes nothing"},
		{"duplicate", []mappedGraphWrite{write}, append(line("W1", quote), line("W1", quote)...), "duplicate write"},
		{"malformed", []mappedGraphWrite{write}, []byte("call\tapi/example.go\n"), "six tab-separated fields"},
	} {
		t.Run(control.name, func(t *testing.T) {
			_, failures := validateWritePathMap(control.writes, text, control.index)
			shown := fmt.Sprint(failures)
			if !strings.Contains(shown, control.want) {
				t.Fatalf("control did not fail at %q: %s", control.want, shown)
			}
		})
	}
}

func TestWritePathMapCountsAllOccurrencesAndCopies(t *testing.T) {
	t.Parallel()
	graph := plantedWritePathGraph(t, map[string]string{
		"packages/envoy/internal/dispatch/example/work.go": `package example

import (
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

func drain(q DB) {
	for {
		ids := read(q)
		if len(ids) == 0 {
			return
		}
		writeRows(ids)
	}
}

func read(q DB) []string {
	rows := q.Query(ctx, "select id from work_rows where owed_at is not null order by id limit 10")
	return collect(rows)
}

func collect(Rows) []string { return nil }

func writeRows(ids []string) { graphstore.Write(ctx, tx, ids) }

func mutate(q DB) {
	q.Exec(ctx, "update work_rows set unrelated = 1")
	q.Exec(ctx, "update work_rows set owed_at = now()")
}

func copyRows(q DB, table string) { q.CopyFrom(ctx, pgx.Identifier{"public", table}, nil, nil) }

func seed(q DB) {
	table := "work_rows"
	copyRows(q, table)
}
`,
		"packages/envoy/internal/dispatch/example/db.go": plantedDatabase("example"),
	})
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(storeMigrations)), 0700); err != nil {
		t.Fatal(err)
	}
	writes, queues, failures := discoverMapWrites(root, graph)
	if len(failures) != 0 {
		t.Fatal(failures)
	}
	if !queues["work_rows"]["owed_at"] {
		t.Fatalf("an unregistered CLI batch loop lost its work source: %v", queues)
	}
	var got []string
	for _, write := range writes {
		got = append(got, write.function+":"+write.write)
	}
	for _, want := range []string{"mutate:update work_rows#2", "seed:copy into work_rows#1"} {
		if !slices.Contains(got, want) {
			t.Errorf("missing %s from %v", want, got)
		}
	}
	for _, unwanted := range []string{"mutate:update work_rows#1", "copyRows:copy into work_rows#1", "seed:copy into public#1"} {
		if slices.Contains(got, unwanted) {
			t.Errorf("wrong source attribution %s in %v", unwanted, got)
		}
	}
}

func TestWritePathMapScalarDebtComesFromRecordedWork(t *testing.T) {
	t.Parallel()
	for _, recorder := range []struct{ name, statement, verb string }{
		{"insert", "insert into scalar_work (id, owed_at) values (1, now()) returning owed_at", "insert into"},
		{"update", "update scalar_work set owed_at = now() where id = 1 returning owed_at", "update"},
	} {
		t.Run(recorder.name, func(t *testing.T) {
			graph := plantedWritePathGraph(t, map[string]string{
				"packages/envoy/internal/dispatch/example/debt.go": fmt.Sprintf(`package example

import "github.com/sjawhar/envoy/internal/dispatch/graphstore"

var recorded, cursor, build any

func record(q DB) {
	q.QueryRow(ctx, %q).Scan(&recorded)
	graphstore.Write(ctx, tx, nil, nil)
}

func drain(q DB) {
	q.QueryRow(ctx, "select owed_at, event_id from scalar_work where id = 1").Scan(&recorded, &cursor)
	graphstore.Write(ctx, tx, nil, nil)
	q.Exec(ctx, "update scalar_work set owed_at = null where owed_at = $1", recorded)
}

func fleet(q DB) {
	q.QueryRow(ctx, "select build from fleet_metadata where live_until > now()").Scan(&build)
	graphstore.Write(ctx, tx, nil, nil)
}
`, recorder.statement),
				"packages/envoy/internal/dispatch/example/db.go": plantedDatabase("example"),
			})
			writes, queues, failures := discoverMapWrites(writePathFixtureRoot(t), graph)
			if len(failures) != 0 {
				t.Fatal(failures)
			}
			if !queues["scalar_work"]["owed_at"] || !queues["scalar_work"]["event_id"] {
				t.Fatalf("lost the recorded debt or cursor: %v", queues)
			}
			if queues["fleet_metadata"] != nil {
				t.Fatalf("fleet metadata became a work item or persisted debt: %v", queues)
			}
			requireUnmappedWrite(t, writes, "example/debt.go", "record", recorder.verb+" scalar_work#1")
			requireUnmappedWrite(t, writes, "example/debt.go", "drain", "update scalar_work#1")
		})
	}
}

func TestWritePathMapReportsUnresolvedScalarSources(t *testing.T) {
	t.Parallel()
	graph := plantedWritePathGraph(t, map[string]string{
		"packages/envoy/internal/dispatch/example/unresolved.go": `package example

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

var id any

func drain(q DB, table string) {
	q.QueryRow(ctx, fmt.Sprintf("select id from %s where owed_at is not null", table)).Scan(&id)
	graphstore.Write(ctx, tx, nil, nil)
}
`,
		"packages/envoy/internal/dispatch/example/db.go": plantedDatabase("example"),
	})
	candidates, failures := graph.candidates()
	if len(failures) != 0 {
		t.Fatal(failures)
	}
	_, failures = graph.graphQueues(candidates)
	shown := fmt.Sprint(failures)
	for _, want := range []string{"example/unresolved.go", "drain", "unresolved scalar read that could supply graph work"} {
		if !strings.Contains(shown, want) {
			t.Errorf("lost %q in %s", want, shown)
		}
	}
}

func writePathFixtureRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(storeMigrations)), 0700); err != nil {
		t.Fatal(err)
	}
	return root
}

func requireUnmappedWrite(t *testing.T, writes []mappedGraphWrite, file, function, write string) {
	t.Helper()
	if !slices.ContainsFunc(writes, func(found mappedGraphWrite) bool {
		return found.file == file && found.function == function && found.write == write
	}) {
		t.Fatalf("missing %s %s %s from %v", file, function, write, writes)
	}
	// The evidence is frozen and empty. Discovering a producer must therefore
	// fail reconciliation, not merely return an interesting parser result.
	_, failures := validateWritePathMap(writes, nil, nil)
	shown := fmt.Sprint(failures)
	for _, wanted := range []string{"unmapped graph write", file, function, write} {
		if !strings.Contains(shown, wanted) {
			t.Errorf("frozen evidence did not reject %q: %s", wanted, shown)
		}
	}
}

// An init-registered callback reaches a writer through a downstream interface,
// and SQL in a package that never imports graphstore is still read.
func TestWritePathMapCallGraphKeepsRegisteredCallbacksAndOutsideSQL(t *testing.T) {
	t.Parallel()
	graph := plantedWritePathGraph(t, map[string]string{
		"packages/envoy/internal/dispatch/graphstore/writer.go": "package graphstore\n\nfunc Write() {}\n",
		"packages/envoy/registry/registry.go": `package registry

type Step interface{ Run() }

var step Step

func Set(s Step) { step = s }
func Drain()     { step.Run() }
`,
		"packages/envoy/registration/register.go": `package registration

import (
	gs "github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/registry"
)

type work struct{}

func (work) Run() { gs.Write() }

func init() { registry.Set(work{}) }
`,
		"packages/envoy/cmd/service/main.go": `package main

import (
	_ "github.com/sjawhar/envoy/registration"
	"github.com/sjawhar/envoy/registry"
)

func main() { registry.Drain() }
`,
		"packages/envoy/sqlparts/table.go": "package sqlparts\n\nconst Table = \"graph_outside\"\n",
		"packages/envoy/outside/sql.go": `package outside

import (
	"fmt"

	"github.com/sjawhar/envoy/registry"
	"github.com/sjawhar/envoy/sqlparts"
)

type quiet struct{}

func (quiet) Run() {}

var db DB

func Configure()    { registry.Set(quiet{}) }
func table() string { return sqlparts.Table }
func Put()          { db.Exec(ctx, fmt.Sprintf("insert into %s values (1)", table())) }
func Direct()       { db.Exec(ctx, "update graph_direct set value = 1") }
`,
		"packages/envoy/outside/db.go": plantedDatabase("outside"),
	})
	if !plantedFunction(t, graph, "packages/envoy/registry/registry.go", "Drain").graph {
		t.Fatal("the downstream interface lost the init-registered writer")
	}
	if plantedFunction(t, graph, "packages/envoy/outside/sql.go", "Configure").graph {
		t.Fatal("registering a quiet step became a graph write")
	}
	writes, _, failures := discoverMapWrites(writePathFixtureRoot(t), graph)
	if len(failures) != 0 {
		t.Fatal(failures)
	}
	requireUnmappedWrite(t, writes, "packages/envoy/registration/register.go", "work.Run", "gs.Write#1")
	requireUnmappedWrite(t, writes, "packages/envoy/outside/sql.go", "Put", "insert into graph_outside#1")
	requireUnmappedWrite(t, writes, "packages/envoy/outside/sql.go", "Direct", "update graph_direct#1")
}

func requireSourceFault(t *testing.T, writes []mappedGraphWrite, failures []error, file, detail string) {
	t.Helper()
	// Freeze valid evidence for the unchanged graph-writing drain. A producer
	// fault must fail source discovery even though this evidence still matches.
	quote := "`drain` (`" + file + "`)"
	text := []byte("| W1 | " + quote + " | Writes graph facts. | Holds the owner. |\n")
	index := []byte("call\t" + file + "\tdrain\tgraphstore.Write#1\tW1\t" + quote + "\n")
	if _, invalid := validateWritePathMap(writes, text, index); len(invalid) != 0 {
		t.Fatalf("frozen drain evidence unexpectedly changed: %v", invalid)
	}
	shown := fmt.Sprint(failures)
	if len(failures) == 0 || !strings.Contains(shown, file) || !strings.Contains(shown, detail) {
		t.Fatalf("source discovery did not reject %s %q: %v", file, detail, failures)
	}
}

// plantedDrain is a graph-writing drain over the rows query selects.
func plantedDrain(query string) string {
	return fmt.Sprintf(`package example

import "github.com/sjawhar/envoy/internal/dispatch/graphstore"

func drain(q DB) {
	for _, row := range q.Query(ctx, %q) {
		graphstore.Write(ctx, tx, row)
	}
}
`, query)
}

func TestWritePathMapFollowsCTEAndDerivedWorkColumns(t *testing.T) {
	t.Parallel()
	for _, query := range []string{
		"with pending as (select id, owed_at as ready from work_rows) select id from pending where ready is not null",
		"with pending(item, ready) as (select id, owed_at from work_rows) select item from pending order by ready",
		"with pending(\"Item\", \"Ready\") as (select id, owed_at from work_rows) select \"Item\" from pending where \"Ready\" is not null",
		"select work.item from (select id as item, owed_at as ready from work_rows) work where work.ready is not null",
		"with pending as (select id, owed_at as ready from work_rows), picked as (select id, ready as due from pending) select id from picked where due is not null",
	} {
		t.Run(query, func(t *testing.T) {
			graph := plantedWritePathGraph(t, map[string]string{
				"packages/envoy/internal/dispatch/example/lineage.go": plantedDrain(query) + `
func owe(q DB) { q.Exec(ctx, "update work_rows set owed_at = now()") }
`,
				"packages/envoy/internal/dispatch/example/db.go": plantedDatabase("example"),
			})
			writes, queues, failures := discoverMapWrites(writePathFixtureRoot(t), graph)
			if len(failures) != 0 {
				t.Fatal(failures)
			}
			if !queues["work_rows"]["owed_at"] {
				t.Fatalf("the outer selector lost its base column: %v", queues)
			}
			requireUnmappedWrite(t, writes, "example/lineage.go", "owe", "update work_rows#1")
		})
	}
	t.Run("unresolved required projection", func(t *testing.T) {
		graph := plantedWritePathGraph(t, map[string]string{
			"packages/envoy/internal/dispatch/example/unknown_lineage.go": plantedDrain(
				"with pending as (select id, mystery() as ready from work_rows) select id from pending where ready is not null"),
			"packages/envoy/internal/dispatch/example/db.go": plantedDatabase("example"),
		})
		writes, _, failures := discoverMapWrites(writePathFixtureRoot(t), graph)
		requireSourceFault(t, writes, failures, "example/unknown_lineage.go", "unresolved work-column lineage")
	})
}

func writePathMigration(t *testing.T, root, name, sql string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(storeMigrations), name), []byte(sql), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestWritePathMapFollowsSQLWorkFunctions(t *testing.T) {
	t.Parallel()
	makeGraph := func(t *testing.T) *mapSourceGraph {
		return plantedWritePathGraph(t, map[string]string{
			"packages/envoy/internal/dispatch/example/sql_work.go": plantedDrain("select id from work_items() where ready is not null") + `
func owe(q DB) { q.Exec(ctx, "update sql_work set owed_at = now()") }
`,
			"packages/envoy/internal/dispatch/example/db.go": plantedDatabase("example"),
		})
	}
	t.Run("isolated table-returning function", func(t *testing.T) {
		root := writePathFixtureRoot(t)
		writePathMigration(t, root, "20261208000000_work.up.sql", `create function public.work_items()
			returns table (id uuid, ready timestamptz) language sql as $work$
			select id, owed_at from sql_work where enabled is true
			$work$;`)
		writes, queues, failures := discoverMapWrites(root, makeGraph(t))
		if len(failures) != 0 {
			t.Fatal(failures)
		}
		if !queues["sql_work"]["owed_at"] || !queues["sql_work"]["enabled"] {
			t.Fatalf("lost function work or outer selector lineage: %v", queues)
		}
		requireUnmappedWrite(t, writes, "example/sql_work.go", "owe", "update sql_work#1")
	})
	for _, defect := range []string{"recursive", "ambiguous"} {
		t.Run(defect, func(t *testing.T) {
			root := writePathFixtureRoot(t)
			body := "select id, ready from work_items()"
			if defect == "ambiguous" {
				body = "select id, owed_at from sql_work"
			}
			writePathMigration(t, root, "20261208000000_work.up.sql",
				"create function work_items() returns table (id uuid, ready timestamptz) language sql as $$ "+body+" $$;")
			if defect == "ambiguous" {
				writePathMigration(t, root, "20261208000001_other.up.sql",
					"create function work_items() returns table (id uuid, ready timestamptz) language sql as $$ select id, marked_at from other_work $$;")
			}
			writes, _, failures := discoverMapWrites(root, makeGraph(t))
			requireSourceFault(t, writes, failures, "example/sql_work.go", defect+" SQL work function")
		})
	}
	t.Run("real decisions documents predicate", func(t *testing.T) {
		root := writePathFixtureRoot(t)
		const migration = "20261117093337_decisions_documents.up.sql"
		source, err := os.ReadFile(filepath.Join(repositoryRoot(t), filepath.FromSlash(storeMigrations), migration))
		if err != nil {
			t.Fatal(err)
		}
		writePathMigration(t, root, migration, string(source))
		graph := plantedWritePathGraph(t, map[string]string{
			"packages/envoy/internal/dispatch/example/decisions_work.go": plantedDrain("select id from decisions_documents()") + `
func owe(q DB) { q.Exec(ctx, "update artifacts set role = 'decisions'") }
`,
			"packages/envoy/internal/dispatch/example/db.go": plantedDatabase("example"),
		})
		writes, queues, failures := discoverMapWrites(root, graph)
		if len(failures) != 0 {
			t.Fatal(failures)
		}
		for _, column := range []string{"issue_key", "kind", "role", "slug"} {
			if !queues["artifacts"][column] {
				t.Errorf("decisions_documents lost artifacts.%s: %v", column, queues)
			}
		}
		if queues["artifact_retirements"] != nil || queues["artifact_versions"] != nil {
			t.Errorf("a scalar retirement lookup became a work queue: %v", queues)
		}
		requireUnmappedWrite(t, writes, "example/decisions_work.go", "owe", "update artifacts#1")
	})
}

func TestWritePathMapCopyGettersAndUnknownTargets(t *testing.T) {
	t.Parallel()
	const prefix = `package example

import (
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

func drain(q DB) {
	for _, row := range q.Query(ctx, "select id from work_rows where owed_at is not null") {
		graphstore.Write(ctx, tx, row)
	}
}
`
	t.Run("getters and forwarding", func(t *testing.T) {
		graph := plantedWritePathGraph(t, map[string]string{
			"packages/envoy/internal/dispatch/example/copy.go": prefix + `
func table() string { return "work_rows" }

func identifier() pgx.Identifier { return pgx.Identifier{"public", table()} }

func copyRows(q DB, table string) { q.CopyFrom(ctx, pgx.Identifier{"public", table}, nil, nil) }

func relay(q DB, table string) { copyRows(q, table) }

func seed(q DB) {
	q.CopyFrom(ctx, pgx.Identifier{table()}, nil, nil)
	q.CopyFrom(ctx, identifier(), nil, nil)
	relay(q, table())
}
`,
			"packages/envoy/internal/dispatch/example/db.go": plantedDatabase("example"),
		})
		writes, _, failures := discoverMapWrites(writePathFixtureRoot(t), graph)
		if len(failures) != 0 {
			t.Fatal(failures)
		}
		for occurrence := 1; occurrence <= 3; occurrence++ {
			requireUnmappedWrite(t, writes, "example/copy.go", "seed", fmt.Sprintf("copy into work_rows#%d", occurrence))
		}
		for _, write := range writes {
			if write.kind == "copy" && write.function != "seed" {
				t.Errorf("generic forwarding/getter acquired a producer row: %v", write)
			}
		}
	})
	t.Run("unresolved runtime identifier", func(t *testing.T) {
		graph := plantedWritePathGraph(t, map[string]string{
			"packages/envoy/internal/dispatch/example/copy.go": prefix + `
var runtimeConfig string

func runtimeConfiguredCopy(q DB) { q.CopyFrom(ctx, pgx.Identifier{runtimeConfig}, nil, nil) }
`,
			"packages/envoy/internal/dispatch/example/db.go": plantedDatabase("example"),
		})
		writes, _, failures := discoverMapWrites(writePathFixtureRoot(t), graph)
		requireSourceFault(t, writes, failures, "example/copy.go", "unresolved graph/queue COPY table")
		if !strings.Contains(fmt.Sprint(failures), "runtimeConfiguredCopy") {
			t.Fatal("COPY diagnostic lost its producer function")
		}
	})
}

func TestWritePathMapConstrainsMethodReceivers(t *testing.T) {
	t.Parallel()
	graph := plantedWritePathGraph(t, map[string]string{
		"packages/envoy/internal/dispatch/docs/receivers.go": `package docs

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

type WriteStep func()

type Ledger struct{ queue []WriteStep }

func (l *Ledger) Queue(step WriteStep) { l.queue = append(l.queue, step) }

func runQueue(steps []WriteStep) {
	for _, step := range steps {
		step()
	}
}

func (l *Ledger) Commit(ctx context.Context) { runQueue(l.queue) }

func proper() {
	l := &Ledger{}
	l.Queue(func() { graphstore.Write(ctx, tx, nil, nil) })
	l.Commit(ctx)
}

func external(tx pgx.Tx) { tx.Commit(ctx) }

func compactionCandidates(q DB) Rows {
	return q.Query(ctx, "select id from doc_compaction_owed where ready is not null")
}

func compact(q DB) {
	for _, row := range compactionCandidates(q) {
		tx, err := q.Begin(ctx)
		if err != nil {
			return
		}
		tx.Exec(ctx, "delete from doc_compaction_owed where id = $1", row)
		tx.Commit(ctx)
	}
}

func owe(q DB) { q.Exec(ctx, "insert into doc_compaction_owed (id) values (1)") }
`,
		"packages/envoy/internal/dispatch/docs/db.go": plantedDatabase("docs"),
		"packages/envoy/internal/dispatch/refs/receivers.go": `package refs

import (
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

type Batch struct{}

type BlockIndexing struct{}

func (BlockIndexing) Queue(batch *Batch) { graphstore.QueueNodes(batch, nil) }

func external(b *pgx.Batch) { b.Queue("select 1") }
`,
	})
	var ledgerCommit, runQueue *mapSourceFunction
	for _, fn := range graph.functions {
		if fn.name == "Ledger.Commit" {
			ledgerCommit = fn
		}
		if fn.name == "runQueue" {
			runQueue = fn
		}
		if fn.name != "external" && fn.name != "compact" {
			continue
		}
		ast.Inspect(fn.body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			selector, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || selector.Sel.Name != "Commit" && selector.Sel.Name != "Queue" {
				return true
			}
			if targets := graph.callTargets(fn.file, call); len(targets) != 0 {
				t.Errorf("%s borrowed incompatible methods: %v", fn.name, targets)
			}
			return true
		})
	}
	if ledgerCommit == nil || !ledgerCommit.graph || runQueue == nil || !runQueue.graph {
		t.Fatal("receiver precision lost Ledger.Commit -> runQueue -> queued graph callback")
	}
	writes, queues, failures := discoverMapWrites(writePathFixtureRoot(t), graph)
	if len(failures) != 0 {
		t.Fatal(failures)
	}
	if queues["doc_compaction_owed"] != nil {
		t.Fatalf("an incompatible Commit invented compaction graph work: %v", queues)
	}
	requireUnmappedWrite(t, writes, "docs/receivers.go", "proper", "graphstore.Write#1")
	fakeQuote := "`owe` (`docs/receivers.go`)"
	fakeMap := []byte("| W1 | " + fakeQuote + " | Writes compaction graph work. | Holds its owner. |\n")
	fakeIndex := []byte("sql\tdocs/receivers.go\towe\tinsert into doc_compaction_owed#1\tW1\t" + fakeQuote + "\n")
	_, invalid := validateWritePathMap(writes, fakeMap, fakeIndex)
	if !strings.Contains(fmt.Sprint(invalid), "stale index line") {
		t.Fatalf("frozen evidence accepted invented compaction graph work: %v", invalid)
	}
}

// plantedCallGraphAt reports whether the typed call graph says the one call of
// callee in fn may reach a graph writer. A writer in a branch that the resolver
// prunes does not mark the call of the function that holds that branch.
func plantedCallGraphAt(t *testing.T, graph *mapSourceGraph, fn *mapSourceFunction, callee string) bool {
	t.Helper()
	var matched *ast.CallExpr
	ast.Inspect(fn.body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		name, ok := call.Fun.(*ast.Ident)
		if !ok || name.Name != callee {
			return true
		}
		if matched != nil {
			t.Fatalf("multiple calls to %s in %s", callee, fn.name)
		}
		matched = call
		return true
	})
	if matched == nil {
		t.Fatalf("no call to %s in %s", callee, fn.name)
	}
	return graph.typed.graphAt[matched]
}

func TestWritePathMapGlobalCaptureKeepsWriterContext(t *testing.T) {
	t.Parallel()
	const path = "packages/envoy/internal/dispatch/example/global_capture.go"
	graph := plantedWritePathGraph(t, map[string]string{
		path: `package example

import "github.com/sjawhar/envoy/internal/dispatch/graphstore"

type holder struct{ f func() }

var shared holder

func register(p *holder, h func()) { p.f = h }

func write() { graphstore.Write(ctx, tx, nil, nil) }
func quiet() {}

func install(cb func(), store bool) {
	name := "drain"
	set := func() { register(&shared, cb) }
	run := func() {
		println(name)
		shared.f()
	}
	if store {
		set()
	} else {
		run()
	}
}

func arm()   { install(write, true) }
func drain() { install(quiet, false) }
`,
		"packages/envoy/internal/dispatch/example/db.go": plantedDatabase("example"),
	})
	drain := plantedFunction(t, graph, path, "drain")
	if !drain.graph {
		t.Fatal("drain lost the graph writer stored into shared by arm")
	}
	if names := calleeNames(drain); !slices.Contains(names, "write") {
		t.Fatalf("drain calls %v; want write from shared.f", names)
	}
}

func TestWritePathMapNilReturnChainPrunesDeadBranch(t *testing.T) {
	t.Parallel()
	const path = "packages/envoy/internal/dispatch/example/nil_chain.go"
	graph := plantedWritePathGraph(t, map[string]string{
		path: `package example

import "github.com/sjawhar/envoy/internal/dispatch/graphstore"

func write() { graphstore.Write(ctx, tx, nil, nil) }

func level2() error { return nil }
func level1() error { return level2() }
func level0() error { return level1() }

func whenSet() {
	if level0() != nil {
		write()
	}
}

func whenNil() {
	if level0() == nil {
		write()
	}
}

func runSet() { whenSet() }
func runNil() { whenNil() }
`,
		"packages/envoy/internal/dispatch/example/db.go": plantedDatabase("example"),
	})
	if plantedCallGraphAt(t, graph, plantedFunction(t, graph, path, "runSet"), "whenSet") {
		t.Error("an always-nil return chain failed to prune its != nil branch")
	}
	if !plantedCallGraphAt(t, graph, plantedFunction(t, graph, path, "runNil"), "whenNil") {
		t.Error("an always-nil return chain dropped its == nil branch")
	}
}

func TestWritePathMapMixedNilReturnKeepsBothBranches(t *testing.T) {
	t.Parallel()
	const path = "packages/envoy/internal/dispatch/example/mixed_nil.go"
	graph := plantedWritePathGraph(t, map[string]string{
		path: `package example

import "github.com/sjawhar/envoy/internal/dispatch/graphstore"

type fault struct{}

func (*fault) Error() string { return "fault" }

var fail bool

func write() { graphstore.Write(ctx, tx, nil, nil) }

func level1() error {
	if fail {
		return &fault{}
	}
	return nil
}

func level0() error { return level1() }

func whenSet() {
	if level0() != nil {
		write()
	}
}

func whenNil() {
	if level0() == nil {
		write()
	}
}

func runSet() { whenSet() }
func runNil() { whenNil() }
`,
		"packages/envoy/internal/dispatch/example/db.go": plantedDatabase("example"),
	})
	if !plantedCallGraphAt(t, graph, plantedFunction(t, graph, path, "runSet"), "whenSet") {
		t.Error("a mixed nil/non-nil return chain pruned its != nil branch")
	}
	if !plantedCallGraphAt(t, graph, plantedFunction(t, graph, path, "runNil"), "whenNil") {
		t.Error("a mixed nil/non-nil return chain pruned its == nil branch")
	}
}

func TestWritePathMapRecursiveNilReturnStaysUnknown(t *testing.T) {
	t.Parallel()
	const path = "packages/envoy/internal/dispatch/example/recursive_nil.go"
	graph := plantedWritePathGraph(t, map[string]string{
		path: `package example

import "github.com/sjawhar/envoy/internal/dispatch/graphstore"

var retry bool

func write() { graphstore.Write(ctx, tx, nil, nil) }

func loop() error {
	if retry {
		return loop()
	}
	return nil
}

func whenSet() {
	if loop() != nil {
		write()
	}
}

func whenNil() {
	if loop() == nil {
		write()
	}
}

func runSet() { whenSet() }
func runNil() { whenNil() }
`,
		"packages/envoy/internal/dispatch/example/db.go": plantedDatabase("example"),
	})
	if !plantedCallGraphAt(t, graph, plantedFunction(t, graph, path, "runSet"), "whenSet") {
		t.Error("a self-recursive return pruned its != nil branch instead of staying unknown")
	}
	if !plantedCallGraphAt(t, graph, plantedFunction(t, graph, path, "runNil"), "whenNil") {
		t.Error("a self-recursive return pruned its == nil branch instead of staying unknown")
	}
}

func TestWritePathMapForwardedNilParameterPrunesDeadBranch(t *testing.T) {
	t.Parallel()
	const path = "packages/envoy/internal/dispatch/example/forwarded_nil.go"
	graph := plantedWritePathGraph(t, map[string]string{
		path: `package example

import "github.com/sjawhar/envoy/internal/dispatch/graphstore"

func write() { graphstore.Write(ctx, tx, nil, nil) }

func id(err error) error { return err }

func whenSet() {
	if id(nil) != nil {
		write()
	}
}

func whenNil() {
	if id(nil) == nil {
		write()
	}
}

func runSet() { whenSet() }
func runNil() { whenNil() }
`,
		"packages/envoy/internal/dispatch/example/db.go": plantedDatabase("example"),
	})
	if plantedCallGraphAt(t, graph, plantedFunction(t, graph, path, "runSet"), "whenSet") {
		t.Error("a forwarded nil parameter failed to prune its != nil branch")
	}
	if !plantedCallGraphAt(t, graph, plantedFunction(t, graph, path, "runNil"), "whenNil") {
		t.Error("a forwarded nil parameter dropped its == nil branch")
	}
}

func TestWritePathMapInterfaceNilChannelMethodPrunesDeadBranch(t *testing.T) {
	t.Parallel()
	const path = "packages/envoy/internal/dispatch/example/interface_nil.go"
	graph := plantedWritePathGraph(t, map[string]string{
		path: `package example

import "github.com/sjawhar/envoy/internal/dispatch/graphstore"

type signal interface{ Done() <-chan struct{} }

type never struct{}

func (never) Done() <-chan struct{} { return nil }

func empty() signal { return never{} }

func write() { graphstore.Write(ctx, tx, nil, nil) }

func whenSet() {
	if empty().Done() != nil {
		write()
	}
}

func whenNil() {
	if empty().Done() == nil {
		write()
	}
}

func runSet() { whenSet() }
func runNil() { whenNil() }
`,
		"packages/envoy/internal/dispatch/example/db.go": plantedDatabase("example"),
	})
	if plantedCallGraphAt(t, graph, plantedFunction(t, graph, path, "runSet"), "whenSet") {
		t.Error("a concrete interface method returning a nil channel failed to prune its != nil branch")
	}
	if !plantedCallGraphAt(t, graph, plantedFunction(t, graph, path, "runNil"), "whenNil") {
		t.Error("a concrete interface method returning a nil channel dropped its == nil branch")
	}
}

func TestWritePathMapReconvergentNilReturnChainMemoizes(t *testing.T) {
	t.Parallel()
	const path = "packages/envoy/internal/dispatch/example/reconvergent_nil.go"
	var source strings.Builder
	source.WriteString(`package example

import "github.com/sjawhar/envoy/internal/dispatch/graphstore"

var retry bool

func write() { graphstore.Write(ctx, tx, nil, nil) }

func whenSet() {
	if level0() != nil {
		write()
	}
}

func whenNil() {
	if level0() == nil {
		write()
	}
}

func runSet() { whenSet() }
func runNil() { whenNil() }
`)
	const levels = 48
	for i := range levels {
		fmt.Fprintf(&source, "func level%d() error {\n\tif retry {\n\t\treturn level%d()\n\t}\n\treturn level%d()\n}\n", i, i+1, i+1)
	}
	fmt.Fprintf(&source, "func level%d() error { return nil }\n", levels)
	graph := plantedWritePathGraph(t, map[string]string{
		path: source.String(),
		"packages/envoy/internal/dispatch/example/db.go": plantedDatabase("example"),
	})
	if plantedCallGraphAt(t, graph, plantedFunction(t, graph, path, "runSet"), "whenSet") {
		t.Error("the 48-level always-nil chain failed to prune its != nil branch")
	}
	if !plantedCallGraphAt(t, graph, plantedFunction(t, graph, path, "runNil"), "whenNil") {
		t.Error("the 48-level always-nil chain dropped its == nil branch")
	}
}
