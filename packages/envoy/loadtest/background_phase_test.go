package main

//ci:reads packages/envoy/internal/dispatch/api/route_*.go TestStepOneReadsEachOwedDocumentThroughARouteWhoseReadQueuesItsCompaction parses the routes whose read queues a document's compaction
//ci:reads packages/envoy/internal/dispatch/api/*.go TestEveryLoopThePhaseFeedsHasADrainWithinStepOnesBound reads the period of a drain's server loop from the server's source
//ci:reads packages/envoy/internal/dispatch/cireconcile/*.go TestEveryLoopThePhaseFeedsHasADrainWithinStepOnesBound reads the period of a drain's server loop from the server's source
//ci:reads packages/envoy/internal/dispatch/delivery/*.go TestEveryLoopThePhaseFeedsHasADrainWithinStepOnesBound reads the period of a drain's server loop from the server's source
//ci:reads packages/envoy/internal/dispatch/docs/*.go TestEveryLoopThePhaseFeedsHasADrainWithinStepOnesBound reads the period of a drain's server loop from the server's source
//ci:reads packages/envoy/internal/dispatch/embedqueue/*.go TestEveryLoopThePhaseFeedsHasADrainWithinStepOnesBound reads the period of a drain's server loop from the server's source
//ci:reads packages/envoy/internal/dispatch/legionfacts/*.go TestEveryLoopThePhaseFeedsHasADrainWithinStepOnesBound reads the period of a drain's server loop from the server's source
//ci:reads packages/envoy/internal/dispatch/mergewindow/*.go TestEveryLoopThePhaseFeedsHasADrainWithinStepOnesBound reads the period of a drain's server loop from the server's source
//ci:reads packages/envoy/internal/mergestate/*.go TestEveryLoopThePhaseFeedsHasADrainWithinStepOnesBound reads the period of a drain's server loop from the server's source

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/gosource"
)

// openBackgroundConn is a connection to c's database, as loadgen background opens one.
func openBackgroundConn(t *testing.T, c backgroundCopy) *pgx.Conn {
	t.Helper()
	b, err := os.ReadFile(c.pgFile)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(context.Background(), strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func drainDefs(bound time.Duration) []backgroundLoopDef {
	defs := slices.Clone(backgroundLoops)
	for i := range defs {
		if defs[i].drain != nil {
			d := *defs[i].drain
			d.bound = bound
			defs[i].drain = &d
		}
	}
	return defs
}

func withBound(defs []backgroundLoopDef, loop string, bound time.Duration) []backgroundLoopDef {
	defs = slices.Clone(defs)
	for i := range defs {
		if defs[i].name == loop {
			d := *defs[i].drain
			d.bound = bound
			defs[i].drain = &d
		}
	}
	return defs
}

func loopDef(t *testing.T, name string) backgroundLoopDef {
	t.Helper()
	i := slices.IndexFunc(backgroundLoops, func(def backgroundLoopDef) bool { return def.name == name })
	if i < 0 {
		t.Fatalf("backgroundLoops counts no %s", name)
	}
	return backgroundLoops[i]
}

// timeUnits are the time package's units a duration constant of the server is written in.
var timeUnits = map[string]time.Duration{"Nanosecond": time.Nanosecond, "Microsecond": time.Microsecond, "Millisecond": time.Millisecond,
	"Second": time.Second, "Minute": time.Minute, "Hour": time.Hour}

// serverDuration is the value of the server's duration constant ref, <package path under the
// module>.<name>, read from the package's non-test source: a constant written with numbers, time's
// units, the package's other constants, conversions to time.Duration and arithmetic.
func serverDuration(ref string) (time.Duration, error) {
	cut := strings.LastIndex(ref, ".")
	if cut < 0 {
		return 0, fmt.Errorf("%q names no package and constant", ref)
	}
	dir, name := filepath.Join("..", ref[:cut]), ref[cut+1:]
	files, err := gosource.ParseDir(token.NewFileSet(), dir, gosource.AllNonTest)
	if err != nil {
		return 0, err
	}
	consts := map[string]ast.Expr{}
	for _, file := range files {
		for _, decl := range file.Decls {
			if gen, ok := decl.(*ast.GenDecl); ok && gen.Tok == token.CONST {
				for _, spec := range gen.Specs {
					for i, id := range spec.(*ast.ValueSpec).Names {
						if values := spec.(*ast.ValueSpec).Values; i < len(values) {
							consts[id.Name] = values[i]
						}
					}
				}
			}
		}
	}
	var eval func(expr ast.Expr, seen []string) (constant.Value, error)
	eval = func(expr ast.Expr, seen []string) (constant.Value, error) {
		switch e := expr.(type) {
		case *ast.BasicLit:
			return constant.MakeFromLiteral(e.Value, e.Kind, 0), nil
		case *ast.ParenExpr:
			return eval(e.X, seen)
		case *ast.Ident:
			value, ok := consts[e.Name]
			if !ok || slices.Contains(seen, e.Name) {
				return nil, fmt.Errorf("%s declares no constant %s with a value", dir, e.Name)
			}
			return eval(value, append(seen, e.Name))
		case *ast.SelectorExpr:
			if pkg, ok := e.X.(*ast.Ident); ok && pkg.Name == "time" {
				if unit, ok := timeUnits[e.Sel.Name]; ok {
					return constant.MakeInt64(int64(unit)), nil
				}
			}
		case *ast.CallExpr:
			if sel, ok := e.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Duration" && len(e.Args) == 1 {
				return eval(e.Args[0], seen)
			}
		case *ast.UnaryExpr:
			x, err := eval(e.X, seen)
			if err != nil {
				return nil, err
			}
			return constant.UnaryOp(e.Op, x, 0), nil
		case *ast.BinaryExpr:
			x, err := eval(e.X, seen)
			if err != nil {
				return nil, err
			}
			y, err := eval(e.Y, seen)
			if err != nil {
				return nil, err
			}
			return constant.BinaryOp(x, e.Op, y), nil
		}
		return nil, fmt.Errorf("%s: %s is written as %T, which this reading does not evaluate", ref, name, expr)
	}
	value, err := eval(&ast.Ident{Name: name}, nil)
	if err != nil {
		return 0, err
	}
	nanos, exact := constant.Int64Val(constant.ToInt(value))
	if !exact {
		return 0, fmt.Errorf("%s is %s, no whole number of nanoseconds", ref, value)
	}
	return time.Duration(nanos), nil
}

// Each loop the phase feeds has a drain, a re-mark loop that says why step 1 drains it after the
// others may have one, and no other loop has one; each drain says what drains it, waits no longer
// than step 1's bound, and, where the server paces the loop that drains it, longer than that
// period, read from the server's source; and the drains after the others, which wait one after
// another once the longest of the others has ended, wait within step 1's bound with it.
func TestEveryLoopThePhaseFeedsHasADrainWithinStepOnesBound(t *testing.T) {
	t.Parallel()
	if len(phaseLoops()) == 0 {
		t.Fatal("backgroundLoops names no loop the pre-window phase feeds")
	}
	paced := 0
	var others, after time.Duration
	for _, def := range backgroundLoops {
		drain := def.drain
		switch {
		case def.class.drained() && drain == nil:
			t.Errorf("the pre-window phase feeds %s, and step 1 has no drain of it", def.name)
			continue
		case drain == nil:
			continue
		case drain.last && (def.class != classReMark || strings.TrimSpace(def.why) == ""):
			t.Errorf("step 1 drains %s after the others, which is no re-mark loop saying why", def.name)
			continue
		case !drain.last && !def.class.drained():
			t.Errorf("step 1 drains %s, which is no loop the pre-window phase feeds", def.name)
			continue
		case strings.TrimSpace(drain.how) == "":
			t.Errorf("step 1's drain of %s says nothing of what drains it", def.name)
		case drain.bound <= 0 || drain.bound > phaseDrainBound:
			t.Errorf("step 1's drain of %s waits %s, outside (0, %s]", def.name, drain.bound, phaseDrainBound)
		}
		if drain.last {
			after += drain.bound
		} else {
			others = max(others, drain.bound)
		}
		if drain.begin != 0 || drain.beginPeriod != "" {
			// The server holds the work back until it is due, up to beginPeriod, and checks it first a
			// period after step 0 queues it: the begin bound covers both.
			hold, err := serverDuration(drain.beginPeriod)
			var first time.Duration
			if err == nil && drain.period != "" {
				first, err = serverDuration(drain.period)
			}
			switch {
			case err != nil:
				t.Errorf("step 0 lets %s begin within %s, held by %s: %v", def.name, drain.begin, drain.beginPeriod, err)
			case drain.begin <= hold+first:
				t.Errorf("step 0 lets %s begin within %s, which the server holds back up to %s (%s) and checks first %s on", def.name, drain.begin, hold, drain.beginPeriod, first)
			}
		}
		if drain.period == "" {
			continue
		}
		period, err := serverDuration(drain.period)
		switch {
		case err != nil:
			t.Errorf("step 1's drain of %s is paced by %s: %v", def.name, drain.period, err)
		case drain.bound <= period:
			t.Errorf("step 1 waits %s for %s, which the server drains every %s (%s)", drain.bound, def.name, period, drain.period)
		default:
			paced++
		}
	}
	if paced == 0 {
		t.Error("no drain names the server's period of the loop that drains it")
	}
	if others+after > phaseDrainBound {
		t.Errorf("step 1 waits up to %s for its drains and then %s for the ones after them, past its bound of %s", others, after, phaseDrainBound)
	}
}

// documentCompactionReads are the GET patterns of the server's routes whose read class names
// docsCompactionNote: a read of a document's live text, whose cold read queues its compaction.
func documentCompactionReads(t *testing.T) []string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join("..", "internal", "dispatch", "api", "route_*.go"))
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var patterns []string
	for _, path := range matches {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := gosource.ParseFile(fset, path, nil)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if id, isIdent := typeIdent(lit); !ok || !isIdent || id != "routeDecl" {
				return true
			}
			var method, pattern string
			notes := false
			for _, elt := range lit.Elts {
				kv, ok := elt.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				key, _ := kv.Key.(*ast.Ident)
				switch {
				case key == nil:
				case key.Name == "Pattern":
					if s, ok := kv.Value.(*ast.BasicLit); ok {
						pattern, _ = strconv.Unquote(s.Value)
					}
				case key.Name == "Method":
					if sel, ok := kv.Value.(*ast.SelectorExpr); ok {
						method = sel.Sel.Name
					}
				case key.Name == "Read":
					ast.Inspect(kv.Value, func(m ast.Node) bool {
						if id, ok := m.(*ast.Ident); ok && id.Name == "docsCompactionNote" {
							notes = true
						}
						return true
					})
				}
			}
			if notes && method == "MethodGet" {
				patterns = append(patterns, pattern)
			}
			return true
		})
	}
	return patterns
}

func typeIdent(lit *ast.CompositeLit) (string, bool) {
	if lit == nil {
		return "", false
	}
	id, ok := lit.Type.(*ast.Ident)
	if !ok {
		return "", false
	}
	return id.Name, true
}

func TestStepOneReadsEachOwedDocumentThroughARouteWhoseReadQueuesItsCompaction(t *testing.T) {
	t.Parallel()
	patterns := documentCompactionReads(t)
	if len(patterns) == 0 {
		t.Fatal("read no route whose read class names docsCompactionNote: the server marks a compaction-queuing read elsewhere now")
	}
	if !slices.Contains(patterns, phaseDocumentRead) {
		t.Errorf("step 1 reads each owed document at GET %s, which is no route whose read queues the document's compaction (%v)", phaseDocumentRead, patterns)
	}
	if drain := loopDef(t, "compaction sweep").drain; drain == nil || !drain.readDocuments {
		t.Error("step 1 does not read the compaction sweep's documents, so the copy's owed documents wait for the hourly sweep")
	}
}

// documents gives the copy n live documents of one issue of project and answers their ids.
func (c backgroundCopy) documents(t *testing.T, project string, n int) []string {
	t.Helper()
	c.exec(t, `insert into people (email, member_kind) values ('alice', 'full') on conflict do nothing`)
	c.exec(t, `insert into projects (key, name, next_number, default_assignee) values ($1, 'Compaction fixture', 2, 'alice') on conflict do nothing`, project)
	c.exec(t, `insert into issues (key, project_key, number, title, status, created_by, rank)
		values ($1 || '-1', $1, 1, 'documents', 'triage', '{"kind":"user","id":"alice"}'::jsonb, 'm') on conflict do nothing`, project)
	rows, err := c.database.Pool.Query(context.Background(), `insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		select $2 || '-1', $2, 'doc-' || gen_random_uuid(), 'doc.md', 'doc', '{"kind":"user","id":"alice"}'::jsonb from generate_series(1, $1)
		returning id::text`, n, project)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	c.clearTriggeredWork(t)
	return ids
}

// clearTriggeredWork empties the work the fixture's rows owe, through the server's triggers, the
// term statistics, the coverage counts and the backlink counts, which no server here drains, so a
// drain owes only what its test makes. The backlink tables take a delete only from their worker's
// transaction.
func (c backgroundCopy) clearTriggeredWork(t *testing.T) {
	t.Helper()
	c.exec(t, `delete from search_term_queue`)
	c.exec(t, `delete from search_coverage_deltas`)
	c.exec(t, `begin; set local dispatch.backlink_counts_worker = 'on'; delete from backlink_pending; delete from backlink_marks; commit`)
}

// oweApart owes the compaction sweep a deleted document and an id with no document row, the two
// owed documents no read through Dispatch queues.
func (c backgroundCopy) oweApart(t *testing.T) {
	t.Helper()
	deleted := c.documents(t, "CMP", 1)[0]
	c.exec(t, `insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count) values ($1, now(), '{"kind":"user","id":"alice"}'::jsonb, 1)`, deleted)
	c.exec(t, `insert into doc_compaction_owed (artifact_id) values ($1), ('00000000-0000-4000-a000-0000000000ff')`, deleted)
	c.clearTriggeredWork(t)
}

// seesAllBut is the reader's credential as the copy's Dispatch answers it: it sees every project
// but hidden, and counts its reads.
func seesAllBut(reads *atomic.Int64, hidden ...string) projectsSeen {
	return func(_ context.Context, projects []string) (map[string]bool, error) {
		reads.Add(1)
		seen := map[string]bool{}
		for _, p := range projects {
			seen[p] = !slices.Contains(hidden, p)
		}
		return seen, nil
	}
}

// sortedSetApart is d's documents set apart by their reads, by id.
func sortedSetApart(d []setApartRead) []setApartRead {
	d = slices.Clone(d)
	slices.SortFunc(d, func(a, b setApartRead) int { return strings.Compare(a.ID, b.ID) })
	return d
}

// Step 1 drains each loop the phase feeds and names each still owing at its bound. The compaction
// sweep's drain counts and reads only live documents: an owed document deleted or with no document
// row is counted apart and read by none, and does not keep the drain from finishing. A read
// Dispatch answers 410, or 404 for a document of a project the reader's credential does not see,
// sets its document apart, by id, answer and project, and the drain still finishes; a live
// document whose read is refused otherwise, a 404 in a project the reader sees among them, is
// named, with its answer, by the stop it leaves owed; and a drain that cannot read which projects
// the reader sees stops, saying so.
//
//nolint:paralleltest // its drains' 300 ms bounds are time the load of tests running beside it could use up.
func TestStepOneDrainsEachLoopAndStopsNamingOneStillOwing(t *testing.T) {
	c := openBackgroundCopy(t)
	ctx := context.Background()
	wait := func(ctx context.Context, d time.Duration) bool { return sleepUntil(ctx, time.Now().Add(d)) }
	owedDocs := c.documents(t, "CMP", 3)
	hidden, gone := c.documents(t, "HID", 1)[0], c.documents(t, "CMP", 1)[0]
	for _, id := range append(slices.Clone(owedDocs), hidden, gone) {
		c.exec(t, `insert into doc_compaction_owed (artifact_id) values ($1)`, id)
	}
	c.oweApart(t)
	c.exec(t, `insert into events (seq, type, actor, payload, notify)
		select g, 'loadtest.fixture', '{}'::jsonb, '{}'::jsonb, false from generate_series(1, 2) g`)
	conn := openBackgroundConn(t, c)
	js := c.js
	// The server's compaction queue, which compacts a document read cold: here the read deletes its
	// owed row, as the queue's fold does, unless Dispatch answers it otherwise.
	var mu sync.Mutex
	var read []string
	answers := map[string]int{hidden: http.StatusNotFound, gone: http.StatusGone}
	reader := func(ctx context.Context, id string) (int, error) {
		mu.Lock()
		read = append(read, id)
		answer, refused := answers[id]
		mu.Unlock()
		if refused {
			return answer, nil
		}
		_, err := c.database.Pool.Exec(ctx, `delete from doc_compaction_owed where artifact_id = $1`, id)
		return http.StatusOK, err
	}
	var listed atomic.Int64
	seen := seesAllBut(&listed, "HID")
	drains := drainDefs(300 * time.Millisecond)
	byLoop := func(drained []backgroundDrained) map[string]backgroundDrained {
		out := map[string]backgroundDrained{}
		for _, d := range drained {
			out[d.Loop] = d
		}
		return out
	}
	apart := func(d backgroundDrained) string {
		if d.OwedDeleted == nil || d.OwedNoRow == nil {
			return "none"
		}
		return fmt.Sprintf("%d deleted, %d with no row", *d.OwedDeleted, *d.OwedNoRow)
	}
	setApart := []setApartRead{{ID: hidden, Answer: http.StatusNotFound, Project: "HID"}, {ID: gone, Answer: http.StatusGone, Project: "CMP"}}
	setApart = sortedSetApart(setApart)
	drained, err := drainPhaseLoops(ctx, conn, js, drains, time.Minute, 50*time.Millisecond, reader, seen, wait)
	if err == nil || !strings.Contains(err.Error(), "outbox publisher (2 events left") {
		t.Fatalf("step 1 with two unpublished events and no server to publish them answered %v, want a stop naming the outbox publisher and what it left", err)
	}
	slices.Sort(read)
	if want := slices.Sorted(slices.Values(append(slices.Clone(owedDocs), hidden, gone))); !slices.Equal(read, want) {
		t.Errorf("step 1 read %v, want each live owed document once, %v", read, want)
	}
	if len(drained) != len(phaseLoops()) {
		t.Errorf("step 1 recorded %d drains, want one of each of the %d loops the phase feeds", len(drained), len(phaseLoops()))
	}
	loops := byLoop(drained)
	if d := loops["compaction sweep"]; d.OwedAtStart != 5 || d.Left != 0 || d.Read != 5 || d.ReadFailed != 0 || d.Refused != nil || apart(d) != "1 deleted, 1 with no row" ||
		d.SetApartCount != 2 || !slices.Equal(sortedSetApart(d.SetApart), setApart) || listed.Load() != 1 {
		t.Errorf("step 1's drain of the compaction sweep is %+v (apart %s) after %d reads of the projects the reader sees, want 5 live owed at its start, 5 read, 0 left, "+
			"1 deleted and 1 with no row apart, %+v set apart by their reads, and one read of the projects", d, apart(d), listed.Load(), setApart)
	}
	if d := loops["outbox publisher"]; d.OwedAtStart != 2 || d.Left != 2 || apart(d) != "none" || d.SetApart != nil {
		t.Errorf("step 1's drain of the outbox is %+v (apart %s), want 2 owed and 2 left at its bound, nothing apart", d, apart(d))
	}
	if strings.Contains(err.Error(), "compaction sweep (") || strings.Contains(err.Error(), "edit notices (") {
		t.Errorf("step 1 names a loop it drained, or one that owed nothing: %v", err)
	}
	// With no unpublished event and no issue owed its task count, which no server here counts, every
	// loop drains and step 1 answers no error, though the deleted document, the id with no row and
	// the two documents set apart by their reads are still owed.
	c.exec(t, `update events set published_at = now()`)
	c.exec(t, `insert into issue_facts_cursor (name, position) values ('events', (select max(id) from events))
		on conflict (name) do update set position = excluded.position`)
	c.exec(t, `delete from task_progress_owed`)
	read = nil
	drained, err = drainPhaseLoops(ctx, conn, js, drains, time.Minute, 50*time.Millisecond, reader, seen, wait)
	if err != nil {
		t.Errorf("step 1 on a copy owing no live document a read can queue answered %v", err)
	}
	if d := byLoop(drained)["compaction sweep"]; d.OwedAtStart != 2 || d.Left != 0 || len(read) != 2 || apart(d) != "1 deleted, 1 with no row" ||
		!slices.Equal(sortedSetApart(d.SetApart), setApart) {
		t.Errorf("step 1's drain of the compaction sweep is %+v (apart %s) after reads of %v, want the 2 documents set apart read again and set apart again, and 1 deleted and 1 with no row apart", d, apart(d), read)
	}
	// A live document whose read Dispatch refuses stays owed, and the stop names it: a 503, and a
	// 404 for a document of a project the reader sees, which is the copy's fault.
	refused, missing := c.documents(t, "CMP", 1)[0], c.documents(t, "CMP", 1)[0]
	answers[refused], answers[missing] = http.StatusServiceUnavailable, http.StatusNotFound
	c.exec(t, `insert into doc_compaction_owed (artifact_id) values ($1), ($2)`, refused, missing)
	drained, err = drainPhaseLoops(ctx, conn, js, drains, time.Minute, 50*time.Millisecond, reader, seen, wait)
	if err == nil || !strings.Contains(err.Error(), "compaction sweep (2 documents left") || !strings.Contains(err.Error(), refused+": answered 503") ||
		!strings.Contains(err.Error(), missing+": answered 404 in project CMP, which the reader sees") {
		t.Errorf("step 1 whose reads of two live owed documents were refused answered %v, want a stop naming the compaction sweep, %s's 503 and %s's 404 in a project the reader sees", err, refused, missing)
	}
	if d := byLoop(drained)["compaction sweep"]; d.Read != 4 || d.ReadFailed != 2 || len(d.Refused) != 2 || d.SetApartCount != 2 {
		t.Errorf("step 1's drain of the compaction sweep is %+v, want 4 reads, 2 refused and recorded by id, 2 set apart", d)
	}
	// Step 1 stops when it cannot read which projects the reader sees, naming that read.
	unread := func(context.Context, []string) (map[string]bool, error) { return nil, errors.New("answered 500") }
	if _, err := drainPhaseLoops(ctx, conn, js, drains, time.Minute, 50*time.Millisecond, reader, unread, wait); err == nil || !strings.Contains(err.Error(), "read which projects the reader sees: answered 500") {
		t.Errorf("step 1 whose read of the projects the reader sees failed answered %v, want a stop naming that read", err)
	}
}

// Step 1 runs within its total of its start, and each drain's document reads within the drain's
// bound: reads Dispatch has not answered by the bound are cut, and the stop names the documents
// left unread; and a step whose total passes before its loops' bounds stops at the total, naming
// each loop still owing.
func TestStepOneReadsAndWaitsWithinItsBounds(t *testing.T) {
	t.Parallel()
	c := openBackgroundCopy(t)
	ctx := context.Background()
	wait := func(ctx context.Context, d time.Duration) bool { return sleepUntil(ctx, time.Now().Add(d)) }
	owed := c.documents(t, "CMP", phaseDrainReaders+4)
	c.exec(t, `insert into doc_compaction_owed (artifact_id) select unnest($1::uuid[])`, owed)
	conn := openBackgroundConn(t, c)
	// A Dispatch that answers no read before its caller gives up.
	stalled := func(ctx context.Context, _ string) (int, error) {
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(20 * time.Second):
			return http.StatusOK, nil
		}
	}
	began := time.Now()
	drained, err := drainPhaseLoops(ctx, conn, c.js, drainDefs(300*time.Millisecond), time.Minute, 50*time.Millisecond, stalled, seesAllBut(new(atomic.Int64)), wait)
	if took := time.Since(began); took > 10*time.Second || err == nil || !strings.Contains(err.Error(), fmt.Sprintf("compaction sweep (%d documents left after 300ms", len(owed))) ||
		!strings.Contains(err.Error(), "of its owed documents were not read by its bound") {
		t.Errorf("step 1 whose reads Dispatch does not answer took %s and answered %v, want a stop within the compaction sweep's bound of 300ms naming it and its documents left unread", took, err)
	}
	for _, d := range drained {
		if d.Loop == "compaction sweep" && (d.Unread == 0 || d.Read+d.Unread != len(owed) || d.ReadFailed != d.Read) {
			t.Errorf("step 1's drain of the compaction sweep read %d (%d refused) and left %d unread, want each of its %d documents read and cut at its bound, or left unread, and some unread",
				d.Read, d.ReadFailed, d.Unread, len(owed))
		}
	}

	c.exec(t, `delete from doc_compaction_owed`)
	c.exec(t, `insert into events (seq, type, actor, payload, notify)
		select g, 'loadtest.fixture', '{}'::jsonb, '{}'::jsonb, false from generate_series(1, 2) g`)
	began = time.Now()
	_, err = drainPhaseLoops(ctx, conn, c.js, drainDefs(time.Minute), 2*time.Second, 50*time.Millisecond, stalled, seesAllBut(new(atomic.Int64)), wait)
	if took := time.Since(began); took > 15*time.Second || err == nil || !strings.Contains(err.Error(), "step 1 passed its bound of 2s") ||
		!strings.Contains(err.Error(), "outbox publisher (2 events left") {
		t.Errorf("step 1 of a total of 2s, its loops bound at a minute and two events unpublished, took %s and answered %v, want a stop at its total naming the outbox publisher", took, err)
	}
}

// The runner's log line of each loop the setup wait drained and of each step 1 drain gives the
// owed documents the drain set apart, so the log alone says why the compaction sweep finished with
// rows owed; a loop that sets nothing apart says nothing of it.
func TestTheDrainsLogLinesGiveTheOwedDocumentsSetApart(t *testing.T) {
	t.Parallel()
	deleted, noRow := int64(2), int64(0)
	const apart = "; set apart for the hourly sweep: 2 deleted, 0 with no document row, 1 by a read (410, or 404 hidden from the reader)"
	for name, c := range map[string]struct {
		line, starts string
		apart        bool
	}{
		"step 0's compaction sweep": {backgroundDebt{Loop: "compaction sweep", Unit: "documents", OwedAtStart: 5, Read: 5, OwedDeleted: &deleted, OwedNoRow: &noRow, SetApartCount: 1}.logLine(3),
			"setup wait: compaction sweep: 5 documents owed at the start, 5 read (0 refused)", true},
		"step 0's outbox": {backgroundDebt{Loop: "outbox publisher", Unit: "events", OwedAtStart: 2}.logLine(3),
			"setup wait: outbox publisher: 2 events owed at the start", false},
		"step 1's compaction sweep": {backgroundDrained{Loop: "compaction sweep", How: "reads", BoundSeconds: 300, OwedDeleted: &deleted, OwedNoRow: &noRow, SetApartCount: 1}.logLine(),
			"compaction sweep: 0 owed at the drain's start, 0 left after 0 s of its 300 s bound (reads)", true},
		"step 1's outbox": {backgroundDrained{Loop: "outbox publisher", How: "publishes", BoundSeconds: 300, OwedAtStart: 2, Left: 2}.logLine(),
			"outbox publisher: 2 owed at the drain's start, 2 left", false},
	} {
		if !strings.HasPrefix(c.line, c.starts) || strings.Contains(c.line, apart) != c.apart {
			t.Errorf("%s logs %q, want it to start %q and to give the documents set apart: %t", name, c.line, c.starts, c.apart)
		}
	}
}

// Step 1 drains the coverage counts' rows at or below the largest id at its start: rows the
// embedder writes during the step are its standing work, not the step's, so a table it keeps
// writing to still drains, and the drain records its mark and the rows written past it.
//
//nolint:paralleltest // its drains' 300 ms bounds are time the load of tests running beside it could use up.
func TestStepOneDrainsTheCoverageRowsAtOrBelowItsStartMark(t *testing.T) {
	c := openBackgroundCopy(t)
	ctx := context.Background()
	// The migrations that write plan_task's schema nodes (20261222135642, 20261222135742 and
	// 20261222142100) leave kept backlink count changes pending, which no worker of this test turns
	// into counts; the delete stands in for the worker, whose setting alone the table's guard admits.
	c.exec(t, `begin; set local dispatch.backlink_counts_worker = 'on'; delete from backlink_pending; commit`)
	c.exec(t, `insert into search_coverage_deltas (kind, model, matched, dead, items)
		select 'issue', 'm', true, false, 1 from generate_series(1, 3)`)
	var mark int64
	if err := c.database.Pool.QueryRow(ctx, `select max(id) from search_coverage_deltas`).Scan(&mark); err != nil {
		t.Fatal(err)
	}
	conn := openBackgroundConn(t, c)
	// Each poll's wait is a fold of every row there is, followed by one row the embedder writes.
	foldAndWrite := func(ctx context.Context, _ time.Duration) bool {
		if _, err := c.database.Pool.Exec(ctx, `delete from search_coverage_deltas`); err != nil {
			t.Error(err)
		}
		if _, err := c.database.Pool.Exec(ctx, `insert into search_coverage_deltas (kind, model, matched, dead, items) values ('issue', 'm', true, false, 1)`); err != nil {
			t.Error(err)
		}
		return true
	}
	drained, err := drainPhaseLoops(ctx, conn, c.js, drainDefs(300*time.Millisecond), time.Minute, 50*time.Millisecond, func(context.Context, string) (int, error) { return http.StatusOK, nil }, seesAllBut(new(atomic.Int64)), foldAndWrite)
	if err != nil {
		t.Fatalf("step 1 with the embedder writing a delta row at each poll answered %v, want the rows of its start drained", err)
	}
	for _, d := range drained {
		if d.Loop != "search coverage counts" {
			continue
		}
		if d.OwedAtStart != 3 || d.Left != 0 || d.Mark == nil || *d.Mark != mark || d.WrittenDuring == nil || *d.WrittenDuring != 1 {
			t.Errorf("step 1's drain of the coverage counts is %+v (mark %v, written %v), want 3 owed at its start, 0 left, mark %d and 1 row written past it", d, d.Mark, d.WrittenDuring, mark)
		}
		return
	}
	t.Error("step 1 recorded no drain of the search coverage counts")
}

// Step 1 drains the check states settler after every other drain, since their writes mark issues
// owed and step 2's stop of the worker does not hold it: here the outbox's drain marks an issue at
// each event published, which the settler's drain then counts at its start. It waits until no
// issue holds a mark due now and reads that back a poll later, so a mark that lands just after
// its count first reads 0 is drained too, and it counts no mark due later. One whose issues with
// a mark due now stay above 0 past its bound stops step 1, naming it and how many it left.
func TestStepOneDrainsTheCheckStatesSettlerLastToNoMarkDueNow(t *testing.T) {
	t.Parallel()
	const settler = "check states settler"
	c := openBackgroundCopy(t)
	ctx := context.Background()
	conn := openBackgroundConn(t, c)
	defs := withBound([]backgroundLoopDef{loopDef(t, settler), loopDef(t, "outbox publisher")}, settler, 5*time.Second)
	read := func(context.Context, string) (int, error) { return http.StatusOK, nil }
	c.exec(t, `delete from check_states_owed`)
	c.exec(t, `insert into check_states_owed (issue_key, due_at, failures) values ('BGW-9', now() + interval '1 hour', 1)`)
	c.exec(t, `insert into events (seq, type, actor, payload, notify)
		select g, 'loadtest.fixture', '{}'::jsonb, '{}'::jsonb, false from generate_series(1, 2) g`)
	count := func(sql string) int64 {
		t.Helper()
		var n int64
		if err := c.database.Pool.QueryRow(ctx, sql).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	const dueNow = `select count(distinct issue_key) from check_states_owed where due_at <= now()`
	// The server, at each poll: while the outbox owes, it publishes one event, and the write marks
	// an issue owed; then it settles one issue with a mark due now; and the first poll that finds
	// none due now lands one more mark, a write that was still in flight.
	marked, late := 0, false
	serve := func(context.Context, time.Duration) bool {
		switch {
		case count(`select count(*) from events where published_at is null`) > 0:
			marked++
			c.exec(t, `update events set published_at = now() where id = (select min(id) from events where published_at is null)`)
			c.exec(t, `select check_states_owe($1)`, "BGW-"+strconv.Itoa(marked))
		case count(dueNow) > 0:
			c.exec(t, `delete from check_states_owed where issue_key = (select min(issue_key) from check_states_owed where due_at <= now()) and due_at <= now()`)
		case !late:
			late = true
			c.exec(t, `select check_states_owe('BGW-8')`)
		}
		return true
	}
	drained, err := drainPhaseLoops(ctx, conn, c.js, defs, time.Minute, 10*time.Millisecond, read, seesAllBut(new(atomic.Int64)), serve)
	if err != nil {
		t.Fatalf("step 1 whose settler drains its marks due now answered %v", err)
	}
	if len(drained) != 2 || drained[1].Loop != settler {
		t.Fatalf("step 1 recorded %+v, want the outbox's drain and then the settler's", drained)
	}
	if d := drained[1]; d.OwedAtStart != 2 || d.Left != 0 {
		t.Errorf("step 1's drain of the settler is %+v, want 2 issues owed at its start, the 2 the outbox's drain marked, and 0 left", d)
	}
	// The poll the drain's read back waited for, had it not waited.
	serve(ctx, 0)
	if n := count(dueNow); n != 0 || !late {
		t.Errorf("a poll after the settler's drain ended, %d issues hold a mark due now (the late mark landed: %t), want 0: the drain reads its 0 back", n, late)
	}
	if n := count(`select count(*) from check_states_owed where due_at > now()`); n != 1 {
		t.Errorf("%d marks due later are left, want the 1 the drain does not wait for", n)
	}

	c.exec(t, `delete from check_states_owed where due_at <= now()`)
	c.exec(t, `select check_states_owe('BGW-1'), check_states_owe('BGW-2')`)
	idle := func(ctx context.Context, d time.Duration) bool { return sleepUntil(ctx, time.Now().Add(d)) }
	drained, err = drainPhaseLoops(ctx, conn, c.js, withBound(defs, settler, 300*time.Millisecond), time.Minute, 10*time.Millisecond, read, seesAllBut(new(atomic.Int64)), idle)
	if err == nil || !strings.Contains(err.Error(), settler+" (2 issues left after 300ms") {
		t.Errorf("step 1 whose settler settles none of its 2 issues with a mark due now answered %v, want a stop naming the settler and its 2 issues left", err)
	}
	if len(drained) != 2 || drained[1].Loop != settler || drained[1].Left != 2 {
		t.Errorf("step 1 recorded %+v, want the settler's drain last, with 2 issues left", drained)
	}
}

// Step 0's setup wait drains each loop the phase feeds that owes work at its start: it reads each
// live document the compaction sweep owes once, waits for each loop to begin draining within its
// step 1 bound, reads its rate from the minute after, and waits for it to reach 0 within its delay
// and twice the time that rate gives its work, or its step 1 bound where that is longer; a loop
// that does not begin draining, or is past its bound, stops the wait naming its numbers and each
// read Dispatch refused, a 404 in a project the reader sees among them, and a copy owing nothing
// waits for nothing. An owed document deleted or with no document row is counted apart, read by
// none and waited for by none; one whose read answers 410, or 404 in a project the reader does not
// see, is set apart by its read and waited for by none; and a wait that cannot read which projects
// the reader sees stops, saying so.
func TestStepZeroDrainsEachLoopsOwedWorkWithinTheBoundItsFirstMinuteGives(t *testing.T) {
	t.Parallel()
	c := openBackgroundCopy(t)
	ctx := context.Background()
	conn := openBackgroundConn(t, c)
	// settle leaves no loop owing: the events published and the facts read, and no issue owed its
	// task count, which no server here counts.
	settle := func(ctx context.Context) error {
		_, err := c.database.Pool.Exec(ctx, `with published as (update events set published_at = now() where published_at is null),
			counted as (delete from task_progress_owed)
			insert into issue_facts_cursor (name, position) values ('events', (select coalesce(max(id), 0) from events))
			on conflict (name) do update set position = excluded.position`)
		return err
	}
	if err := settle(ctx); err != nil {
		t.Fatal(err)
	}
	var live []string
	owe := func(n int) {
		c.exec(t, `delete from doc_compaction_owed`)
		live = c.documents(t, "CMP", n)
		c.exec(t, `insert into doc_compaction_owed (artifact_id) select unnest($1::uuid[])`, live)
	}
	compactOne := func(ctx context.Context) error {
		_, err := c.database.Pool.Exec(ctx, `delete from doc_compaction_owed
			where artifact_id = (select artifact_id from doc_compaction_owed where artifact_id = any($1::uuid[]) limit 1)`, live)
		return err
	}
	var reads atomic.Int64
	answers := map[string]int{}
	reader := func(_ context.Context, id string) (int, error) {
		reads.Add(1)
		if answer, ok := answers[id]; ok {
			return answer, nil
		}
		return http.StatusOK, nil
	}
	var listed atomic.Int64
	seen := seesAllBut(&listed, "HID")
	sortSetApart := func(debts []backgroundDebt) []backgroundDebt {
		for i := range debts {
			debts[i].SetApart = sortedSetApart(debts[i].SetApart)
		}
		return debts
	}
	drains := drainDefs(2 * time.Minute)
	// The server's loops, on a clock of the test's: every poll moves the clock 5 s, then does the
	// loops' work of that poll.
	sleeps := 0
	clocked := func(work func(ctx context.Context, poll int) error) (func() time.Time, func(context.Context, time.Duration) bool) {
		at, poll := time.Date(2026, 12, 21, 11, 0, 0, 0, time.UTC), 0
		return func() time.Time { return at }, func(ctx context.Context, d time.Duration) bool {
			at, poll, sleeps = at.Add(d), poll+1, sleeps+1
			if err := work(ctx, poll); err != nil {
				t.Error(err)
			}
			return true
		}
	}

	// The compaction sweep begins 100 s in, as a read document waits compactTail, then drains a
	// document every 5 s; the outbox and the facts consumer take both of two events at once, 100 s
	// in, as a loop at a longer period's pass does, and the task progress loop the two issues the
	// two set-apart documents owe their counts.
	owe(10)
	c.oweApart(t)
	hidden, gone := c.documents(t, "HID", 1)[0], c.documents(t, "CMP", 1)[0]
	answers[hidden], answers[gone] = http.StatusNotFound, http.StatusGone
	c.exec(t, `insert into doc_compaction_owed (artifact_id) values ($1), ($2)`, hidden, gone)
	c.exec(t, `insert into events (seq, type, actor, payload, notify)
		select g, 'loadtest.fixture', '{}'::jsonb, '{}'::jsonb, false from generate_series(1, 2) g`)
	now, sleep := clocked(func(ctx context.Context, poll int) error {
		if poll > 20 {
			if err := compactOne(ctx); err != nil {
				return err
			}
		}
		if poll == 20 {
			return settle(ctx)
		}
		return nil
	})
	debts, err := drainSetupDebts(ctx, conn, c.js, drains, reader, seen, 5*time.Second, now, sleep)
	if err != nil {
		t.Fatalf("a wait whose loops each drain within their bounds answered %v", err)
	}
	one, none := int64(1), int64(0)
	want := []backgroundDebt{
		{Loop: "outbox publisher", Unit: "events", OwedAtStart: 2, DrainStartSeconds: 95, AfterMinute: 0, RatePerSecond: 0.4, BoundSeconds: 120, WaitedSeconds: 100},
		{Loop: "compaction sweep", Unit: "documents", OwedAtStart: 12, Read: 12, OwedDeleted: &one, OwedNoRow: &one, SetApartCount: 2,
			SetApart:          sortedSetApart([]setApartRead{{ID: hidden, Answer: http.StatusNotFound, Project: "HID"}, {ID: gone, Answer: http.StatusGone, Project: "CMP"}}),
			DrainStartSeconds: 100, AfterMinute: 0, RatePerSecond: 0.2, BoundSeconds: 200, WaitedSeconds: 150},
		{Loop: "task progress reconciliation", Unit: "issues", OwedAtStart: 2, DrainStartSeconds: 95, AfterMinute: 0, RatePerSecond: 0.4, BoundSeconds: 120, WaitedSeconds: 100},
		{Loop: "Legion facts", Unit: "input debts", OwedAtStart: 2, DrainStartSeconds: 95, AfterMinute: 0, RatePerSecond: 0.4, BoundSeconds: 120, WaitedSeconds: 100},
	}
	if debts = sortSetApart(debts); !reflect.DeepEqual(debts, want) || reads.Load() != 12 || listed.Load() != 1 {
		t.Errorf("the wait recorded %+v after %d reads and %d reads of the projects the reader sees, want %+v after 12 and 1", debts, reads.Load(), listed.Load(), want)
	}

	// A loop whose step 1 bound is longer than the time its first minute's rate gives its work
	// keeps its step 1 bound.
	slow := withBound(drains, "compaction sweep", 5*time.Minute)
	owe(10)
	now, sleep = clocked(func(ctx context.Context, poll int) error {
		if poll%2 == 0 && (poll <= 12 || poll > 40) {
			return compactOne(ctx)
		}
		return nil
	})
	debts, err = drainSetupDebts(ctx, conn, c.js, slow, reader, seen, 5*time.Second, now, sleep)
	if want := []backgroundDebt{{Loop: "compaction sweep", Unit: "documents", OwedAtStart: 10, Read: 10, OwedDeleted: &none, OwedNoRow: &none, DrainStartSeconds: 5, AfterMinute: 4, RatePerSecond: 0.1, BoundSeconds: 300, WaitedSeconds: 240}}; err != nil || !reflect.DeepEqual(debts, want) {
		t.Errorf("a loop that drains within its step 1 bound, past the time its rate gives, answered %+v, %v; want %+v", debts, err, want)
	}

	owe(30)
	now, sleep = clocked(func(ctx context.Context, poll int) error {
		if poll <= 12 {
			return compactOne(ctx)
		}
		return nil
	})
	if _, err := drainSetupDebts(ctx, conn, c.js, drains, reader, seen, 5*time.Second, now, sleep); err == nil ||
		!strings.Contains(err.Error(), "compaction sweep: 18 of the 30 documents owed at its start left after 305 s, past its bound of 300 s (0 s before it began draining, then 2 times the time its first minute's 0.20 documents a second gives the work)") {
		t.Errorf("a loop that stops draining after its first minute answered %v, want a stop naming what is left and the bound its rate gives", err)
	}

	// The seed's or the copy's documents written just before the wait are not due for up to
	// compactMaxTailAge, so their first compaction comes 10 minutes in, past the 2-minute step 1
	// bound and within the begin bound, and the wait drains them.
	owe(10)
	now, sleep = clocked(func(ctx context.Context, poll int) error {
		if poll > 120 {
			return compactOne(ctx)
		}
		return nil
	})
	if debts, err := drainSetupDebts(ctx, conn, c.js, drains, reader, seen, 5*time.Second, now, sleep); err != nil ||
		len(debts) != 1 || debts[0].DrainStartSeconds != 600 || debts[0].Left != 0 {
		t.Errorf("documents first due 10 minutes in answered %+v, %v; want them drained, beginning 600 s in", debts, err)
	}

	owe(10)
	now, sleep = clocked(func(context.Context, int) error { return nil })
	missing := func(context.Context, string) (int, error) { return http.StatusNotFound, nil }
	if _, err := drainSetupDebts(ctx, conn, c.js, drains, missing, seen, 5*time.Second, now, sleep); err == nil ||
		!strings.Contains(err.Error(), "compaction sweep: none of the 10 documents owed at its start drained within its begin bound, 18m0s, which covers the server's internal/dispatch/docs.compactMaxTailAge; of its reads, 10 refused: ") ||
		!strings.Contains(err.Error(), live[0]+": answered 404 in project CMP, which the reader sees") {
		t.Errorf("a loop that drains nothing, each read answered 404 in a project the reader sees, answered %v, want a stop at its begin bound naming what it owes and each refusal", err)
	}

	unread := func(context.Context, []string) (map[string]bool, error) { return nil, errors.New("answered 500") }
	if _, err := drainSetupDebts(ctx, conn, c.js, drains, reader, unread, 5*time.Second, now, sleep); err == nil || !strings.Contains(err.Error(), "read which projects the reader sees: answered 500") {
		t.Errorf("a wait whose read of the projects the reader sees failed answered %v, want a stop naming that read", err)
	}

	owe(0)
	c.oweApart(t)
	sleeps = 0
	reads.Store(0)
	if debts, err := drainSetupDebts(ctx, conn, c.js, drains, reader, seen, 5*time.Second, now, sleep); err != nil || sleeps != 0 || reads.Load() != 0 ||
		!reflect.DeepEqual(debts, []backgroundDebt{{Loop: "compaction sweep", Unit: "documents", OwedDeleted: &one, OwedNoRow: &one}}) {
		t.Errorf("a copy owing only a deleted document and an id with no row answered %+v, %v after %d polls and %d reads; want them counted apart and no wait", debts, err, sleeps, reads.Load())
	}

	owe(0)
	if debts, err := drainSetupDebts(ctx, conn, c.js, drains, reader, seen, 5*time.Second, now, sleep); err != nil || len(debts) != 0 || sleeps != 0 {
		t.Errorf("a copy owing nothing answered %+v, %v after %d polls; want nothing owed and no wait", debts, err, sleeps)
	}
}

func TestStepZeroReadsBWithTheEmbeddingQueueAtItsTarget(t *testing.T) {
	t.Parallel()
	c := openBackgroundCopy(t)
	ctx := context.Background()
	c.exec(t, `delete from embeddings`)
	c.exec(t, `insert into embeddings (kind, id, text_snapshot, content_hash)
		select 'comment_block', 'owed-' || g, 'owed text ' || g, 'o' || g from generate_series(1, 1500) g`)
	c.exec(t, `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding)
		select 'comment_block', 'done-' || g, 'text ' || g, 'h' || g, 'h' || g, array_fill(0.1::real, array[1536])::vector
		from generate_series(1, 2000) g`)
	c.exec(t, `update suggestion_outcome_cursor set event_id = 0`)
	conn := openBackgroundConn(t, c)
	never := func(context.Context, time.Duration) bool { return true }
	if got, err := waitEmbeddingPending(ctx, conn, 2000, 1000, time.Minute, never); err != nil || got != 1500 {
		t.Errorf("step 0 with 1,500 pending and a target of 2,000 answered %d, %v; want 1,500 at once", got, err)
	}
	if _, err := waitEmbeddingPending(ctx, conn, 1200, 1000, 0, never); err == nil || !strings.Contains(err.Error(), "embedding queue: it still holds 1500") {
		t.Errorf("step 0 whose queue never came down to its target answered %v, want a stop naming the embedding queue", err)
	}
	if _, err := waitEmbeddingPending(ctx, conn, 2500, 2000, time.Minute, never); err == nil || !strings.Contains(err.Error(), "below the floor of 2000") {
		t.Errorf("step 0 whose queue holds fewer than its floor answered %v, want a stop naming the floor", err)
	}

	before, _ := c.run(t, backgroundPhaseBefore, "1", "-embed-pending", "2000")
	if before.Embedding == nil || *before.Embedding != (backgroundEmbedding{Pending: 1500, Embedded: 2000}) {
		t.Errorf("the step 0 file holds the embedding queue at %+v, want 1,500 pending and 2,000 embedded", before.Embedding)
	}
	c.exec(t, `update embeddings set embedded_hash = content_hash, embedding = array_fill(0.1::real, array[1536])::vector where id in ('owed-1', 'owed-2')`)
	_, _ = c.run(t, backgroundPhaseHeld, "1")
	start, loops := c.run(t, backgroundPhaseStart, "2", "-before", c.file(backgroundPhaseBefore, "1"), "-held", c.file(backgroundPhaseHeld, "1"), "-phase-record", c.phaseRecord(t, 2))
	if start.EmbeddingAtRaise == nil || *start.EmbeddingAtRaise != (backgroundEmbedding{Pending: 1498, Embedded: 2002}) {
		t.Errorf("the start file holds the queue before the raise at %+v, want 1,498 pending and 2,002 embedded (step 5)", start.EmbeddingAtRaise)
	}
	if start.Embedding == nil || start.Embedding.Pending != 3000 || loops["embedding queue"].Owed != 3000 {
		t.Errorf("the start file holds the queue after the raise at %+v (counted %d), want 2 × max(1,500, 1,498) = 3,000 pending", start.Embedding, loops["embedding queue"].Owed)
	}
	if err := runBackground([]string{"-pg-file", c.pgFile, "-phase", backgroundPhaseHeld, "-embed-pending", "2000", "-out", filepath.Join(c.dir, "x.json")}); err == nil {
		t.Error("-embed-pending was taken at a phase other than step 0")
	}
	if err := runBackground([]string{"-pg-file", c.pgFile, "-phase", backgroundPhaseBefore, "-embed-pending", "1000", "-embed-wait", "1ms", "-out", filepath.Join(c.dir, "x.json")}); err == nil || !strings.Contains(err.Error(), "is not above -embed-floor 1000") {
		t.Errorf("-embed-pending at its floor gave %v, want a refusal naming the floor", err)
	}
}

// The drains read through the copy's Dispatch with the reader's token: each owed document's text,
// whose answer's status the drain judges, and whether the reader sees each project, which the
// project route answers 404 PROJECT_NOT_FOUND for a project its caller does not see. Any other
// answer of that route, a 404 of another code among them, leaves the projects unknown and is an
// error naming the project and the answer.
func TestTheDrainsReadDocumentsAndProjectsThroughTheCopysDispatch(t *testing.T) {
	t.Parallel()
	if projectNotFoundCode != apicode.ProjectNotFound.Name() || apicode.ProjectNotFound.Status() != http.StatusNotFound {
		t.Errorf("the drains take %q for a project the reader does not see, and the server answers it %s %d", projectNotFoundCode, apicode.ProjectNotFound.Name(), apicode.ProjectNotFound.Status())
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer reader" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/v1/artifacts/doc-1/text":
			_, _ = w.Write([]byte("# text"))
		case "/api/v1/artifacts/doc-2/text":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no such document","code":"ARTIFACT_TEXT_NOT_FOUND"}`))
		case "/api/v2/projects/SEEN/controller":
			_, _ = w.Write([]byte(`{"session":null}`))
		case "/api/v2/projects/HID/controller":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"project not found","code":"PROJECT_NOT_FOUND"}`))
		case "/api/v2/projects/ODD/controller":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no route","code":"NOT_FOUND"}`))
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	t.Cleanup(srv.Close)
	ctx := context.Background()
	read := httpDocumentReader(srv.Client(), srv.URL, "reader")
	for id, want := range map[string]int{"doc-1": http.StatusOK, "doc-2": http.StatusNotFound} {
		if status, err := read(ctx, id); status != want || err != nil {
			t.Errorf("the read of %s answered %d, %v; want %d", id, status, err, want)
		}
	}
	seen := httpProjectsSeen(srv.Client(), srv.URL, "reader")
	if got, err := seen(ctx, []string{"SEEN", "HID"}); err != nil || !maps.Equal(got, map[string]bool{"SEEN": true, "HID": false}) {
		t.Errorf("the reader sees %v, %v; want SEEN and not HID", got, err)
	}
	for project, want := range map[string]string{"ODD": "answered 404 NOT_FOUND", "BAD": "answered 500"} {
		if _, err := seen(ctx, []string{"SEEN", project}); err == nil || !strings.Contains(err.Error(), project) || !strings.Contains(err.Error(), want) {
			t.Errorf("a probe of %s answered %v, want an error naming it and %q", project, err, want)
		}
	}
	if _, err := httpProjectsSeen(srv.Client(), srv.URL, "another")(ctx, []string{"SEEN"}); err == nil || !strings.Contains(err.Error(), "answered 401") {
		t.Errorf("a probe its token was refused answered %v, want an error naming the 401", err)
	}
}

func TestStepOneTakesItsDispatchAndTokenByFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	pgFile := filepath.Join(dir, "pg-url")
	if err := os.WriteFile(pgFile, []byte("postgres://dispatch@127.0.0.1:1/dispatch\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"-phase", backgroundPhaseDrain},
		{"-phase", backgroundPhaseDrain, "-url", "http://dispatch"},
		{"-phase", backgroundPhaseStart, "-url", "http://dispatch"},
	} {
		err := runBackground(append([]string{"-pg-file", pgFile, "-out", filepath.Join(dir, "x.json")}, args...))
		if err == nil || !strings.Contains(err.Error(), "-url") {
			t.Errorf("loadgen background %v answered %v, want a refusal naming -url and -token-file", args, err)
		}
	}
	b, _ := json.Marshal(backgroundFile{Phase: backgroundPhaseDrain, Drained: []backgroundDrained{{Loop: "x"}}})
	if !strings.Contains(string(b), `"drained":[{"loop":"x"`) {
		t.Errorf("step 1's file does not carry its drains: %s", b)
	}
}

func TestTheSettlementResumptionIsCoveredWithItsRatioNotGated(t *testing.T) {
	t.Parallel()
	i := slices.IndexFunc(backgroundLoops, func(def backgroundLoopDef) bool { return def.name == "settlement resumption" })
	if i < 0 {
		t.Fatal("backgroundLoops counts no settlement resumption")
	}
	def := backgroundLoops[i]
	if def.class != classUngated || !def.class.covered() || !def.class.drained() {
		t.Fatalf("the settlement resumption is classed %q, want %q: covered, drained by the phase, its ratio not gated", def.class, classUngated)
	}
	for _, words := range []string{"docs.ShutdownDrainBudget", "not M times anything", `"at a chosen multiple of today's"`} {
		if !strings.Contains(def.why, words) {
			t.Errorf("the settlement resumption's reason does not say %s: %q", words, def.why)
		}
	}
	if docs.ShutdownDrainBudget <= 0 {
		t.Errorf("the drain the reason rests on is %s", docs.ShutdownDrainBudget)
	}
	missing := make([]string, len(backgroundLoops))
	hows, err := backgroundHows(context.Background(), nil, backgroundPhaseStart, 1, nil, nil, missing)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	renderBackgroundMarkdown(&b, reportBackground{Start: &backgroundFile{Phase: backgroundPhaseStart, Multiple: 1, Loops: []backgroundLoop{
		{Loop: def.name, Unit: def.unit, Class: def.class.String(), How: hows[i]}}}})
	row := ""
	for _, line := range strings.Split(b.String(), "\n") {
		if strings.HasPrefix(line, "| settlement resumption |") {
			row = line
		}
	}
	if !strings.Contains(row, "covered, ratio not gated") || !strings.Contains(row, "at a chosen multiple of today") {
		t.Errorf("the report's row of the settlement resumption does not print its class and reason: %q", row)
	}
}

func TestAShortRaiseRaisesNoLoop(t *testing.T) {
	t.Parallel()
	c := openBackgroundCopy(t)
	c.exec(t, `delete from embeddings`)
	c.exec(t, `delete from check_states_owed`)
	c.exec(t, `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding)
		select 'comment_block', 'done-' || g, 'text ' || g, 'h' || g, 'h' || g, array_fill(0.1::real, array[1536])::vector
		from generate_series(1, 30) g`)
	counts := func(phase string, embeddings, checks int64) string {
		f := backgroundFile{Phase: phase, Multiple: 1}
		for _, def := range backgroundLoops {
			l := backgroundLoop{Loop: def.name}
			switch def.name {
			case "embedding queue":
				l.Owed = embeddings
			case "check states settler":
				l.Owed = checks
			}
			f.Loops = append(f.Loops, l)
		}
		path := filepath.Join(c.dir, phase+".json")
		b, _ := json.Marshal(f)
		if err := os.WriteFile(path, b, 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	before, held := counts(backgroundPhaseBefore, 10, 50), counts(backgroundPhaseHeld, 10, 50)
	err := runBackground([]string{"-pg-file", c.pgFile, "-nats", c.natsURL, "-phase", backgroundPhaseStart, "-multiple", "2",
		"-before", before, "-held", held, "-phase-record", c.phaseRecord(t, 2), "-out", filepath.Join(c.dir, "start.json")})
	if err == nil || !strings.Contains(err.Error(), "check states settler") || !strings.Contains(err.Error(), "no loop was raised") {
		t.Fatalf("a raise the copy holds too few check states for answered %v, want a stop naming the check states settler", err)
	}
	var pending int64
	if err := c.database.Pool.QueryRow(context.Background(), embeddingQueueCount()).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 0 {
		t.Errorf("the short raise left %d embeddings owed: the embedding queue, raised before the check states settler, kept its raise", pending)
	}
}
