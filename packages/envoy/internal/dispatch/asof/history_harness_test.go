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
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// pickedEntities are the entities whose payload shadow the count of reads at a cut picked (R4),
// in the order of the two-digit index ii of their migrations: an entity's history table is
// migration 202612141000ii, its trigger 202612141001ii and its fill 202612141002ii, ii its place
// here counted from 01. All the tables come first, then all the triggers, then all the fills, so
// TestAVersionBeforeTheHistoryAnswersAtItsCut applies each block whole.
var pickedEntities = [...]string{
	"issues", "issue_links", "issue_external_links", "issue_components", "projects", "asks",
	"ask_followers", "comments", "messages", "comment_deliveries", "message_deliveries", "artifacts",
}

const (
	historyTablesBlock   = 20261214100000
	historyTriggersBlock = 20261214100100
	historyFillsBlock    = 20261214100200
)

// historyEntity is one picked entity, as its own file registers it (registerHistory): its shadow
// reads public.<table>_history, which the trigger <table>_history_capture on events writes and
// its fill fills, under one selection rule, types (L) and owners (P).
type historyEntity struct {
	table string
	// types is L: the type lists the shadow reads, and every type of
	// contracts.DispatchEventTypes but the ones it leaves out where it reads every event of its
	// owner. The trigger in force after every migration must name exactly these.
	types []string
	// owners is P over the alias row ("new" in the trigger, "e" in the fill), written as both
	// migrations write it.
	owners func(row string) string
	// ownerColumns are the event's owner columns the history copies (issue_key, artifact_id,
	// project_key): the ones the shadow reads the events by.
	ownerColumns []string
	// keys are the columns of the table that name one of its rows.
	keys []string
	// times selects the times the shadow compares the cut with beside the events' created_at,
	// one timestamptz column: present rows' times, schema_migrations.applied_at, constants.
	times string
	// seed writes the rows eventOf's events need, before TestAHistoryRowCommitsWithItsWrite and
	// TestAPickedEntityReadsItsHistoryAtACut write their own.
	seed historyStep
	// eventOf is an event of eventType that owners selects.
	eventOf  func(eventType string) historyWrite
	commits  []historyCommitRow
	reads    []historyReadRow
	workload []historyWorkloadRow
	rules    []historyRuleRow
	// shapes are the typed columns that the trigger and the fill take from each type's payload,
	// which TestTheHistoryTakesEveryPayloadShapeProductionHolds holds to each captured shape.
	shapes map[string][]historyShapeColumn
}

// historyStep is a write of a workload: rows and events, each as its writer writes them.
type historyStep func(w world)

// historyWrite is one event a test appends.
type historyWrite struct {
	owner   owner
	kind    string
	payload any
}

// historyCommitRow is one of the entity's own rows of TestAHistoryRowCommitsWithItsWrite: an
// event the shadow reads that writes no row of the entity's table, or one of a type of its when
// list that its owners leave out. columns are the history row's values, as text, where recorded;
// filled holds the fill to the same columns, run again over the row's events; read, where set,
// holds what the row's events leave to read at their cut.
type historyCommitRow struct {
	name     string
	write    historyWrite
	recorded bool
	columns  map[string]any
	filled   bool
	read     *historyCommitRead
}

// historyCommitRead is a read of the state a commit row's events change: prior, committed in a
// transaction of its own just before them, sets that state, and read, bound to a cut through the
// history reader, answers before at prior's time and after at the time of the row's last event.
type historyCommitRead struct {
	prior         historyWrite
	read          string
	args          []any
	before, after any
}

// historyReadRow is one row of TestAPickedEntityReadsItsHistoryAtACut.
type historyReadRow struct {
	name    string
	prepare func(w world) historyRead
}

// historyRead is a state whose history row change edits away from its event's payload: read at
// cut, read answers payload before the change and history after it.
type historyRead struct {
	event            int64
	change           string
	cut              string
	read             string
	args             []any
	payload, history any
}

// historyWorkloadRow is one workload row of TestAVersionBeforeTheHistoryAnswersAtItsCut. Its
// steps run written before the trigger, after it, straddling it (the first straddle steps before
// it, 0 for half of them) and after the fill. pins are answers the payload derivation gives, which name
// the case the row holds; then is a write after the comparison, followed by another comparison
// and thenPins; check holds what the answers alone do not.
type historyWorkloadRow struct {
	name     string
	steps    []historyStep
	straddle int
	pins     []historyPin
	then     historyStep
	thenPins []historyPin
	check    func(w world)
}

// historyPin is the one text value read answers at cut, nil for SQL null.
type historyPin struct {
	cut  string
	read string
	args []any
	want any
}

// historyRuleRow is one non-event rule of the shadow: the payload and the cut held fixed by seed,
// the rule's source set by each variant, after the fill (or before the trigger, for a source the
// history copies), and read answering each variant's want at cut.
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

// historyShapeColumn is a typed column the history takes from a payload member.
type historyShapeColumn struct {
	column string
	member []string
}

var historyEntities = map[string]*historyEntity{}

// registerHistory adds an entity's history to the tests: each entity's file calls it from init.
func registerHistory(entity historyEntity) {
	if !slices.Contains(pickedEntities[:], entity.table) {
		panic(fmt.Sprintf("registerHistory: %s is no picked entity", entity.table))
	}
	if _, taken := historyEntities[entity.table]; taken {
		panic(fmt.Sprintf("registerHistory: %s is registered twice", entity.table))
	}
	historyEntities[entity.table] = &entity
}

// registeredHistory are the registered entities, in pickedEntities' order.
func registeredHistory() []*historyEntity {
	var entities []*historyEntity
	for _, table := range pickedEntities {
		if entity, ok := historyEntities[table]; ok {
			entities = append(entities, entity)
		}
	}
	return entities
}

func (e *historyEntity) history() string { return e.table + "_history" }

// trigger names the trigger on events and the function it executes.
func (e *historyEntity) trigger() string { return e.table + "_history_capture" }

func (e *historyEntity) version(block int) int {
	return block + slices.Index(pickedEntities[:], e.table) + 1
}

func (e *historyEntity) keyOf(row map[string]any) string {
	parts := make([]string, len(e.keys))
	for index, key := range e.keys {
		parts[index] = key + "=" + shown(row[key])
	}
	return strings.Join(parts, " ")
}

// on is w for the subtest t, so a failure of its helpers ends t and not the test that made w.
func (w world) on(t *testing.T) world { return world{t: t, database: w.database} }

// historyVersions are the versions TestAVersionBeforeTheHistoryAnswersAtItsCut migrates through:
// the newest embedded migration before the history tables, the newest before the fills, and the
// newest through the last fill. A migration above the fills block is no part of what the test
// compares, and the set holds later ones, so applyFill stops at throughFills.
type historyVersions struct{ before, throughTriggers, throughFills int }

var embeddedHistoryVersions = sync.OnceValues(func() (historyVersions, error) {
	entries, err := fs.ReadDir(store.Migrations(), "migrations")
	if err != nil {
		return historyVersions{}, fmt.Errorf("list the embedded migrations: %w", err)
	}
	var versions historyVersions
	for _, entry := range entries {
		name, isUp := strings.CutSuffix(entry.Name(), ".up.sql")
		if !isUp {
			continue
		}
		digits, _, _ := strings.Cut(name, "_")
		version, err := strconv.Atoi(digits)
		if err != nil {
			return historyVersions{}, fmt.Errorf("the migration %s names no version: %w", entry.Name(), err)
		}
		if version <= historyTablesBlock {
			versions.before = max(versions.before, version)
		}
		if version <= historyFillsBlock {
			versions.throughTriggers = max(versions.throughTriggers, version)
		}
		if version <= historyFillsBlock+len(pickedEntities) {
			versions.throughFills = max(versions.throughFills, version)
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

const beforeHistoryKey = "the embedded migrations through the newest before the history tables (asof's history tests)"

// migrateBeforeHistory leaves the database databaseURL names as the release before the history
// left a deployment: migrated through the newest migration before the history tables.
func migrateBeforeHistory(databaseURL string) error {
	versions, err := embeddedHistoryVersions()
	if err != nil {
		return err
	}
	ctx := context.Background()
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("open the database: %w", err)
	}
	defer database.Pool.Close()
	return database.MigrateThrough(ctx, versions.before)
}

// requireHistoryMigrations fails t unless the embedded set holds the entity's three migrations.
func requireHistoryMigrations(t *testing.T, entity *historyEntity) {
	t.Helper()
	for _, migration := range []struct {
		block int
		what  string
	}{{historyTablesBlock, "history table"}, {historyTriggersBlock, "trigger"}, {historyFillsBlock, "fill"}} {
		if _, err := store.MigrationText(entity.version(migration.block)); err != nil {
			t.Fatalf("%s has no migration %d, its %s: %v", entity.table, entity.version(migration.block), migration.what, err)
		}
	}
}

// historyRun is one database of TestAVersionBeforeTheHistoryAnswersAtItsCut, which starts as the
// release before the history left a deployment.
type historyRun struct {
	t        *testing.T
	w        world
	entity   *historyEntity
	versions historyVersions
	// watermark is the newest event's id when the triggers were applied.
	watermark int64
}

func openHistoryRun(t *testing.T, entity *historyEntity) *historyRun {
	t.Helper()
	versions := requireHistoryVersions(t)
	database := storetest.OpenFrom(t, beforeHistoryKey, migrateBeforeHistory)
	return &historyRun{t: t, w: world{t: t, database: database}, entity: entity, versions: versions}
}

// applyTriggers applies the history tables and the triggers, as the next release's boot does.
func (r *historyRun) applyTriggers() {
	r.t.Helper()
	ctx := context.Background()
	if err := r.w.database.Pool.QueryRow(ctx, `select coalesce(max(id), 0) from public.events`).Scan(&r.watermark); err != nil {
		r.t.Fatalf("read the newest event: %v", err)
	}
	if err := r.w.database.MigrateThrough(ctx, r.versions.throughTriggers); err != nil {
		r.t.Fatalf("migrate through the triggers (%d): %v", r.versions.throughTriggers, err)
	}
}

// applyFill holds the trigger to each event written since applyTriggers, then applies the fills,
// and no migration above them.
func (r *historyRun) applyFill() {
	r.t.Helper()
	if wrong := r.recordedWrong(r.watermark, triggerTypes(r.t, r.w.database.Pool, r.entity)); len(wrong) > 0 {
		r.t.Errorf("%s: the trigger in force did not write exactly one history row of each of the events %v, written after it and before the fill",
			r.entity.table, wrong)
	}
	if err := r.w.database.MigrateThrough(context.Background(), r.versions.throughFills); err != nil {
		r.t.Fatalf("migrate through the fills (%d): %v", r.versions.throughFills, err)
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

// recordedWrong are the events after the id after, of the types types, that the entity's owners
// select and that the history does not hold exactly one row of, each with its id, its type and
// the rows it has.
func (r *historyRun) recordedWrong(after int64, types []string) []string {
	r.t.Helper()
	return r.texts(`select e.id::text || ' ' || e.type || ' (' || count(h.event_id) || ' rows)' from public.events e
		left join public.`+r.entity.history()+` h on h.event_id = e.id
		where e.id > $2 and e.type = any($1) and (`+r.entity.owners("e")+`) is true
		group by e.id, e.type having count(h.event_id) <> 1
		order by e.id`, types, after)
}

// requireTheRecordSet holds the history to exactly one row for each event that the trigger in
// force names and the owners select, and no other. A type the trigger does not name yet has no
// row until a migration replaces the trigger and fills it.
func (r *historyRun) requireTheRecordSet() {
	r.t.Helper()
	types := triggerTypes(r.t, r.w.database.Pool, r.entity)
	if wrong := r.recordedWrong(0, types); len(wrong) > 0 {
		r.t.Errorf("%s: the history does not hold exactly one row of each of the events %v, which its trigger names and its owners select",
			r.entity.table, wrong)
	}
	extra := r.texts(`select h.event_id::text || ' ' || h.kind from public.`+r.entity.history()+` h
		where not exists (select from public.events e
			where e.id = h.event_id and e.type = any($1) and (`+r.entity.owners("e")+`) is true)
		order by h.event_id`, types)
	if len(extra) > 0 {
		r.t.Errorf("%s: the history holds rows of the events %v, which its trigger and owners do not select", r.entity.table, extra)
	}
}

// triggerTypes are the types the WHEN clause of the entity's trigger on events names in the
// database q reads, in order, as pg_get_triggerdef gives it; none where no such trigger exists.
func triggerTypes(t *testing.T, q eventAppender, entity *historyEntity) []string {
	t.Helper()
	var definition *string
	if err := q.QueryRow(context.Background(), `select (select pg_get_triggerdef(tg.oid) from pg_trigger tg
		where tg.tgrelid = 'public.events'::regclass and tg.tgname = $1)`, entity.trigger()).Scan(&definition); err != nil {
		t.Fatalf("read the trigger %s: %v", entity.trigger(), err)
	}
	if definition == nil {
		return nil
	}
	return literalsOf(*definition)
}

// cuts are the cuts the comparison reads at: each time T of the events and of the entity's own
// times, and each of extra, at T - 1µs, T and T + 1µs.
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

// historyDifferencesShown bounds the differences one comparison names.
const historyDifferencesShown = 20

// compare holds the history reader to the payload derivation at every cut of the workload, row by row
// and column by column. stage names the moment in the test's failures.
func (r *historyRun) compare(stage string, extra ...string) {
	r.t.Helper()
	var differences []string
	for _, cut := range r.cuts(extra...) {
		payload, read := r.rowsAt(cut, 0), r.rowsAt(cut, store.AllHistoriesDone)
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

// rowsAt are the rows of the entity's table at cut by key, each a map of column to value as
// to_jsonb gives it, from the entity's shadow under histories: its payload derivation where
// histories lacks its fill, else its history reader. A key keeps every row that holds it, in the
// order of their JSON text, so a reader that answers a row more or less often than the payload
// derivation differs from it even where the derivation itself repeats a row.
func (r *historyRun) rowsAt(cut asof.Cut, histories store.HistoryDone) map[string][]map[string]any {
	r.t.Helper()
	member := asof.ShadowsWith(cut, histories, r.entity.table)
	texts := r.texts("with " + member + "\nselect to_jsonb(s)::text from " + r.entity.table + " s")
	slices.Sort(texts)
	rows := map[string][]map[string]any{}
	for _, text := range texts {
		var row map[string]any
		if err := json.Unmarshal([]byte(text), &row); err != nil {
			r.t.Fatalf("decode a row of %s: %v", r.entity.table, err)
		}
		key := r.entity.keyOf(row)
		rows[key] = append(rows[key], row)
	}
	return rows
}

// requirePins holds the payload derivation and the history reader to each pin's answer: the
// payload derivation of the entity's table alone, and the read bound to the cut (Bind) through
// the history reader of every table it names.
func (r *historyRun) requirePins(stage string, pins ...historyPin) {
	r.t.Helper()
	for _, pin := range pins {
		cut := mustCut(r.t, pin.cut)
		payload := r.answer("with "+asof.ShadowsWith(cut, 0, r.entity.table)+"\n"+pin.read, pin.args...)
		if payload != pin.want {
			r.t.Errorf("(%s) %s: the payload derivation answers %s at %s to %q, want %s: the row no longer holds the case it names",
				stage, r.entity.table, shown(payload), pin.cut, pin.read, shown(pin.want))
		}
		bound, err := asof.Bind(pin.read, cut)
		if err != nil {
			r.t.Fatalf("bind %q: %v", pin.read, err)
		}
		if read := r.answer(bound, pin.args...); read != pin.want {
			r.t.Errorf("(%s) %s: the history reader answers %s at %s to %q, want the payload derivation's %s",
				stage, r.entity.table, shown(read), pin.cut, pin.read, shown(pin.want))
		}
	}
}

// answer is the one text value statement answers, nil for SQL null.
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

// historyVariant places a workload's steps around the migrations.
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

// run writes the variant's steps around the migrations and holds the record set.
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

// historyRow is the history row of the event id as to_jsonb gives it, nil where there is none.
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

// eventRow is the event id as to_jsonb gives it.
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

// copiedWrong names each column of the entity's history row that does not hold its event's
// value, a column the row lacks among them.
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

// asText is a value decoded from JSON as the text SQL would give it, nil for null.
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

// normalizedSQL is sql with every run of white space one space, which is how the selection rule
// is compared across the migrations and the registry.
func normalizedSQL(sql string) string { return strings.Join(strings.Fields(sql), " ") }

// sqlLiteral is a SQL string literal, its quotes doubled.
var sqlLiteral = regexp.MustCompile(`'((?:[^']|'')*)'`)

// literalsOf are the string literals of sql, in order.
func literalsOf(sql string) []string {
	var literals []string
	for _, match := range sqlLiteral.FindAllStringSubmatch(sql, -1) {
		literals = append(literals, strings.ReplaceAll(match[1], "''", "'"))
	}
	return literals
}

// typeListProblems names each way got, a list of event types, is not want.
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

// slicesWithout are the values of values that without lacks.
func slicesWithout(values, without []string) []string {
	var left []string
	for _, value := range values {
		if !slices.Contains(without, value) {
			left = append(left, value)
		}
	}
	return left
}
