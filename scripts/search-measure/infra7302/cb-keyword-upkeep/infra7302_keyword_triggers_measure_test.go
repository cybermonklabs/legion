//go:build twobuild

package main

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// keywordTrigger is one trigger of the public schema with its function, as pg_trigger and pg_proc
// hold them, and why it is on the keyword list: each function it reaches (its own, then each
// public function a reached body names) that computes a keyword vector or writes a search
// column or one of the keyword tables.
type keywordTrigger struct {
	Table      string   `json:"table"`
	Name       string   `json:"name"`
	Definition string   `json:"definition"`
	Function   string   `json:"function"`
	Reasons    []string `json:"reasons"`
	Body       string   `json:"function_definition"`
}

type triggerFunction struct{ name, definition string }

const triggersSQL = `
	select c.relname::text, t.tgname::text, pg_get_triggerdef(t.oid), p.oid::regprocedure::text, pg_get_functiondef(p.oid)
	  from pg_trigger t
	  join pg_class c on c.oid = t.tgrelid
	  join pg_namespace n on n.oid = c.relnamespace
	  join pg_proc p on p.oid = t.tgfoid
	 where not t.tgisinternal and n.nspname = 'public'
	 order by c.relname, t.tgname`

// publicFunctionsSQL is every function of the public schema that no extension installs, which a
// trigger function may call, with its definition.
const publicFunctionsSQL = `
	select p.proname::text, p.oid::regprocedure::text, pg_get_functiondef(p.oid)
	  from pg_proc p join pg_namespace n on n.oid = p.pronamespace
	 where n.nspname = 'public' and p.prokind in ('f', 'p')
	   and not exists (select from pg_depend d where d.classid = 'pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e')`

// bm25TablesSQL is each table that holds a bm25 index: the BM25 index's table.
const bm25TablesSQL = `
	select distinct i.indrelid::regclass::text
	  from pg_index i join pg_class c on c.oid = i.indexrelid join pg_am am on am.oid = c.relam
	 where am.amname = 'bm25'`

// TestMeasureTheKeywordTriggersAgainstTheBase prints, as KEYWORD_TRIGGERS_MEASUREMENT JSON lines,
// each trigger whose function computes a keyword vector or writes a search column,
// document_search, search_term_queue, search_items_queue, search_items or the BM25 index's table:
// on a database the base's boot migrated, and on one the head's migrations made, and the
// comparison of the two lists. It also prints every trigger on search_items at the head. It fails
// where a trigger of the base's list is not in the head's with the same definition, and where the
// control, one of them dropped from the head's database, is not seen as missing.
func TestMeasureTheKeywordTriggersAgainstTheBase(t *testing.T) {
	base := openMeasureBase(t)
	baseDB := soloDatabase(t, base.executable())
	headDB := storetest.Open(t)
	baseList, baseAll := readKeywordTriggers(t, baseDB)
	headList, headAll := readKeywordTriggers(t, headDB)
	emitMeasurement(t, "KEYWORD_TRIGGERS_MEASUREMENT", map[string]any{
		"phase": "base", "database": "the base's boot migrated it", "base_build": base.commit,
		"keyword_triggers": baseList, "every_trigger_count": baseAll,
	})
	emitMeasurement(t, "KEYWORD_TRIGGERS_MEASUREMENT", map[string]any{
		"phase": "head", "database": "the head's migrations made it (storetest's template)",
		"keyword_triggers": headList, "every_trigger_count": headAll,
	})

	type compared struct {
		Table string          `json:"table"`
		Name  string          `json:"name"`
		State string          `json:"state"`
		Head  *keywordTrigger `json:"head,omitempty"`
		Base  *keywordTrigger `json:"base,omitempty"`
	}
	key := func(trigger keywordTrigger) string { return trigger.Table + "." + trigger.Name }
	compare := func(headList []keywordTrigger) (missing, changed, same []compared, added []keywordTrigger) {
		heads := map[string]keywordTrigger{}
		for _, trigger := range headList {
			heads[key(trigger)] = trigger
		}
		for _, trigger := range baseList {
			head, held := heads[key(trigger)]
			delete(heads, key(trigger))
			switch {
			case !held:
				missing = append(missing, compared{Table: trigger.Table, Name: trigger.Name, State: "in the base's list, not in the head's", Base: &trigger})
			case head.Definition != trigger.Definition || head.Body != trigger.Body:
				changed = append(changed, compared{Table: trigger.Table, Name: trigger.Name, State: "another definition at the head", Base: &trigger, Head: &head})
			default:
				same = append(same, compared{Table: trigger.Table, Name: trigger.Name, State: "the same definition"})
			}
		}
		for _, trigger := range headList {
			if _, left := heads[key(trigger)]; left {
				added = append(added, trigger)
			}
		}
		return missing, changed, same, added
	}
	missing, changed, same, added := compare(headList)
	emitMeasurement(t, "KEYWORD_TRIGGERS_MEASUREMENT", map[string]any{
		"phase": "comparison", "base_build": base.commit,
		"same": same, "changed": changed, "missing_at_head": missing, "added_at_head": added,
		"search_items_triggers_at_head": readTriggersOf(t, headDB, "search_items"),
	})
	if len(baseList) == 0 || len(missing) != 0 || len(changed) != 0 {
		t.Errorf("of the base's %d keyword triggers, %d are missing at the head and %d have another definition, want some and none and none", len(baseList), len(missing), len(changed))
	}
	if len(same) == 0 {
		return
	}
	dropped := same[0]
	if _, err := headDB.Pool.Exec(testwait.Context(t), "drop trigger "+pgx.Identifier{dropped.Name}.Sanitize()+" on "+pgx.Identifier{"public", dropped.Table}.Sanitize()); err != nil {
		t.Fatalf("could not reach the phase: drop %s of %s for the control: %v", dropped.Name, dropped.Table, err)
	}
	controlList, _ := readKeywordTriggers(t, headDB)
	controlMissing, _, _, _ := compare(controlList)
	emitMeasurement(t, "KEYWORD_TRIGGERS_MEASUREMENT", map[string]any{
		"phase": "control", "dropped": dropped.Table + "." + dropped.Name, "missing_at_head": controlMissing,
	})
	if len(controlMissing) != len(missing)+1 {
		t.Errorf("with %s of %s dropped, %d triggers read as missing, want %d", dropped.Name, dropped.Table, len(controlMissing), len(missing)+1)
	}
}

func readTriggersOf(t *testing.T, database *store.Store, table string) []string {
	t.Helper()
	rows, err := database.Pool.Query(testwait.Context(t),
		`select pg_get_triggerdef(t.oid) from pg_trigger t where t.tgrelid = $1::regclass and not t.tgisinternal order by t.tgname`, table)
	if err != nil {
		t.Fatalf("could not reach the phase: read the triggers of %s: %v", table, err)
	}
	triggers, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("could not reach the phase: read the triggers of %s: %v", table, err)
	}
	return triggers
}

// readKeywordTriggers answers the keyword triggers of database and the count of every trigger it
// read them from.
func readKeywordTriggers(t *testing.T, database *store.Store) ([]keywordTrigger, int) {
	t.Helper()
	ctx := testwait.Context(t)
	rows, err := database.Pool.Query(ctx, bm25TablesSQL)
	if err != nil {
		t.Fatalf("could not reach the phase: read the BM25 index's tables: %v", err)
	}
	bm25Tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("could not reach the phase: read the BM25 index's tables: %v", err)
	}
	written := append([]string{"document_search", "search_term_queue", "search_items_queue", "search_items"}, bm25Tables...)
	slices.Sort(written)
	written = slices.Compact(written)
	writes := regexp.MustCompile(`(?is)\b(insert\s+into|update|delete\s+from|merge\s+into)\s+(only\s+)?(public\.)?(` +
		strings.Join(written, "|") + `)\b`)
	vector := regexp.MustCompile(`(?i)\b(to_tsvector|setweight|array_to_tsvector|jsonb?_to_tsvector|tsvector_concat|strip)\s*\(|::\s*tsvector\b`)
	searchColumn := regexp.MustCompile(`(?i)\bnew\.search\s*(:=|=)|\bset\s+search\s*=|,\s*search\s*=\s*`)

	rows, err = database.Pool.Query(ctx, publicFunctionsSQL)
	if err != nil {
		t.Fatalf("could not reach the phase: read the public functions: %v", err)
	}
	byName := map[string][]triggerFunction{}
	var proname, signature, definition string
	if _, err := pgx.ForEachRow(rows, []any{&proname, &signature, &definition}, func() error {
		byName[proname] = append(byName[proname], triggerFunction{name: signature, definition: definition})
		return nil
	}); err != nil {
		t.Fatalf("could not reach the phase: read the public functions: %v", err)
	}
	names := make([]string, 0, len(byName))
	for name := range byName {
		names = append(names, regexp.QuoteMeta(name))
	}
	slices.Sort(names)
	called := regexp.MustCompile(`(?i)\b(` + strings.Join(names, "|") + `)\s*\(`)

	reasonsOf := func(function triggerFunction) []string {
		var reasons []string
		seen := map[string]bool{function.name: true}
		queue := []triggerFunction{function}
		for len(queue) > 0 {
			next := queue[0]
			queue = queue[1:]
			for _, match := range writes.FindAllStringSubmatch(next.definition, -1) {
				reasons = append(reasons, fmt.Sprintf("%s writes %s (%s)", next.name, strings.ToLower(match[4]), strings.Join(strings.Fields(match[0]), " ")))
			}
			if vector.MatchString(next.definition) {
				reasons = append(reasons, fmt.Sprintf("%s computes a keyword vector (%s)", next.name, vector.FindString(next.definition)))
			}
			if match := searchColumn.FindString(next.definition); match != "" {
				reasons = append(reasons, fmt.Sprintf("%s writes a search column (%s)", next.name, strings.Join(strings.Fields(match), " ")))
			}
			for _, match := range called.FindAllStringSubmatch(next.definition, -1) {
				for _, callee := range byName[strings.ToLower(match[1])] {
					if !seen[callee.name] {
						seen[callee.name] = true
						queue = append(queue, callee)
					}
				}
			}
		}
		slices.Sort(reasons)
		return slices.Compact(reasons)
	}

	rows, err = database.Pool.Query(ctx, triggersSQL)
	if err != nil {
		t.Fatalf("could not reach the phase: read pg_trigger: %v", err)
	}
	var listed []keywordTrigger
	every := 0
	var trigger keywordTrigger
	if _, err := pgx.ForEachRow(rows, []any{&trigger.Table, &trigger.Name, &trigger.Definition, &trigger.Function, &trigger.Body}, func() error {
		every++
		reasons := reasonsOf(triggerFunction{name: trigger.Function, definition: trigger.Body})
		if len(reasons) > 0 {
			found := trigger
			found.Reasons = reasons
			listed = append(listed, found)
		}
		return nil
	}); err != nil {
		t.Fatalf("could not reach the phase: read pg_trigger: %v", err)
	}
	return listed, every
}
