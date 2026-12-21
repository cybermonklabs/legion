package main

//ci:reads packages/envoy/internal/dispatch/api/route_*.go TestStepOneReadsEachOwedDocumentThroughARouteWhoseReadQueuesItsCompaction parses the routes whose read queues a document's compaction

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/legionfacts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/mergestate"
)

// serverPeriods are the periods of the server's loops that drain a phase loop, where the server
// exports one: each drain's bound must cover its loop's period.
var serverPeriods = map[string]time.Duration{
	"settlement resumption":   docs.SettlementResumeInterval,
	"term statistics refresh": dispatchapi.SearchTermStatsInterval,
	"Legion facts":            legionfacts.Freshness,
	"deploy fan-out":          delivery.DeployFanOutScan,
	"merge window reconcile":  delivery.WindowReconcileInterval,
	"merge window":            mergewindow.PassInterval,
	"maintenance sweep":       dispatchapi.MaintenanceSweepInterval,
	"CI verify":               cireconcile.VerifyInterval,
	"merge-state reader":      mergestate.PassInterval,
}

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

func TestEveryLoopThePhaseFeedsHasADrainWithinStepOnesBound(t *testing.T) {
	phase := map[string]bool{}
	for _, name := range phaseLoops() {
		phase[name] = true
		drain, ok := phaseDrains[name]
		switch {
		case !ok:
			t.Errorf("the pre-window phase feeds %s, and step 1 has no drain of it (phaseDrains)", name)
			continue
		case strings.TrimSpace(drain.how) == "":
			t.Errorf("step 1's drain of %s says nothing of what drains it", name)
		case drain.bound <= 0 || drain.bound > phaseDrainBound:
			t.Errorf("step 1's drain of %s waits %s, outside (0, %s]", name, drain.bound, phaseDrainBound)
		}
		if period, ok := serverPeriods[name]; ok && drain.bound <= period {
			t.Errorf("step 1 waits %s for %s, which the server drains every %s", drain.bound, name, period)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(phaseDrains)) {
		if !phase[name] {
			t.Errorf("step 1 drains %s, which is no loop the pre-window phase feeds", name)
		}
	}
	if len(phase) == 0 {
		t.Fatal("backgroundLoops names no loop the pre-window phase feeds")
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
		file, err := parser.ParseFile(fset, path, nil, 0)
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
	patterns := documentCompactionReads(t)
	if len(patterns) == 0 {
		t.Fatal("read no route whose read class names docsCompactionNote: the server marks a compaction-queuing read elsewhere now")
	}
	if !slices.Contains(patterns, phaseDocumentRead) {
		t.Errorf("step 1 reads each owed document at GET %s, which is no route whose read queues the document's compaction (%v)", phaseDocumentRead, patterns)
	}
	if !phaseDrains["compaction sweep"].readDocuments {
		t.Error("step 1 does not read the compaction sweep's documents, so the copy's owed documents wait for the hourly sweep")
	}
}

func TestStepOneDrainsEachLoopAndStopsNamingOneStillOwing(t *testing.T) {
	c := openBackgroundCopy(t)
	ctx := context.Background()
	owedDocs := []string{"00000000-0000-4000-a000-000000000001", "00000000-0000-4000-a000-000000000002", "00000000-0000-4000-a000-000000000003"}
	for _, id := range owedDocs {
		c.exec(t, `insert into doc_compaction_owed (artifact_id) values ($1)`, id)
	}
	c.exec(t, `insert into events (seq, type, actor, payload, notify)
		select g, 'loadtest.fixture', '{}'::jsonb, '{}'::jsonb, false from generate_series(1, 2) g`)
	conn := openBackgroundConn(t, c)
	js := c.js
	// The server's compaction queue, which compacts a document read cold: here the read deletes its
	// owed row, as the queue's fold does.
	var mu sync.Mutex
	var read []string
	reader := func(ctx context.Context, id string) error {
		mu.Lock()
		read = append(read, id)
		mu.Unlock()
		_, err := c.database.Pool.Exec(ctx, `delete from doc_compaction_owed where artifact_id = $1`, id)
		return err
	}
	drains := map[string]phaseDrain{}
	for name, d := range phaseDrains {
		d.bound = 300 * time.Millisecond
		drains[name] = d
	}
	drained, err := drainPhaseLoops(ctx, conn, js, drains, 50*time.Millisecond, reader, sleepFor)
	if err == nil || !strings.Contains(err.Error(), "outbox publisher (2 events left") {
		t.Fatalf("step 1 with two unpublished events and no server to publish them answered %v, want a stop naming the outbox publisher and what it left", err)
	}
	slices.Sort(read)
	if !slices.Equal(read, owedDocs) {
		t.Errorf("step 1 read %v, want each owed document once, %v", read, owedDocs)
	}
	byLoop := map[string]backgroundDrained{}
	for _, d := range drained {
		byLoop[d.Loop] = d
	}
	if len(drained) != len(phaseLoops()) {
		t.Errorf("step 1 recorded %d drains, want one of each of the %d loops the phase feeds", len(drained), len(phaseLoops()))
	}
	if d := byLoop["compaction sweep"]; d.OwedAtStart != 3 || d.Left != 0 || d.Read != 3 || d.ReadFailed != 0 {
		t.Errorf("step 1's drain of the compaction sweep is %+v, want 3 owed at its start, 3 read and 0 left", d)
	}
	if d := byLoop["outbox publisher"]; d.OwedAtStart != 2 || d.Left != 2 {
		t.Errorf("step 1's drain of the outbox is %+v, want 2 owed and 2 left at its bound", d)
	}
	if strings.Contains(err.Error(), "compaction sweep (") || strings.Contains(err.Error(), "edit notices (") {
		t.Errorf("step 1 names a loop it drained, or one that owed nothing: %v", err)
	}
	// With no unpublished event, every loop drains and step 1 answers no error.
	c.exec(t, `update events set published_at = now()`)
	c.exec(t, `insert into issue_facts_cursor (name, position) values ('events', (select max(id) from events))
		on conflict (name) do update set position = excluded.position`)
	if _, err := drainPhaseLoops(ctx, conn, js, drains, 50*time.Millisecond, reader, sleepFor); err != nil {
		t.Errorf("step 1 on a copy owing nothing answered %v", err)
	}
}

// Step 1 drains the coverage counts' rows at or below the largest id at its start: rows the
// embedder writes during the step are its standing work, not the step's, so a table it keeps
// writing to still drains, and the drain records its mark and the rows written past it.
func TestStepOneDrainsTheCoverageRowsAtOrBelowItsStartMark(t *testing.T) {
	c := openBackgroundCopy(t)
	ctx := context.Background()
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
	drains := map[string]phaseDrain{}
	for name, d := range phaseDrains {
		d.bound = 300 * time.Millisecond
		drains[name] = d
	}
	drained, err := drainPhaseLoops(ctx, conn, c.js, drains, 50*time.Millisecond, func(context.Context, string) error { return nil }, foldAndWrite)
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

// Step 0's setup wait drains each loop step 1 drains that owes work at its start: it reads each
// document the compaction sweep owes once, waits for each loop to begin draining within its step 1
// bound, reads its rate from the minute after, and waits for it to reach 0 within its delay and
// twice the time that rate gives its work, or its step 1 bound where that is longer; a loop that
// does not begin draining, or is past its bound, stops the wait naming its numbers, and a copy
// owing nothing waits for nothing.
func TestStepZeroDrainsEachLoopsOwedWorkWithinTheBoundItsFirstMinuteGives(t *testing.T) {
	c := openBackgroundCopy(t)
	ctx := context.Background()
	conn := openBackgroundConn(t, c)
	settle := func(ctx context.Context) error {
		_, err := c.database.Pool.Exec(ctx, `with published as (update events set published_at = now() where published_at is null)
			insert into issue_facts_cursor (name, position) values ('events', (select coalesce(max(id), 0) from events))
			on conflict (name) do update set position = excluded.position`)
		return err
	}
	if err := settle(ctx); err != nil {
		t.Fatal(err)
	}
	owe := func(n int) {
		c.exec(t, `delete from doc_compaction_owed`)
		c.exec(t, `insert into doc_compaction_owed (artifact_id) select gen_random_uuid() from generate_series(1, $1)`, n)
	}
	compactOne := func(ctx context.Context) error {
		_, err := c.database.Pool.Exec(ctx, `delete from doc_compaction_owed where artifact_id = (select artifact_id from doc_compaction_owed limit 1)`)
		return err
	}
	var reads atomic.Int64
	reader := func(context.Context, string) error { reads.Add(1); return nil }
	drains := map[string]phaseDrain{}
	for name, d := range phaseDrains {
		d.bound = 2 * time.Minute
		drains[name] = d
	}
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
	// in, as a loop at a longer period's pass does.
	owe(10)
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
	debts, err := drainSetupDebts(ctx, conn, c.js, drains, reader, 5*time.Second, now, sleep)
	if err != nil {
		t.Fatalf("a wait whose loops each drain within their bounds answered %v", err)
	}
	want := []backgroundDebt{
		{Loop: "outbox publisher", Unit: "events", OwedAtStart: 2, DrainStartSeconds: 95, AfterMinute: 0, RatePerSecond: 0.4, BoundSeconds: 120, WaitedSeconds: 100},
		{Loop: "compaction sweep", Unit: "documents", OwedAtStart: 10, Read: 10, DrainStartSeconds: 100, AfterMinute: 0, RatePerSecond: 0.2, BoundSeconds: 200, WaitedSeconds: 150},
		{Loop: "Legion facts", Unit: "events", OwedAtStart: 2, DrainStartSeconds: 95, AfterMinute: 0, RatePerSecond: 0.4, BoundSeconds: 120, WaitedSeconds: 100},
	}
	if !slices.Equal(debts, want) || reads.Load() != 10 {
		t.Errorf("the wait recorded %+v after %d reads, want %+v after 10", debts, reads.Load(), want)
	}

	// A loop whose step 1 bound is longer than the time its first minute's rate gives its work
	// keeps its step 1 bound.
	slow := maps.Clone(drains)
	sweep := slow["compaction sweep"]
	sweep.bound = 5 * time.Minute
	slow["compaction sweep"] = sweep
	owe(10)
	now, sleep = clocked(func(ctx context.Context, poll int) error {
		if poll%2 == 0 && (poll <= 12 || poll > 40) {
			return compactOne(ctx)
		}
		return nil
	})
	debts, err = drainSetupDebts(ctx, conn, c.js, slow, reader, 5*time.Second, now, sleep)
	if want := []backgroundDebt{{Loop: "compaction sweep", Unit: "documents", OwedAtStart: 10, Read: 10, DrainStartSeconds: 5, AfterMinute: 4, RatePerSecond: 0.1, BoundSeconds: 300, WaitedSeconds: 240}}; err != nil || !slices.Equal(debts, want) {
		t.Errorf("a loop that drains within its step 1 bound, past the time its rate gives, answered %+v, %v; want %+v", debts, err, want)
	}

	owe(30)
	now, sleep = clocked(func(ctx context.Context, poll int) error {
		if poll <= 12 {
			return compactOne(ctx)
		}
		return nil
	})
	if _, err := drainSetupDebts(ctx, conn, c.js, drains, reader, 5*time.Second, now, sleep); err == nil ||
		!strings.Contains(err.Error(), "compaction sweep: 18 of the 30 documents owed at its start left after 305 s, past its bound of 300 s (0 s before it began draining, then 2 times the time its first minute's 0.20 documents a second gives the work)") {
		t.Errorf("a loop that stops draining after its first minute answered %v, want a stop naming what is left and the bound its rate gives", err)
	}

	owe(10)
	now, sleep = clocked(func(context.Context, int) error { return nil })
	if _, err := drainSetupDebts(ctx, conn, c.js, drains, reader, 5*time.Second, now, sleep); err == nil ||
		!strings.Contains(err.Error(), "compaction sweep: none of the 10 documents owed at its start drained within its step 1 bound, 2m0s") {
		t.Errorf("a loop that drains nothing answered %v, want a stop at its step 1 bound naming what it owes", err)
	}

	owe(0)
	sleeps = 0
	if debts, err := drainSetupDebts(ctx, conn, c.js, drains, reader, 5*time.Second, now, sleep); err != nil || len(debts) != 0 || sleeps != 0 {
		t.Errorf("a copy owing nothing answered %+v, %v after %d polls; want nothing owed and no wait", debts, err, sleeps)
	}
}

func TestStepZeroReadsBWithTheEmbeddingQueueAtItsTarget(t *testing.T) {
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
	start, loops := c.run(t, backgroundPhaseStart, "2", "-before", c.file(backgroundPhaseBefore, "1"), "-held", c.file(backgroundPhaseHeld, "1"))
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

func TestStepOneTakesItsDispatchAndTokenByFile(t *testing.T) {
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
		"-before", before, "-held", held, "-out", filepath.Join(c.dir, "start.json")})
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
