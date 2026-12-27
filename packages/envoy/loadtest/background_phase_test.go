package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"maps"
	"net/http"
	"net/http/httptest"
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
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/gosource"
)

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

func (c backgroundCopy) clearTriggeredWork(t *testing.T) {
	t.Helper()
	c.exec(t, `delete from search_term_queue`)
	c.exec(t, `delete from search_coverage_deltas`)
	c.exec(t, `begin; set local dispatch.backlink_counts_worker = 'on'; delete from backlink_pending; delete from backlink_marks; commit`)
}

func (c backgroundCopy) oweApart(t *testing.T) {
	t.Helper()
	deleted := c.documents(t, "CMP", 1)[0]
	c.exec(t, `insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count) values ($1, now(), '{"kind":"user","id":"alice"}'::jsonb, 1)`, deleted)
	c.exec(t, `insert into doc_compaction_owed (artifact_id) values ($1), ('00000000-0000-4000-a000-0000000000ff')`, deleted)
	c.clearTriggeredWork(t)
}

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
	c.bindIntakeDurables(t)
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
	unread := func(context.Context, []string) (map[string]bool, error) { return nil, errors.New("answered 500") }
	if _, err := drainPhaseLoops(ctx, conn, js, drains, time.Minute, 50*time.Millisecond, reader, unread, wait); err == nil || !strings.Contains(err.Error(), "read which projects the reader sees: answered 500") {
		t.Errorf("step 1 whose read of the projects the reader sees failed answered %v, want a stop naming that read", err)
	}
}

// Steps 0 and 1 drain a loop only in the CI lane mode it runs in: in legacy mode (no control serves) the
// CI verify drain runs and stops naming the request left, and the CI intake drain is skipped saying
// why; once a control serves, the CI verify drain is skipped saying why and the CI intake drain, its
// three consumers bound, runs.
func TestEachCILaneDrainRunsOnlyInItsLanesMode(t *testing.T) {
	t.Parallel()
	c := openBackgroundCopy(t)
	ctx := context.Background()
	conn := openBackgroundConn(t, c)
	wait := func(ctx context.Context, d time.Duration) bool { return sleepUntil(ctx, time.Now().Add(d)) }
	verify, intake := loopDef(t, "CI verify"), loopDef(t, "CI intake")
	defs := withBound(withBound([]backgroundLoopDef{verify, intake}, "CI verify", 200*time.Millisecond), "CI intake", 200*time.Millisecond)
	kv, err := c.js.KeyValue(bus.CIStateBucket)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kv.Put("verify.acme.app.41."+strings.Repeat("a", 40), []byte("{}")); err != nil {
		t.Fatal(err)
	}
	read := func(context.Context, string) (int, error) { return http.StatusOK, nil }
	seen := seesAllBut(new(atomic.Int64))
	byName := func(drained []backgroundDrained) map[string]backgroundDrained {
		out := map[string]backgroundDrained{}
		for _, d := range drained {
			out[d.Loop] = d
		}
		return out
	}
	drained, err := drainPhaseLoops(ctx, conn, c.js, defs, time.Minute, 50*time.Millisecond, read, seen, wait)
	got := byName(drained)
	if err == nil || !strings.Contains(err.Error(), "CI verify (1 requests left") || len(drained) != 2 || got["CI verify"].Skipped != "" {
		t.Errorf("step 1 in legacy mode with one verify request no loop answers gave %+v, %v; want the CI verify drain run and a stop naming the request left", drained, err)
	}
	if got["CI intake"].Skipped != intake.lane.why {
		t.Errorf("step 1 in legacy mode gave the CI intake drain %+v; want it skipped, saying why: %q", got["CI intake"], intake.lane.why)
	}
	debts, err := drainSetupDebts(ctx, conn, c.js, defs[1:], read, seen, 50*time.Millisecond, time.Now, wait)
	if err != nil || len(debts) != 1 || debts[0].Loop != "CI intake" || debts[0].Skipped != intake.lane.why {
		t.Errorf("step 0 in legacy mode gave %+v, %v; want the CI intake drain skipped, saying why", debts, err)
	}
	c.exec(t, ciLaneServingSQL)
	c.provisionCIEvidence(t)
	c.bindCIRepairDurable(t)
	drained, err = drainPhaseLoops(ctx, conn, c.js, defs, time.Minute, 50*time.Millisecond, read, seen, wait)
	got = byName(drained)
	if err != nil || len(drained) != 2 || got["CI verify"].Skipped != verify.lane.why || got["CI intake"].Skipped != "" {
		t.Errorf("step 1 with the CI lane serving gave %+v, %v; want the CI verify drain skipped, saying why, and the CI intake drain run", drained, err)
	}
	debts, err = drainSetupDebts(ctx, conn, c.js, defs, read, seen, 50*time.Millisecond, time.Now, wait)
	if err != nil || len(debts) != 1 || debts[0].Loop != "CI verify" || debts[0].Skipped != verify.lane.why {
		t.Errorf("step 0 with the CI lane serving gave %+v, %v; want the CI verify drain skipped, saying why, and the CI intake, which owes nothing, no debt", debts, err)
	}
}

// While the CI lane serves, the CI intake reads three consumers, and a copy missing the stream or
// the durable of one of them leaves the intake's count unmeasured, naming it, and stops steps 0 and
// 1 at their drain of it, naming it, though the consumers bound owe nothing; once all three are
// bound, it is counted and drained. So do the delivery intakes, whose two durables the server binds
// (delivery.StartIntakes): the event intake's alone, its job intake's missing, leaves them
// unmeasured and stops both drains naming the job intake's durable, and with both bound they are
// counted and drained.
func TestAMissingIntakeConsumerLeavesItsCountUnmeasuredAndStopsItsDrain(t *testing.T) {
	t.Parallel()
	c := openBackgroundCopy(t)
	ctx := context.Background()
	conn := openBackgroundConn(t, c)
	c.exec(t, ciLaneServingSQL)
	wait := func(ctx context.Context, d time.Duration) bool { return sleepUntil(ctx, time.Now().Add(d)) }
	read := func(context.Context, string) (int, error) { return http.StatusOK, nil }
	seen := seesAllBut(new(atomic.Int64))
	def := loopDef(t, "CI intake")
	intake := withBound([]backgroundLoopDef{def}, def.name, 200*time.Millisecond)
	deliveries := withBound([]backgroundLoopDef{loopDef(t, "delivery intakes")}, "delivery intakes", 200*time.Millisecond)
	missing := func(defs []backgroundLoopDef, what string) {
		t.Helper()
		name := defs[0].name
		if _, loops := c.run(t, backgroundPhaseEnd, "1"); !strings.Contains(loops[name].Unmeasured, what) || loops[name].Owed != 0 {
			t.Errorf("with %s, loadgen background counts the %s as %+v, want it unmeasured, naming that", what, name, loops[name])
		}
		if debts, err := drainSetupDebts(ctx, conn, c.js, defs, read, seen, 50*time.Millisecond, time.Now, wait); err == nil || !strings.Contains(err.Error(), what) {
			t.Errorf("step 0 with %s gave %+v, %v; want a stop naming that", what, debts, err)
		}
		if drained, err := drainPhaseLoops(ctx, conn, c.js, defs, time.Minute, 50*time.Millisecond, read, seen, wait); err == nil || !strings.Contains(err.Error(), what) {
			t.Errorf("step 1 with %s gave %+v, %v; want a stop naming that", what, drained, err)
		}
	}
	missing(intake, "no stream "+def.consumers[0].stream)
	c.provisionCIEvidence(t)
	missing(intake, "no consumer "+def.consumers[2].durable+" of "+def.consumers[2].stream)

	missing(deliveries, "no consumer "+bus.DispatchDeliveryDurable+" of "+bus.Stream)
	bind := func(durable string) {
		t.Helper()
		if _, err := c.js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{Durable: durable, AckPolicy: natsgo.AckExplicitPolicy, DeliverPolicy: natsgo.DeliverNewPolicy,
			FilterSubject: contracts.GithubTopicPrefix + durable + ".>"}); err != nil {
			t.Fatal(err)
		}
	}
	bind(bus.DispatchDeliveryDurable)
	missing(deliveries, "no consumer "+bus.DispatchJobDurable+" of "+bus.Stream)
	bind(bus.DispatchJobDurable)
	if _, loops := c.run(t, backgroundPhaseEnd, "1"); loops["delivery intakes"].Unmeasured != "" || loops["delivery intakes"].Owed != 0 {
		t.Errorf("with both their durables bound, the delivery intakes are counted %+v, want 0 counted", loops["delivery intakes"])
	}
	if drained, err := drainPhaseLoops(ctx, conn, c.js, deliveries, time.Minute, 50*time.Millisecond, read, seen, wait); err != nil || len(drained) != 1 || drained[0].Left != 0 {
		t.Errorf("step 1 with both delivery durables bound gave %+v, %v; want them drained at 0", drained, err)
	}

	c.bindCIRepairDurable(t)
	if _, loops := c.run(t, backgroundPhaseEnd, "1"); loops[def.name].Unmeasured != "" || loops[def.name].Owed != 0 {
		t.Errorf("with its three consumers bound, the CI intake is counted %+v, want 0 counted", loops[def.name])
	}
	if debts, err := drainSetupDebts(ctx, conn, c.js, intake, read, seen, 50*time.Millisecond, time.Now, wait); err != nil || len(debts) != 0 {
		t.Errorf("step 0 with the CI intake's three consumers bound gave %+v, %v; want nothing owed", debts, err)
	}
}

// Step 1 runs within its total of its start, and each drain's document reads within the drain's
// bound: reads Dispatch has not answered by the bound are cut, and the stop names the documents
// left unread; and a step whose total passes before its loops' bounds stops at the total, naming
// each loop whose final count the total left unread as unconfirmed.
func TestStepOneReadsAndWaitsWithinItsBounds(t *testing.T) {
	t.Parallel()
	c := openBackgroundCopy(t)
	c.bindIntakeDurables(t)
	ctx := context.Background()
	wait := func(ctx context.Context, d time.Duration) bool { return sleepUntil(ctx, time.Now().Add(d)) }
	owed := c.documents(t, "CMP", phaseDrainReaders+4)
	c.exec(t, `insert into doc_compaction_owed (artifact_id) select unnest($1::uuid[])`, owed)
	conn := openBackgroundConn(t, c)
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
		!strings.Contains(err.Error(), "outbox publisher (final count unconfirmed: step 1's total bound left no final read") {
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
	c.bindIntakeDurables(t)
	ctx := context.Background()
	c.exec(t, `begin; set local dispatch.backlink_counts_worker = 'on'; delete from backlink_pending; commit`)
	c.exec(t, `insert into search_coverage_deltas (kind, model, matched, dead, items)
		select 'issue', 'm', true, false, 1 from generate_series(1, 3)`)
	var mark int64
	if err := c.database.Pool.QueryRow(ctx, `select max(id) from search_coverage_deltas`).Scan(&mark); err != nil {
		t.Fatal(err)
	}
	conn := openBackgroundConn(t, c)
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

// A cycle of the index upkeep that comes due during step 1 holds no phase: step 1 reads the due
// cycles at its start and again once the drains that wait have ended, with the graph rebuilds
// started during it and the tables whose last statement ended during it, and goes on with the
// count above 0, no error and no wait of its own; a table whose statement ended before step 1 is
// not counted. Step 0's setup wait owes it nothing. Control: the same loop drained as the others
// are waits to its bound and stops step 1 and step 0, each naming it and the cycle it left.
func TestADueUpkeepCycleDuringStepOneHoldsNoPhase(t *testing.T) {
	t.Parallel()
	const upkeepLoop = "index upkeep"
	c := openBackgroundCopy(t)
	ctx := context.Background()
	conn := openBackgroundConn(t, c)
	upkeep := loopDef(t, upkeepLoop)
	defs := []backgroundLoopDef{upkeep, loopDef(t, "outbox publisher")}
	read := func(context.Context, string) (int, error) { return http.StatusOK, nil }
	c.exec(t, `delete from index_upkeep`)
	c.exec(t, `delete from index_upkeep_tables`)
	c.exec(t, `insert into index_upkeep_tables (table_name, first_seen_option_off, statement_ended_at)
		values ('public.meaning_vectors_p_old', false, now() - interval '1 hour')`)
	c.exec(t, `update events set published_at = now() where published_at is null`)
	c.exec(t, `insert into events (seq, type, actor, payload, notify)
		select g, 'loadtest.fixture', '{}'::jsonb, '{}'::jsonb, false from generate_series(1, 2) g`)
	polls, due := 0, false
	serve := func(ctx context.Context, d time.Duration) bool {
		polls++
		if !due {
			due = true
			c.exec(t, `insert into index_upkeep_tables (table_name, first_seen_option_off, cycle_due_at, statement_ended_at)
				values ('public.meaning_vectors_p_bgw', false, now(), now())`)
			c.exec(t, `insert into index_upkeep (index_name, table_name, index_oid, size_bytes, population, tup_upd, tup_del, baseline_at, rebuild_started_at)
				values ('public.meaning_vectors_p_bgw_graph', 'public.meaning_vectors_p_bgw', 1, 1, 1, 0, 0, now(), now())`)
		}
		c.exec(t, `update events set published_at = now() where id = (select min(id) from events where published_at is null)`)
		return sleepUntil(ctx, time.Now().Add(d))
	}
	began := time.Now()
	drained, err := drainPhaseLoops(ctx, conn, c.js, defs, time.Minute, 10*time.Millisecond, read, seesAllBut(new(atomic.Int64)), serve)
	took := time.Since(began)
	if err != nil {
		t.Fatalf("step 1 during which an upkeep cycle came due answered %v after %s, want no stop", err, took)
	}
	if polls != 2 || took >= upkeep.drain.bound {
		t.Errorf("step 1 polled %d times over %s, want the outbox's 2 publishes alone: no wait for the upkeep, whose bound is %s", polls, took, upkeep.drain.bound)
	}
	got := map[string]backgroundDrained{}
	for _, d := range drained {
		got[d.Loop] = d
	}
	d, ok := got[upkeepLoop]
	switch {
	case !ok:
		t.Fatalf("step 1 recorded %+v, want a record of the %s", drained, upkeepLoop)
	case d.OwedAtStart != 0 || d.Left != 1 || d.FinalUnconfirmed:
		t.Errorf("step 1's record of the %s is %+v, want 0 due cycles at its start and 1 at its end", upkeepLoop, d)
	case d.RebuildsStarted == nil || *d.RebuildsStarted != 1 || d.StatementsEnded == nil || *d.StatementsEnded != 1:
		t.Errorf("step 1's record of the %s is %+v, want 1 rebuild started and 1 table's statement ended during it, not the one of an hour before", upkeepLoop, d)
	}
	if o, ok := got["outbox publisher"]; !ok || o.Left != 0 {
		t.Errorf("step 1 recorded %+v, want the outbox publisher's drain with 0 left", drained)
	}
	idle := func(ctx context.Context, d time.Duration) bool { return sleepUntil(ctx, time.Now().Add(d)) }
	short := upkeep
	recorded := *upkeep.drain
	recorded.bound = 300 * time.Millisecond
	short.drain = &recorded
	if debts, err := drainSetupDebts(ctx, conn, c.js, []backgroundLoopDef{short}, read, seesAllBut(new(atomic.Int64)), 10*time.Millisecond, time.Now, idle); err != nil || len(debts) != 0 {
		t.Errorf("step 0 with 1 upkeep cycle due gave %+v, %v; want no debt of the %s and no wait for it", debts, err, upkeepLoop)
	}

	ordinary := short
	waited := recorded
	waited.recordOnly = false
	ordinary.drain = &waited
	began = time.Now()
	drained, err = drainPhaseLoops(ctx, conn, c.js, []backgroundLoopDef{ordinary}, time.Minute, 10*time.Millisecond, read, seesAllBut(new(atomic.Int64)), idle)
	took = time.Since(began)
	if err == nil || !strings.Contains(err.Error(), upkeepLoop+" (1 tables with a due cycle left after 300ms") || took < waited.bound {
		t.Errorf("step 1 waiting on the %s as on the other drains answered %v after %s, want a stop at its bound of %s naming its 1 due cycle", upkeepLoop, err, took, waited.bound)
	}
	if len(drained) != 1 || drained[0].Left != 1 || drained[0].RebuildsStarted != nil {
		t.Errorf("step 1 waiting on the %s recorded %+v, want its drain with 1 left and no record of rebuilds", upkeepLoop, drained)
	}
	if debts, err := drainSetupDebts(ctx, conn, c.js, []backgroundLoopDef{ordinary}, read, seesAllBut(new(atomic.Int64)), 10*time.Millisecond, time.Now, idle); err == nil ||
		!strings.Contains(err.Error(), upkeepLoop+": none of the 1 tables with a due cycle owed at its start drained within its step 1 bound, 300ms") {
		t.Errorf("step 0 waiting on the %s as on the other drains gave %+v, %v; want a stop naming its 1 due cycle", upkeepLoop, debts, err)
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
	for _, words := range []string{"internal/dispatch/docs/service.go's ShutdownDrainBudget", "not M times anything", `"at a chosen multiple of today's"`} {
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

// The index upkeep is covered with its ratio not gated, its reason citing the rule that makes a
// cycle due and the loop it runs in, and saying the check shows no R20 multiple for it; the report
// gives its start row so, and its step-1 record as recorded at step 1's end and not waited for,
// with the rebuilds started and the statements ended during step 1, beside a drain that waits.
// After a pre-window phase its start row says it was recorded and not waited for, where the
// settlement resumption's, whose drain waits, says it was drained.
func TestTheIndexUpkeepIsCoveredUngatedAndRecordedNotWaitedFor(t *testing.T) {
	t.Parallel()
	const upkeepLoop = "index upkeep"
	i := slices.IndexFunc(backgroundLoops, func(def backgroundLoopDef) bool { return def.name == upkeepLoop })
	if i < 0 {
		t.Fatal("backgroundLoops counts no index upkeep")
	}
	def := backgroundLoops[i]
	if def.class != classUngated || def.drain == nil || !def.drain.recordOnly || def.drain.bound <= 0 || def.drain.bound > phaseDrainBound {
		t.Fatalf("the index upkeep is classed %q with drain %+v, want %q with a step-1 record bounded within %s", def.class, def.drain, classUngated, phaseDrainBound)
	}
	for _, words := range []string{"internal/dispatch/indexupkeep/due.go's Due", "internal/dispatch/indexupkeep/worker.go's Upkeep.Run", "pg_stat counters", `"at a chosen multiple of today's"`} {
		if !strings.Contains(def.why, words) {
			t.Errorf("the index upkeep's reason does not say %s: %q", words, def.why)
		}
	}
	missing := make([]string, len(backgroundLoops))
	hows, err := backgroundHows(context.Background(), nil, backgroundPhaseStart, 1, nil, nil, missing)
	if err != nil {
		t.Fatal(err)
	}
	loops := func(upkeep, outbox int64) *backgroundFile {
		return &backgroundFile{Phase: backgroundPhaseStart, Multiple: 1, Loops: []backgroundLoop{
			{Loop: def.name, Owed: upkeep, Unit: def.unit, Class: def.class.String(), How: hows[i]},
			{Loop: "outbox", Owed: outbox, Unit: "events", Class: classPhase.String()},
		}}
	}
	started, ended := int64(1), int64(2)
	p := &reportPrewindow{Multiple: 1, Before: loops(0, 30), Held: loops(0, 0),
		Drain: &backgroundFile{Phase: backgroundPhaseDrain, Drained: []backgroundDrained{
			{Loop: def.name, How: def.drain.how, BoundSeconds: 120, WaitedSeconds: 12, OwedAtStart: 0, Left: 1, RebuildsStarted: &started, StatementsEnded: &ended},
			{Loop: "outbox", How: "waits for the publisher", BoundSeconds: 120, WaitedSeconds: 12, OwedAtStart: 30},
		}}}
	var b strings.Builder
	renderBackgroundMarkdown(&b, reportBackground{Start: loops(1, 200), Prewindow: p})
	got := b.String()
	row := ""
	for _, line := range strings.Split(got, "\n") {
		if strings.HasPrefix(line, "| index upkeep |") && strings.Contains(line, "covered, ratio not gated") && strings.Contains(line, "at a chosen multiple of today") {
			row = line
		}
	}
	if row == "" {
		t.Errorf("the report gives no row of the index upkeep with its class and its reason:\n%s", got)
	}
	for _, want := range []string{
		"| index upkeep | 0 | 1, recorded at step 1's end, not waited for | — | 120 s | " + def.drain.how + " |\n",
		"\nindex upkeep at step 1, recorded at its end and not waited for: 1 graph rebuilds started during it and still running, 2 tables whose last rebuild or cleanup ended during it.\n",
		"| outbox | 30 | 0 | 12 s | 120 s | waits for the publisher |\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the report lacks %q:\n%s", want, got)
		}
	}
	for _, d := range p.Drain.Drained {
		line, want := d.logLine(), "left after"
		if d.RebuildsStarted != nil {
			want = "1 at its end, recorded and not waited for: 1 graph rebuilds started during it and still running, 2 tables whose last rebuild or cleanup ended during it"
		}
		if !strings.Contains(line, want) {
			t.Errorf("step 1's log line of the %s is %q, want it to say %q", d.Loop, line, want)
		}
	}
	settlement := loopDef(t, "settlement resumption")
	var rows strings.Builder
	renderBackgroundMarkdown(&rows, reportBackground{Start: &backgroundFile{Phase: backgroundPhaseStart, Multiple: 1, Loops: []backgroundLoop{
		{Loop: def.name, Unit: def.unit, Class: def.class.String(), How: def.ungatedHow()},
		{Loop: settlement.name, Unit: settlement.unit, Class: settlement.class.String(), How: settlement.ungatedHow()}}}})
	for _, c := range []struct{ loop, says, not string }{
		{def.name, "covered, ratio not gated, recorded at step 1's end and not waited for, fed by the pre-window phase: ", "drained"},
		{settlement.name, "covered, ratio not gated, drained and fed by the pre-window phase: ", "not waited for"},
	} {
		row := ""
		for _, line := range strings.Split(rows.String(), "\n") {
			if strings.HasPrefix(line, "| "+c.loop+" |") {
				row = line
			}
		}
		if !strings.Contains(row, c.says) || strings.Contains(row, c.not) {
			t.Errorf("after a pre-window phase the report's row of the %s is %q, want it to say %q and not %q", c.loop, row, c.says, c.not)
		}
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
