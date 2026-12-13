//go:build plant

package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAPrivateProjectKeepsThePlantStatementsWithinAQuarter(t *testing.T) {
	// Not parallel: it captures the default logger and measures the restored plant's wall clock.
	logs := &logtest.Buffer{}
	handler := slog.NewJSONHandler(io.MultiWriter(os.Stdout, logs), nil)
	logtest.SetDefault(t, handler)
	database, commit := openRulePlant(t)
	prepareRulePlantReaders(t, database)
	ctx := context.Background()
	state, err := database.RuleProjectFillState(ctx)
	if err != nil || !state.Due() || state.Reading || state.PassGeneration != nil {
		t.Fatalf("the restored plant must owe its first full fill; got %+v: %v", state, err)
	}
	plan, err := database.RuleProjectFillPlan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	class := rulePlantClass(t, database, plan)
	skip := os.Getenv("DISPATCH_PLANT_SKIP_FILL_TABLE")
	if skip != "" && !slices.ContainsFunc(plan, func(table store.RuleProjectFillTablePlan) bool { return table.Table == skip }) {
		t.Fatalf("DISPATCH_PLANT_SKIP_FILL_TABLE=%q is not a table of this fill", skip)
	}

	firstRead, naturalHead := rulePlantDocumentRead(t, database)
	full := newRulePlantFillReading(t, database, plan, commit, "full", logs)
	if skip != "" {
		before := full.fill.Step
		full.fill.Step = func(ctx context.Context, step store.RuleProjectFillStep, table string) error {
			if err := before(ctx, step, table); err != nil {
				return err
			}
			if step == store.RuleProjectFillWalking {
				_, err := database.Pool.Exec(ctx, `update public.rule_project_fill set done_at = now() where table_name = $1`, skip)
				return err
			}
			return nil
		}
	}
	if err := storetest.MakeCopiesActing(ctx, database, func(ctx context.Context) error { return full.run(ctx) }); err != nil {
		t.Fatal(err)
	}
	firstRead()
	full.report(skip)
	rulePlantEmptyCounts(t, database, class, plan, skip)

	start := newRulePlantFillReading(t, database, plan, commit, "start", logs)
	if err := start.run(ctx); err != nil {
		t.Fatal(err)
	}
	start.report("")
	for series, ratio := range measureRulePlant(t, database) {
		if ratio > 1.25 {
			t.Errorf("%s private/public ratio %.6f exceeds 1.25", series, ratio)
		}
	}
	fmt.Printf("c-plant4-cost: deadlock_retries=%d\n", strings.Count(logs.String(), `"msg":"dispatch: a deadlock was retried"`))
	if !naturalHead && skip == "" {
		rulePlantAuxiliaryCacheProof(t, database, commit)
	}
}

func rulePlantClass(t *testing.T, database *store.Store, plan []store.RuleProjectFillTablePlan) []string {
	t.Helper()
	catalog := readRuleProjectCatalog(t, database)
	class := map[string]bool{}
	for _, policy := range catalog.policies {
		if policy.name != "viewer" {
			continue
		}
		if _, excluded := leftOutOfTheClass[policy.table]; excluded {
			continue
		}
		for _, function := range policy.functions {
			if kind, _ := policyFunctionKindOf(function); kind == kindParentProject {
				class[policy.table] = true
			}
		}
	}
	if len(class) == 0 {
		t.Fatal("the catalog supplied no copied-project class")
	}
	for _, table := range plan {
		if !class[table.Table] {
			t.Fatalf("the fill holds table %s outside the class read from the original viewer policies", table.Table)
		}
	}
	for table := range class {
		if table == "embeddings" || table == "going_requests" {
			continue
		}
		if !slices.ContainsFunc(plan, func(entry store.RuleProjectFillTablePlan) bool { return entry.Table == table }) {
			t.Errorf("the catalog's class table %s is missing from the fill", table)
		}
	}
	for _, table := range []string{"refs", "block_refs", "embeddings"} {
		if !class[table] {
			t.Fatalf("the catalog supplied no %s class table", table)
		}
	}
	var tables []string
	for table := range class {
		tables = append(tables, table)
	}
	slices.Sort(tables)
	return tables
}

type rulePlantFillReading struct {
	t        *testing.T
	database *store.Store
	plan     []store.RuleProjectFillTablePlan
	phase    string
	logs     *logtest.Buffer
	logStart int
	fill     store.RuleProjectFill
	before   map[string]int64
	first    map[string]time.Time
	batches  *rulePlantBatchTrace
	began    time.Time
}

func newRulePlantFillReading(t *testing.T, database *store.Store, plan []store.RuleProjectFillTablePlan, commit, phase string, logs *logtest.Buffer) *rulePlantFillReading {
	t.Helper()
	batches := &rulePlantBatchTrace{own: map[string]string{}, active: map[*pgx.Conn]rulePlantBatchHold{}, longest: map[string]time.Duration{}}
	reading := &rulePlantFillReading{t: t, database: database, plan: plan, phase: phase, logs: logs,
		before: map[string]int64{}, first: map[string]time.Time{}, batches: batches}
	for _, table := range plan {
		reading.before[table.Table] = rulePlantRelationSize(t, database, table.Table)
		for _, statement := range table.Statements {
			if strings.HasPrefix(statement.SQL, "select l.ctid::text, array[") {
				marker := " from public." + table.Table + " l"
				projected, _, found := strings.Cut(statement.SQL, marker)
				if !found {
					t.Fatalf("the fill's row-lock statement names no %s row", table.Table)
				}
				batches.own[projected+marker] = table.Table
			}
		}
	}
	reading.database = &store.Store{Pool: storetest.Traced(t, database.Pool, batches, nil)}
	reading.fill = store.RuleProjectFill{Commit: commit, Logger: slog.Default(), Step: func(_ context.Context, step store.RuleProjectFillStep, table string) error {
		now := time.Now()
		switch step {
		case store.RuleProjectFillBatchStarting:
			if reading.first[table].IsZero() {
				reading.first[table] = now
			}
		}
		return nil
	}}
	return reading
}

func (r *rulePlantFillReading) run(ctx context.Context) error {
	r.logStart = r.logs.Len()
	r.began = time.Now()
	_, err := r.fill.Run(ctx, r.database)
	return err
}

type rulePlantBatchHold struct {
	table  string
	began  time.Time
	ending bool
}

type rulePlantBatchTrace struct {
	mu      sync.Mutex
	own     map[string]string
	active  map[*pgx.Conn]rulePlantBatchHold
	longest map[string]time.Duration
}

func (r *rulePlantBatchTrace) TraceQueryStart(ctx context.Context, connection *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.mu.Lock()
	defer r.mu.Unlock()
	if strings.HasPrefix(data.SQL, "select l.ctid::text, array[") {
		if from := strings.Index(data.SQL, " from public."); from >= 0 {
			if alias := strings.Index(data.SQL[from:], " l"); alias >= 0 {
				if table, own := r.own[data.SQL[:from+alias+2]]; own {
					if _, held := r.active[connection]; !held {
						r.active[connection] = rulePlantBatchHold{table: table, began: time.Now()}
					}
				}
			}
		}
	}
	if held, found := r.active[connection]; found && (data.SQL == "commit" || data.SQL == "rollback") {
		held.ending = true
		r.active[connection] = held
	}
	return ctx
}

func (r *rulePlantBatchTrace) TraceQueryEnd(_ context.Context, connection *pgx.Conn, _ pgx.TraceQueryEndData) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if held, found := r.active[connection]; found && held.ending {
		r.longest[held.table] = max(r.longest[held.table], time.Since(held.began))
		delete(r.active, connection)
	}
}

func (r *rulePlantBatchTrace) longestFor(table string) time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.longest[table]
}

type rulePlantFillLine struct {
	Time     time.Time       `json:"time"`
	Message  string          `json:"msg"`
	Table    string          `json:"table"`
	Duration json.RawMessage `json:"duration"`
}

func (r *rulePlantFillReading) report(skip string) {
	r.t.Helper()
	prefix := "c-plant4-cost"
	ends := map[string]time.Time{}
	var readingOn time.Time
	var duration time.Duration
	for line := range strings.SplitSeq(r.logs.String()[r.logStart:], "\n") {
		if line == "" {
			continue
		}
		var record rulePlantFillLine
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			r.t.Fatalf("decode the fill's JSON log line: %v", err)
		}
		switch record.Message {
		case "dispatch: the rule project fill finished a table":
			ends[record.Table] = record.Time
		case "dispatch: the rule project fill turned reading on":
			readingOn = record.Time
		case "dispatch: the rule project fill finished", "dispatch: the rule project fill's pass at start finished":
			var nanoseconds int64
			if err := json.Unmarshal(record.Duration, &nanoseconds); err != nil {
				r.t.Fatalf("read the completed fill's duration: %v", err)
			}
			duration = time.Duration(nanoseconds)
		}
	}
	if duration <= 0 || (r.phase == "full" && readingOn.IsZero()) {
		r.t.Fatalf("the %s pass has no completion duration or required reading-on line", r.phase)
	}
	fmt.Printf("%s: fill: pass=%s duration_ms=%.3f\n", prefix, r.phase, rulePlantMilliseconds(duration))
	if r.phase == "full" {
		fmt.Printf("%s: reading-on: duration_ms=%.3f reading=true\n", prefix, rulePlantMilliseconds(readingOn.Sub(r.began)))
	}
	for _, table := range r.plan {
		name := table.Table
		var rows, written int64
		if err := r.database.Pool.QueryRow(context.Background(), `select (select count(*) from public.`+pgx.Identifier{name}.Sanitize()+`),
			written from public.rule_project_fill where table_name = $1`, name).Scan(&rows, &written); err != nil {
			r.t.Fatal(err)
		}
		after := rulePlantRelationSize(r.t, r.database, name)
		if name == skip {
			fmt.Printf("%s: table-fill: pass=%s table=%s skipped=true rows=%d set=%d bytes_before=%d bytes_after=%d\n",
				prefix, r.phase, name, rows, written, r.before[name], after)
			continue
		}
		end, ended := ends[name]
		began, started := r.first[name]
		if !ended || !started || !end.After(began) {
			r.t.Errorf("%s pass has no complete timing of class table %s", r.phase, name)
			continue
		}
		longest := r.batches.longestFor(name)
		if longest <= 0 {
			r.t.Errorf("%s pass has no observed row-lock transaction for %s", r.phase, name)
		}
		fmt.Printf("%s: table-fill: pass=%s table=%s rows=%d set=%d duration_ms=%.3f bytes_before=%d bytes_after=%d longest_batch_lock_upper_ms=%.3f\n",
			prefix, r.phase, name, rows, written, rulePlantMilliseconds(end.Sub(began)), r.before[name], after, rulePlantMilliseconds(longest))
		if longest >= time.Second {
			r.t.Errorf("%s pass on %s has batch row-lock duration bounded by %s, not less than one second", r.phase, name, longest)
		}
	}
}

func rulePlantRelationSize(t *testing.T, database *store.Store, table string) int64 {
	t.Helper()
	var size int64
	if err := database.Pool.QueryRow(context.Background(), `select pg_total_relation_size($1::regclass)`, "public."+table).Scan(&size); err != nil {
		t.Fatal(err)
	}
	return size
}

func rulePlantCopyProjection(t *testing.T, table store.RuleProjectFillTablePlan) string {
	t.Helper()
	prefix := "from (select l.ctid as fill_row, "
	suffix := " from public." + table.Table + " l where l.ctid = any($1::text[]::tid[]) offset 0) v where "
	for _, statement := range table.Statements {
		_, after, found := strings.Cut(statement.SQL, prefix)
		if !found {
			continue
		}
		projection, _, found := strings.Cut(after, suffix)
		if !found || projection == "" {
			t.Fatalf("the production fill's %s content statement has no readable copy projection", table.Table)
		}
		return projection
	}
	t.Fatalf("the production fill plan holds no content statement for %s", table.Table)
	return ""
}

func rulePlantEmptyCounts(t *testing.T, database *store.Store, class []string, plan []store.RuleProjectFillTablePlan, skip string) {
	t.Helper()
	byTable := map[string]store.RuleProjectFillTablePlan{}
	for _, table := range plan {
		byTable[table.Table] = table
	}
	counted := map[string]bool{}
	var skipCount int64
	for _, name := range class {
		tx, err := database.Pool.Begin(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		func() {
			ctx := context.Background()
			defer tx.Rollback(ctx)
			var predicate string
			switch name {
			case "embeddings":
				predicate = `l.project_key is null and (` + rulePlantEmbeddingProject + `) is not null`
			case "going_requests":
				// Its current rule reads its own project, not another row. It has no copy to fill.
				predicate = "false"
			default:
				table, found := byTable[name]
				if !found {
					t.Errorf("class table %s has no canonical copy expressions", name)
					return
				}
				var columns []string
				if err := tx.QueryRow(ctx, `select public.dispatch_rule_project_columns($1)`, name).Scan(&columns); err != nil || len(columns) == 0 {
					t.Fatalf("class table %s has no copy columns: %v", name, err)
				}
				projection := rulePlantCopyProjection(t, table)
				var empty []string
				for _, column := range columns {
					alias := " as " + column
					if !strings.HasSuffix(projection, alias) && !strings.Contains(projection, alias+", ") {
						t.Fatalf("the production fill plan for %s has no canonical expression for copy %s", name, column)
					}
					quoted := pgx.Identifier{column}.Sanitize()
					empty = append(empty, "(l."+quoted+" is null and v."+quoted+" is not null)")
				}
				predicate = strings.Join(empty, " or ")
				predicate = "exists (select from (select " + projection + " offset 0) v where " + predicate + ")"
			}
			var rows, empty int64
			query := `select count(*), count(*) filter (where ` + predicate + `) from public.` + pgx.Identifier{name}.Sanitize() + ` l`
			if err := tx.QueryRow(ctx, query).Scan(&rows, &empty); err != nil {
				t.Fatalf("count %s's empty copies using its production lookups: %v", name, err)
			}
			counted[name] = true
			fmt.Printf("c-plant4-cost: empty: table=%s rows=%d empty_with_project=%d exception=%t\n", name, rows, empty, name == "embeddings")
			if name == skip {
				skipCount = empty
			}
			if name != "embeddings" && empty != 0 {
				t.Errorf("%s has %d empty copies whose canonical lookup answers a project", name, empty)
			}
		}()
	}
	for _, name := range class {
		if !counted[name] {
			t.Errorf("class table %s is missing its empty-copy count", name)
		}
	}
	if skip != "" && skipCount == 0 {
		t.Fatalf("the skip-fill control for %s left no count above zero, so it did not exercise the count refusal", skip)
	}
}

const rulePlantEmbeddingProject = `case l.kind
	when 'issue' then public.dispatch_rule_project_of_issue(l.id)
	when 'document' then public.dispatch_rule_project_of_document(public.dispatch_uuid_of(l.id))
	when 'comment' then public.dispatch_rule_project_of_comment(public.dispatch_uuid_of(l.id))
	when 'ask' then public.dispatch_rule_project_of_ask(public.dispatch_uuid_of(l.id))
	when 'message' then coalesce(public.dispatch_rule_project_of_message(public.dispatch_uuid_of(l.id)),
		public.dispatch_rule_project_of_message_party(public.dispatch_uuid_of(l.id)))
	when 'document_block' then public.dispatch_rule_project_of_document(public.dispatch_uuid_of(split_part(l.id, '#', 1)))
	when 'comment_block' then public.dispatch_rule_project_of_comment(public.dispatch_uuid_of(split_part(split_part(l.id, '#', 1), '/', 2)))
	when 'message_block' then coalesce(public.dispatch_rule_project_of_message(public.dispatch_uuid_of(split_part(split_part(l.id, '#', 1), '/', 2))),
		public.dispatch_rule_project_of_message_party(public.dispatch_uuid_of(split_part(split_part(l.id, '#', 1), '/', 2))))
	when 'ask_part' then public.dispatch_rule_project_of_ask(public.dispatch_uuid_of(split_part(split_part(l.id, '#', 1), '/', 2))) end`

func rulePlantDocumentRead(t *testing.T, database *store.Store) (func(), bool) {
	t.Helper()
	document := rulePlantNaturalHead(t, database)
	if document != "" {
		return rulePlantCacheRead(t, database, document, "c-plant4-cost", os.Getenv("DISPATCH_PLANT_SKIP_FILL_TABLE") == "doc_updates"), true
	}
	if err := database.Pool.QueryRow(t.Context(), `select id::text from artifacts
		where kind = 'doc' order by (issue_key = 'SEED1-2495') desc nulls last, is_primary desc, id limit 1`).Scan(&document); err != nil {
		t.Fatalf("find the untouched timing copy's document read: %v", err)
	}
	handler, _, stop := newStoppableTestServer(t, testServerOptions{store: database, documentClock: clocktest.Held()})
	testcleanup.Add(t, stop)
	target := "/api/v1/artifacts/" + document + "/text"
	before := dispatchRequest(t, handler, http.MethodGet, target, nil, rulePlantPerson)
	if before.Code != http.StatusOK {
		t.Fatalf("warm the untouched timing copy's saved-text read: status=%d body=%.300s", before.Code, before.Body.String())
	}
	return func() {
		defer stop()
		began := time.Now()
		after := dispatchRequest(t, handler, http.MethodGet, target, nil, rulePlantPerson)
		elapsed := time.Since(began)
		fmt.Printf("c-plant4-cost: first-document-read: artifact=%s durable_updates=false duration_ms=%.3f status=%d cache_proof=false\n",
			document, rulePlantMilliseconds(elapsed), after.Code)
		if after.Code != http.StatusOK || !bytes.Equal(before.Body.Bytes(), after.Body.Bytes()) {
			t.Fatalf("the untouched timing copy's first document read changed: status=%d difference=%s", after.Code,
				firstJSONDifference(after.Body.Bytes(), before.Body.Bytes()))
		}
	}, false
}

func rulePlantNaturalHead(t *testing.T, database *store.Store) string {
	t.Helper()
	ctx := t.Context()
	var total int64
	if err := database.Pool.QueryRow(ctx, `select count(*) from artifacts where kind = 'doc'`).Scan(&total); err != nil {
		t.Fatal(err)
	}
	rows, err := database.Pool.Query(ctx, `select a.id::text from artifacts a where a.kind = 'doc'
		and (exists (select from doc_updates u where u.artifact_id = a.id)
			or exists (select from doc_checkpoints c where c.artifact_id = a.id))
		order by (a.issue_key = 'SEED1-2495') desc nulls last, a.is_primary desc, a.id`)
	if err != nil {
		t.Fatal(err)
	}
	documents, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	handler, _, stop := newStoppableTestServer(t, testServerOptions{store: database, documentClock: clocktest.Held()})
	defer stop()
	persist := docs.NewPgVersioned(database)
	var durable, readable, loadable, withBlocks, canonical, changes int64
	chosen := ""
	for _, document := range documents {
		stamp, err := persist.DocumentStamp(ctx, document)
		if err != nil {
			t.Fatalf("inspect effective head of %s: %v", document, err)
		}
		if stamp.Version == 0 || stamp.Row == "" {
			continue
		}
		durable++
		metadata := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+document, nil, rulePlantPerson)
		if metadata.Code != http.StatusOK {
			if metadata.Code != http.StatusForbidden && metadata.Code != http.StatusNotFound {
				t.Fatalf("inspect readability of %s: status=%d body=%.300s", document, metadata.Code, metadata.Body.String())
			}
			continue
		}
		readable++
		loaded, err := persist.LoadDocument(ctx, document)
		if err != nil {
			t.Logf("plant head is not loadable: artifact=%s error=%v", document, err)
			continue
		}
		if loaded.Doc == nil || loaded.Stamp != stamp {
			t.Fatalf("plant head moved while checking eligibility: artifact=%s before=%+v loaded=%+v", document, stamp, loaded.Stamp)
		}
		tree, err := pmdoc.Read(loaded.Doc.GetXmlFragment("prosemirror"))
		if err != nil {
			t.Logf("plant head has no readable document tree: artifact=%s error=%v", document, err)
			continue
		}
		loadable++
		_, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
		if err != nil {
			t.Logf("plant head cannot render its blocks: artifact=%s error=%v", document, err)
			continue
		}
		if len(offsets) == 0 {
			continue
		}
		withBlocks++
		head := rulePlantReadHead(t, database, document)
		if head.stamp != stamp {
			t.Fatalf("plant head moved while checking its copy: artifact=%s before=%+v after=%+v", document, stamp, head.stamp)
		}
		if head.canonical == nil {
			continue
		}
		canonical++
		if reflect.DeepEqual(head.project, head.canonical) {
			continue
		}
		changes++
		if chosen == "" {
			chosen = document
		}
	}
	fmt.Printf("c-plant4-aux: natural-eligibility: documents=%d histories=%d durable_effective_head=%d readable=%d loadable=%d with_blocks=%d canonical_project=%d first_fill_changes_copy=%d complete=true cumulative=true selected=%q\n",
		total, len(documents), durable, readable, loadable, withBlocks, canonical, changes, chosen)
	return chosen
}

type rulePlantHead struct {
	stamp     docs.DocumentStamp
	project   *string
	canonical *string
	history   []string
}

func rulePlantReadHead(t *testing.T, database *store.Store, document string) rulePlantHead {
	t.Helper()
	ctx := t.Context()
	stamp, err := docs.NewPgVersioned(database).DocumentStamp(ctx, document)
	if err != nil || stamp.Version == 0 || stamp.Row == "" {
		t.Fatalf("read the authoritative effective head of %s: stamp=%+v error=%v", document, stamp, err)
	}
	plan, err := database.RuleProjectFillPlan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var projection string
	for _, table := range plan {
		if table.Table == "doc_updates" {
			projection = rulePlantCopyProjection(t, table)
			break
		}
	}
	if projection == "" {
		t.Fatal("the production fill has no doc_updates copy projection")
	}
	head := rulePlantHead{stamp: stamp}
	var row string
	if err := database.Pool.QueryRow(ctx, `select l.rule_project, v.rule_project, l.xmin::text
		from public.doc_updates l cross join lateral (select `+projection+` offset 0) v
		where l.artifact_id = $1::uuid and l.version = $2`, document, stamp.Version).
		Scan(&head.project, &head.canonical, &row); err != nil || row != stamp.Row {
		t.Fatalf("read the copy of %s's effective head: stamp=%+v xmin=%q error=%v", document, stamp, row, err)
	}
	rows, err := database.Pool.Query(ctx, `select 'update:' || (to_jsonb(u) - 'rule_project')::text
		from public.doc_updates u where u.artifact_id = $1::uuid
		union all select 'checkpoint:' || (to_jsonb(c) - 'rule_project')::text
		from public.doc_checkpoints c where c.artifact_id = $1::uuid order by 1`, document)
	if err != nil {
		t.Fatal(err)
	}
	head.history, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return head
}

type rulePlantLoadObserver struct {
	docs.VersionedStore
	document string
	mu       sync.Mutex
	loads    []docs.DocumentStamp
}

func (p *rulePlantLoadObserver) LoadDocument(ctx context.Context, room string) (docs.LoadedDocument, error) {
	loaded, err := p.VersionedStore.LoadDocument(ctx, room)
	if room == p.document {
		p.mu.Lock()
		p.loads = append(p.loads, loaded.Stamp)
		p.mu.Unlock()
	}
	return loaded, err
}

func (p *rulePlantLoadObserver) observed() []docs.DocumentStamp {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.loads)
}

func rulePlantCacheRead(t *testing.T, database *store.Store, document, prefix string, skipped bool) func() {
	t.Helper()
	connection, err := database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := connection.Exec(t.Context(), `select pg_advisory_lock(hashtext($1))`, document); err != nil {
		connection.Release()
		t.Fatalf("exclude append, settlement, compaction and prune writers with the document's normal session lock: %v", err)
	}
	var unlocked sync.Once
	unlock := func() {
		unlocked.Do(func() {
			if err := duty.FreeSessionLock(connection, `select pg_advisory_unlock(hashtext($1))`, document); err != nil {
				t.Errorf("free the cache proof's document lock: %v", err)
			}
		})
	}
	testcleanup.Add(t, unlock)
	beforeHead := rulePlantReadHead(t, database, document)
	if beforeHead.canonical == nil || reflect.DeepEqual(beforeHead.project, beforeHead.canonical) {
		t.Fatalf("%s no longer has a genuine first-fill copy transition: copied=%v canonical=%v", document, beforeHead.project, beforeHead.canonical)
	}
	observer := &rulePlantLoadObserver{VersionedStore: docs.NewPgVersioned(database), document: document}
	handler, deps, stop := newStoppableTestServer(t, testServerOptions{
		store: database, documentClock: clocktest.Held(),
		persistence: func(*store.Store) docs.VersionedStore { return observer },
	})
	testcleanup.Add(t, stop)
	service := deps.Docs.(*docs.Service)
	assertCold := func() {
		t.Helper()
		figures := service.RoomFigures()
		if figures.ResidentRooms != 0 || figures.RoomRecords != 0 || figures.Connections != 0 || figures.ReadCache.Entries != 1 {
			t.Fatalf("the same nonresident cache entry must serve this proof: %+v", figures)
		}
	}
	target := "/api/v1/artifacts/" + document + "/text"
	before := dispatchRequest(t, handler, http.MethodGet, target, nil, rulePlantPerson)
	if before.Code != http.StatusOK || !slices.Equal(observer.observed(), []docs.DocumentStamp{beforeHead.stamp}) {
		t.Fatalf("warm %s with one real durable load: status=%d loads=%+v body=%.300s", document, before.Code, observer.observed(), before.Body.String())
	}
	repeat := dispatchRequest(t, handler, http.MethodGet, target, nil, rulePlantPerson)
	blocks := dispatchRequest(t, handler, http.MethodGet, target+"?blocks=true", nil, rulePlantPerson)
	if repeat.Code != http.StatusOK || blocks.Code != http.StatusOK || !bytes.Equal(before.Body.Bytes(), repeat.Body.Bytes()) || len(observer.observed()) != 1 {
		t.Fatalf("repeated warm reads must add no durable load: text_status=%d blocks_status=%d loads=%+v", repeat.Code, blocks.Code, observer.observed())
	}
	var answer artifactText
	if err := json.Unmarshal(blocks.Body.Bytes(), &answer); err != nil || answer.Token == "" || answer.Blocks == nil || len(*answer.Blocks) == 0 {
		t.Fatalf("the warmed head must supply text, a token and blocks: error=%v body=%.300s", err, blocks.Body.String())
	}
	assertCold()
	fmt.Printf("%s: cache-warm: artifact=%s version=%d xmin=%s durable_loads=1 repeat_loads=0 resident=false blocks=%d\n",
		prefix, document, beforeHead.stamp.Version, beforeHead.stamp.Row, len(*answer.Blocks))
	return func() {
		defer unlock()
		defer stop()
		began := time.Now()
		after := dispatchRequest(t, handler, http.MethodGet, target, nil, rulePlantPerson)
		elapsed := time.Since(began)
		fmt.Printf("%s: first-document-read: artifact=%s durable_updates=true duration_ms=%.3f status=%d\n",
			prefix, document, rulePlantMilliseconds(elapsed), after.Code)
		if after.Code != http.StatusOK || !bytes.Equal(before.Body.Bytes(), after.Body.Bytes()) {
			t.Fatalf("the first document read after the fill changed its answer: status=%d difference=%s", after.Code,
				firstJSONDifference(after.Body.Bytes(), before.Body.Bytes()))
		}
		filled := rulePlantReadHead(t, database, document)
		if filled.stamp.Version != beforeHead.stamp.Version || !slices.Equal(filled.history, beforeHead.history) {
			t.Fatalf("the fill changed logical version or CRDT history: before=%+v after=%+v history_equal=%t",
				beforeHead.stamp, filled.stamp, slices.Equal(filled.history, beforeHead.history))
		}
		loads := observer.observed()
		want := []docs.DocumentStamp{beforeHead.stamp, filled.stamp}
		if skipped {
			want = want[:1]
			if filled.stamp != beforeHead.stamp || !reflect.DeepEqual(filled.project, beforeHead.project) {
				t.Fatal("the skipped doc_updates table changed the authoritative head")
			}
		} else if filled.stamp.Row == beforeHead.stamp.Row || !reflect.DeepEqual(filled.project, beforeHead.canonical) {
			t.Fatalf("the first fill did not rewrite the effective head's project and xmin: before=%+v after=%+v", beforeHead.stamp, filled.stamp)
		}
		if !slices.Equal(loads, want) {
			t.Fatalf("fresh-load observation failed: the first post-fill nonresident read must perform exactly one real durable load under the new genuine stamp; got=%+v want=%+v", loads, want)
		}
		following := dispatchRequest(t, handler, http.MethodGet, target, nil, rulePlantPerson)
		afterBlocks := dispatchRequest(t, handler, http.MethodGet, target+"?blocks=true", nil, rulePlantPerson)
		if following.Code != http.StatusOK || afterBlocks.Code != http.StatusOK ||
			!bytes.Equal(before.Body.Bytes(), following.Body.Bytes()) || !bytes.Equal(blocks.Body.Bytes(), afterBlocks.Body.Bytes()) ||
			!slices.Equal(observer.observed(), want) {
			t.Fatalf("following reads must keep identical text/token/blocks and add no durable load: text_status=%d blocks_status=%d loads=%+v difference=%s",
				following.Code, afterBlocks.Code, observer.observed(), firstJSONDifference(afterBlocks.Body.Bytes(), blocks.Body.Bytes()))
		}
		assertCold()
		fmt.Printf("%s: cache-transition: artifact=%s version=%d old_xmin=%s new_xmin=%s history_unchanged=true text_token_blocks_unchanged=true durable_loads=%d following_loads=0 skipped=%t\n",
			prefix, document, filled.stamp.Version, beforeHead.stamp.Row, filled.stamp.Row, len(want), skipped)
	}
}

func TestThePlantFirstFillCacheMechanism(t *testing.T) {
	// Not parallel: the isolated restored plant owes exactly one first full fill.
	database, commit := openRulePlant(t)
	prepareRulePlantReaders(t, database)
	rulePlantRequirePristine(t, database)
	document := rulePlantNaturalHead(t, database)
	if document == "" {
		rulePlantAuxiliaryCacheProof(t, database, commit)
		return
	}
	read := rulePlantCacheRead(t, database, document, "c-plant4-aux", false)
	rulePlantRunAuxiliaryFill(t, database, commit)
	read()
}

func rulePlantRequirePristine(t *testing.T, database *store.Store) {
	t.Helper()
	state, err := database.RuleProjectFillState(t.Context())
	if err != nil || !state.Due() || state.Writing || state.Reading || state.PassGeneration != nil || state.MaxPass != 0 {
		t.Fatalf("the auxiliary proof requires the genuine pre-first-fill state, never reset bookkeeping: state=%+v error=%v", state, err)
	}
}

func rulePlantAuxiliaryCacheProof(t *testing.T, timing *store.Store, commit string) {
	t.Helper()
	url := os.Getenv("DISPATCH_PLANT_AUX_DATABASE_URL")
	copyID := os.Getenv("DISPATCH_PLANT_AUX_COPY")
	source := os.Getenv("DISPATCH_PLANT_AUX_SOURCE")
	if url == "" || copyID == "" || copyID == source || source != "plant-4-20261203a" {
		t.Fatal("complete natural eligibility found no transition: provide DISPATCH_PLANT_AUX_DATABASE_URL, a distinct DISPATCH_PLANT_AUX_COPY identity, and DISPATCH_PLANT_AUX_SOURCE=plant-4-20261203a for a separately pristine plant-derived clone; the timing database must not be prepared")
	}
	ctx := t.Context()
	auxiliary, err := store.Open(ctx, url)
	if err != nil {
		t.Fatalf("open the separately supplied auxiliary clone: %v", err)
	}
	testcleanup.Add(t, auxiliary.Pool.Close)
	identity := func(database *store.Store) string {
		t.Helper()
		var id string
		if err := database.Pool.QueryRow(ctx, `select system_identifier::text || '/' ||
			(select oid::text from pg_database where datname = current_database()) || '/' ||
			pg_postmaster_start_time()::text from pg_control_system()`).Scan(&id); err != nil {
			t.Fatalf("read the database's physical identity: %v", err)
		}
		return id
	}
	timingID, auxiliaryID := identity(timing), identity(auxiliary)
	if timingID == auxiliaryID {
		t.Fatal("the auxiliary connection names the timing database; fallback preparation is forbidden there")
	}
	if err := auxiliary.Migrate(ctx); err != nil {
		t.Fatalf("migrate the separately supplied auxiliary clone: %v", err)
	}
	rulePlantRequirePristine(t, auxiliary)
	prepareRulePlantReaders(t, auxiliary)
	fmt.Printf("c-plant4-aux: clone: source=%s copy=%q build=%s database_identity=%s timing_identity=%s machine=%q\n",
		source, copyID, commit, auxiliaryID, timingID, os.Getenv("DISPATCH_MEASUREMENT_MACHINE"))
	document := rulePlantMaterializeExisting(t, auxiliary)
	rulePlantRequirePristine(t, auxiliary)
	read := rulePlantCacheRead(t, auxiliary, document, "c-plant4-aux", false)
	rulePlantRunAuxiliaryFill(t, auxiliary, commit)
	read()
}

func rulePlantRunAuxiliaryFill(t *testing.T, database *store.Store, commit string) {
	t.Helper()
	rulePlantRequirePristine(t, database)
	began := time.Now()
	fill := store.RuleProjectFill{Commit: commit, Logger: slog.Default()}
	if err := storetest.MakeCopiesActing(t.Context(), database, func(ctx context.Context) error {
		_, err := fill.Run(ctx, database)
		return err
	}); err != nil {
		t.Fatalf("run the auxiliary clone's actual first full fill through reading-on: %v", err)
	}
	state, err := database.RuleProjectFillState(t.Context())
	if err != nil || state.Due() || !state.Reading || !state.Ended {
		t.Fatalf("the auxiliary first full fill did not complete: state=%+v error=%v", state, err)
	}
	fmt.Printf("c-plant4-aux: first-full-fill: duration_ms=%.3f reading=true pass=%d\n", rulePlantMilliseconds(time.Since(began)), state.MaxPass)
}

type rulePlantSavedDocument struct {
	id, issue, project, ref, markdown string
	version                           int
}

func rulePlantMaterializeExisting(t *testing.T, database *store.Store) string {
	t.Helper()
	ctx := t.Context()
	var saved rulePlantSavedDocument
	if err := database.Pool.QueryRow(ctx, `with anchored as (
			select anchor->>'artifact_id' as artifact from comments where anchor->>'artifact_id' is not null
			union select anchor->>'artifact_id' from asks where anchor->>'artifact_id' is not null
			union select block_artifact_id::text from asks where block_artifact_id is not null)
		select a.id::text, a.issue_key, i.project_key, a.ref_key, v.markdown, v.number
		from artifacts a join issues i on i.key = a.issue_key
		cross join lateral (select markdown, number from artifact_versions where artifact_id = a.id order by number desc limit 1) v
		join document_block_versions b on b.artifact_id = a.id and b.version = v.number
		left join anchored n on n.artifact = a.id::text
		where a.kind = 'doc' and a.is_primary and i.closed_at is null
			and exists (select from document_blocks d where d.artifact_id = a.id and d.type = 'table')
			and not exists (select from artifact_retirements r where r.artifact_id = a.id)
			and not exists (select from doc_updates u where u.artifact_id = a.id)
			and not exists (select from doc_checkpoints c where c.artifact_id = a.id)
			and not exists (select from doc_snapshots s where s.artifact_id = a.id)
			and not exists (select from doc_settlements_pending p where p.artifact_id = a.id)
		order by (n.artifact is not null) desc, (a.issue_key = 'SEED1-2495') desc, a.id limit 1`).
		Scan(&saved.id, &saved.issue, &saved.project, &saved.ref, &saved.markdown, &saved.version); err != nil {
		t.Fatalf("find one existing clean primary document whose indexed latest version holds a table on the pristine clone: %v", err)
	}
	nextID := 0
	prior, err := pmdoc.ParseRenderingWithBlockIDs(saved.markdown, func() string {
		nextID++
		return fmt.Sprintf("b%d", nextID)
	})
	if err != nil {
		t.Fatalf("reconstruct dispatch-seed's saved structural identities for %s: %v", saved.id, err)
	}
	typed := ""
	pmdoc.Walk(prior, func(node *pmdoc.Node) bool {
		if pmdoc.IsTypedBlock(node.Type) {
			typed = node.Type
		}
		return true
	})
	if typed != "" || pmdoc.BlockIDRepairCount(prior) != 0 {
		t.Fatalf("the auxiliary primary document is not a clean seed fixture: artifact=%s typed=%q repairs=%d",
			saved.id, typed, pmdoc.BlockIDRepairCount(prior))
	}
	tree, _, err := pmdoc.ParseWritten(saved.markdown, prior)
	if err != nil || !prior.EqualWithBlockIDs(tree) {
		t.Fatalf("carry the existing saved identities without reminting for %s: equal=%t error=%v", saved.id, prior.EqualWithBlockIDs(tree), err)
	}
	markdown, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	if err != nil || markdown != saved.markdown {
		t.Fatalf("the auxiliary materialization cannot preserve the exact saved bytes of %s: equal=%t error=%v", saved.id, markdown == saved.markdown, err)
	}
	paths, tables, err := pmdoc.BlockPathsAndTableRows(tree)
	if err != nil || len(tables) == 0 {
		t.Fatalf("read saved table/row/cell identities of %s: tables=%d error=%v", saved.id, len(tables), err)
	}
	rows, err := database.Pool.Query(ctx, `select b.block_id, b.type, b.text_sha256, b.node_id, t.text
		from document_blocks b cross join lateral (select text from document_block_texts
			where artifact_id = b.artifact_id and block_id = b.block_id and version <= $2 order by version desc limit 1) t
		where b.artifact_id = $1::uuid order by b.block_id`, saved.id, saved.version)
	if err != nil {
		t.Fatal(err)
	}
	type savedBlock struct{ id, kind, sum, node, text string }
	indexed, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (savedBlock, error) {
		var block savedBlock
		err := row.Scan(&block.id, &block.kind, &block.sum, &block.node, &block.text)
		return block, err
	})
	if err != nil || len(indexed) != len(offsets) {
		t.Fatalf("preserve every saved block of %s: indexed=%d rendered=%d error=%v", saved.id, len(indexed), len(offsets), err)
	}
	byID := make(map[string]pmdoc.BlockOffset, len(offsets))
	for _, offset := range offsets {
		byID[offset.ID] = offset
	}
	for _, block := range indexed {
		offset, found := byID[block.id]
		if !found || offset.From < 0 || offset.To < offset.From || offset.To > len(markdown) {
			t.Fatalf("saved block %s of %s has no preserved byte range", block.id, saved.id)
		}
		text := markdown[offset.From:offset.To]
		if block.kind != offset.Type || block.node != saved.ref+"#"+block.id || block.text != text || block.sum != refs.BlockTextSum(text) {
			t.Fatalf("saved block identity/text/offset preservation failed: artifact=%s block=%s range=[%d,%d) type=%s saved_type=%s",
				saved.id, block.id, offset.From, offset.To, offset.Type, block.kind)
		}
	}
	anchors, err := database.Pool.Query(ctx, `select anchor->>'block_id' from comments where anchor->>'artifact_id' = $1
		union all select anchor->>'block_id' from asks where anchor->>'artifact_id' = $1
		union all select block_id from asks where block_artifact_id = $1::uuid`, saved.id)
	if err != nil {
		t.Fatal(err)
	}
	anchored, err := pgx.CollectRows(anchors, pgx.RowTo[*string])
	if err != nil {
		t.Fatal(err)
	}
	tableAnchors := 0
	for _, id := range anchored {
		if id != nil {
			path, found := paths[*id]
			if !found {
				t.Fatalf("the saved table/row/cell or block reference %q of %s has no preserved structural identity", *id, saved.id)
			}
			if path.Table != nil {
				tableAnchors++
			}
		}
	}
	before := rulePlantPreservedRows(t, database, saved)
	persist := docs.NewPgVersioned(database)
	service := docs.New(docs.Deps{Store: database, Persistence: persist, NoCompactionQueue: true, Settle: time.Hour})
	stop := func() {
		t.Helper()
		if err := docstest.Shutdown(t, testwait.Context(t), service); err != nil {
			t.Fatalf("finish the auxiliary preparation's ordinary document-service lifecycle: %v", err)
		}
	}
	var stopped sync.Once
	stopOnce := func() { stopped.Do(stop) }
	testcleanup.Add(t, stopOnce)
	doc := crdt.New()
	if err := doc.TransactE(func(tx *crdt.Transaction) error {
		return pmdoc.Update(tx, doc.GetXmlFragment("prosemirror"), tree)
	}); err != nil {
		t.Fatalf("encode the existing saved tree: %v", err)
	}
	update := crdt.EncodeStateAsUpdateV1(doc, nil)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if err := store.LockOwner(joined, tx, store.IssueOwner(saved.issue)); err != nil {
		t.Fatal(err)
	}
	if err := docs.LockDocumentRoom(joined, tx, saved.id); err != nil {
		t.Fatal(err)
	}
	var unchanged bool
	if err := tx.QueryRow(joined, `select
		not exists(select from doc_updates where artifact_id = $1::uuid)
		and not exists(select from doc_checkpoints where artifact_id = $1::uuid)
		and (select markdown = $2 and number = $3 from artifact_versions where artifact_id = $1::uuid order by number desc limit 1)`,
		saved.id, saved.markdown, saved.version).Scan(&unchanged); err != nil || !unchanged {
		t.Fatalf("the existing primary document changed before its locked append: artifact=%s unchanged=%t error=%v", saved.id, unchanged, err)
	}
	version, err := persist.AppendUpdateTx(joined, tx, saved.id, update, true)
	if err != nil || version != 1 {
		t.Fatalf("append one real initial update through the joined persistence path: version=%d error=%v", version, err)
	}
	if err := ledger.Commit(joined); err != nil {
		t.Fatalf("commit the joined auxiliary append: %v", err)
	}
	settledWithoutVersion(t, database, service, saved.id)
	stopOnce()
	after := rulePlantPreservedRows(t, database, saved)
	for table, previous := range before {
		if !slices.Equal(previous, after[table]) {
			difference := "row count changed"
			for index := range min(len(previous), len(after[table])) {
				if previous[index] != after[table][index] {
					difference = fmt.Sprintf("row=%d %s", index, firstJSONDifference([]byte(after[table][index]), []byte(previous[index])))
					break
				}
			}
			t.Fatalf("auxiliary preparation changed existing business/version/index/ref row values in %s for %s: before=%d rows after=%d rows difference=%s",
				table, saved.id, len(previous), len(after[table]), difference)
		}
	}
	loaded, err := persist.LoadDocument(ctx, saved.id)
	if err != nil || loaded.Doc == nil {
		t.Fatalf("load the ordinarily settled auxiliary head: %v", err)
	}
	restored, err := pmdoc.Read(loaded.Doc.GetXmlFragment("prosemirror"))
	if err != nil || !tree.EqualWithBlockIDs(restored) {
		t.Fatalf("ordinary settlement changed saved structural identities: equal=%t error=%v", tree.EqualWithBlockIDs(restored), err)
	}
	rendered, restoredOffsets, err := pmdoc.RenderWithBlockOffsets(restored)
	restoredPaths, restoredTables, pathsErr := pmdoc.BlockPathsAndTableRows(restored)
	if err != nil || pathsErr != nil || rendered != saved.markdown || !reflect.DeepEqual(offsets, restoredOffsets) ||
		!reflect.DeepEqual(paths, restoredPaths) || !reflect.DeepEqual(tables, restoredTables) {
		t.Fatalf("ordinary settlement changed saved bytes, block offsets or table/row/cell references: render_error=%v paths_error=%v", err, pathsErr)
	}
	head := rulePlantReadHead(t, database, saved.id)
	if head.canonical == nil || reflect.DeepEqual(head.project, head.canonical) {
		t.Fatalf("ordinary settlement left no genuine first-fill copy rewrite for %s; no copy will be cleared to manufacture one", saved.id)
	}
	var updates, compactionOwed int64
	var pending bool
	if err := database.Pool.QueryRow(ctx, `select
		(select count(*) from doc_updates where artifact_id = $1::uuid),
		exists(select from doc_settlements_pending where artifact_id = $1::uuid),
		(select count(*) from doc_compaction_owed where artifact_id = $1::uuid)`, saved.id).
		Scan(&updates, &pending, &compactionOwed); err != nil || updates != 1 || pending || head.stamp.Version != 1 {
		t.Fatalf("preparation must leave only one real CRDT update and completed ordinary settlement: updates=%d pending=%t compaction_owed=%d head=%+v error=%v",
			updates, pending, compactionOwed, head.stamp, err)
	}
	compared := 0
	for _, values := range before {
		compared += len(values)
	}
	fmt.Printf("c-plant4-aux: preparation: artifact=%s saved_version=%d markdown_sha256=%x structural_ids=%d blocks=%d tables=%d anchors=%d table_anchors=%d compared_tables=%d compared_rows=%d row_values_unchanged=true append_version=%d update_rows=%d settlement_was_owed=true settlement_pending=false compaction_owed=%d\n",
		saved.id, saved.version, sha256.Sum256([]byte(saved.markdown)), nextID, len(offsets), len(tables), len(anchored), tableAnchors, len(before), compared, version, updates, compactionOwed)
	return saved.id
}

func rulePlantPreservedRows(t *testing.T, database *store.Store, document rulePlantSavedDocument) map[string][]string {
	t.Helper()
	ctx := t.Context()
	rows, err := database.Pool.Query(ctx, `select c.relname, a.attname::text, pg_catalog.format_type(a.atttypid, a.atttypmod),
			coalesce(p.conkey = array[a.attnum], false)
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
		left join pg_constraint p on p.conrelid = c.oid and p.contype = 'p'
		where n.nspname = 'public' and c.relkind in ('r', 'p') and not c.relispartition
		order by c.relname, a.attnum`)
	if err != nil {
		t.Fatal(err)
	}
	type column struct {
		table, name, kind string
		key               bool
	}
	columns, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (column, error) {
		var read column
		err := row.Scan(&read.table, &read.name, &read.kind, &read.key)
		return read, err
	})
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	byTable := make(map[string][]column)
	for _, read := range columns {
		if _, seen := byTable[read.table]; !seen {
			tables = append(tables, read.table)
		}
		byTable[read.table] = append(byTable[read.table], read)
	}
	preserved := make(map[string][]string)
	for _, table := range tables {
		var terms, projection []string
		for _, read := range byTable[table] {
			quoted := "t." + pgx.Identifier{read.name}.Sanitize()
			if read.kind == "bytea" {
				projection = append(projection, "encode(sha256("+quoted+"), 'hex') as "+pgx.Identifier{read.name}.Sanitize())
			} else {
				projection = append(projection, quoted)
			}
			switch {
			case read.kind == "uuid":
				terms = append(terms, quoted+" = target.artifact::uuid")
			case read.kind == "uuid[]":
				terms = append(terms, "target.artifact::uuid = any("+quoted+")")
			case read.kind == "text[]" || strings.HasPrefix(read.kind, "character varying") && strings.HasSuffix(read.kind, "[]"):
				terms = append(terms, quoted+"::text[] && array[target.artifact, target.ref, target.issue]")
			case read.kind == "text" || strings.HasPrefix(read.kind, "character varying"):
				text := quoted + "::text"
				term := "(" + text + " in (target.artifact, target.ref, target.issue) or starts_with(" + text + ", target.artifact || '#') or starts_with(" + text + ", target.ref || '#')"
				if read.key {
					term += " or " + text + " = target.project"
				}
				terms = append(terms, term+")")
			case read.kind == "jsonb" || read.kind == "json":
				terms = append(terms, "(strpos("+quoted+"::text, target.artifact) > 0 or strpos("+quoted+"::text, target.ref) > 0)")
			}
		}
		if len(terms) == 0 {
			continue
		}
		predicate := "(" + strings.Join(terms, " or ") + ")"
		switch table {
		case "doc_updates", "doc_settlements_pending", "doc_compaction_owed":
			predicate = "t.artifact_id <> target.artifact::uuid"
		}
		query := `with target as (select $1::text as artifact, $2::text as issue, $3::text as ref, $4::text as project)
			select to_jsonb(s)::text from (select ` + strings.Join(projection, ", ") + ` from public.` + pgx.Identifier{table}.Sanitize() +
			` t cross join target where ` + predicate + `) s order by 1`
		rows, err := database.Pool.Query(ctx, query, document.id, document.issue, document.ref, document.project)
		if err != nil {
			t.Fatalf("read existing %s row values for preservation: %v", table, err)
		}
		preserved[table], err = pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("collect existing %s row values for preservation: %v", table, err)
		}
	}
	for _, required := range []string{
		"artifacts", "artifact_versions", "asks", "block_refs", "comments", "doc_compaction_owed", "doc_settlements_pending", "doc_updates",
		"document_block_texts", "document_block_versions", "document_blocks", "document_indexed_versions", "document_search",
		"embedding_window_states", "embeddings", "events", "graph_nodes", "graph_tuples", "issues", "refs",
		"search_items", "search_items_queue", "search_term_queue",
	} {
		if _, found := preserved[required]; !found {
			t.Fatalf("the preservation comparison selected no identity column of %s", required)
		}
	}
	var events string
	if err := database.Pool.QueryRow(ctx, `select coalesce(max(id), 0)::text from events`).Scan(&events); err != nil {
		t.Fatal(err)
	}
	preserved["events id high-water"] = []string{events}
	return preserved
}

func TestWriteThePlantVersionOnlyCacheOverlay(t *testing.T) {
	// Not parallel: the caller gives this control one output directory for its compiler overlay.
	directory := os.Getenv("DISPATCH_PLANT_CACHE_OVERLAY_DIR")
	if directory == "" {
		t.Skip("DISPATCH_PLANT_CACHE_OVERLAY_DIR names an isolated output directory for the fault control")
	}
	directory, err := filepath.Abs(directory)
	if err != nil {
		t.Fatal(err)
	}
	temporary, err := filepath.Abs(os.Getenv("TMPDIR"))
	if err != nil || os.Getenv("TMPDIR") == "" || !strings.HasPrefix(directory, temporary+string(filepath.Separator)) {
		t.Fatal("the fault overlay output must be below TMPDIR")
	}
	_, current, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("locate the plant proof's source")
	}
	source := filepath.Join(filepath.Dir(current), "..", "docs", "read_cache.go")
	original, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	from := []byte("if read.stamp != stamp {")
	to := []byte("if read.stamp.Version != stamp.Version {")
	if bytes.Count(original, from) != 1 {
		t.Fatal("the real cache identity comparison changed; the version-only fault must be reviewed")
	}
	if err := os.Mkdir(directory, 0700); err != nil {
		t.Fatalf("create the new isolated fault-overlay directory: %v", err)
	}
	replacement := filepath.Join(directory, "read_cache.go")
	if err := os.WriteFile(replacement, bytes.Replace(original, from, to, 1), 0600); err != nil {
		t.Fatal(err)
	}
	overlay, err := json.Marshal(struct {
		Replace map[string]string
	}{Replace: map[string]string{filepath.Clean(source): replacement}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "overlay.json")
	if err := os.WriteFile(path, overlay, 0600); err != nil {
		t.Fatal(err)
	}
	fmt.Printf("c-plant4-aux: fault-overlay: overlay=%s source_sha256=%x mutation=cache-comparison-version-only database_stamps=unmodified expected_failure=fresh-load-observation\n", path, sha256.Sum256(original))
}
