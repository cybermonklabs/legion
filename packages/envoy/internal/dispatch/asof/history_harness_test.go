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

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// An entity's history table is migration historyTablesBlock+ii and its trigger
// historyTriggersBlock+ii, ii its place in store.HistoryEntities counted from 01. All the tables
// come first, then all the triggers, so TestAVersionBeforeTheHistoryAnswersAtItsCut applies each
// block whole. Each fill's progress row, <entity>_history_fill, is a migration of its own after
// them, in the same order.
const (
	historyTablesBlock   = 20261214100000
	historyTriggersBlock = 20261214100100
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

// historyCommitAppends is how many times TestAHistoryRowCommitsWithItsWrite appends a commit
// row's event, a second apart, in one transaction on one connection. PL/pgSQL plans each statement
// of the trigger's function for its first five executions on a connection with the event's values
// as constants, which the planner folds (custom plans); from the sixth it runs the generic plan it
// caches, in which they are parameters, unless that plan costs more than the custom plans did with
// their planning. A guard that a folded value decides can keep a cast from running in a custom
// plan and not in the generic one, so the sixth append, past the five custom plans whatever the
// connection ran before, holds the row under the generic plan too.
const historyCommitAppends = 6

// historyCommitTimes are the times of a commit row's appends: at, then a second apart.
func historyCommitTimes(at time.Time) []time.Time {
	times := make([]time.Time, historyCommitAppends)
	for index := range times {
		times[index] = at.Add(time.Duration(index) * time.Second)
	}
	return times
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
	if store.HistoryIndex(entity.table) < 0 {
		panic(fmt.Sprintf("registerHistory: %s has no typed history in store.HistoryEntities", entity.table))
	}
	if _, taken := historyEntities[entity.table]; taken {
		panic(fmt.Sprintf("registerHistory: %s is registered twice", entity.table))
	}
	historyEntities[entity.table] = &entity
}

// registeredHistory are the registered entities, in the order of store.HistoryEntities.
func registeredHistory() []*historyEntity {
	var entities []*historyEntity
	for _, table := range store.HistoryEntities {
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
	return block + store.HistoryIndex(e.table) + 1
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
// the newest embedded migration through the last trigger, and the newest through the last
// progress row of the history fills, above which no migration is part of what it compares.
// progress is the version of each entity's progress row.
type historyVersions struct {
	throughTriggers, throughProgress int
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
			versions.throughProgress = max(versions.throughProgress, version)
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

// historyStart is the migrations a run of TestAVersionBeforeTheHistoryAnswersAtItsCut starts
// from, on an empty log: the release before the history, which is every embedded migration but the
// history tables, their triggers and the fills' progress rows, as a deployment stands when the
// next release boots; that release with the tables and the triggers applied over it, as that boot
// applies them; or every migration. Each is a template made once: the first migrated from empty,
// the second a copy of the first (storetest.Built), so no run pays for the whole history twice, and
// the last Open's (storetest.Open). So a run whose steps begin after the triggers, or after the
// fill, applies none of the migrations it writes nothing before, and a run that writes before the
// triggers applies each history migration after its writes, as the next release's boot does.
type historyStart int

const (
	theReleaseBeforeTheHistory historyStart = iota
	throughTheTriggers
	throughTheProgressRows
)

var (
	releaseBeforeTheHistory = storetest.Built{
		Key:   "every embedded migration but the history tables, their triggers and the fills' progress rows (asof's history tests)",
		From:  storetest.Template1,
		Build: migrateTheReleaseBeforeTheHistory,
	}
	releaseBeforeThroughTheTriggers = storetest.Built{
		Key:   "every embedded migration but the history fills' progress rows (asof's history tests)",
		From:  &releaseBeforeTheHistory,
		Build: migrateThroughTheTriggers,
	}
)

// open is a database cloned from the template of s, dropped after t ends.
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

// isHistoryMigration answers whether the migration version is a history table, a trigger or a
// fill's progress row.
func isHistoryMigration(versions historyVersions, version int) bool {
	if version > historyTablesBlock && version <= historyTablesBlock+len(store.HistoryEntities) ||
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

// migrateTheReleaseBeforeTheHistory brings the empty database databaseURL names to the release
// before the history: the runner applies the embedded set less the history migrations
// (store.MigrateSet), which a later MigrateThrough applies.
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

// migrateThroughTheTriggers applies the history tables and their triggers to a copy of the release
// before the history, as the next release's boot does.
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
	return database.MigrateThrough(ctx, versions.throughTriggers)
}

// requireHistoryMigrations fails t unless the embedded set holds the entity's history table, its
// trigger and its fill's progress row.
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

// historyRun is one database of TestAVersionBeforeTheHistoryAnswersAtItsCut, which starts from a
// template of its historyStart.
type historyRun struct {
	t        *testing.T
	w        world
	entity   *historyEntity
	versions historyVersions
	// gate is the history gate the run's reads take, which the entity's fill marks done.
	gate *store.HistoryGate
	// watermark is the newest event's id when the triggers were applied.
	watermark int64
}

func openHistoryRun(t *testing.T, entity *historyEntity, start historyStart) *historyRun {
	t.Helper()
	versions := requireHistoryVersions(t)
	return &historyRun{t: t, w: world{t: t, database: start.open(t)}, entity: entity, versions: versions, gate: store.NewHistoryGate()}
}

// applyTriggers applies the history tables and the triggers, as the next release's boot does,
// where the run's template has not.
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

// applyFill holds the trigger to each event written since applyTriggers, then applies the
// migrations through the history fills' progress rows (applyProgressRows) and runs the entity's
// fill (store.FillHistory) until it records itself done in the gate the run's reads take.
func (r *historyRun) applyFill() {
	r.t.Helper()
	if wrong := r.recordedWrong(r.watermark, triggerTypes(r.t, r.w.database.Pool, r.entity)); len(wrong) > 0 {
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

// applyProgressRows applies the migrations through the history fills' progress rows, as the next
// release's boot does, where the run's template has not, then sets the entity's row's
// migration_xid to 0, so its fill waits for no transaction: every writer of the run's events has
// committed, and a transaction another test holds open on the shared server would otherwise hold
// the fill back until it ends.
func (r *historyRun) applyProgressRows() {
	r.t.Helper()
	ctx := context.Background()
	if err := r.w.database.MigrateThrough(ctx, r.versions.throughProgress); err != nil {
		r.t.Fatalf("migrate through the history fills' progress rows (%d): %v", r.versions.throughProgress, err)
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

// triggerTypes are the types of the type list that leads the WHEN clause of the entity's trigger
// on events in the database q reads, in order, as pg_get_triggerdef gives it (whenTypes), and not
// the literals of the owners after it; none where no such trigger exists.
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
	return whenTypes(*definition)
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

// compare holds the history reader, which the run's gate binds once the entity's fill is done, to
// the payload derivation at every cut of the workload, row by row and column by column. stage
// names the moment in the test's failures.
func (r *historyRun) compare(stage string, extra ...string) {
	r.t.Helper()
	var differences []string
	for _, cut := range r.cuts(extra...) {
		payload, read := r.rowsAt(cut, 0), r.rowsAt(cut, r.gate.Done())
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
// payload derivation of the entity's table alone, and the read bound to the cut by the run's gate
// (asof.BindWith), which binds the entity's history reader once its fill is done and the payload
// derivation of each other picked table the read names, whose fill the run does not run.
func (r *historyRun) requirePins(stage string, pins ...historyPin) {
	r.t.Helper()
	for _, pin := range pins {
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

// start is the template the variant's run starts from: the release before the history where it
// writes before the triggers, else the furthest template its first write comes after.
func (v historyVariant) start() historyStart {
	switch {
	case len(v.before) > 0:
		return theReleaseBeforeTheHistory
	case len(v.between) > 0:
		return throughTheTriggers
	}
	return throughTheProgressRows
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
