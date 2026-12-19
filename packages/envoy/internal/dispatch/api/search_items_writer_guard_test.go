//go:build !race

// The guards are static, as lock_level_test.go's are: they read the module's source, so the race
// detector adds nothing to them.

package api

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// searchItemsWrite matches a statement, lower-cased with its whitespace collapsed, that writes
// search_items: an insert, an update, a delete, a merge, a copy or a truncate of it, wherever in the
// statement it sits, a data-modifying common table expression's included. search_items_queue and
// search_items_fill are tables of their own, which the word boundary leaves out.
var searchItemsWrite = regexp.MustCompile(
	`\b(?:insert into|delete from|merge into|copy|truncate(?: table)?)(?: only)? (?:public\.)?(?:"search_items"|search_items\b)` +
		`|\bupdate (?:only )?(?:public\.)?(?:"search_items"|search_items\b)(?: (?:as )?\w+)? set\b`)

// searchItemsLock is the name of the store's one statement for the lock every writer of
// search_items takes (store's lockSearchItemsQuery), and searchItemsLockPackage the module-relative
// directory of the package that declares it: a statement of that name elsewhere, or the lock's SQL
// spelled out, is not that statement.
const (
	searchItemsLock        = "lockSearchItemsQuery"
	searchItemsLockPackage = "internal/dispatch/store"
)

// searchItemsWriterRule is what a writer the guards refuse is told: the rule, and why the word
// counts need it.
const searchItemsWriterRule = "Every writer of search_items takes the search items lock (store.lockSearchItemsQuery) in its\n" +
	"transaction before it writes, and none runs in a person's or an agent's write: a write of an item\n" +
	"writes its row of search_items_queue, which the worker takes under that lock. The word counts the\n" +
	"term picker reads (search_word_counts, kept by triggers on search_items, filled by a walk under the\n" +
	"same lock) are exact only so (packages/envoy/ARCHITECTURE.md, Invariants). Take the lock first, in\n" +
	"the store's own statement, or write a queue row instead."

// searchItemsWriter is one function the lock guard reads, with what its own body does: where it
// writes search_items, where it first names the store's lock statement, and the functions it calls,
// by name, with where. A function value a package-level declaration holds is one too.
type searchItemsWriter struct {
	// where is the function's module-relative file and name.
	where  string
	name   string
	writes []searchItemsWriteSite
	lockAt token.Pos
	calls  map[string][]token.Pos
}

// searchItemsWriteSite is one write of search_items: where it is and what it writes.
type searchItemsWriteSite struct {
	at        token.Pos
	statement string
}

// readSearchItemsWriter reads body, a function's of the file at path in package pkg, for the lock
// guard. inStore says the file is the lock statement's package, where its name is that statement.
func readSearchItemsWriter(path, name string, body ast.Node, pkg string, inStore bool, constants map[string]string) *searchItemsWriter {
	fn := &searchItemsWriter{where: moduleRelative(path) + " " + name, name: name, calls: map[string][]token.Pos{}}
	ast.Inspect(body, func(node ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok {
			if called := searchItemsCalledName(call); called != "" {
				fn.calls[called] = append(fn.calls[called], call.Pos())
			}
		}
		if ident, ok := node.(*ast.Ident); ok && inStore && ident.Name == searchItemsLock {
			if !fn.lockAt.IsValid() {
				fn.lockAt = ident.Pos()
			}
			return false
		}
		if copiesIntoSearchItems(node) {
			fn.writes = append(fn.writes, searchItemsWriteSite{at: node.Pos(), statement: "a copy into search_items"})
			return false
		}
		expression, ok := node.(ast.Expr)
		if !ok {
			return true
		}
		text, ok := literalText(expression, pkg, constants)
		if !ok {
			return true
		}
		if statement := sqlWhitespace.ReplaceAllString(strings.ToLower(text), " "); searchItemsWrite.MatchString(statement) {
			fn.writes = append(fn.writes, searchItemsWriteSite{at: expression.Pos(), statement: statement})
		}
		return false
	})
	return fn
}

// searchItemsCalledName is the name a call calls a function or a method by, or "" for a call of a
// function value of no name.
func searchItemsCalledName(call *ast.CallExpr) string {
	fun := ast.Unparen(call.Fun)
	switch generic := fun.(type) {
	case *ast.IndexExpr:
		fun = ast.Unparen(generic.X)
	case *ast.IndexListExpr:
		fun = ast.Unparen(generic.X)
	}
	switch named := fun.(type) {
	case *ast.Ident:
		return named.Name
	case *ast.SelectorExpr:
		return named.Sel.Name
	}
	return ""
}

// copiesIntoSearchItems reports whether node is the table a copy names, pgx.Identifier{…} whose last
// part is search_items.
func copiesIntoSearchItems(node ast.Node) bool {
	literal, ok := node.(*ast.CompositeLit)
	if !ok {
		return false
	}
	typ, ok := literal.Type.(*ast.SelectorExpr)
	if !ok || typ.Sel.Name != "Identifier" {
		return false
	}
	if pkg, ok := typ.X.(*ast.Ident); !ok || pkg.Name != "pgx" {
		return false
	}
	parts, ok := goStringLiterals(literal)
	return ok && len(parts) > 0 && parts[len(parts)-1] == "search_items"
}

// searchItemsLockOffences reads every function of sources and answers each write of search_items
// that runs outside the search items lock, as "<file> <function>: <statement>", and every function
// it read writing search_items, as "<file> <function>".
//
// A function's writes run under the lock where it names the store's lock statement before its first
// write, or where it is unexported and every call of it in its package comes after its caller named
// the lock, or from a caller whose every call does, to any depth: the store's upsertSearchItems
// writes for the worker's batch and the fill's batch, each of which takes the lock first. An
// exported function that writes must take the lock itself, since a caller outside its package
// cannot. Calls are read by name within a package, so a function a call names could be one of
// several of that name, and each counts as called there; a function only handed as a value is
// called by nobody this scan sees, and must take the lock itself. A function value a package-level
// declaration holds must take the lock itself too.
func searchItemsLockOffences(sources []moduleSource, constants map[string]string) (offences, writers []string) {
	byPackage := map[string][]*searchItemsWriter{}
	for _, source := range sources {
		dir := filepath.Dir(source.path)
		pkg := source.file.Name.Name
		inStore := filepath.ToSlash(filepath.Dir(moduleRelative(source.path))) == searchItemsLockPackage
		for _, declared := range source.file.Decls {
			switch decl := declared.(type) {
			case *ast.FuncDecl:
				if decl.Body != nil {
					byPackage[dir] = append(byPackage[dir], readSearchItemsWriter(source.path, decl.Name.Name, decl.Body, pkg, inStore, constants))
				}
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					values, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for index, value := range values.Values {
						name := values.Names[min(index, len(values.Names)-1)].Name
						ast.Inspect(value, func(node ast.Node) bool {
							literal, ok := node.(*ast.FuncLit)
							if !ok {
								return true
							}
							fn := readSearchItemsWriter(source.path, name, literal.Body, pkg, inStore, constants)
							if len(fn.writes) > 0 {
								writers = append(writers, fn.where)
								if !fn.lockAt.IsValid() || fn.lockAt > fn.writes[0].at {
									offences = append(offences, fn.where+": "+fn.writes[0].statement)
								}
							}
							return false
						})
					}
				}
			}
		}
	}
	for _, functions := range byPackage {
		type callSite struct {
			caller *searchItemsWriter
			at     token.Pos
		}
		callers := map[string][]callSite{}
		for _, fn := range functions {
			for name, sites := range fn.calls {
				for _, at := range sites {
					callers[name] = append(callers[name], callSite{caller: fn, at: at})
				}
			}
		}
		// heldByCallers is whether every call of fn runs under the lock; a function still being read
		// further up the same chain of callers counts as not, so a cycle proves nothing.
		const reading, held, notHeld = 1, 2, 3
		state := map[*searchItemsWriter]int{}
		var heldByCallers func(fn *searchItemsWriter) bool
		heldByCallers = func(fn *searchItemsWriter) bool {
			switch state[fn] {
			case held:
				return true
			case reading, notHeld:
				return false
			}
			state[fn] = reading
			sites := callers[fn.name]
			ok := !ast.IsExported(fn.name) && len(sites) > 0
			for _, site := range sites {
				if !ok {
					break
				}
				if site.caller.lockAt.IsValid() && site.caller.lockAt < site.at {
					continue
				}
				ok = heldByCallers(site.caller)
			}
			state[fn] = notHeld
			if ok {
				state[fn] = held
			}
			return ok
		}
		for _, fn := range functions {
			if len(fn.writes) == 0 {
				continue
			}
			writers = append(writers, fn.where)
			if fn.lockAt.IsValid() && fn.lockAt < fn.writes[0].at {
				continue
			}
			if !heldByCallers(fn) {
				offences = append(offences, fn.where+": "+fn.writes[0].statement)
			}
		}
	}
	slices.Sort(offences)
	slices.Sort(writers)
	return offences, writers
}

// TestEveryWriterOfSearchItemsTakesTheSearchItemsLockFirst holds the first half of the rule the
// word counts rest on (searchItemsWriterRule): every Go function of the envoy module that writes
// search_items - an insert, an update, a delete, a merge, a copy or a truncate, its statement read
// through the module's string constants as the other source guards read theirs - takes the store's
// search items lock first, itself or in every caller that reaches it (searchItemsLockOffences). It
// reads names and the order they come in, not transactions: that the lock and the write share one
// is the store's code to keep, which its own tests read.
//
// It does not read a write through a SQL function a migration defines, which no Go statement
// spells; no migration defines one that writes search_items.
func TestEveryWriterOfSearchItemsTakesTheSearchItemsLockFirst(t *testing.T) {
	t.Parallel()
	sources := moduleSources(t)
	constants, err := stringConstants(sources)
	if err != nil {
		t.Fatal(err)
	}
	offences, writers := searchItemsLockOffences(sources, constants)
	if len(offences) > 0 {
		t.Errorf("these write search_items outside the search items lock:\n\t%s\n%s", strings.Join(offences, "\n\t"), searchItemsWriterRule)
	}
	for _, want := range []string{
		"internal/dispatch/store/search_items.go DrainSearchItemsQueue",
		"internal/dispatch/store/search_items.go upsertSearchItems",
	} {
		if !slices.Contains(writers, want) {
			t.Errorf("the guard does not read %s writing search_items, so it would pass by seeing nothing; it reads %q", want, writers)
		}
	}
	t.Logf("%d Go files of the module parsed; the writers of search_items are %q", len(sources), writers)
}

// searchItemsRouteStops are the functions the route guard does not follow, each with why the
// writes past it run in no person's or agent's write.
var searchItemsRouteStops = map[string]string{
	// A search, a related-item check and the near-copy gate drain the queue first where the
	// process runs no worker (Deps.SearchItemsWorkerRuns false), which every server a test builds
	// is and no deployment is (cmd/dispatch sets it): the drain is the worker's own batch
	// (store.DrainSearchItemsQueue), under the lock, on a context of its own.
	"api.server.drainSearchItemsBeforeSearch": "the worker's batch, run only where no worker runs, which no deployment is",
}

// searchItemsRouteOffences walks every route's handler as the source declares it
// (tableRowsInSource) through graph, into every function a call runs or is handed, and stops at
// the functions stops names; it answers each reached function's own write of search_items, as
// "<function>: <statement>", and the stops it met.
func searchItemsRouteOffences(t *testing.T, graph *lockGraph, stops map[string]string) (offences []string, met map[string]bool) {
	t.Helper()
	met = map[string]bool{}
	reached := map[*lockFunction]bool{}
	var walk func(fn *lockFunction)
	walk = func(fn *lockFunction) {
		if fn == nil || reached[fn] {
			return
		}
		if _, stop := stops[fn.name]; stop {
			met[fn.name] = true
			return
		}
		reached[fn] = true
		for _, call := range ownCalls(fn) {
			direct, _ := graph.resolve(call.Fun)
			callees := slices.Clone(direct)
			for _, argument := range call.Args {
				handed, _ := graph.resolve(argument)
				callees = append(callees, handed...)
			}
			for _, callee := range callees {
				walk(callee)
			}
		}
	}
	for _, row := range tableRowsInSource(t, graph) {
		for _, handler := range graph.functionValue(row.handler) {
			walk(handler)
		}
	}
	for fn := range reached {
		ast.Inspect(fn.body, func(node ast.Node) bool {
			if _, ok := node.(*ast.FuncLit); ok {
				return false
			}
			if copiesIntoSearchItems(node) {
				offences = append(offences, fn.name+": a copy into search_items")
				return false
			}
			expression, ok := node.(ast.Expr)
			if !ok {
				return true
			}
			text, ok := literalText(expression, fn.pkg, graph.constants)
			if !ok {
				return true
			}
			if statement := sqlWhitespace.ReplaceAllString(strings.ToLower(text), " "); searchItemsWrite.MatchString(statement) {
				offences = append(offences, fn.name+": "+statement)
			}
			return false
		})
	}
	slices.Sort(offences)
	return offences, met
}

// TestNoRouteReachesAWriteOfSearchItems holds the second half of the rule the word counts rest on
// (searchItemsWriterRule): no route's handler, person's or agent's, reaches a write of
// search_items, through any call it makes, any function it hands a call, and any goroutine it
// starts, but past the stops searchItemsRouteStops names with their reason. It reads the call graph
// the copy-lock guard builds of the Dispatch server (copyLockGraph), whose resolution
// TestCopyLockOrderGuardFollowsTheLockTakers holds to the chains it follows.
func TestNoRouteReachesAWriteOfSearchItems(t *testing.T) {
	t.Parallel()
	offences, met := searchItemsRouteOffences(t, copyLockGraph(t), searchItemsRouteStops)
	if len(offences) > 0 {
		t.Errorf("a route's handler reaches these writes of search_items:\n\t%s\n%s", strings.Join(offences, "\n\t"), searchItemsWriterRule)
	}
	for name := range searchItemsRouteStops {
		if !met[name] {
			t.Errorf("searchItemsRouteStops names %s, which no route's handler reaches any more: remove it", name)
		}
	}
}

// TestTheSearchItemsRouteGuardSeesTheSearchDrainPastItsStop is the route guard's negative control:
// with no stop, the walk reaches the worker's batch that a search's drain runs and reads its write
// of search_items, so the guard sees a write on a route's path where one is.
func TestTheSearchItemsRouteGuardSeesTheSearchDrainPastItsStop(t *testing.T) {
	t.Parallel()
	offences, _ := searchItemsRouteOffences(t, copyLockGraph(t), nil)
	if !slices.ContainsFunc(offences, func(offence string) bool {
		return strings.HasPrefix(offence, "store.Store.DrainSearchItemsQueue: ")
	}) {
		t.Errorf("with no stop the guard reads %q on the routes' paths, want store.Store.DrainSearchItemsQueue's write, "+
			"which a search's drain reaches: it would pass by seeing nothing", offences)
	}
}

// TestTheSearchItemsWriterGuardSeesAPlantedWriter is the lock guard's negative control: it plants a
// writer in each shape the guard reads and checks it is refused - a write before the lock, a write
// with none, an unexported writer one caller reaches without the lock, a copy, a function value,
// and a lock statement of the same name outside the store - and that what it must admit is admitted:
// an unexported writer whose one caller takes the lock first, and writes of other tables and reads
// of search_items.
func TestTheSearchItemsWriterGuardSeesAPlantedWriter(t *testing.T) {
	t.Parallel()
	planted := map[string]string{
		filepath.Join(moduleRoot, "internal/dispatch/store/planted.go"): `package store

const plantedUpsert = ` + "`" + `insert into search_items (kind, id) values ($1, $2)
	on conflict (kind, id) do update set id = excluded.id` + "`" + `

func (s *Store) WritesUnderTheLock(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, lockSearchItemsQuery); err != nil {
		return err
	}
	return writesForItsCaller(ctx, tx)
}

func writesForItsCaller(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, plantedUpsert)
	return err
}

func (s *Store) WritesBeforeTheLock(ctx context.Context, tx pgx.Tx) {
	tx.Exec(ctx, "DELETE FROM search_items WHERE kind = $1", "issue")
	tx.Exec(ctx, lockSearchItemsQuery)
}

func (s *Store) WritesWithNoLock(ctx context.Context, tx pgx.Tx) {
	tx.Exec(ctx, ` + "`" + `UPDATE  search_items
	   SET project_key = $2 WHERE id = $1` + "`" + `)
}

func writesForAnUnlockedCaller(ctx context.Context, tx pgx.Tx) {
	tx.Exec(ctx, "truncate search_items")
}

func (s *Store) CallsTheWriterBare(ctx context.Context, tx pgx.Tx) {
	writesForAnUnlockedCaller(ctx, tx)
}

func (s *Store) Copies(ctx context.Context) {
	s.Pool.CopyFrom(ctx, pgx.Identifier{"public", "search_items"}, nil, nil)
}

var writesAsAValue = func(ctx context.Context, tx pgx.Tx) {
	tx.Exec(ctx, "insert into search_items (kind) values ('issue')")
}

func (s *Store) WritesOtherTables(ctx context.Context, tx pgx.Tx) {
	tx.Exec(ctx, "insert into search_items_queue (kind, item_id) values ($1, $2)")
	tx.Exec(ctx, "select kind from search_items where id = $1")
	tx.Exec(ctx, "insert into search_word_counts (project_key, word, items) values ($1, $2, 1) on conflict (project_key, word) do update set items = 1")
	tx.Exec(ctx, "delete from search_items_fill")
}
`,
		filepath.Join(moduleRoot, "internal/dispatch/api/planted.go"): `package api

const lockSearchItemsQuery = "select pg_advisory_xact_lock(hashtext('dispatch-search-items'), 0)"

func (s *server) writesUnderALockOfItsOwn(ctx context.Context, tx pgx.Tx) {
	tx.Exec(ctx, lockSearchItemsQuery)
	tx.Exec(ctx, "delete from search_items where id = $1")
}
`,
	}
	positions := token.NewFileSet()
	var sources []moduleSource
	for _, path := range slices.Sorted(maps.Keys(planted)) {
		file, err := parser.ParseFile(positions, path, planted[path], 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		sources = append(sources, moduleSource{path: path, file: file, positions: positions})
	}
	constants, err := stringConstants(sources)
	if err != nil {
		t.Fatal(err)
	}
	offences, writers := searchItemsLockOffences(sources, constants)
	var refused []string
	for _, offence := range offences {
		where, _, _ := strings.Cut(offence, ": ")
		refused = append(refused, where)
	}
	want := []string{
		"internal/dispatch/api/planted.go writesUnderALockOfItsOwn",
		"internal/dispatch/store/planted.go Copies",
		"internal/dispatch/store/planted.go WritesBeforeTheLock",
		"internal/dispatch/store/planted.go WritesWithNoLock",
		"internal/dispatch/store/planted.go writesAsAValue",
		"internal/dispatch/store/planted.go writesForAnUnlockedCaller",
	}
	slices.Sort(want)
	if !slices.Equal(refused, want) {
		t.Errorf("the guard refuses %q, want %q; its offences are:\n\t%s", refused, want, strings.Join(offences, "\n\t"))
	}
	if admitted := "internal/dispatch/store/planted.go writesForItsCaller"; !slices.Contains(writers, admitted) || slices.Contains(refused, admitted) {
		t.Errorf("the guard reads the writers %q and refuses %q, want it to read %s and admit it, its one caller holding the lock",
			writers, refused, admitted)
	}
	if slices.ContainsFunc(writers, func(writer string) bool { return strings.HasSuffix(writer, " WritesOtherTables") }) {
		t.Errorf("the guard reads WritesOtherTables as a writer of search_items, which writes other tables and reads search_items")
	}
}
