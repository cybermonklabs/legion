package asof_test

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const (
	historyTablesBlock   = 20261214100000
	historyTriggersBlock = 20261214100100
	historyRemovals      = "event_history_removals"
)

type historyEntity struct {
	table        string
	types        []string
	owners       func(row string) string
	ownerColumns []string
	keys         []string
	times        string
	seed         historyStep
	eventOf      func(eventType string) historyWrite
	commits      []historyCommitRow
	reads        []historyReadRow
	workload     []historyWorkloadRow
	rules        []historyRuleRow
	shapes       map[string][]historyShapeColumn
}

type historyStep func(w world)

type historyWrite struct {
	owner   owner
	kind    string
	payload any
}

type historyCommitRow struct {
	name     string
	write    historyWrite
	recorded bool
	columns  map[string]any
	filled   bool
	read     *historyCommitRead
}

const (
	plpgsqlCustomPlans   = 5
	historyCommitAppends = plpgsqlCustomPlans + 1
)

func historyCommitTimes(at time.Time) []time.Time {
	times := make([]time.Time, historyCommitAppends)
	for index := range times {
		times[index] = at.Add(time.Duration(index) * time.Second)
	}
	return times
}

type historyCommitRead struct {
	prior         historyWrite
	read          string
	args          []any
	before, after any
}

type historyReadRow struct {
	name    string
	prepare func(w world) historyRead
}

type historyRead struct {
	event            int64
	change           string
	cut              string
	read             string
	args             []any
	payload, history any
}

type historyWorkloadRow struct {
	name     string
	steps    []historyStep
	straddle int
	pins     []historyPin
	then     historyStep
	thenPins []historyPin
	check    func(w world)
}

type historyPin struct {
	cut  string
	read string
	args []any
	want any
	why  string
}

type historyRuleRow struct {
	name     string
	seed     historyStep
	cut      string
	read     string
	args     []any
	variants []historyRuleVariant
}

type historyRuleVariant struct {
	name             string
	vary             historyStep
	beforeTheTrigger bool
	want             any
}

func sharedRuleVariants(variants []historyRuleVariant) (readOnly []historyRuleVariant, writer *historyRuleVariant, alone []historyRuleVariant) {
	for index := range variants {
		variant := &variants[index]
		switch {
		case variant.vary == nil:
			readOnly = append(readOnly, *variant)
		case writer == nil && !variant.beforeTheTrigger:
			writer = variant
		default:
			alone = append(alone, *variant)
		}
	}
	return readOnly, writer, alone
}

type historyShapeColumn struct {
	column string
	member []string
}

var historyEntities = map[string]*historyEntity{}

func registerHistory(entity historyEntity) {
	if store.HistoryIndex(entity.table) < 0 {
		panic(fmt.Sprintf("registerHistory: %s has no typed history in store.HistoryEntities", entity.table))
	}
	if _, taken := historyEntities[entity.table]; taken {
		panic(fmt.Sprintf("registerHistory: %s is registered twice", entity.table))
	}
	historyEntities[entity.table] = &entity
}

func registeredHistory() []*historyEntity {
	var entities []*historyEntity
	for _, table := range store.HistoryEntities {
		if entity, ok := historyEntities[table]; ok {
			entities = append(entities, entity)
		}
	}
	return entities
}

const unlistedEventType = "history.unlisted"

func everyWrittenType() []string {
	return append(slices.Clone(contracts.DispatchEventTypes), unlistedEventType)
}

func (e *historyEntity) readsEveryType() bool { return e.types == nil }

func (e *historyEntity) history() string { return e.table + "_history" }

func (e *historyEntity) trigger() string { return e.table + "_history_capture" }

func (e *historyEntity) version(block int) int {
	return block + store.HistoryIndex(e.table) + 1
}

func (e *historyEntity) keyOf(row map[string]any) string {
	parts := make([]string, len(e.keys))
	for index, key := range e.keys {
		parts[index] = key + "=" + shown(row[key])
	}
	return strings.Join(parts, " ")
}

func (w world) on(t *testing.T) world { return world{t: t, database: w.database} }

type historyVersions struct {
	throughTriggers, throughRemovals int
	progress                         map[string]int
}

var embeddedHistoryVersions = sync.OnceValues(func() (historyVersions, error) {
	entries, err := fs.ReadDir(store.Migrations(), "migrations")
	if err != nil {
		return historyVersions{}, fmt.Errorf("list the embedded migrations: %w", err)
	}
	versions := historyVersions{progress: map[string]int{}}
	for _, entry := range entries {
		name, isUp := strings.CutSuffix(entry.Name(), ".up.sql")
		if !isUp {
			continue
		}
		digits, rest, _ := strings.Cut(name, "_")
		version, err := strconv.Atoi(digits)
		if err != nil {
			return historyVersions{}, fmt.Errorf("the migration %s names no version: %w", entry.Name(), err)
		}
		if version <= historyTriggersBlock+len(store.HistoryEntities) {
			versions.throughTriggers = max(versions.throughTriggers, version)
		}
		if entity, isProgress := strings.CutSuffix(rest, "_history_fill"); isProgress && store.HistoryIndex(entity) >= 0 {
			versions.progress[entity] = version
		}
		if rest == historyRemovals {
			versions.throughRemovals = version
		}
	}
	return versions, nil
})

func requireHistoryVersions(t *testing.T) historyVersions {
	t.Helper()
	versions, err := embeddedHistoryVersions()
	if err != nil {
		t.Fatal(err)
	}
	return versions
}

type historyStart int

const (
	theReleaseBeforeTheHistory historyStart = iota
	throughTheTriggers
	throughTheProgressRows
)

var (
	releaseBeforeTheHistory = storetest.Built{
		Key:   "every embedded migration but the history tables, their triggers, the fills' progress rows and the removals (asof's history tests)",
		From:  storetest.Template1,
		Build: migrateTheReleaseBeforeTheHistory,
	}
	releaseBeforeThroughTheTriggers = storetest.Built{
		Key:   "every embedded migration but the history fills' progress rows and the removals (asof's history tests)",
		From:  &releaseBeforeTheHistory,
		Build: migrateThroughTheTriggers,
	}
)

func (s historyStart) open(t *testing.T) *store.Store {
	t.Helper()
	switch s {
	case theReleaseBeforeTheHistory:
		return storetest.OpenBuilt(t, releaseBeforeTheHistory)
	case throughTheTriggers:
		return storetest.OpenBuilt(t, releaseBeforeThroughTheTriggers)
	}
	return storetest.Open(t)
}

func isHistoryMigration(versions historyVersions, version int) bool {
	if version == versions.throughRemovals ||
		version > historyTablesBlock && version <= historyTablesBlock+len(store.HistoryEntities) ||
		version > historyTriggersBlock && version <= historyTriggersBlock+len(store.HistoryEntities) {
		return true
	}
	for _, row := range versions.progress {
		if row == version {
			return true
		}
	}
	return false
}

func migrateTheReleaseBeforeTheHistory(ctx context.Context, databaseURL string) error {
	versions, err := embeddedHistoryVersions()
	if err != nil {
		return err
	}
	embedded := store.Migrations()
	entries, err := fs.ReadDir(embedded, "migrations")
	if err != nil {
		return fmt.Errorf("list the embedded migrations: %w", err)
	}
	set := fstest.MapFS{}
	for _, entry := range entries {
		digits, _, _ := strings.Cut(entry.Name(), "_")
		version, err := strconv.Atoi(digits)
		if err != nil {
			return fmt.Errorf("the migration %s names no version: %w", entry.Name(), err)
		}
		if isHistoryMigration(versions, version) {
			continue
		}
		data, err := fs.ReadFile(embedded, "migrations/"+entry.Name())
		if err != nil {
			return fmt.Errorf("read the embedded migration %s: %w", entry.Name(), err)
		}
		set["migrations/"+entry.Name()] = &fstest.MapFile{Data: data}
	}
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("open the database: %w", err)
	}
	defer database.Pool.Close()
	return database.MigrateSet(ctx, set)
}

func migrateThroughTheTriggers(ctx context.Context, databaseURL string) error {
	versions, err := embeddedHistoryVersions()
	if err != nil {
		return err
	}
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("open the database: %w", err)
	}
	defer database.Pool.Close()
	return testdb.RepeatStatementTimeouts(ctx, func(ctx context.Context) error {
		return database.MigrateThrough(ctx, versions.throughTriggers)
	})
}

func requireHistoryMigrations(t *testing.T, entity *historyEntity) {
	t.Helper()
	for _, migration := range []struct {
		block int
		what  string
	}{{historyTablesBlock, "history table"}, {historyTriggersBlock, "trigger"}} {
		if _, err := store.MigrationText(entity.version(migration.block)); err != nil {
			t.Fatalf("%s has no migration %d, its %s: %v", entity.table, entity.version(migration.block), migration.what, err)
		}
	}
	if requireHistoryVersions(t).progress[entity.table] == 0 {
		t.Fatalf("%s has no migration of its fill's progress row, %s_history_fill", entity.table, entity.table)
	}
}

type historyRun struct {
	t         *testing.T
	w         world
	entity    *historyEntity
	versions  historyVersions
	gate      *store.HistoryGate
	watermark int64
}

func openHistoryRun(t *testing.T, entity *historyEntity, start historyStart) *historyRun {
	t.Helper()
	versions := requireHistoryVersions(t)
	return &historyRun{t: t, w: world{t: t, database: start.open(t)}, entity: entity, versions: versions, gate: store.NewHistoryGate()}
}

func openHistoryRuleRun(t *testing.T, entity *historyEntity, rule historyRuleRow, beforeTheTrigger historyStep) *historyRun {
	t.Helper()
	r := openHistoryRun(t, entity, theReleaseBeforeTheHistory)
	rule.seed(r.w)
	if beforeTheTrigger != nil {
		beforeTheTrigger(r.w)
	}
	r.applyTriggers()
	r.applyFill()
	return r
}

func (r *historyRun) on(t *testing.T) *historyRun {
	run := *r
	run.t, run.w = t, r.w.on(t)
	return &run
}

func (r *historyRun) requireTheRule(rule historyRuleRow, variant historyRuleVariant) {
	r.t.Helper()
	r.requireTheRecordSet()
	stage := rule.name + ", " + variant.name
	r.compare(stage, rule.cut)
	r.requirePins(stage, historyPin{cut: rule.cut, read: rule.read, args: rule.args, want: variant.want})
}

func (r *historyRun) applyTriggers() {
	r.t.Helper()
	ctx := context.Background()
	if err := r.w.database.Pool.QueryRow(ctx, `select coalesce(max(id), 0) from public.events`).Scan(&r.watermark); err != nil {
		r.t.Fatalf("read the newest event: %v", err)
	}
	if err := testdb.RepeatStatementTimeouts(ctx, func(ctx context.Context) error {
		return r.w.database.MigrateThrough(ctx, r.versions.throughTriggers)
	}); err != nil {
		r.t.Fatalf("migrate through the triggers (%d): %v", r.versions.throughTriggers, err)
	}
}

func (r *historyRun) applyFill() {
	r.t.Helper()
	if wrong := r.recordedWrong(r.watermark, readTriggerSelection(r.t, r.w.database.Pool, r.entity)); len(wrong) > 0 {
		r.t.Errorf("%s: the trigger in force did not write exactly one history row of each of the events %v, written after it and before the fill",
			r.entity.table, wrong)
	}
	r.applyProgressRows()
	if err := r.w.database.FillHistory(context.Background(), r.entity.table, r.gate, store.HistoryFillOptions{}); err != nil {
		r.t.Fatalf("run the %s history fill: %v", r.entity.table, err)
	}
	if !r.gate.Done().Of(r.entity.table) {
		r.t.Fatalf("the %s history fill returned, and the gate the reads take does not hold it", r.entity.table)
	}
}

func (r *historyRun) applyProgressRows() {
	r.t.Helper()
	ctx := context.Background()
	if err := testdb.RepeatStatementTimeouts(ctx, func(ctx context.Context) error {
		return r.w.database.MigrateThrough(ctx, r.versions.throughRemovals)
	}); err != nil {
		r.t.Fatalf("migrate through the history fills' progress rows and the removals (%d): %v", r.versions.throughRemovals, err)
	}
	if _, err := r.w.database.Pool.Exec(ctx, `update public.`+r.entity.table+`_history_fill set migration_xid = '0'::xid8`); err != nil {
		r.t.Fatalf("let the %s history fill wait for no transaction: %v", r.entity.table, err)
	}
}

func (r *historyRun) texts(statement string, args ...any) []string {
	r.t.Helper()
	rows, err := r.w.database.Pool.Query(context.Background(), statement, args...)
	if err != nil {
		r.t.Fatalf("query (%s): %v", strings.Join(strings.Fields(statement), " "), err)
	}
	defer rows.Close()
	var texts []string
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			r.t.Fatalf("read a row: %v", err)
		}
		texts = append(texts, text)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("query (%s): %v", strings.Join(strings.Fields(statement), " "), err)
	}
	return texts
}

func (r *historyRun) recordedWrong(after int64, selects triggerSelection) []string {
	r.t.Helper()
	return r.texts(`select e.id::text || ' ' || e.type || ' (' || count(h.event_id) || ' rows)' from public.events e
		left join public.`+r.entity.history()+` h on h.event_id = e.id
		where e.id > $2 and (e.type = any($1) or $3) and (`+r.entity.owners("e")+`) is true
		group by e.id, e.type having count(h.event_id) <> 1
		order by e.id`, selects.named, after, selects.every)
}

func (r *historyRun) requireTheRecordSet() {
	r.t.Helper()
	selects := readTriggerSelection(r.t, r.w.database.Pool, r.entity)
	if wrong := r.recordedWrong(0, selects); len(wrong) > 0 {
		r.t.Errorf("%s: the history does not hold exactly one row of each of the events %v, which its trigger and its owners select",
			r.entity.table, wrong)
	}
	extra := r.texts(`select h.event_id::text || ' ' || h.kind from public.`+r.entity.history()+` h
		where not exists (select from public.events e
			where e.id = h.event_id and (e.type = any($1) or $2) and (`+r.entity.owners("e")+`) is true)
		order by h.event_id`, selects.named, selects.every)
	if len(extra) > 0 {
		r.t.Errorf("%s: the history holds rows of the events %v, which its trigger and owners do not select", r.entity.table, extra)
	}
}

type triggerSelection struct {
	named []string
	every bool
}

func (s triggerSelection) listed() []string {
	if s.every {
		return contracts.DispatchEventTypes
	}
	return s.named
}

func readTriggerSelection(t *testing.T, q eventAppender, entity *historyEntity) triggerSelection {
	t.Helper()
	var definition *string
	if err := q.QueryRow(context.Background(), `select (select pg_get_triggerdef(tg.oid) from pg_trigger tg
		where tg.tgrelid = 'public.events'::regclass and tg.tgname = $1)`, entity.trigger()).Scan(&definition); err != nil {
		t.Fatalf("read the trigger %s: %v", entity.trigger(), err)
	}
	if definition == nil {
		return triggerSelection{}
	}
	named := whenTypes(*definition)
	return triggerSelection{named: named, every: named == nil}
}

func (r *historyRun) cuts(extra ...string) []asof.Cut {
	r.t.Helper()
	statement := `select distinct created_at from public.events`
	if r.entity.times != "" {
		statement += " union select * from (" + r.entity.times + ") t"
	}
	rows, err := r.w.database.Pool.Query(context.Background(), statement)
	if err != nil {
		r.t.Fatalf("read the times of the workload: %v", err)
	}
	var times []time.Time
	for rows.Next() {
		var at *time.Time
		if err := rows.Scan(&at); err != nil {
			r.t.Fatalf("read a time of the workload: %v", err)
		}
		if at != nil {
			times = append(times, *at)
		}
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the times of the workload: %v", err)
	}
	for _, raw := range extra {
		times = append(times, when(r.t, raw))
	}
	seen := map[int64]bool{}
	var cuts []asof.Cut
	for _, at := range times {
		for _, offset := range []time.Duration{-time.Microsecond, 0, time.Microsecond} {
			cut := asof.CutAt(at.Add(offset))
			if micro := cut.Time().UnixMicro(); !seen[micro] {
				seen[micro] = true
				cuts = append(cuts, cut)
			}
		}
	}
	slices.SortFunc(cuts, func(a, b asof.Cut) int { return a.Time().Compare(b.Time()) })
	return cuts
}

const historyDifferencesShown = 20

func (r *historyRun) compare(stage string, extra ...string) {
	r.t.Helper()
	cuts := r.cuts(extra...)
	payloads, reads := r.rowsAtEachCut(cuts, 0), r.rowsAtEachCut(cuts, r.gate.Done())
	var differences []string
	for at, cut := range cuts {
		payload, read := payloads[at], reads[at]
		for _, key := range slices.Sorted(mapKeys(payload, read)) {
			olds, news := payload[key], read[key]
			switch {
			case len(news) == 0:
				differences = append(differences, fmt.Sprintf("%s %s at the cut %s: the payload derivation answers the row, the history reader none", r.entity.table, key, cut))
			case len(olds) == 0:
				differences = append(differences, fmt.Sprintf("%s %s at the cut %s: the history reader answers the row, the payload derivation none", r.entity.table, key, cut))
			case len(olds) != len(news):
				differences = append(differences, fmt.Sprintf("%s %s at the cut %s: the payload derivation answers %d rows of the key, the history reader %d",
					r.entity.table, key, cut, len(olds), len(news)))
			default:
				for index := range olds {
					old, now := olds[index], news[index]
					for _, column := range slices.Sorted(mapKeys(old, now)) {
						if !reflect.DeepEqual(old[column], now[column]) {
							differences = append(differences, fmt.Sprintf("%s %s, column %s, at the cut %s: the payload derivation answers %s, the history reader %s",
								r.entity.table, key, column, cut, shown(old[column]), shown(now[column])))
						}
					}
				}
			}
		}
	}
	for index, difference := range differences {
		if index == historyDifferencesShown {
			r.t.Errorf("(%s) and %d differences more", stage, len(differences)-index)
			break
		}
		r.t.Errorf("(%s) %s", stage, difference)
	}
}

var cutParameterSentinel = asof.CutAt(time.Date(1999, 12, 31, 23, 58, 59, 987654000, time.UTC))

func cutParameterShadow(t *testing.T, histories store.HistoryDone, table string) string {
	t.Helper()
	member := asof.ShadowsWith(cutParameterSentinel, histories, table)
	if !strings.Contains(member, cutParameterSentinel.Literal()) {
		t.Fatalf("the shadow of %s writes no cut literal (%s) to bind as a parameter", table, cutParameterSentinel.Literal())
	}
	return strings.ReplaceAll(member, cutParameterSentinel.Literal(), "$1::timestamptz")
}

func (r *historyRun) rowsAtEachCut(cuts []asof.Cut, histories store.HistoryDone) []map[string][]map[string]any {
	r.t.Helper()
	ctx := context.Background()
	tx, err := r.w.database.Pool.Begin(ctx)
	if err != nil {
		r.t.Fatalf("begin the reads of %s at each cut: %v", r.entity.table, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "set local plan_cache_mode = force_generic_plan"); err != nil {
		r.t.Fatalf("plan the reads of %s at each cut once: %v", r.entity.table, err)
	}
	statement := "with " + cutParameterShadow(r.t, histories, r.entity.table) + "\nselect to_jsonb(s)::text from " + r.entity.table + " s"
	answers := make([]map[string][]map[string]any, len(cuts))
	for index, cut := range cuts {
		rows, err := tx.Query(ctx, statement, cut.String())
		if err != nil {
			r.t.Fatalf("read %s at the cut %s: %v", r.entity.table, cut, err)
		}
		texts, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			r.t.Fatalf("read %s at the cut %s: %v", r.entity.table, cut, err)
		}
		slices.Sort(texts)
		answers[index] = map[string][]map[string]any{}
		for _, text := range texts {
			var row map[string]any
			if err := json.Unmarshal([]byte(text), &row); err != nil {
				r.t.Fatalf("decode a row of %s: %v", r.entity.table, err)
			}
			key := r.entity.keyOf(row)
			answers[index][key] = append(answers[index][key], row)
		}
	}
	return answers
}

func (r *historyRun) requirePins(stage string, pins ...historyPin) {
	r.t.Helper()
	for _, pin := range pins {
		stage := stage
		if pin.why != "" {
			stage += ", " + pin.why
		}
		cut := mustCut(r.t, pin.cut)
		payload := r.answer("with "+asof.ShadowsWith(cut, 0, r.entity.table)+"\n"+pin.read, pin.args...)
		if payload != pin.want {
			r.t.Errorf("(%s) %s: the payload derivation answers %s at %s to %q, want %s: the row no longer holds the case it names",
				stage, r.entity.table, shown(payload), pin.cut, pin.read, shown(pin.want))
		}
		bound, err := asof.BindWith(pin.read, cut, r.gate.Done())
		if err != nil {
			r.t.Fatalf("bind %q: %v", pin.read, err)
		}
		if read := r.answer(bound, pin.args...); read != pin.want {
			r.t.Errorf("(%s) %s: the history reader answers %s at %s to %q, want the payload derivation's %s",
				stage, r.entity.table, shown(read), pin.cut, pin.read, shown(pin.want))
		}
	}
}

func (r *historyRun) answer(statement string, args ...any) any {
	r.t.Helper()
	var value *string
	if err := r.w.database.Pool.QueryRow(context.Background(), statement, args...).Scan(&value); err != nil {
		r.t.Fatalf("query (%s): %v", strings.Join(strings.Fields(statement), " "), err)
	}
	if value == nil {
		return nil
	}
	return *value
}

type historyVariant struct {
	name                   string
	before, between, after []historyStep
}

func workloadVariants(row historyWorkloadRow) []historyVariant {
	variants := []historyVariant{
		{name: "written before the trigger", before: row.steps},
		{name: "written after the trigger", between: row.steps},
	}
	straddle := cmp.Or(row.straddle, len(row.steps)/2)
	if straddle > 0 && straddle < len(row.steps) {
		variants = append(variants, historyVariant{name: "straddling the trigger", before: row.steps[:straddle], between: row.steps[straddle:]})
	}
	return append(variants, historyVariant{name: "written after the fill", after: row.steps})
}

func (v historyVariant) start() historyStart {
	switch {
	case len(v.before) > 0:
		return theReleaseBeforeTheHistory
	case len(v.between) > 0:
		return throughTheTriggers
	}
	return throughTheProgressRows
}

func (r *historyRun) run(variant historyVariant) {
	r.t.Helper()
	for _, step := range variant.before {
		step(r.w)
	}
	r.applyTriggers()
	for _, step := range variant.between {
		step(r.w)
	}
	r.applyFill()
	for _, step := range variant.after {
		step(r.w)
	}
	r.requireTheRecordSet()
}

func historyRow(t *testing.T, q eventAppender, entity *historyEntity, id int64) map[string]any {
	t.Helper()
	var text *string
	if err := q.QueryRow(context.Background(), `select (select to_jsonb(h)::text from public.`+entity.history()+` h where h.event_id = $1)`, id).Scan(&text); err != nil {
		t.Fatalf("read the history row of event %d: %v", id, err)
	}
	if text == nil {
		return nil
	}
	var row map[string]any
	if err := json.Unmarshal([]byte(*text), &row); err != nil {
		t.Fatalf("decode the history row of event %d: %v", id, err)
	}
	return row
}

func eventRow(t *testing.T, q eventAppender, id int64) map[string]any {
	t.Helper()
	var text string
	if err := q.QueryRow(context.Background(), `select to_jsonb(e)::text from public.events e where e.id = $1`, id).Scan(&text); err != nil {
		t.Fatalf("read event %d: %v", id, err)
	}
	var row map[string]any
	if err := json.Unmarshal([]byte(text), &row); err != nil {
		t.Fatalf("decode event %d: %v", id, err)
	}
	return row
}

func copiedWrong(entity *historyEntity, history, event map[string]any) []string {
	pairs := [][2]string{{"event_seq", "seq"}, {"created_at", "created_at"}, {"kind", "type"}}
	for _, column := range entity.ownerColumns {
		pairs = append(pairs, [2]string{column, column})
	}
	var wrong []string
	for _, pair := range pairs {
		value, held := history[pair[0]]
		switch {
		case !held:
			wrong = append(wrong, "no column "+pair[0])
		case !reflect.DeepEqual(value, event[pair[1]]):
			wrong = append(wrong, fmt.Sprintf("%s %s (the event's %s is %s)", pair[0], shown(value), pair[1], shown(event[pair[1]])))
		}
	}
	return wrong
}

func asText(value any) any {
	switch value := value.(type) {
	case nil:
		return nil
	case string:
		return value
	default:
		encoded, _ := json.Marshal(value)
		return string(encoded)
	}
}

func shown(value any) string {
	if value == nil {
		return "null"
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprint(value)
	}
	return string(encoded)
}

func mapKeys[V any](maps ...map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		seen := map[string]bool{}
		for _, m := range maps {
			for key := range m {
				if seen[key] {
					continue
				}
				seen[key] = true
				if !yield(key) {
					return
				}
			}
		}
	}
}

func normalizedSQL(sql string) string { return strings.Join(strings.Fields(sql), " ") }

var sqlLiteral = regexp.MustCompile(`'((?:[^']|'')*)'`)

func literalsOf(sql string) []string {
	var literals []string
	for _, match := range sqlLiteral.FindAllStringSubmatch(sql, -1) {
		literals = append(literals, strings.ReplaceAll(match[1], "''", "'"))
	}
	return literals
}

func typeListProblems(got, want []string) []string {
	var problems []string
	if missing := slicesWithout(want, got); len(missing) > 0 {
		problems = append(problems, fmt.Sprintf("lacks %v", missing))
	}
	if extra := slicesWithout(got, want); len(extra) > 0 {
		problems = append(problems, fmt.Sprintf("holds %v, which L does not", extra))
	}
	if len(problems) == 0 && !slices.Equal(got, want) {
		problems = append(problems, fmt.Sprintf("names L in the order %v, want %v", got, want))
	}
	return problems
}

func slicesWithout(values, without []string) []string {
	var left []string
	for _, value := range values {
		if !slices.Contains(without, value) {
			left = append(left, value)
		}
	}
	return left
}
