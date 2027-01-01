//go:build !race && testhooks

package documents_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const partsEdits = 6

type partsStatement struct {
	sql  string
	args []any
	took time.Duration
}

type partsTrip struct {
	kind         string
	statements   []partsStatement
	began, ended time.Time
	last         time.Time
	phase        editPhase
	own          bool
}

type partsTripKey struct{}

type partsTracer struct {
	*editTracer
	mu    sync.Mutex
	trips []*partsTrip

	splits  atomic.Bool
	apart   atomic.Bool
	singles map[string]*partsSingle
	order   []string
}

type partsSingle struct {
	calls, arguments int
	took             time.Duration
}

var endsATransaction = regexp.MustCompile(`(?i)^\s*(begin|commit|rollback|savepoint|release)\b`)

func (p *partsTracer) alone(ctx context.Context, conn *pgx.Conn, batch *pgx.Batch) {
	trace := p.current.Load()
	if !p.splits.Load() || trace == nil || ctx.Value(editRequestKey{}) != trace || conn.PgConn().TxStatus() != 'T' ||
		slices.ContainsFunc(batch.QueuedQueries, func(query *pgx.QueuedQuery) bool { return endsATransaction.MatchString(query.SQL) }) {
		return
	}
	p.apart.Store(true)
	defer p.apart.Store(false)
	for pass := range 2 {
		if _, err := conn.Exec(ctx, "savepoint alone"); err != nil {
			fmt.Printf("PARTS-REFUSED what=alone error=%q\n", oneLine(err.Error(), 300))
			return
		}
		for index, query := range batch.QueuedQueries {
			explained := pass == 0 && strings.Contains(query.SQL, "insert into artifact_versions (")
			began := time.Now()
			var err error
			if explained {
				var rows pgx.Rows
				if rows, err = conn.Query(ctx, "explain (analyze, buffers, wal) "+query.SQL, query.Arguments...); err == nil {
					var lines []string
					lines, err = pgx.CollectRows(rows, pgx.RowTo[string])
					for _, line := range lines {
						fmt.Printf("PARTS-EXPLAIN %s\n", line[:min(len(line), 300)])
					}
				}
			} else {
				_, err = conn.Exec(ctx, query.SQL, query.Arguments...)
			}
			took := time.Since(began)
			if err != nil {
				fmt.Printf("PARTS-REFUSED what=alone n=%d sql=%q error=%q\n", index+1, oneLine(query.SQL, 120), oneLine(err.Error(), 300))
				break
			}
			if pass == 0 {
				continue
			}
			key := oneLine(query.SQL, 260)
			if p.singles[key] == nil {
				p.singles[key] = &partsSingle{}
				p.order = append(p.order, key)
			}
			p.singles[key].calls++
			p.singles[key].took += took
			p.singles[key].arguments += argumentBytes(query.Arguments)
		}
		if _, err := conn.Exec(ctx, "rollback to savepoint alone; release savepoint alone"); err != nil {
			fmt.Printf("PARTS-REFUSED what=alone error=%q\n", oneLine(err.Error(), 300))
			return
		}
	}
}

func eachAlone(t *testing.T, rig *editRig, recorder *partsTracer, given editedDocument, shape string, edits [][]model.EditOp) {
	t.Helper()
	recorder.singles, recorder.order = map[string]*partsSingle{}, nil
	recorder.splits.Store(true)
	for _, ops := range edits {
		rig.edit(t, given, editRequest{ops: ops})
	}
	recorder.splits.Store(false)
	recorder.take()
	for _, key := range recorder.order {
		single, each := recorder.singles[key], float64(len(edits))
		fmt.Printf("PARTS-ALONE shape=%s calls=%.1f took=%.2f arguments=%.0f sql=%q\n", shape, float64(single.calls)/each, ms(single.took)/each, float64(single.arguments)/each, key)
	}
}

func (p *partsTracer) open(ctx context.Context, kind string) (context.Context, *partsTrip) {
	trace := p.current.Load()
	if trace == nil {
		return ctx, &partsTrip{}
	}
	trace.mu.Lock()
	phase := trace.phase
	trace.mu.Unlock()
	now := time.Now()
	trip := &partsTrip{kind: kind, began: now, last: now, phase: phase, own: ctx.Value(editRequestKey{}) == trace}
	return context.WithValue(ctx, partsTripKey{}, trip), trip
}

func (p *partsTracer) done(ctx context.Context) {
	if trip, ok := ctx.Value(partsTripKey{}).(*partsTrip); ok {
		trip.ended = time.Now()
		p.mu.Lock()
		p.trips = append(p.trips, trip)
		p.mu.Unlock()
	}
}

func (p *partsTracer) take() []*partsTrip {
	p.mu.Lock()
	defer p.mu.Unlock()
	trips := p.trips
	p.trips = nil
	slices.SortStableFunc(trips, func(a, b *partsTrip) int { return a.began.Compare(b.began) })
	return trips
}

func (p *partsTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if p.apart.Load() {
		return ctx
	}
	ctx = p.editTracer.TraceQueryStart(ctx, conn, data)
	ctx, trip := p.open(ctx, "query")
	trip.statements = append(trip.statements, partsStatement{sql: data.SQL, args: data.Args})
	return ctx
}

func (p *partsTracer) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if p.apart.Load() {
		return
	}
	if trip, ok := ctx.Value(partsTripKey{}).(*partsTrip); ok && len(trip.statements) > 0 {
		trip.statements[0].took = time.Since(trip.began)
	}
	p.done(ctx)
	p.editTracer.TraceQueryEnd(ctx, conn, data)
}

func (p *partsTracer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	p.alone(ctx, conn, data.Batch)
	ctx = p.editTracer.TraceBatchStart(ctx, conn, data)
	ctx, _ = p.open(ctx, "batch")
	return ctx
}

func (p *partsTracer) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	if trip, ok := ctx.Value(partsTripKey{}).(*partsTrip); ok {
		now := time.Now()
		trip.statements = append(trip.statements, partsStatement{sql: data.SQL, args: data.Args, took: now.Sub(trip.last)})
		trip.last = now
	}
	p.editTracer.TraceBatchQuery(ctx, conn, data)
}

func (p *partsTracer) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	p.done(ctx)
	p.editTracer.TraceBatchEnd(ctx, conn, data)
}

func (p *partsTracer) TracePrepareStart(ctx context.Context, _ *pgx.Conn, data pgx.TracePrepareStartData) context.Context {
	if p.apart.Load() {
		return ctx
	}
	ctx, trip := p.open(ctx, "prepare")
	trip.statements = append(trip.statements, partsStatement{sql: data.SQL})
	return ctx
}

func (p *partsTracer) TracePrepareEnd(ctx context.Context, _ *pgx.Conn, data pgx.TracePrepareEndData) {
	if p.apart.Load() {
		return
	}
	if !data.AlreadyPrepared {
		p.done(ctx)
	}
}

func oneLine(sql string, most int) string {
	line := strings.Join(strings.Fields(sql), " ")
	if len(line) > most {
		line = line[:most]
	}
	return line
}

func ms(took time.Duration) float64 { return float64(took.Microseconds()) / 1000 }

func medianMS(times []time.Duration) float64 { return medianSeconds(times) * 1000 }

func argumentBytes(args []any) (size int) {
	for _, arg := range args {
		switch value := arg.(type) {
		case string:
			size += len(value)
		case []byte:
			size += len(value)
		case [][]byte:
			for _, one := range value {
				size += len(one)
			}
		case []string:
			for _, one := range value {
				size += len(one)
			}
		}
	}
	return size
}

func printTrips(shape string, timed timedEdit, trips []*partsTrip) {
	number, last := 0, time.Time{}
	for _, trip := range trips {
		if !trip.own {
			continue
		}
		number++
		gap := time.Duration(0)
		if !last.IsZero() {
			gap = trip.began.Sub(last)
		}
		if trip.ended.After(last) {
			last = trip.ended
		}
		first := ""
		if len(trip.statements) > 0 {
			first = oneLine(trip.statements[0].sql, 150)
		}
		fmt.Printf("PARTS-TRIP shape=%s n=%d at=%.1f own-before=%.1f took=%.1f phase=%q kind=%s statements=%d first=%q\n", shape, number,
			ms(trip.began.Sub(timed.granted)), ms(gap), ms(trip.ended.Sub(trip.began)), trip.phase, trip.kind, len(trip.statements), first)
		if len(trip.statements) > 1 {
			for index, statement := range trip.statements {
				fmt.Printf("PARTS-SQL shape=%s n=%d.%d took=%.1f arguments=%d sql=%q\n", shape, number, index+1, ms(statement.took), argumentBytes(statement.args), oneLine(statement.sql, 170))
			}
		}
	}
	fmt.Printf("PARTS-TRIPS shape=%s trips=%d hold=%.1f request=%.1f\n", shape, number, ms(timed.hold), ms(timed.request))
}

func shortened(t *testing.T, markdown string, wanted int) string {
	t.Helper()
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse the given document: %v", err)
	}
	size := 0
	var kept []*pmdoc.Node
	for _, block := range tree.Children {
		one := *tree
		one.Children = []*pmdoc.Node{block}
		length := len(markdownOf(t, &one))
		if length > wanted/3 || size+length > wanted {
			continue
		}
		kept, size = append(kept, block), size+length
	}
	tree.Children = kept
	return markdownOf(t, tree)
}

func withoutTypedBlocks(markdown string) string {
	var kept []string
	for _, line := range strings.Split(markdown, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), ":::") {
			line = ""
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}

//nolint:paralleltest // it times the work of the whole process.
func TestThePartsOfStoringAVersion(t *testing.T) {
	file := os.Getenv(givenFileEnv)
	if file == "" {
		t.Skip("no given document")
	}
	text, err := os.ReadFile(file) //nolint:gosec // G304: the file that the caller names.
	if err != nil {
		t.Fatal(err)
	}
	issue := os.Getenv(givenSpecEnv)
	plain := withoutTypedBlocks(string(text))
	small := shortened(t, plain, 100_000)
	for _, shape := range []struct{ name, spec, history, text string }{
		{"spec-100KB", issue, "", small},
		{"spec-400KB", issue, "", shortened(t, plain, 400_000)},
		{"spec-920KB", issue, "", plain},
		{"document-920KB", "", "", plain},
	} {
		if only := os.Getenv("EDIT_TIME_ONLY"); only != "" && shape.name != only {
			continue
		}
		t.Run(shape.name, func(t *testing.T) {
			t.Setenv(givenSpecEnv, shape.spec)
			filled := givenDocumentOf(t, shape.name, shape.history, shape.text)
			database := storetest.OpenFilled(t, filled)
			tracer := &editTracer{}
			recorder := &partsTracer{editTracer: tracer}
			rig := newEditRigOn(newEditServer(t, database, recorder), newEditServer(t, database, nil), tracer)
			warmUp(t, rig, rig.named(t, warmUpDocument))
			given := rig.given(t)
			tree := treeOf(t, decodedState(t, rig.stored(t, given)))
			places := manyPlaces(markdownOf(t, tree), tree, partsEdits, 1)
			if len(places) < partsEdits {
				t.Fatalf("the document has %d places, want %d", len(places), partsEdits)
			}
			ctx := context.Background()
			if _, err := database.Pool.Exec(ctx, "vacuum (analyze)"); err != nil {
				t.Fatal(err)
			}
			if os.Getenv("EDIT_TIME_NO_WORDS") != "" {
				if _, err := database.Pool.Exec(ctx, "create or replace function artifact_versions_search() returns trigger language plpgsql as $$ begin new.search := ''::tsvector; return new; end $$"); err != nil {
					t.Fatalf("leave the words out of a save: %v", err)
				}
				rig.edit(t, given, editRequest{ops: []model.EditOp{{Op: "replace", Find: places[0].phrase, With: places[0].phrase + " first"}}})
			}
			recorder.take()
			var insert, update partsStatement
			took, sizes := map[string][]time.Duration{}, map[string]int{}
			var order []string
			var holds, requests []time.Duration
			for number, place := range places {
				timed := rig.edit(t, given, editRequest{ops: []model.EditOp{{Op: "replace", Find: place.phrase, With: place.phrase + " again"}}})
				trips := recorder.take()
				holds, requests = append(holds, timed.hold), append(requests, timed.request)
				for _, trip := range trips {
					for _, statement := range trip.statements {
						key := string(trip.phase) + "|" + oneLine(statement.sql, 200)
						if len(took[key]) == 0 {
							order = append(order, key)
						}
						took[key], sizes[key] = append(took[key], statement.took), argumentBytes(statement.args)
						switch {
						case strings.Contains(statement.sql, "insert into artifact_versions (") && trip.own:
							insert = statement
						case strings.Contains(statement.sql, "insert into doc_updates") && trip.own:
							update = statement
						}
					}
				}
				if number == len(places)-1 {
					printTrips(shape.name, timed, trips)
				}
			}
			fmt.Printf("PARTS-EDIT shape=%s edits=%d hold=%.1f request=%.1f\n", shape.name, len(holds), medianMS(holds), medianMS(requests))
			for _, key := range order {
				fmt.Printf("PARTS-STATEMENT shape=%s calls=%d median=%.2f arguments=%d %s\n", shape.name, len(took[key]), medianMS(took[key]), sizes[key], key)
			}
			if insert.sql == "" || update.sql == "" {
				t.Fatalf("the edit inserted a version: %t, and appended an update: %t", insert.sql != "", update.sql != "")
			}
			var markdown, kept, inRow, lexemes int64
			if err := database.Pool.QueryRow(ctx, `select octet_length(v.markdown), pg_column_size(v.markdown), coalesce(pg_column_size(v.search), 0), coalesce(length(v.search), 0)
				from artifact_versions v where v.artifact_id = $1 order by v.number desc limit 1`, given.id).Scan(&markdown, &kept, &inRow, &lexemes); err != nil {
				t.Fatal(err)
			}
			fmt.Printf("PARTS-SIZES shape=%s markdown=%d stored-markdown=%d vector=%d words=%d\n", shape.name, markdown, kept, inRow, lexemes)

			var edits [][]model.EditOp
			for _, place := range places {
				edits = append(edits, []model.EditOp{{Op: "replace", Find: place.phrase, With: place.phrase + " alone"}})
			}
			eachAlone(t, rig, recorder, given, shape.name, edits)
		})
	}
}

var _ = pmdoc.Parse

const builtParagraphs = 400

func builtDocument(words []string, size int) string {
	each := size / builtParagraphs
	var built strings.Builder
	built.WriteString("# A document of many paragraphs\n\n")
	for number, at := 0, 0; number < builtParagraphs; number++ {
		start := built.Len()
		fmt.Fprintf(&built, "Place%d stands here", number)
		for built.Len()-start < each {
			built.WriteString(" " + words[(at*7919)%len(words)])
			at++
		}
		built.WriteString(".\n\n")
	}
	return built.String()
}

func plainWords(text string) (words []string) {
	for _, word := range strings.Fields(text) {
		if !strings.ContainsFunc(word, func(letter rune) bool { return letter < 'a' || letter > 'z' }) {
			words = append(words, word)
		}
	}
	return words
}

//nolint:paralleltest // it times the work of the whole process.
func TestAnEditOfManyChanges(t *testing.T) {
	file := os.Getenv(givenFileEnv)
	if file == "" {
		t.Skip("no given document")
	}
	text, err := os.ReadFile(file) //nolint:gosec // G304: the file that the caller names.
	if err != nil {
		t.Fatal(err)
	}
	const shape = "small-180KB"
	database := storetest.OpenFilled(t, givenDocumentOf(t, shape, "", builtDocument(plainWords(string(text)), 180_000)))
	tracer := &editTracer{}
	recorder := &partsTracer{editTracer: tracer}
	rig := newEditRigOn(newEditServer(t, database, recorder), newEditServer(t, database, nil), tracer)
	warmUp(t, rig, rig.named(t, warmUpDocument))
	given := rig.given(t)
	tree := treeOf(t, decodedState(t, rig.stored(t, given)))
	var phrases []string
	for number := range 150 {
		phrases = append(phrases, fmt.Sprintf("Place%d stands here", number*builtParagraphs/150))
	}
	fmt.Printf("PARTS-PLACES shape=%s blocks=%d places=%d\n", shape, len(tree.Children), len(phrases))
	if _, err := database.Pool.Exec(context.Background(), "vacuum (analyze)"); err != nil {
		t.Fatal(err)
	}
	for _, count := range []int{1, 30, 150} {
		if count > len(phrases) {
			t.Errorf("the document has %d places, want %d", len(phrases), count)
			continue
		}
		name := fmt.Sprintf("%s-changes-%d", shape, count)
		edit := func(word string) (ops []model.EditOp) {
			for index := range count {
				phrase := phrases[index*len(phrases)/count]
				ops = append(ops, model.EditOp{Op: "replace", Find: phrase, With: phrase + " " + word})
			}
			return ops
		}
		rig.edit(t, given, editRequest{ops: edit("warm")})
		recorder.take()
		type seen struct {
			calls int
			took  time.Duration
		}
		statements, order := map[string]*seen{}, []string{}
		var holds, requests, under, before []time.Duration
		trips, edits := 0, 5
		for number := range edits {
			timed := rig.edit(t, given, editRequest{ops: edit(fmt.Sprintf("timed%d", number))})
			holds, requests = append(holds, timed.hold), append(requests, timed.request)
			var inside, outside time.Duration
			taken := recorder.take()
			for _, trip := range taken {
				if !trip.own || len(trip.statements) == 0 {
					continue
				}
				trips++
				took := trip.ended.Sub(trip.began)
				if trip.phase == underTheLock {
					inside += took
				} else {
					outside += took
				}
				key := fmt.Sprintf("%s|%s|%d|%s", trip.phase, trip.kind, len(trip.statements), oneLine(trip.statements[0].sql, 200))
				if trip.kind == "batch" {
					key = fmt.Sprintf("%s|batch|%s", trip.phase, oneLine(trip.statements[0].sql, 200))
				}
				if statements[key] == nil {
					statements[key] = &seen{}
					order = append(order, key)
				}
				statements[key].calls += len(trip.statements)
				statements[key].took += took
			}
			under, before = append(under, inside), append(before, outside)
			if number == edits-1 {
				printTrips(name, timed, taken)
			}
		}
		fmt.Printf("PARTS-CHANGES shape=%s changes=%d edits=%d hold=%.1f request=%.1f database-under=%.1f database-beside=%.1f trips=%.1f\n", shape, count, edits,
			medianMS(holds), medianMS(requests), medianMS(under), medianMS(before), float64(trips)/float64(edits))
		for _, key := range order {
			fmt.Printf("PARTS-TRIPS-OF shape=%s changes=%d statements=%.1f took=%.2f %s\n", shape, count, float64(statements[key].calls)/float64(edits), ms(statements[key].took)/float64(edits), key)
		}
		eachAlone(t, rig, recorder, given, name, [][]model.EditOp{edit("alone1"), edit("alone2"), edit("alone3")})
	}
}

func (r *editRig) uploads(t *testing.T, document editedDocument, name, markdown string) timedEdit {
	t.Helper()
	trace := &editTrace{lockKey: store.IssueOwner(document.issue).LockKey(), phase: beforeTheLock}
	var took time.Duration
	response := apitest.IssueDocumentUpload(t, http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.Method == http.MethodGet {
			r.handler.ServeHTTP(w, request)
			return
		}
		if !r.tracer.current.CompareAndSwap(nil, trace) {
			t.Error("the rig times one request at a time, and one is running")
		}
		defer r.tracer.current.Store(nil)
		began := time.Now()
		r.handler.ServeHTTP(w, request.WithContext(context.WithValue(request.Context(), editRequestKey{}, trace)))
		took = time.Since(began)
	}), document.issue, name, markdown)
	if response.Code >= 300 {
		t.Fatalf("the upload was answered %d: %s", response.Code, oneLine(response.Body.String(), 300))
	}
	trace.mu.Lock()
	defer trace.mu.Unlock()
	return timedEdit{granted: trace.granted, hold: trace.committed.Sub(trace.granted), request: took}
}

//nolint:paralleltest // it times the work of the whole process.
func TestTheCallsOfAnEditAndOfAnUpload(t *testing.T) {
	file := os.Getenv(givenFileEnv)
	if file == "" {
		t.Skip("no given document")
	}
	text, err := os.ReadFile(file) //nolint:gosec // G304: the file that the caller names.
	if err != nil {
		t.Fatal(err)
	}
	const name = "calls.md"
	plain := shortened(t, withoutTypedBlocks(string(text)), 100_000)
	database := storetest.OpenFilled(t, storetest.Filled{Key: "one document for the calls of an edit and of an upload", Fill: func(_ context.Context, database *store.Store) error {
		server := newEditServer(t, database, nil)
		server.namedIssues(t, plain)
		server.uploadWarmUp(t)
		server.upload(t, name, plain)
		server.index(t)
		server.stop()
		return nil
	}})
	tracer := &editTracer{}
	recorder := &partsTracer{editTracer: tracer}
	rig := newEditRigOn(newEditServer(t, database, recorder), newEditServer(t, database, nil), tracer)
	warmUp(t, rig, rig.named(t, warmUpDocument))
	document := rig.named(t, name)
	markdown := func() string { return markdownOf(t, treeOf(t, decodedState(t, rig.stored(t, document)))) }
	tree := treeOf(t, decodedState(t, rig.stored(t, document)))
	places := manyPlaces(markdownOf(t, tree), tree, 8, 1)
	if _, err := database.Pool.Exec(context.Background(), "vacuum (analyze)"); err != nil {
		t.Fatal(err)
	}
	for _, what := range []string{"edit", "upload"} {
		var holds, requests []time.Duration
		for number, place := range places {
			recorder.take()
			var timed timedEdit
			if what == "edit" {
				timed = rig.edit(t, document, editRequest{ops: []model.EditOp{{Op: "replace", Find: place.phrase, With: place.phrase + " edited"}}})
			} else {
				timed = rig.uploads(t, document, name, strings.Replace(markdown(), place.phrase, place.phrase+" uploaded", 1))
			}
			trips := recorder.take()
			if number > 1 {
				holds, requests = append(holds, timed.hold), append(requests, timed.request)
			}
			if number == len(places)-1 {
				printTrips("calls-of-an-"+what, timed, trips)
			}
		}
		fmt.Printf("PARTS-EDIT shape=calls-of-an-%s edits=%d hold=%.1f request=%.1f\n", what, len(holds), medianMS(holds), medianMS(requests))
	}
}
