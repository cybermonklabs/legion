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

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var publicRelation = regexp.MustCompile(`\bpublic\.([a-z_][a-z0-9_]*)\b`)

// The count of reads at a cut picked twelve entities, the fills of store.HistoryEntities in the
// order of their migrations, and each one's shadow has two definitions. Its history reader reads
// its own history table in place of the event payloads: public.<table>_history, no other entity's
// history and no post_body_history, whose rows the history copies, and no public.events at all.
// Its payload derivation, which a read binds until the entity's fill is done, reads public.events
// and no typed history. Every other shadow has one definition, which reads no typed history. Each
// entity of store.HistoryEntities registers its history (registerHistory), and no other does.
func TestTheShadowsThatReadHistoryAreThePickedSet(t *testing.T) {
	t.Parallel()
	for table := range historyEntities {
		if store.HistoryIndex(table) < 0 {
			t.Errorf("%s registers a history, and store.HistoryEntities has no such entity", table)
		}
	}
	typed := map[string]bool{}
	for _, table := range store.HistoryEntities {
		typed[table+"_history"] = true
	}
	cut := asof.CutAt(time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC))
	for _, table := range asof.ShadowedTables() {
		reader, derivation := asof.Shadows(cut, table), asof.ShadowsWith(cut, 0, table)
		history, payload := relationsNamed(reader), relationsNamed(derivation)
		var problems []string
		if store.HistoryIndex(table) < 0 {
			if derivation != reader {
				problems = append(problems, "has a payload derivation beside its definition")
			}
			for _, relation := range slices.Sorted(maps.Keys(history)) {
				if typed[relation] {
					problems = append(problems, "reads public."+relation)
				}
			}
			if len(problems) > 0 {
				t.Errorf("the %s shadow, of no entity of store.HistoryEntities, %s", table, strings.Join(problems, ", "))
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

func relationsNamed(members string) map[string]bool {
	named := map[string]bool{}
	for _, match := range publicRelation.FindAllStringSubmatch(members, -1) {
		named[match[1]] = true
	}
	return named
}

var historyCommitAt = time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)

// Each picked entity's trigger runs in the write's own transaction (the design's step 6). Its
// inventory: the history table holds the event's id, seq, created_at and type, unique by the id
// and with no foreign key; the trigger on events fires after each insert, for each row, at once
// and not at the commit, when the event's type is one the trigger names, and those types are
// exactly L; where the shadow reads every type, its when clause is its owners P alone and holds no
// list, so a type added to the log later is recorded with no change here, and an event its owners
// do not select calls no function; its function's first statement leaves out any event its owners
// P do not select, where P is SQL null as well as false. Then each event of each type the trigger
// selects that P selects commits its history row, copying the event's id, seq, created_at, type
// and owner columns; a write that rolls back leaves none; an event of a type outside L writes
// none, and one of a type that contracts does not list writes its row where the shadow reads every
// type. And the entity's own rows: each event its shadow reads that writes no row of its table,
// and each event that its owners leave out.
//
//nolint:paralleltest // it runs alone, so that its own variants hold the binary's parallel slots and it ends within the 60 s case cap.
func TestAHistoryRowCommitsWithItsWrite(t *testing.T) {
	for _, entity := range registeredHistory() {
		t.Run(entity.table, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			entity.seed(w)
			t.Run("its history table keys each event once and refers to nothing", func(t *testing.T) {
				requireTheHistoryTable(t, w.on(t), entity)
			})
			t.Run("its trigger selects by the types its shadow reads and its owners", func(t *testing.T) {
				requireTheSelectionRule(t, w.on(t), entity)
			})
			listed := readTriggerSelection(t, w.database.Pool, entity).listed()
			if len(listed) == 0 {
				t.Fatalf("%s: the trigger %s is missing or selects no type, so no write can commit a history row", entity.table, entity.trigger())
			}
			t.Run("each type its trigger selects commits its history row", func(t *testing.T) {
				for index, eventType := range listed {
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
				defer func() { _ = tx.Rollback(ctx) }()
				write := entity.eventOf(listed[0])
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
			if entity.readsEveryType() {
				t.Run("a type that contracts does not list commits its history row", func(t *testing.T) {
					id := commitHistoryWrite(t, w.on(t), entity.eventOf(unlistedEventType), historyCommitAt.Add(-2*time.Hour))
					requireRecorded(t, w.on(t), entity, id, unlistedEventType)
				})
			} else {
				t.Run("a type outside its when list writes no history row", func(t *testing.T) {
					outside := slicesWithout(everyWrittenType(), entity.types)[0]
					write := entity.eventOf(listed[0])
					write.kind = outside
					id := commitHistoryWrite(t, w.on(t), write, historyCommitAt.Add(-2*time.Hour))
					if row := historyRow(t, w.database.Pool, entity, id); row != nil {
						t.Errorf("%s: event %d of the type %s, outside its when list, wrote the history row %v", entity.table, id, outside, row)
					}
				})
			}
			for index, row := range entity.commits {
				t.Run(row.name, func(t *testing.T) {
					at := historyCommitAt.Add(-3*time.Hour + time.Duration(index)*time.Minute)
					priorAt := at.Add(-30 * time.Second)
					if row.read != nil {
						commitHistoryWrite(t, w.on(t), row.read.prior, priorAt)
					}
					times := historyCommitTimes(at)
					ids := commitHistoryWrites(t, w.on(t), row.write, times...)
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
						requireCommitRead(t, w.on(t), entity, row, times[len(times)-1], row.read.after)
					}
				})
			}
		})
	}
}

// A history keeps no row of an event that has left the log. A reset gives the events' ids out again
// from 1, and each history keys its rows by the event's id, so a row left behind would refuse the
// next write of its entity. The log is reset both ways that Dispatch meets: a truncate, and a delete
// of every event with a restart of the ids.
func TestAHistoryKeepsNoRowOfAnEventThatLeftTheLog(t *testing.T) {
	t.Parallel()
	for _, entity := range registeredHistory() {
		t.Run(entity.table, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			entity.seed(w)
			listed := readTriggerSelection(t, w.database.Pool, entity).listed()
			if len(listed) == 0 {
				t.Fatalf("%s: the trigger %s is missing or selects no type, so no write can commit a history row", entity.table, entity.trigger())
			}
			at := historyCommitAt
			write := func() int64 {
				at = at.Add(time.Second)
				id := commitHistoryWrite(t, w, entity.eventOf(listed[0]), at)
				requireRecorded(t, w, entity, id, listed[0])
				return id
			}

			kept, deleted := write(), write()
			w.exec(`delete from events where id = $1`, deleted)
			if row := historyRow(t, w.database.Pool, entity, deleted); row != nil {
				t.Errorf("%s: event %d is deleted and left its history row %v", entity.table, deleted, row)
			}
			if row := historyRow(t, w.database.Pool, entity, kept); row == nil {
				t.Errorf("%s: the delete of event %d took the history row of event %d too", entity.table, deleted, kept)
			}

			for _, reset := range [][]string{
				{`truncate events restart identity cascade`},
				{`delete from events`, `alter sequence events_id_seq restart`},
			} {
				for _, statement := range reset {
					w.exec(statement)
				}
				var left int
				if err := w.database.Pool.QueryRow(t.Context(), `select count(*) from `+entity.history()).Scan(&left); err != nil {
					t.Fatalf("count the rows of %s: %v", entity.history(), err)
				}
				if left != 0 {
					t.Fatalf("%s holds %d rows after the reset by %q, want none", entity.history(), left, reset)
				}
				if id := write(); id != 1 {
					t.Fatalf("%s: the first event after the reset by %q has the id %d, want 1", entity.table, reset, id)
				}
			}
		})
	}
}

func requireColumns(t *testing.T, entity *historyEntity, id int64, row historyCommitRow, what string, got map[string]any) {
	t.Helper()
	for _, column := range slices.Sorted(maps.Keys(row.columns)) {
		if value := asText(got[column]); value != row.columns[column] {
			t.Errorf("%s: %s of event %d (%s) holds %s %s, want %s",
				entity.table, what, id, row.write.kind, column, shown(value), shown(row.columns[column]))
		}
	}
}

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

func commitHistoryWrite(t *testing.T, w world, write historyWrite, at time.Time) int64 {
	t.Helper()
	return commitHistoryWrites(t, w, write, at)[0]
}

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
	_, after, found := strings.Cut(definition, ") EXECUTE FUNCTION ")
	if !strings.HasPrefix(definition, head) || !found || after != entity.trigger()+"()" || deferrable || constraint {
		t.Errorf("%s: the trigger is %q, deferrable %t, a constraint trigger %t; want %s…) EXECUTE FUNCTION %s(), not deferred",
			entity.table, definition, deferrable, constraint, head, entity.trigger())
	}
	for _, problem := range typeListProblems(whenTypes(definition), entity.types) {
		t.Errorf("%s: the trigger's when list %s", entity.table, problem)
	}
	owners := normalizedSQL(entity.owners("new"))
	guard := "begin if (" + owners + ") is not true then return null; end if;"
	_, body, _ := strings.Cut(normalizedSQL(function), " AS $function$ ")
	if !strings.HasPrefix(body, guard) {
		t.Errorf("%s: the function %s() begins %q, want its first statement the guard of its owners, %q",
			entity.table, entity.trigger(), body[:min(len(body), len(guard))], guard)
	}
	clause, what := owners, "the owners of its function's guard alone, since its shadow reads every type"
	if !entity.readsEveryType() {
		quoted := make([]string, len(entity.types))
		for index, eventType := range entity.types {
			quoted[index] = "'" + strings.ReplaceAll(eventType, "'", "''") + "'"
		}
		clause, what = "new.type in ("+strings.Join(quoted, ", ")+")", "its when list alone"
	}
	if got, want := whenWithoutTypes(definition, entity.trigger()), deparsedWhen(t, w, entity, clause); got != want {
		t.Errorf("%s: the trigger's when clause is %s, want %s, %s", entity.table, got, what, want)
	}
}

var whenTypeList = regexp.MustCompile(`WHEN \(+new\.type = (?:ANY \(ARRAY\[((?:'(?:[^']|'')*'::text(?:, )?)+)\]\)|('(?:[^']|'')*'::text))`)

func whenTypes(definition string) []string {
	match := whenTypeList.FindStringSubmatch(definition)
	if match == nil {
		return nil
	}
	return literalsOf(match[1] + match[2])
}

func whenWithoutTypes(definition, name string) string {
	if match := whenTypeList.FindStringSubmatchIndex(definition); match != nil {
		group := 2
		if match[group] < 0 {
			group = 4
		}
		definition = definition[:match[group]] + "…" + definition[match[group+1]:]
	}
	before, _, _ := strings.Cut(definition, ") EXECUTE FUNCTION ")
	return strings.TrimPrefix(before, "CREATE TRIGGER "+name+" AFTER INSERT ON public.events FOR EACH ROW WHEN (")
}

func deparsedWhen(t *testing.T, w world, entity *historyEntity, clause string) string {
	t.Helper()
	ctx := context.Background()
	tx, err := w.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	probe := entity.trigger() + "_probe"
	if _, err := tx.Exec(ctx, `create trigger `+probe+` after insert on public.events for each row
		when (`+clause+`) execute function public.`+entity.trigger()+`()`); err != nil {
		t.Fatalf("%s: create a trigger when (%s): %v", entity.table, clause, err)
	}
	var definition string
	if err := tx.QueryRow(ctx, `select pg_get_triggerdef(oid) from pg_trigger
		where tgrelid = 'public.events'::regclass and tgname = $1`, probe).Scan(&definition); err != nil {
		t.Fatalf("%s: read the trigger %s: %v", entity.table, probe, err)
	}
	return whenWithoutTypes(definition, probe)
}

// A picked entity's shadow reads its history and not its events once its fill is done: on a store
// under the cut decorator with a gate of its own, the entity's fill (store.FillHistory) records
// itself done in that gate (a database migrated on an empty log owes none), and then a state whose
// history row is changed to disagree with its event's payload answers, at its cut, the history
// row's value. Each read answers the payload's value first, so the row holds a state the payload
// decides too.
//
//nolint:paralleltest // it runs alone, so that its own variants hold the binary's parallel slots and it ends within the 60 s case cap.
func TestAPickedEntityReadsItsHistoryAtACut(t *testing.T) {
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

//nolint:paralleltest // its workload and rule subtests need the binary's parallel slots to stay within the 60 s case cap.
func TestAVersionBeforeTheHistoryAnswersAtItsCut(t *testing.T) {
	versionsBeforeTheHistoryAnswerAtTheirCut(t, versionHistoryEntitiesWithoutOwnTest(t)...)
}

//nolint:paralleltest // its workload and rule subtests need the binary's parallel slots to stay within the 60 s case cap.
func TestAVersionBeforeTheAsksHistoryAnswersAtItsCut(t *testing.T) {
	versionsBeforeTheHistoryAnswerAtTheirCut(t, asksHistoryEntity)
}

//nolint:paralleltest // its workload and rule subtests need the binary's parallel slots to stay within the 60 s case cap.
func TestAVersionBeforeTheAskFollowersHistoryAnswersAtItsCut(t *testing.T) {
	versionsBeforeTheHistoryAnswerAtTheirCut(t, askFollowersHistoryEntity)
}

//nolint:paralleltest // its workload and rule subtests need the binary's parallel slots to stay within the 60 s case cap.
func TestAVersionBeforeTheIssuesHistoryAnswersAtItsCut(t *testing.T) {
	versionsBeforeTheHistoryAnswerAtTheirCut(t, issuesHistoryEntity)
}

//nolint:paralleltest // its workload and rule subtests need the binary's parallel slots to stay within the 60 s case cap.
func TestAVersionBeforeTheIssueComponentsHistoryAnswersAtItsCut(t *testing.T) {
	versionsBeforeTheHistoryAnswerAtTheirCut(t, issueComponentsHistoryEntity)
}

//nolint:paralleltest // its workload and rule subtests need the binary's parallel slots to stay within the 60 s case cap.
func TestAVersionBeforeTheIssueLinksHistoryAnswersAtItsCut(t *testing.T) {
	versionsBeforeTheHistoryAnswerAtTheirCut(t, issueLinksHistoryEntity)
}

//nolint:paralleltest // its workload and rule subtests need the binary's parallel slots to stay within the 60 s case cap.
func TestAVersionBeforeTheIssueExternalLinksHistoryAnswersAtItsCut(t *testing.T) {
	versionsBeforeTheHistoryAnswerAtTheirCut(t, issueExternalLinksHistoryEntity)
}

//nolint:paralleltest // its workload and rule subtests need the binary's parallel slots to stay within the 60 s case cap.
func TestAVersionBeforeTheCommentsHistoryAnswersAtItsCut(t *testing.T) {
	versionsBeforeTheHistoryAnswerAtTheirCut(t, commentsHistoryEntity)
}

//nolint:paralleltest // its workload and rule subtests need the binary's parallel slots to stay within the 60 s case cap.
func TestAVersionBeforeTheCommentDeliveriesHistoryAnswersAtItsCut(t *testing.T) {
	versionsBeforeTheHistoryAnswerAtTheirCut(t, commentDeliveriesHistoryEntity)
}

//nolint:paralleltest // its workload and rule subtests need the binary's parallel slots to stay within the 60 s case cap.
func TestAVersionBeforeTheMessagesHistoryAnswersAtItsCut(t *testing.T) {
	versionsBeforeTheHistoryAnswerAtTheirCut(t, messagesHistoryEntity)
}

//nolint:paralleltest // its workload and rule subtests need the binary's parallel slots to stay within the 60 s case cap.
func TestAVersionBeforeTheMessageDeliveriesHistoryAnswersAtItsCut(t *testing.T) {
	versionsBeforeTheHistoryAnswerAtTheirCut(t, messageDeliveriesHistoryEntity)
}

//nolint:paralleltest // its workload and rule subtests need the binary's parallel slots to stay within the 60 s case cap.
func TestAVersionBeforeTheProjectsHistoryAnswersAtItsCut(t *testing.T) {
	versionsBeforeTheHistoryAnswerAtTheirCut(t, projectsHistoryEntity)
}

const (
	asksHistoryEntity               = "asks"
	askFollowersHistoryEntity       = "ask_followers"
	issuesHistoryEntity             = "issues"
	issueComponentsHistoryEntity    = "issue_components"
	issueLinksHistoryEntity         = "issue_links"
	issueExternalLinksHistoryEntity = "issue_external_links"
	commentsHistoryEntity           = "comments"
	commentDeliveriesHistoryEntity  = "comment_deliveries"
	messagesHistoryEntity           = "messages"
	messageDeliveriesHistoryEntity  = "message_deliveries"
	projectsHistoryEntity           = "projects"
)

var versionHistoryEntitiesWithOwnTest = [...]string{
	asksHistoryEntity, askFollowersHistoryEntity, issuesHistoryEntity, issueComponentsHistoryEntity,
	issueLinksHistoryEntity, issueExternalLinksHistoryEntity, commentsHistoryEntity, commentDeliveriesHistoryEntity,
	messagesHistoryEntity, messageDeliveriesHistoryEntity, projectsHistoryEntity,
}

func versionHistoryEntitiesWithoutOwnTest(t *testing.T) []string {
	t.Helper()
	separatelyTested := map[string]bool{}
	for _, table := range versionHistoryEntitiesWithOwnTest {
		if historyEntities[table] == nil {
			t.Fatalf("a dedicated version test names %s, which no registered history holds", table)
		}
		if separatelyTested[table] {
			t.Fatalf("two dedicated version tests name %s, which would run twice", table)
		}
		separatelyTested[table] = true
	}
	var rest []string
	for _, table := range store.HistoryEntities {
		if historyEntities[table] == nil {
			t.Fatalf("%s registers no history for its version test", table)
		}
		if !separatelyTested[table] {
			rest = append(rest, table)
		}
	}
	return rest
}

func versionsBeforeTheHistoryAnswerAtTheirCut(t *testing.T, tables ...string) {
	for _, entity := range registeredHistory() {
		if !slices.Contains(tables, entity.table) {
			continue
		}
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
					readOnly, writer, alone := sharedRuleVariants(rule.variants)
					for _, variant := range alone {
						t.Run(variant.name, func(t *testing.T) {
							t.Parallel()
							var beforeTheTrigger historyStep
							if variant.beforeTheTrigger {
								beforeTheTrigger = variant.vary
							}
							r := openHistoryRuleRun(t, entity, rule, beforeTheTrigger)
							if !variant.beforeTheTrigger {
								variant.vary(r.w)
							}
							r.requireTheRule(rule, variant)
						})
					}
					if len(readOnly) == 0 && writer == nil {
						return
					}
					base := openHistoryRuleRun(t, entity, rule, nil)
					if len(readOnly) > 0 {
						t.Run("read-only variants", func(t *testing.T) {
							for _, variant := range readOnly {
								t.Run(variant.name, func(t *testing.T) {
									base.on(t).requireTheRule(rule, variant)
								})
							}
						})
					}
					if writer != nil {
						t.Run(writer.name, func(t *testing.T) {
							r := base.on(t)
							writer.vary(r.w)
							r.requireTheRule(rule, *writer)
						})
					}
				})
			}
		})
	}
}

// Production's log holds each payload in the shape of the build that wrote it. For each captured
// event of a type that a picked entity's trigger selects (testdata/payloads, which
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
			listed := readTriggerSelection(t, w.database.Pool, entity).listed()
			taken := 0
			for _, shape := range shapes {
				if !slices.Contains(listed, shape.eventType) || !captured[shape.name()] {
					continue
				}
				taken++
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
			if taken == 0 {
				t.Errorf("%s: the trigger selects no captured payload", entity.table)
			}
		})
	}
}
