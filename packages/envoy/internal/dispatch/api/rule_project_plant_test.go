//go:build plant

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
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

	firstRead := rulePlantDocumentRead(t, database)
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

func rulePlantDocumentRead(t *testing.T, database *store.Store) func() {
	t.Helper()
	var document string
	if err := database.Pool.QueryRow(context.Background(), `select a.id::text from artifacts a
		where a.issue_key = 'SEED1-2495' and a.kind = 'doc'
		and exists (select from doc_updates u where u.artifact_id = a.id)
		order by a.is_primary desc, a.id limit 1`).Scan(&document); err != nil {
		t.Fatalf("find a plant document with durable updates: %v", err)
	}
	handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database, identity: headerIdentity(database)})
	target := "/api/v1/artifacts/" + document + "/text"
	before := dispatchRequest(t, handler, http.MethodGet, target, nil, rulePlantPerson)
	if before.Code != http.StatusOK {
		t.Fatalf("warm the document's stored-text cache before the fill: status=%d body=%.300s", before.Code, before.Body.String())
	}
	var stamp string
	if err := database.Pool.QueryRow(context.Background(), `select xmin::text from doc_updates where artifact_id = $1::uuid order by version desc limit 1`, document).Scan(&stamp); err != nil {
		t.Fatal(err)
	}
	return func() {
		began := time.Now()
		after := dispatchRequest(t, handler, http.MethodGet, target, nil, rulePlantPerson)
		elapsed := time.Since(began)
		fmt.Printf("c-plant4-cost: first-document-read: artifact=%s duration_ms=%.3f status=%d\n", document, rulePlantMilliseconds(elapsed), after.Code)
		if after.Code != http.StatusOK || !bytes.Equal(before.Body.Bytes(), after.Body.Bytes()) {
			t.Fatalf("the first document read after the fill changed its answer: status=%d difference=%s", after.Code,
				firstJSONDifference(after.Body.Bytes(), before.Body.Bytes()))
		}
		var filled string
		if err := database.Pool.QueryRow(context.Background(), `select xmin::text from doc_updates where artifact_id = $1::uuid order by version desc limit 1`, document).Scan(&filled); err != nil {
			t.Fatal(err)
		}
		if stamp == filled && os.Getenv("DISPATCH_PLANT_SKIP_FILL_TABLE") != "doc_updates" {
			t.Fatal("the fill did not change the warmed document's stored head stamp, so no post-fill cache miss was measured")
		}
	}
}
