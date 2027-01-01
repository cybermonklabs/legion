//go:build !race && testhooks

package documents_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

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
	ctx = p.editTracer.TraceQueryStart(ctx, conn, data)
	ctx, trip := p.open(ctx, "query")
	trip.statements = append(trip.statements, partsStatement{sql: data.SQL, args: data.Args})
	return ctx
}

func (p *partsTracer) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if trip, ok := ctx.Value(partsTripKey{}).(*partsTrip); ok && len(trip.statements) > 0 {
		trip.statements[0].took = time.Since(trip.began)
	}
	p.done(ctx)
	p.editTracer.TraceQueryEnd(ctx, conn, data)
}

func (p *partsTracer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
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
	ctx, trip := p.open(ctx, "prepare")
	trip.statements = append(trip.statements, partsStatement{sql: data.SQL})
	return ctx
}

func (p *partsTracer) TracePrepareEnd(ctx context.Context, _ *pgx.Conn, data pgx.TracePrepareEndData) {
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

type partsPlan struct {
	Triggers []struct {
		Trigger    string  `json:"Trigger Name"`
		Constraint string  `json:"Constraint Name"`
		Relation   string  `json:"Relation"`
		Time       float64 `json:"Time"`
	} `json:"Triggers"`
	Plan      map[string]any `json:"Plan"`
	Execution float64        `json:"Execution Time"`
}

type partsVariant struct {
	name string
	sql  []string
}

func replay(t *testing.T, rig *editRig, statement partsStatement, variant partsVariant) (partsPlan, time.Duration, error) {
	t.Helper()
	ctx := context.Background()
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a replay: %v", err)
	}
	defer tx.Rollback(ctx)
	conn := store.ConnForTest(tx)
	for _, sql := range append([]string{"set local statement_timeout = 0"}, variant.sql...) {
		if _, err := conn.Exec(ctx, sql); err != nil {
			return partsPlan{}, 0, fmt.Errorf("%s: %w", sql, err)
		}
	}
	if _, err := conn.Exec(ctx, "set constraints all immediate"); err != nil {
		return partsPlan{}, 0, err
	}
	var plans []partsPlan
	var took time.Duration
	for range 2 {
		if _, err := conn.Exec(ctx, "savepoint again"); err != nil {
			return partsPlan{}, 0, err
		}
		var raw []byte
		began := time.Now()
		if err := conn.QueryRow(ctx, "explain (analyze, buffers, wal, format json) "+statement.sql, statement.args...).Scan(&raw); err != nil {
			return partsPlan{}, 0, err
		}
		took = time.Since(began)
		plans = nil
		if err := json.Unmarshal(raw, &plans); err != nil {
			return partsPlan{}, 0, err
		}
		if _, err := conn.Exec(ctx, "rollback to savepoint again"); err != nil {
			return partsPlan{}, 0, err
		}
	}
	return plans[0], took, nil
}

func partsVariants(t *testing.T, rig *editRig, tables ...string) (each []partsVariant, triggersOff, indexesOff map[string][]string) {
	t.Helper()
	ctx := context.Background()
	triggersOff, indexesOff = map[string][]string{}, map[string][]string{}
	rows, err := rig.database.Pool.Query(ctx, `
		select 'trigger', c.relname::text, g.tgname::text, '' from pg_trigger g join pg_class c on c.oid = g.tgrelid
		where c.relnamespace = 'public'::regnamespace and c.relname = any($1) and not g.tgisinternal and g.tgtype & 20 <> 0 and g.tgenabled <> 'D'
		union all
		select 'index', c.relname::text, x.relname::text, coalesce((select k.conname::text from pg_constraint k where k.conindid = i.indexrelid and k.conrelid = i.indrelid and k.contype in ('p', 'u') limit 1), '')
		from pg_index i join pg_class c on c.oid = i.indrelid join pg_class x on x.oid = i.indexrelid
		where c.relnamespace = 'public'::regnamespace and c.relname = any($1)
		order by 1, 2, 3`, tables)
	if err != nil {
		t.Fatalf("list the triggers and the indexes: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var kind, table, name, constraint string
		if err := rows.Scan(&kind, &table, &name, &constraint); err != nil {
			t.Fatal(err)
		}
		var sql string
		switch {
		case kind == "trigger":
			sql = fmt.Sprintf(`alter table public.%q disable trigger %q`, table, name)
			triggersOff[table] = append(triggersOff[table], sql)
		case constraint != "":
			sql = fmt.Sprintf(`alter table public.%q drop constraint %q cascade`, table, constraint)
			indexesOff[table] = append(indexesOff[table], sql)
		default:
			sql = fmt.Sprintf(`drop index public.%q`, name)
			indexesOff[table] = append(indexesOff[table], sql)
		}
		each = append(each, partsVariant{name: "without " + kind + " " + table + "." + name, sql: []string{sql}})
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return each, triggersOff, indexesOff
}

func timeVariants(t *testing.T, rig *editRig, shape, what string, statement partsStatement, variants []partsVariant, rounds int) {
	t.Helper()
	execution, took, wal := map[string][]time.Duration{}, map[string][]time.Duration{}, map[string]float64{}
	triggers, refused := map[string][]time.Duration{}, map[string]bool{}
	for range rounds {
		for _, variant := range variants {
			if refused[variant.name] {
				continue
			}
			plan, spent, err := replay(t, rig, statement, variant)
			if err != nil {
				refused[variant.name] = true
				fmt.Printf("PARTS-REFUSED shape=%s what=%s variant=%q error=%q\n", shape, what, variant.name, oneLine(err.Error(), 300))
				continue
			}
			execution[variant.name] = append(execution[variant.name], time.Duration(plan.Execution*float64(time.Millisecond)))
			took[variant.name] = append(took[variant.name], spent)
			if bytes, ok := plan.Plan["WAL Bytes"].(float64); ok {
				wal[variant.name] = bytes
			}
			if variant.name == variants[0].name {
				for _, trigger := range plan.Triggers {
					name := trigger.Relation + "." + trigger.Trigger + trigger.Constraint
					triggers[name] = append(triggers[name], time.Duration(trigger.Time*float64(time.Millisecond)))
				}
			}
		}
	}
	for _, variant := range variants {
		if len(took[variant.name]) > 0 {
			fmt.Printf("PARTS-VERSION shape=%s what=%s variant=%q execution=%.1f took=%.1f wal=%.0f\n", shape, what, variant.name, medianMS(execution[variant.name]), medianMS(took[variant.name]), wal[variant.name])
		}
	}
	for _, name := range slices.Sorted(maps.Keys(triggers)) {
		fmt.Printf("PARTS-TRIGGER shape=%s what=%s trigger=%q took=%.2f\n", shape, what, name, medianMS(triggers[name]))
	}
}

const documentSearchWrite = `insert into document_search (artifact_id, number, created_at, search)
	select v.artifact_id, v.number + 1, now(), v.search from artifact_versions v where v.artifact_id = $1 order by v.number desc limit 1
	on conflict (artifact_id) do update set number = excluded.number, created_at = excluded.created_at, search = excluded.search
	where excluded.number >= document_search.number`

func fillTheWordIndex(t *testing.T, rig *editRig, document editedDocument, rows int) {
	t.Helper()
	ctx := context.Background()
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	conn := store.ConnForTest(tx)
	began := time.Now()
	for _, step := range []partsStatement{
		{sql: "set local statement_timeout = 0"}, {sql: "set local maintenance_work_mem = '2GB'"}, {sql: "set local session_replication_role = replica"}, {sql: "drop index document_search_vector"},
		{sql: `insert into document_search (artifact_id, number, created_at, search)
			select gen_random_uuid(), 1, now(), array_to_tsvector(array(
				select distinct case when random() < 0.5 then own.words[1 + floor(cardinality(own.words) * power(random(), 2))::integer]
					else 'w' || floor(400000 * power(random(), 3))::integer end
				from generate_series(1, 4000) word where filled.number is not null))
			from generate_series(1, $1::integer) filled (number), (select tsvector_to_array(search) as words from document_search where artifact_id = $2) own`, args: []any{rows, document.id}},
		{sql: "create index document_search_vector on document_search using gin (search) with (fastupdate = off)"},
	} {
		if _, err := conn.Exec(ctx, step.sql, step.args...); err != nil {
			t.Fatalf("fill the word index: %s: %v", oneLine(step.sql, 80), err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.database.Pool.Exec(ctx, "vacuum (analyze) document_search"); err != nil {
		t.Fatal(err)
	}
	var index, table string
	if err := rig.database.Pool.QueryRow(ctx, "select pg_size_pretty(pg_relation_size('document_search_vector')), pg_size_pretty(pg_total_relation_size('document_search'))").Scan(&index, &table); err != nil {
		t.Fatal(err)
	}
	fmt.Printf("PARTS-INDEX documents=%d index=%q table-with-it=%q filled-in=%.0fs\n", rows, index, table, time.Since(began).Seconds())
}

func rendered(t *testing.T, rig *editRig, document editedDocument) (markdown string) {
	t.Helper()
	if err := rig.database.Pool.QueryRow(context.Background(), `select markdown from artifact_versions where artifact_id = $1 order by number desc limit 1`, document.id).Scan(&markdown); err != nil {
		t.Fatalf("read the newest version: %v", err)
	}
	return markdown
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

func nestedStatements(t *testing.T, rig *editRig, shape string, statement partsStatement, rounds int) {
	t.Helper()
	ctx := context.Background()
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	config := store.ConnForTest(tx).Config()
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	var notices []string
	config.Tracer = nil
	config.OnNotice = func(_ *pgconn.PgConn, notice *pgconn.Notice) { notices = append(notices, notice.Message) }
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect for the nested statements: %v", err)
	}
	defer conn.Close(ctx)
	for _, sql := range []string{
		"load 'auto_explain'", "set statement_timeout = 0", "set auto_explain.log_level = 'notice'", "set client_min_messages = 'notice'", "set auto_explain.log_analyze = on", "set auto_explain.log_timing = on",
		"set auto_explain.log_triggers = on", "set auto_explain.log_nested_statements = on", "set auto_explain.log_format = 'json'", "set auto_explain.log_parameter_max_length = 0", "set auto_explain.log_min_duration = 0",
	} {
		if _, err := conn.Exec(ctx, sql); err != nil {
			fmt.Printf("PARTS-REFUSED shape=%s what=nested sql=%q error=%q\n", shape, sql, oneLine(err.Error(), 300))
			return
		}
	}
	type seen struct {
		took []time.Duration
		sums []time.Duration
	}
	statements, triggers := map[string]*seen{}, map[string]*seen{}
	for round := range rounds + 1 {
		if _, err := conn.Exec(ctx, "begin"); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(ctx, "set constraints all immediate"); err != nil {
			t.Fatal(err)
		}
		notices = nil
		if _, err := conn.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatalf("store the version again: %v", err)
		}
		heard := notices
		if _, err := conn.Exec(ctx, "rollback"); err != nil {
			t.Fatal(err)
		}
		if round == 0 {
			continue
		}
		own, off := map[string]time.Duration{}, map[string]time.Duration{}
		for _, notice := range heard {
			head, body, found := strings.Cut(notice, "plan:")
			var milliseconds float64
			if _, err := fmt.Sscanf(strings.TrimSpace(head), "duration: %f ms", &milliseconds); !found || err != nil {
				continue
			}
			took := time.Duration(milliseconds * float64(time.Millisecond))
			var plan struct {
				Query string `json:"Query Text"`
				partsPlan
			}
			if err := json.Unmarshal([]byte(body), &plan); err != nil {
				continue
			}
			key := oneLine(plan.Query, 220)
			if statements[key] == nil {
				statements[key] = &seen{}
			}
			statements[key].took = append(statements[key].took, took)
			own[key] += took
			for _, trigger := range plan.Triggers {
				name := trigger.Relation + "." + trigger.Trigger + trigger.Constraint
				off[name] += time.Duration(trigger.Time * float64(time.Millisecond))
			}
		}
		for key, sum := range own {
			statements[key].sums = append(statements[key].sums, sum)
		}
		for name, sum := range off {
			if triggers[name] == nil {
				triggers[name] = &seen{}
			}
			triggers[name].sums = append(triggers[name].sums, sum)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(triggers)) {
		fmt.Printf("PARTS-NESTED-TRIGGER shape=%s rounds=%d took=%.2f trigger=%q\n", shape, len(triggers[name].sums), medianMS(triggers[name].sums), name)
	}
	for _, key := range slices.Sorted(maps.Keys(statements)) {
		fmt.Printf("PARTS-NESTED shape=%s calls=%.1f took=%.2f sql=%q\n", shape, float64(len(statements[key].took))/float64(len(statements[key].sums)), medianMS(statements[key].sums), key)
	}
}

func nextVersion(t *testing.T, insert partsStatement) partsStatement {
	t.Helper()
	if sql := strings.Join(strings.Fields(insert.sql), " "); !strings.Contains(sql, "artifact_versions (artifact_id, number,") || !strings.Contains(sql, "values ($1, $2,") {
		t.Fatalf("the insert does not take the number as its second argument: %s", sql)
	}
	insert.args = slices.Clone(insert.args)
	switch number := insert.args[1].(type) {
	case int:
		insert.args[1] = number + 1
	case int32:
		insert.args[1] = number + 1
	case int64:
		insert.args[1] = number + 1
	default:
		t.Fatalf("the number of the version is a %T", number)
	}
	return insert
}

func textFunctions(t *testing.T, rig *editRig, shape, markdown string, rounds int) {
	t.Helper()
	ctx := context.Background()
	for _, sql := range []string{
		"select octet_length($1::text)", "select length(search_document_text($1))", "select length(search_vector('', search_document_text($1)))", "select length(to_tsvector('english', $1))",
		"select length(search_vector('', $1))", "select sha256(convert_to($1, 'UTF8'))",
	} {
		var times []time.Duration
		for range rounds + 1 {
			began := time.Now()
			var answer any
			if err := rig.database.Pool.QueryRow(ctx, sql, markdown).Scan(&answer); err != nil {
				fmt.Printf("PARTS-REFUSED shape=%s what=function sql=%q error=%q\n", shape, sql, oneLine(err.Error(), 300))
				break
			}
			times = append(times, time.Since(began))
		}
		if len(times) > 1 {
			fmt.Printf("PARTS-FUNCTION shape=%s took=%.2f sql=%q\n", shape, medianMS(times[1:]), sql)
		}
	}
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
	issue, rounds := os.Getenv(givenSpecEnv), 5
	plain := withoutTypedBlocks(string(text))
	small := shortened(t, plain, 100_000)
	for _, shape := range []struct {
		name, spec, history, text string
		filled                    int
	}{
		{"spec-100KB", issue, "", small, 0},
		{"spec-400KB", issue, "", shortened(t, plain, 400_000), 0},
		{"spec-920KB", issue, "", plain, 0},
		{"document-100KB", "", "", small, 0},
		{"document-400KB", "", "", shortened(t, plain, 400_000), 0},
		{"document-920KB", "", "", plain, 0},
		{"typed-spec-920KB", issue, "", string(text), 0},
	} {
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

			insert = nextVersion(t, insert)
			versionParts, triggersOff, indexesOff := partsVariants(t, rig, "artifact_versions")
			bare := slices.Concat(triggersOff["artifact_versions"], indexesOff["artifact_versions"])
			noTriggers := triggersOff["artifact_versions"]
			variants := slices.Concat([]partsVariant{{name: "all"}}, versionParts, []partsVariant{
				{"without a trigger", noTriggers},
				{"the text alone", bare},
				{"the text alone, not compressed", slices.Concat(bare, []string{"alter table artifact_versions alter column markdown set storage external"})},
			})
			timeVariants(t, rig, shape.name, "version", insert, variants, rounds)

			fmt.Printf("PARTS-INSERT shape=%s sql=%q\n", shape.name, oneLine(insert.sql, 1500))
			nestedStatements(t, rig, shape.name, insert, rounds)
			textFunctions(t, rig, shape.name, rendered(t, rig, given), rounds)

			searchWrite := partsStatement{sql: documentSearchWrite, args: []any{given.id}}
			if shape.filled > 0 {
				fillTheWordIndex(t, rig, given, shape.filled)
				few := []partsVariant{{name: "all"}, {"without index document_search_vector", []string{"drop index document_search_vector"}}}
				timeVariants(t, rig, shape.name, "version-beside-a-large-index", insert, append(few, partsVariant{"without trigger artifact_versions_document_search", []string{"alter table artifact_versions disable trigger artifact_versions_document_search"}}), rounds)
				timeVariants(t, rig, shape.name, "document_search-beside-a-large-index", searchWrite, few, rounds)
				for _, queues := range []string{"off", "on"} {
					setTheWordQueues(t, rig, queues)
					longRow(t, rig, recorder, given, shape.name, "queues-"+queues, 200)
				}
			}
		})
	}
}

func setTheWordQueues(t *testing.T, rig *editRig, state string) {
	t.Helper()
	ctx := context.Background()
	rows, err := rig.database.Pool.Query(ctx, `select x.oid::regclass::text, coalesce(array_to_string(x.reloptions, ','), '') from pg_class x join pg_am a on a.oid = x.relam
		where x.relkind = 'i' and a.amname = 'gin' and x.relnamespace = 'public'::regnamespace order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]string{}
	for rows.Next() {
		var name, options string
		if err := rows.Scan(&name, &options); err != nil {
			t.Fatal(err)
		}
		found[name] = options
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, name := range slices.Sorted(maps.Keys(found)) {
		fmt.Printf("PARTS-QUEUE index=%s before=%q now=%s\n", name, found[name], state)
		if _, err := rig.database.Pool.Exec(ctx, fmt.Sprintf("alter index public.%s set (fastupdate = %s)", name, state)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := rig.database.Pool.Exec(ctx, "vacuum (analyze)"); err != nil {
		t.Fatal(err)
	}
}

type rowSave struct {
	number                  int
	hold, request, database time.Duration
	statements              []partsStatement
}

func longRow(t *testing.T, rig *editRig, recorder *partsTracer, given editedDocument, shape, what string, saves int) {
	t.Helper()
	tree := treeOf(t, decodedState(t, rig.stored(t, given)))
	places := manyPlaces(markdownOf(t, tree), tree, 40, 1)
	if len(places) == 0 {
		t.Fatal("the document has no place for a row of saves")
	}
	recorder.take()
	var all []rowSave
	each := map[string][]time.Duration{}
	for number := range saves {
		phrase := places[number%len(places)].phrase
		timed := rig.edit(t, given, editRequest{ops: []model.EditOp{{Op: "replace", Find: phrase, With: fmt.Sprintf("%s %s%d", phrase, strings.ReplaceAll(what, "-", ""), number)}}})
		save := rowSave{number: number + 1, hold: timed.hold, request: timed.request}
		for _, trip := range recorder.take() {
			if !trip.own {
				continue
			}
			save.database += trip.ended.Sub(trip.began)
			for _, statement := range trip.statements {
				save.statements = append(save.statements, statement)
				key := string(trip.phase) + "|" + oneLine(statement.sql, 130)
				each[key] = append(each[key], statement.took)
			}
		}
		all = append(all, save)
	}
	line := func(name string, of func(rowSave) time.Duration) {
		var times []time.Duration
		for _, save := range all {
			times = append(times, of(save))
		}
		slices.Sort(times)
		at := func(share float64) float64 { return ms(times[min(len(times)-1, int(share*float64(len(times))))]) }
		fmt.Printf("PARTS-ROW shape=%s what=%s saves=%d %s median=%.1f p90=%.1f p98=%.1f longest=%.1f\n", shape, what, len(times), name, at(0.5), at(0.9), at(0.98), ms(times[len(times)-1]))
	}
	line("hold", func(save rowSave) time.Duration { return save.hold })
	line("request", func(save rowSave) time.Duration { return save.request })
	line("database", func(save rowSave) time.Duration { return save.database })
	slices.SortStableFunc(all, func(a, b rowSave) int { return int(b.database - a.database) })
	for _, save := range all[:min(6, len(all))] {
		slices.SortStableFunc(save.statements, func(a, b partsStatement) int { return int(b.took - a.took) })
		fmt.Printf("PARTS-ROW-SAVE shape=%s what=%s save=%d hold=%.1f request=%.1f database=%.1f\n", shape, what, save.number, ms(save.hold), ms(save.request), ms(save.database))
		for _, statement := range save.statements[:min(3, len(save.statements))] {
			fmt.Printf("PARTS-ROW-SQL shape=%s what=%s save=%d took=%.1f sql=%q\n", shape, what, save.number, ms(statement.took), oneLine(statement.sql, 110))
		}
	}
	for _, key := range slices.Sorted(maps.Keys(each)) {
		if longest := slices.Max(each[key]); longest >= 15*time.Millisecond {
			fmt.Printf("PARTS-ROW-STATEMENT shape=%s what=%s calls=%d median=%.1f longest=%.1f %s\n", shape, what, len(each[key]), medianMS(each[key]), ms(longest), key)
		}
	}
}

var _ = pmdoc.Parse
