package asof_test

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// publicRelation is a relation a shadow names, which each names with its schema.
var publicRelation = regexp.MustCompile(`\bpublic\.([a-z_][a-z0-9_]*)\b`)

// The count of reads at a cut picked twelve entities, the fills of store.HistoryEntities in the
// order of their migrations, and each one's shadow has two definitions. Its history reader reads
// its own history table in place of the event payloads: public.<table>_history, no other entity's
// history and no post_body_history, whose rows the history copies, and no public.events at all.
// Its payload derivation, which a read binds until the entity's fill is done, reads public.events
// and no typed history. Every other shadow has one definition, which reads no typed history. Each
// picked entity registers its history (registerHistory), and no other entity does.
func TestTheShadowsThatReadHistoryAreThePickedSet(t *testing.T) {
	if !slices.Equal(pickedEntities[:], store.HistoryEntities[:]) {
		t.Errorf("the picked entities are %v, and the history fills of store.HistoryEntities %v", pickedEntities, store.HistoryEntities)
	}
	for table := range historyEntities {
		if !slices.Contains(pickedEntities[:], table) {
			t.Errorf("%s registers a history, and the count picked no such entity", table)
		}
	}
	typed := map[string]bool{}
	for _, table := range pickedEntities {
		typed[table+"_history"] = true
	}
	cut := asof.CutAt(time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC))
	for _, table := range asof.ShadowedTables() {
		reader, derivation := asof.Shadows(cut, table), asof.ShadowsWith(cut, 0, table)
		history, payload := relationsNamed(reader), relationsNamed(derivation)
		var problems []string
		if !slices.Contains(pickedEntities[:], table) {
			if derivation != reader {
				problems = append(problems, "has a payload derivation beside its definition")
			}
			for _, relation := range slices.Sorted(maps.Keys(history)) {
				if typed[relation] {
					problems = append(problems, "reads public."+relation)
				}
			}
			if len(problems) > 0 {
				t.Errorf("the %s shadow, of no picked entity, %s", table, strings.Join(problems, ", "))
			}
			continue
		}
		if historyEntities[table] == nil {
			problems = append(problems, "registers no history")
		}
		own := table + "_history"
		if !history[own] {
			problems = append(problems, "its history reader reads no public."+own)
		}
		for _, relation := range slices.Sorted(maps.Keys(history)) {
			if relation != own && strings.HasSuffix(relation, "_history") {
				problems = append(problems, "its history reader reads public."+relation)
			}
		}
		if history["events"] {
			problems = append(problems, "its history reader reads public.events")
		}
		if !payload["events"] {
			problems = append(problems, "its payload derivation reads no public.events")
		}
		for _, relation := range slices.Sorted(maps.Keys(payload)) {
			if typed[relation] {
				problems = append(problems, "its payload derivation reads public."+relation)
			}
		}
		if len(problems) > 0 {
			t.Errorf("the %s shadow: %s", table, strings.Join(problems, ", "))
		}
	}
}

// relationsNamed are the relations that members, a WITH list's body, names with their schema.
func relationsNamed(members string) map[string]bool {
	named := map[string]bool{}
	for _, match := range publicRelation.FindAllStringSubmatch(members, -1) {
		named[match[1]] = true
	}
	return named
}

// historyCommitAt is the time of each event TestAHistoryRowCommitsWithItsWrite appends, a second
// apart, after every entity's seed.
var historyCommitAt = time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)

// Each picked entity's trigger runs in the write's own transaction (the design's step 6). Its
// inventory: the history table holds the event's id, seq, created_at and type, unique by the id
// and with no foreign key; the trigger on events fires after each insert, for each row, at once
// and not at the commit, when the event's type is one the trigger names, and those types are
// exactly L, so a type added to the log later that the shadow reads fails here until a migration
// replaces the trigger; its function's first statement leaves out any event its owners P do not
// select, where P is SQL null as well as false. Then each event of each type the trigger names
// that P selects commits its history row, copying the event's id, seq, created_at, type and owner
// columns; a write that rolls back leaves none; an event of a type the trigger does not name
// writes none. And the entity's own rows: each event its shadow reads that writes no row of its
// table, and each event that its owners leave out.
func TestAHistoryRowCommitsWithItsWrite(t *testing.T) {
	t.Parallel()
	for _, entity := range registeredHistory() {
		t.Run(entity.table, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			entity.seed(w)
			t.Run("its history table keys each event once and refers to nothing", func(t *testing.T) {
				requireTheHistoryTable(t, w.on(t), entity)
			})
			t.Run("its trigger selects by its when list and its owners", func(t *testing.T) {
				requireTheSelectionRule(t, w.on(t), entity)
			})
			named := triggerTypes(t, w.database.Pool, entity)
			t.Run("each type of its when list commits its history row", func(t *testing.T) {
				for index, eventType := range named {
					id := commitHistoryWrite(t, w.on(t), entity.eventOf(eventType), historyCommitAt.Add(time.Duration(index)*time.Second))
					requireRecorded(t, w.on(t), entity, id, eventType)
				}
			})
			t.Run("a write that rolls back leaves no history row", func(t *testing.T) {
				ctx := context.Background()
				tx, err := w.database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin: %v", err)
				}
				// A failed check ends the subtest with its transaction open, and the store's
				// pool closes only once every connection is given back.
				defer func() { _ = tx.Rollback(ctx) }()
				write := entity.eventOf(entity.types[0])
				id := w.on(t).eventThrough(tx, write.owner, write.kind, alice, write.payload, historyCommitAt.Add(-time.Hour))
				if row := historyRow(t, tx, entity, id); row == nil {
					t.Errorf("%s: the trigger wrote no history row of event %d (%s) in its own transaction", entity.table, id, write.kind)
				}
				if err := tx.Rollback(ctx); err != nil {
					t.Fatalf("roll back: %v", err)
				}
				if row := historyRow(t, w.database.Pool, entity, id); row != nil {
					t.Errorf("%s: event %d rolled back and left its history row %v", entity.table, id, row)
				}
			})
			t.Run("a type outside its when list writes no history row", func(t *testing.T) {
				outside := "history.unread"
				for _, eventType := range contracts.DispatchEventTypes {
					if !slices.Contains(named, eventType) {
						outside = eventType
						break
					}
				}
				write := entity.eventOf(entity.types[0])
				write.kind = outside
				id := commitHistoryWrite(t, w.on(t), write, historyCommitAt.Add(-2*time.Hour))
				if row := historyRow(t, w.database.Pool, entity, id); row != nil {
					t.Errorf("%s: event %d of the type %s, outside its when list, wrote the history row %v", entity.table, id, outside, row)
				}
			})
			for index, row := range entity.commits {
				t.Run(row.name, func(t *testing.T) {
					at := historyCommitAt.Add(-3*time.Hour + time.Duration(index)*time.Minute)
					priorAt := at.Add(-30 * time.Second)
					if row.read != nil {
						commitHistoryWrite(t, w.on(t), row.read.prior, priorAt)
					}
					// Twice on one connection, so the second insert runs the trigger's cached plan.
					ids := commitHistoryWrites(t, w.on(t), row.write, at, at.Add(time.Second))
					for _, id := range ids {
						got := historyRow(t, w.database.Pool, entity, id)
						switch {
						case !row.recorded && got != nil:
							t.Errorf("%s: event %d (%s) wrote the history row %v, want none", entity.table, id, row.write.kind, got)
						case row.recorded && got == nil:
							t.Errorf("%s: event %d (%s) wrote no history row", entity.table, id, row.write.kind)
						case row.recorded:
							requireRecorded(t, w.on(t), entity, id, row.write.kind)
							requireColumns(t, entity, id, row, "the history row", got)
						}
					}
					if row.filled {
						requireFilledColumns(t, w.on(t), entity, ids, row)
					}
					if row.read != nil {
						requireCommitRead(t, w.on(t), entity, row, priorAt, row.read.before)
						requireCommitRead(t, w.on(t), entity, row, at.Add(time.Second), row.read.after)
					}
				})
			}
		})
	}
}

// requireColumns holds what, the history row of event id that got holds, to row's columns.
func requireColumns(t *testing.T, entity *historyEntity, id int64, row historyCommitRow, what string, got map[string]any) {
	t.Helper()
	for _, column := range slices.Sorted(maps.Keys(row.columns)) {
		if value := asText(got[column]); value != row.columns[column] {
			t.Errorf("%s: %s of event %d (%s) holds %s %s, want %s",
				entity.table, what, id, row.write.kind, column, shown(value), shown(row.columns[column]))
		}
	}
}

// requireCommitRead holds row's read, bound to the cut at at through the history reader, to the
// answer want, nil for SQL null.
func requireCommitRead(t *testing.T, w world, entity *historyEntity, row historyCommitRow, at time.Time, want any) {
	t.Helper()
	cut := asof.CutAt(at)
	var value *string
	if err := w.database.Pool.QueryRow(asof.WithCut(context.Background(), cut), row.read.read, row.read.args...).Scan(&value); err != nil {
		t.Fatalf("%s: read %q at %s: %v", entity.table, row.read.read, cut, err)
	}
	var got any
	if value != nil {
		got = *value
	}
	if got != want {
		t.Errorf("%s: %q at %s, after %s, answers %s, want %s", entity.table, row.read.read, cut, row.name, shown(got), shown(want))
	}
}

// requireFilledColumns holds the entity's fill to row's columns: in a transaction it rolls back, it
// deletes the history rows of ids, runs the fill's write over those events again
// (store.HistoryFillWriteForTest) and reads each row it writes.
func requireFilledColumns(t *testing.T, w world, entity *historyEntity, ids []int64, row historyCommitRow) {
	t.Helper()
	ctx := context.Background()
	tx, err := w.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `delete from public.`+entity.history()+` where event_id = any($1)`, ids); err != nil {
		t.Fatalf("%s: delete the history rows of the events %v: %v", entity.table, ids, err)
	}
	if _, err := tx.Exec(ctx, store.HistoryFillWriteForTest(entity.table), slices.Min(ids), slices.Max(ids)); err != nil {
		t.Fatalf("%s: run the fill again: %v", entity.table, err)
	}
	for _, id := range ids {
		got := historyRow(t, tx, entity, id)
		if got == nil {
			t.Errorf("%s: the fill wrote no history row of event %d (%s)", entity.table, id, row.write.kind)
			continue
		}
		requireColumns(t, entity, id, row, "the fill's history row", got)
	}
}

// commitHistoryWrite appends write at at in a transaction of its own, commits it and answers the
// event's id.
func commitHistoryWrite(t *testing.T, w world, write historyWrite, at time.Time) int64 {
	t.Helper()
	return commitHistoryWrites(t, w, write, at)[0]
}

// commitHistoryWrites appends write once at each of at in one transaction, on one connection,
// commits it and answers the events' ids.
func commitHistoryWrites(t *testing.T, w world, write historyWrite, at ...time.Time) []int64 {
	t.Helper()
	ctx := context.Background()
	tx, err := w.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	ids := make([]int64, len(at))
	for index, written := range at {
		ids[index] = w.eventThrough(tx, write.owner, write.kind, alice, write.payload, written)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit %s: %v", write.kind, err)
	}
	return ids
}

// requireRecorded holds the history to one row of the event id, of the type eventType, which
// copies its event's columns.
func requireRecorded(t *testing.T, w world, entity *historyEntity, id int64, eventType string) {
	t.Helper()
	row := historyRow(t, w.database.Pool, entity, id)
	if row == nil {
		t.Errorf("%s: the commit of event %d (%s) left no history row", entity.table, id, eventType)
		return
	}
	if wrong := copiedWrong(entity, row, eventRow(t, w.database.Pool, id)); len(wrong) > 0 {
		t.Errorf("%s: the history row of event %d (%s) holds %s", entity.table, id, eventType, strings.Join(wrong, ", "))
	}
}

// requireTheHistoryTable holds the entity's history table to the columns every history copies
// from its event, to a unique key on event_id alone named <table>_history_event_id_key, and to no
// foreign key, which would lock the table it names at each write.
func requireTheHistoryTable(t *testing.T, w world, entity *historyEntity) {
	t.Helper()
	ctx := context.Background()
	rows, err := w.database.Pool.Query(ctx, `select column_name, data_type, is_nullable from information_schema.columns
		where table_schema = 'public' and table_name = $1`, entity.history())
	columns := map[string]string{}
	for _, read := range scanAll(t, rows, err) {
		columns[read["column_name"].(string)] = read["data_type"].(string) + " " + read["is_nullable"].(string)
	}
	for column, want := range map[string]string{
		"event_id": "bigint NO", "event_seq": "integer NO", "created_at": "timestamp with time zone NO", "kind": "text NO",
	} {
		if columns[column] != want {
			t.Errorf("%s: %s.%s is %q (type, nullable), want %q", entity.table, entity.history(), column, columns[column], want)
		}
	}
	var unique, foreign int
	if err := w.database.Pool.QueryRow(ctx, `
		select count(*) filter (where c.contype = 'u' and c.conname = $2 and c.conkey = array[(
			select a.attnum from pg_attribute a where a.attrelid = c.conrelid and a.attname = 'event_id')]),
			count(*) filter (where c.contype = 'f')
		from pg_constraint c where c.conrelid = ('public.' || $1)::regclass`, entity.history(), entity.history()+"_event_id_key").Scan(&unique, &foreign); err != nil {
		t.Fatalf("read the constraints of %s: %v", entity.history(), err)
	}
	if unique != 1 || foreign != 0 {
		t.Errorf("%s: %s holds %d unique constraints %s_event_id_key on event_id alone and %d foreign keys, want 1 and 0",
			entity.table, entity.history(), unique, entity.history(), foreign)
	}
}

// requireTheSelectionRule holds the trigger on events to the entity's L and its function's
// first statement to the guard of its P.
func requireTheSelectionRule(t *testing.T, w world, entity *historyEntity) {
	t.Helper()
	ctx := context.Background()
	var definition, function string
	var deferrable, constraint bool
	err := w.database.Pool.QueryRow(ctx, `
		select pg_get_triggerdef(tg.oid), tg.tgdeferrable, tg.tgconstraint <> 0, pg_get_functiondef(p.oid)
		from pg_trigger tg join pg_proc p on p.oid = tg.tgfoid
		where tg.tgrelid = 'public.events'::regclass and tg.tgname = $1
		  and p.proname = $1 and p.pronamespace = 'public'::regnamespace`, entity.trigger()).Scan(&definition, &deferrable, &constraint, &function)
	if errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("%s: public.events has no trigger %s that executes public.%s()", entity.table, entity.trigger(), entity.trigger())
	}
	if err != nil {
		t.Fatalf("read the trigger %s: %v", entity.trigger(), err)
	}
	head := "CREATE TRIGGER " + entity.trigger() + " AFTER INSERT ON public.events FOR EACH ROW WHEN ("
	before, after, found := strings.Cut(definition, ") EXECUTE FUNCTION ")
	if !strings.HasPrefix(definition, head) || !found || after != entity.trigger()+"()" || deferrable || constraint {
		t.Errorf("%s: the trigger is %q, deferrable %t, a constraint trigger %t; want %s…) EXECUTE FUNCTION %s(), not deferred",
			entity.table, definition, deferrable, constraint, head, entity.trigger())
	}
	for _, problem := range typeListProblems(literalsOf(strings.TrimPrefix(before, head)), entity.types) {
		t.Errorf("%s: the trigger's when list %s", entity.table, problem)
	}
	guard := "begin if (" + normalizedSQL(entity.owners("new")) + ") is not true then return null; end if;"
	_, body, _ := strings.Cut(normalizedSQL(function), " AS $function$ ")
	if !strings.HasPrefix(body, guard) {
		t.Errorf("%s: the function %s() begins %q, want its first statement the guard of its owners, %q",
			entity.table, entity.trigger(), body[:min(len(body), len(guard))], guard)
	}
}

// A picked entity's shadow reads its history and not its events once its fill is done: on a store
// under the cut decorator with a gate of its own, the entity's fill, run as the server runs it
// (store.FillHistory), records itself done in that gate (a database migrated on an empty log owes
// none), and then a state whose history row is changed to disagree with its event's payload
// answers, at its cut, the history row's value. Each read answers the payload's value first, so the
// row holds a state the payload decides too.
func TestAPickedEntityReadsItsHistoryAtACut(t *testing.T) {
	t.Parallel()
	for _, entity := range registeredHistory() {
		t.Run(entity.table, func(t *testing.T) {
			t.Parallel()
			for _, row := range entity.reads {
				t.Run(row.name, func(t *testing.T) {
					t.Parallel()
					gate := store.NewHistoryGate()
					w := world{t: t, database: storetest.OpenWith(t, asof.WithCutDecorator(gate))}
					entity.seed(w)
					read := row.prepare(w)
					if err := w.database.FillHistory(context.Background(), entity.table, gate, store.HistoryFillOptions{}); err != nil {
						t.Fatalf("run the %s history fill: %v", entity.table, err)
					}
					if !gate.Done().Of(entity.table) {
						t.Fatalf("the %s history fill returned, and the gate the reads take does not hold it", entity.table)
					}
					at := func() any {
						t.Helper()
						var value *string
						if err := w.database.Pool.QueryRow(atCut(t, read.cut), read.read, read.args...).Scan(&value); err != nil {
							t.Fatalf("read %q at %s: %v", read.read, read.cut, err)
						}
						if value == nil {
							return nil
						}
						return *value
					}
					if got := at(); got != read.payload {
						t.Fatalf("%s: %q at %s answers %s before the history row changes, want the payload's %s",
							entity.table, read.read, read.cut, shown(got), shown(read.payload))
					}
					w.exec(read.change, read.event)
					if got := at(); got != read.history {
						t.Errorf("%s: %q at %s answers %s once the history row of event %d holds %s: the shadow reads the payload, not its history",
							entity.table, read.read, read.cut, shown(got), read.event, shown(read.history))
					}
				})
			}
		})
	}
}

// A read at a cut answers what the payload shadow answered before the history (R4): each picked
// entity's payload derivation, the payload shadow of the release before, which a read binds until
// the entity's fill is done, and its history reader answer the same rows, column by column, at
// every cut of each workload row. Each run starts on a database migrated as the release before
// the history left a deployment (every embedded migration but the history tables, their triggers
// and the fills' progress rows), writes the row's steps before the history tables and the
// triggers, between them and the progress rows, around the triggers, or after the fill, and holds
// the history to one row for each event its selection rule selects, the rows of the events written
// after the trigger and before the fill to the trigger alone. It reads once the entity's fill, run
// as the server runs it (store.FillHistory), records itself done in the gate the reads take. A run
// that writes nothing before the triggers, or nothing before the fill, starts from a template
// already migrated through them (historyStart). The cuts are each time T the workload holds, at
// T - 1µs, T and T + 1µs: each event's created_at and each time the entity's times name. Then each
// non-event rule of the shadow holds its payload and its cut fixed, sets the rule's source in each
// variant, and compares the payload derivation with the history reader in each. Each variant runs
// on a database of its own, beside the others.
func TestAVersionBeforeTheHistoryAnswersAtItsCut(t *testing.T) {
	t.Parallel()
	for _, entity := range registeredHistory() {
		t.Run(entity.table, func(t *testing.T) {
			t.Parallel()
			requireHistoryMigrations(t, entity)
			for _, row := range entity.workload {
				t.Run(row.name, func(t *testing.T) {
					t.Parallel()
					for _, variant := range workloadVariants(row) {
						t.Run(variant.name, func(t *testing.T) {
							t.Parallel()
							r := openHistoryRun(t, entity, variant.start())
							r.run(variant)
							cuts := make([]string, 0, len(row.pins)+len(row.thenPins))
							for _, pin := range row.pins {
								cuts = append(cuts, pin.cut)
							}
							for _, pin := range row.thenPins {
								cuts = append(cuts, pin.cut)
							}
							r.compare(row.name+", "+variant.name, cuts...)
							r.requirePins(row.name+", "+variant.name, row.pins...)
							if row.then != nil {
								row.then(r.w)
								r.compare(row.name+", "+variant.name+", then", cuts...)
								r.requirePins(row.name+", "+variant.name+", then", row.thenPins...)
							}
							if row.check != nil {
								row.check(r.w)
							}
						})
					}
				})
			}
			for _, rule := range entity.rules {
				t.Run(rule.name, func(t *testing.T) {
					t.Parallel()
					for _, variant := range rule.variants {
						t.Run(variant.name, func(t *testing.T) {
							t.Parallel()
							r := openHistoryRun(t, entity, theReleaseBeforeTheHistory)
							rule.seed(r.w)
							if variant.beforeTheTrigger {
								variant.vary(r.w)
							}
							r.applyTriggers()
							r.applyFill()
							if !variant.beforeTheTrigger {
								variant.vary(r.w)
							}
							r.requireTheRecordSet()
							stage := rule.name + ", " + variant.name
							r.compare(stage, rule.cut)
							r.requirePins(stage, historyPin{cut: rule.cut, read: rule.read, args: rule.args, want: variant.want})
						})
					}
				})
			}
		})
	}
}

// Production's log holds each payload in the shape of the build that wrote it. For each captured
// event of a type of a picked entity's when list (testdata/payloads, which
// TestEachShadowReadsEveryPayloadShapeProductionHolds reads), the trigger writes a history row
// where the entity's owners select the event and none where they do not; the fill, run over the
// same event, writes the row the trigger wrote; the row copies the event's id, seq, created_at,
// type and owners; and each typed column the entity takes from a payload member holds that member.
func TestTheHistoryTakesEveryPayloadShapeProductionHolds(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	defaults := &columnDefaults{w: w, values: map[string]any{}}
	captured := map[string]bool{}
	for _, name := range payloadFixtureNames(t) {
		captured[name] = true
	}
	shapes := readPayloadShapes(t)
	for _, entity := range registeredHistory() {
		t.Run(entity.table, func(t *testing.T) {
			fill := store.HistoryFillWriteForTest(entity.table)
			named := triggerTypes(t, w.database.Pool, entity)
			for _, shape := range shapes {
				if !slices.Contains(named, shape.eventType) || !captured[shape.name()] {
					continue
				}
				t.Run(shape.name(), func(t *testing.T) {
					s := seedShape(t, w, defaults, readCapturedEvent(t, shape), store.AllHistoriesDone)
					s.appendCaptured()
					var selected bool
					if err := s.tx.QueryRow(context.Background(), `select (`+entity.owners("e")+`) is true from public.events e where e.id = $1`,
						s.event.ID).Scan(&selected); err != nil {
						t.Fatalf("read whether the owners select the event: %v", err)
					}
					triggered := historyRow(t, s.tx, entity, s.event.ID)
					switch {
					case selected && triggered == nil:
						t.Fatalf("%s: the trigger wrote no history row of %s, which its owners select", entity.table, shape.name())
					case !selected && triggered != nil:
						t.Fatalf("%s: the trigger wrote the history row %v of %s, which its owners leave out", entity.table, triggered, shape.name())
					}
					s.exec(`delete from public.`+entity.history()+` where event_id = $1`, s.event.ID)
					s.exec(fill, s.event.ID, s.event.ID)
					if filled := historyRow(t, s.tx, entity, s.event.ID); !reflect.DeepEqual(filled, triggered) {
						t.Fatalf("%s: the fill writes %v of %s, the trigger %v", entity.table, filled, shape.name(), triggered)
					}
					if triggered == nil {
						return
					}
					if wrong := copiedWrong(entity, triggered, eventRow(t, s.tx, s.event.ID)); len(wrong) > 0 {
						t.Errorf("%s: the history row of %s holds %s", entity.table, shape.name(), strings.Join(wrong, ", "))
					}
					for _, column := range entity.shapes[shape.eventType] {
						value, _ := member(s.payload, column.member)
						if got, want := asText(triggered[column.column]), asText(value); got != want {
							t.Errorf("%s: the history row of %s holds %s %s, want the payload's %s %s",
								entity.table, shape.name(), column.column, shown(got), strings.Join(column.member, "."), shown(want))
						}
					}
				})
			}
		})
	}
}
