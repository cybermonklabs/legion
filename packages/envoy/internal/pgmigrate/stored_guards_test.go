package pgmigrate

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// storedCaptureFiles are the psql transcripts under testdata/stored_nodes whose rows hold the
// stored node strings (pg_trigger.tgqual::text, pg_attrdef.adbin::text) the reader's test reads,
// unchanged from their captures. All are PostgreSQL 18.7, database encoding UTF8,
// x86_64, captured 2026-12-08: main, arrays, collations and adbin on the disposable test
// server (PostgreSQL 18.7 (Debian 18.7-1.pgdg13+5), standard_conforming_strings on), each in a
// transaction rolled back, on temporary tables and functions (tgqual-collations-pg18.7.sql is the
// script of collations); production is graph_tuples' three question triggers as production's
// database stores them, read by two read-only SELECT statements (planner-production-stored-guards-md v1).
var storedCaptureFiles = map[string]string{
	"main":       "tgqual-main-pg18.7.txt",
	"arrays":     "tgqual-arrays-pg18.7.txt",
	"collations": "tgqual-collations-pg18.7.txt",
	"production": "tgqual-production-pg18.7.txt",
	"adbin":      "adbin-pg18.7.txt",
}

// storedCaptures reads every capture of storedCaptureFiles, keyed by the capture's name and the
// first column of each row, "main/t_eq": the last column of an unaligned row (field separator
// " ||| ") or an aligned one (" | "), which for a trigger or a column row is its stored node
// string, "" where psql printed SQL NULL.
func storedCaptures(t *testing.T) map[string]string {
	t.Helper()
	captured := map[string]string{}
	for capture, file := range storedCaptureFiles {
		text, err := os.ReadFile(filepath.Join("testdata", "stored_nodes", file))
		if err != nil {
			t.Fatalf("read the capture %s: %v", file, err)
		}
		for _, line := range strings.Split(string(text), "\n") {
			separator := " ||| "
			if !strings.Contains(line, separator) {
				separator = " | "
			}
			if fields := strings.Split(line, separator); len(fields) > 1 {
				captured[capture+"/"+strings.TrimSpace(fields[0])] = strings.TrimSpace(fields[len(fields)-1])
			}
		}
	}
	return captured
}

// storedTextColumn is a column of plain text under the default collation, as guardColumnsQuery
// reads one.
func storedTextColumn(name string, attnum int32) guardColumn {
	return guardColumn{name: name, attnum: attnum, typ: 25, typmod: -1, collation: 100, deterministic: true}
}

// The tables of the captures, as guardColumnsQuery reads them. The collations capture's columns
// are its pg_attribute rows (an integer column has collation 0, which has no pg_collation row, so
// guardColumnsQuery reads it as not deterministic). The main capture's attnums and names are its
// own, kind and to_kind of the type, modifier and collation their captured VARs hold; id and
// other, which no captured guard reads, take types of the test's own. The arrays capture's VARs
// name attnum 2 as the main capture's do, and read against the same columns. Production's are
// graph_tuples' first six columns as boundedWritesFixtureSQL creates them, kind and to_kind at
// the attnums production's VARs hold.
var (
	storedMainColumns = []guardColumn{
		{name: "id", attnum: 1, typ: 23, typmod: -1},
		storedTextColumn("kind", 2), storedTextColumn("to_kind", 3), storedTextColumn("other", 4),
	}
	storedCollationsColumns = []guardColumn{
		{name: "id", attnum: 1, typ: 23, typmod: -1},
		storedTextColumn("kind", 2),
		{name: "c_kind", attnum: 3, typ: 25, typmod: -1, collation: 950, deterministic: true},
		{name: "n", attnum: 4, typ: 23, typmod: -1},
		{name: "v", attnum: 5, typ: 1043, typmod: 9, collation: 100, deterministic: true},
	}
	storedProductionColumns = []guardColumn{
		{name: "seq", attnum: 1, typ: 20, typmod: -1},
		storedTextColumn("from_kind", 2), storedTextColumn("from_id", 3), storedTextColumn("kind", 4),
		storedTextColumn("to_kind", 5), storedTextColumn("to_id", 6),
	}
)

// storedLeaf is the insertGuard of one comparison or null test of column.
func storedLeaf(op, column string, values ...guardValue) insertGuard {
	return insertGuard{op: op, column: column, values: values}
}

// storedBoolean is the insertGuard of a boolean operator over args.
func storedBoolean(op string, args ...insertGuard) insertGuard {
	return insertGuard{op: op, args: args}
}

// capturedText is a text value, and capturedNull SQL NULL.
func capturedText(text string) guardValue { return guardValue{text: text} }

var capturedNull = guardValue{null: true}

// storedColumnsWith is columns with the column name replaced by column.
func storedColumnsWith(columns []guardColumn, column guardColumn) []guardColumn {
	out := make([]guardColumn, len(columns))
	for i, c := range columns {
		if c.name == column.name {
			c = column
		}
		out[i] = c
	}
	return out
}

// Each stored WHEN condition PostgreSQL 18.7 wrote for a supported guard decodes to the
// insertGuard evaluate takes, VARs resolved by attnum against the table's columns; each form
// outside the supported language and value domain, captured or derived from a capture by one
// change (replace, cut or suffix), refuses with its class of reason; and a trigger that reads one
// refuses naming the trigger. Each stored default decodes to the value an omitted column takes,
// or refuses. The checks read behaviour only: the decoded guard or value, the refusal's class and
// the trigger's name, never a refusal's words.
func TestTheStoredGuardReaderReadsEachCapturedFormAndRefusesEveryOther(t *testing.T) {
	t.Parallel()
	captured := storedCaptures(t)
	stored := func(t *testing.T, from string) string {
		t.Helper()
		text, ok := captured[from]
		if !ok || !strings.HasPrefix(text, "{") {
			t.Fatalf("no stored node string %s among the captures: %q", from, text)
		}
		return text
	}
	copiedFrom, ask, other := capturedText("copied_from"), capturedText("ask"), capturedText("other")
	kindIsCopiedFrom := storedLeaf("=", "kind", copiedFrom)

	t.Run("supported guards", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			from    string
			columns []guardColumn
			guard   insertGuard
		}{
			{"main/t_eq", storedMainColumns, kindIsCopiedFrom},
			{"main/t_ne", storedMainColumns, storedLeaf("<>", "kind", copiedFrom)},
			{"main/t_eq_null", storedMainColumns, storedLeaf("=", "kind", capturedNull)},
			{"main/t_empty", storedMainColumns, storedLeaf("=", "kind", capturedText(""))},
			{"main/t_special", storedMainColumns, storedLeaf("=", "kind", capturedText("a b\\c\nd\"'\u00e9"))},
			{"main/t_in", storedMainColumns, storedLeaf("=", "kind", copiedFrom, other)},
			{"main/t_in_null", storedMainColumns, storedLeaf("=", "kind", copiedFrom, capturedNull)},
			{"main/t_not_in", storedMainColumns, storedLeaf("not in", "kind", copiedFrom, other)},
			{"main/t_not_in_null", storedMainColumns, storedLeaf("not in", "kind", capturedNull, copiedFrom)},
			{"main/t_is_null", storedMainColumns, storedLeaf("null", "kind")},
			{"main/t_is_not_null", storedMainColumns, storedLeaf("not null", "kind")},
			{"main/t_and", storedMainColumns, storedBoolean("and", kindIsCopiedFrom, storedLeaf("=", "to_kind", ask))},
			{"main/t_or", storedMainColumns, storedBoolean("or", kindIsCopiedFrom, storedLeaf("=", "to_kind", ask))},
			{"main/t_not", storedMainColumns, storedBoolean("not", kindIsCopiedFrom)},
			{"arrays/t_any_arr", storedMainColumns, storedLeaf("=", "kind", copiedFrom, other)},
			{"arrays/t_all_arr", storedMainColumns, storedLeaf("not in", "kind", copiedFrom, capturedNull)},
			{"arrays/t_long", storedMainColumns, storedLeaf("=", "kind", capturedText(strings.Repeat("x", 136)))},
			{"collations/t_c_eq", storedCollationsColumns, storedLeaf("=", "c_kind", capturedText("x"))},
			{"collations/t_c_in", storedCollationsColumns, storedLeaf("=", "c_kind", capturedText("x"), capturedText("y"))},
			{"collations/t_in_one", storedCollationsColumns, storedLeaf("=", "kind", capturedText("x"))},
			{"collations/t_text_cast", storedCollationsColumns, storedLeaf("=", "kind", capturedText("x"))},
			{"collations/t_any_one", storedCollationsColumns, storedLeaf("=", "kind", capturedText("x"))},
			{"collations/t_constraint", storedCollationsColumns, storedLeaf("=", "kind", capturedText("x"))},
			{"collations/t_nested", storedCollationsColumns, storedBoolean("not", storedBoolean("and",
				storedLeaf("=", "kind", capturedText("x")),
				storedBoolean("or", storedLeaf("null", "kind"), storedLeaf("not in", "kind", capturedText("y"), capturedNull))))},
			{"production/graph_tuples_question_revisions_inserted", storedProductionColumns, storedBoolean("and", kindIsCopiedFrom, storedLeaf("=", "to_kind", ask))},
		} {
			guard, refused := storedGuardOf(stored(t, row.from), row.columns)
			if refused != nil || !reflect.DeepEqual(guard, row.guard) {
				t.Errorf("%s: decoded %+v, refused %+v; want %+v", row.from, guard, refused, row.guard)
			}
		}
		// Production's inserted guard, as evaluate reads it: true for a copied_from ask tuple,
		// false for the ask migration's waits_on_person value tuple.
		inserted, refused := storedGuardOf(stored(t, "production/graph_tuples_question_revisions_inserted"), storedProductionColumns)
		if refused != nil {
			t.Fatalf("production's inserted guard refused: %+v", refused)
		}
		if truth := inserted.evaluate(map[string]guardValue{"kind": copiedFrom, "to_kind": ask}); truth != guardTrue {
			t.Errorf("production's inserted guard evaluates to %d for a copied_from ask tuple, want true", truth)
		}
		if truth := inserted.evaluate(map[string]guardValue{"kind": capturedText("waits_on_person"), "to_kind": capturedText("value")}); truth != guardFalse {
			t.Errorf("production's inserted guard evaluates to %d for a waits_on_person value tuple, want false", truth)
		}
	})

	t.Run("refused guards", func(t *testing.T) {
		t.Parallel()
		const eq = "main/t_eq"
		for _, row := range []struct {
			name, from string
			columns    []guardColumn
			// replace holds pairs of a substring of the capture and its replacement, each made once;
			// cut drops that many bytes from the end, and suffix is appended.
			replace []string
			cut     int
			suffix  string
			reason  storedReason
		}{
			{name: "a custom operator", from: "main/t_custom_op", reason: storedOperator},
			{name: "text >", from: "main/t_gt", reason: storedOperator},
			{name: "integer =", from: "collations/t_int", columns: storedCollationsColumns, reason: storedOperator},
			{name: "a FUNCEXPR beside a comparison", from: "main/t_func", reason: storedNode},
			{name: "a FUNCEXPR compared with", from: "main/t_130", reason: storedNode},
			{name: "a COLLATEEXPR", from: "main/t_collate", reason: storedNode},
			{name: "a RELABELTYPE of a cast column", from: "main/t_cast_col", reason: storedNode},
			{name: "a RELABELTYPE of a varchar constant", from: "collations/t_varchar_cast", columns: storedCollationsColumns, reason: storedNode},
			{name: "a RELABELTYPE of a varchar column", from: "collations/t_varchar_col", columns: storedCollationsColumns, reason: storedNode},
			{name: "a DISTINCTEXPR", from: "collations/t_before", columns: storedCollationsColumns, reason: storedNode},
			{name: "a CONST of type text[]", from: "arrays/t_any_const", reason: storedNode},
			{name: "a CONST on the left", from: "main/t_const_left", reason: storedNode},
			{name: "OLD in an update trigger", from: "main/t_upd", reason: storedColumn},
			{name: "OLD in production's changed trigger", from: "production/graph_tuples_question_revisions_changed", columns: storedProductionColumns, reason: storedColumn},
			{name: "OLD in production's deleted trigger", from: "production/graph_tuples_question_revisions_deleted", columns: storedProductionColumns, reason: storedColumn},
			{name: "an unknown node", from: eq, replace: []string{"{OPEXPR ", "{WINDOWFUNC "}, reason: storedNode},
			{name: "an unknown field", from: eq, replace: []string{":opno 98 ", ":opno 98 :opextra 0 "}, reason: storedField},
			{name: "reordered fields", from: eq, replace: []string{":opno 98 :opfuncid 67 ", ":opfuncid 67 :opno 98 "}, reason: storedField},
			{name: "a missing field", from: eq, replace: []string{" :opretset false", ""}, reason: storedField},
			{name: "a field after the last", from: eq, replace: []string{":varattnosyn 2 :location -1}", ":varattnosyn 2 :location -1 :varextra 0}"}, reason: storedField},
			{name: "a location other than -1", from: eq, replace: []string{":varattnosyn 2 :location -1}", ":varattnosyn 2 :location 7}"}, reason: storedField},
			{name: "truncated in a Datum", from: eq, cut: 30, reason: storedUnreadable},
			{name: "truncated before the last brace", from: eq, cut: 1, reason: storedUnreadable},
			{name: "text after the expression", from: eq, suffix: " {CONST}", reason: storedUnreadable},
			{name: "an integer not written as nodeToString writes it", from: eq, replace: []string{":opno 98 ", ":opno 098 "}, reason: storedUnreadable},
			{name: "a byte out of a signed char's range", from: eq, replace: []string{"0 0 0 99 ", "0 0 0 227 "}, reason: storedUnreadable},
			{name: "a 1-byte varlena header", from: eq, replace: []string{"15 [ 60 0 0 0 99 ", "12 [ 25 99 "}, reason: storedDatum},
			{name: "an odd varlena header", from: eq, replace: []string{"15 [ 60 0 0 0 ", "15 [ 61 0 0 0 "}, reason: storedDatum},
			{name: "a compressed varlena header", from: eq, replace: []string{"15 [ 60 0 0 0 ", "15 [ 62 0 0 0 "}, reason: storedDatum},
			{name: "fewer than four header bytes", from: "main/t_empty", replace: []string{"4 [ 16 0 0 0 ]", "3 [ 12 0 0 ]"}, reason: storedDatum},
			{name: "a header of another length", from: eq, replace: []string{"15 [ 60 0 0 0 ", "15 [ 64 0 0 0 "}, reason: storedDatum},
			{name: "more bytes than the length", from: eq, replace: []string{"111 109 ]", "111 109 109 ]"}, reason: storedDatum},
			{name: "a null constant with a Datum", from: "main/t_eq_null", replace: []string{":constvalue <>", ":constvalue 4 [ 16 0 0 0 ]"}, reason: storedDatum},
			{name: "invalid UTF-8", from: "main/t_special", replace: []string{"-61 -87 ", "-61 -61 "}, reason: storedText},
			{name: "a NUL byte", from: eq, replace: []string{"0 0 0 99 ", "0 0 0 0 "}, reason: storedText},
			{name: "a hashed IN", from: "main/t_in", replace: []string{":hashfuncid 0 ", ":hashfuncid 1234 "}, reason: storedOperator},
			{name: "a negated hash function", from: "main/t_in", replace: []string{":negfuncid 0 ", ":negfuncid 1234 "}, reason: storedOperator},
			{name: "= ALL", from: "main/t_in", replace: []string{":useOr true ", ":useOr false "}, reason: storedOperator},
			{name: "<> ANY", from: "main/t_not_in", replace: []string{":useOr false ", ":useOr true "}, reason: storedOperator},
			{name: "a multidimensional array", from: "main/t_in", replace: []string{":multidims false ", ":multidims true "}, reason: storedNode},
			{name: "an empty array", from: "collations/t_any_one", columns: storedCollationsColumns,
				replace: []string{":elements ({CONST :consttype 25 :consttypmod -1 :constcollid 100 :constlen -1 :constbyval false :constisnull false :location -1 :constvalue 5 [ 20 0 0 0 120 ]}) :multidims", ":elements <> :multidims"}, reason: storedNode},
			{name: "an empty parenthesized array", from: "collations/t_any_one", columns: storedCollationsColumns,
				replace: []string{":elements ({CONST :consttype 25 :consttypmod -1 :constcollid 100 :constlen -1 :constbyval false :constisnull false :location -1 :constvalue 5 [ 20 0 0 0 120 ]}) :multidims", ":elements () :multidims"}, reason: storedNode},
			{name: "an array of another type", from: "main/t_in", replace: []string{":array_typeid 1009 ", ":array_typeid 1015 "}, reason: storedType},
			{name: "an array of another element type", from: "main/t_in", replace: []string{":element_typeid 25 ", ":element_typeid 1043 "}, reason: storedType},
			{name: "an array of another collation", from: "main/t_in", replace: []string{":array_collid 100 ", ":array_collid 950 "}, reason: storedCollation},
			{name: "non-empty varnullingrels", from: eq, replace: []string{":varnullingrels (b) ", ":varnullingrels (b 1) "}, reason: storedColumn},
			{name: "an outer level's column", from: eq, replace: []string{":varlevelsup 0 ", ":varlevelsup 1 "}, reason: storedColumn},
			{name: "a RETURNING old or new", from: eq, replace: []string{":varreturningtype 0 ", ":varreturningtype 1 "}, reason: storedColumn},
			{name: "an attnum of no column", from: eq, replace: []string{":varattno 2 ", ":varattno 9 ", ":varattnosyn 2 ", ":varattnosyn 9 "}, reason: storedColumn},
			{name: "a varnosyn of another entry", from: eq, replace: []string{":varnosyn 2 ", ":varnosyn 3 "}, reason: storedColumn},
			{name: "a varattnosyn of another column", from: eq, replace: []string{":varattnosyn 2 ", ":varattnosyn 3 "}, reason: storedColumn},
			{name: "a generated column", from: eq, columns: storedColumnsWith(storedMainColumns, guardColumn{name: "kind", attnum: 2, typ: 25, typmod: -1, collation: 100, deterministic: true, generated: "s"}), reason: storedColumn},
			{name: "a VAR of another type", from: eq, replace: []string{":vartype 25 ", ":vartype 1043 "}, reason: storedType},
			{name: "a column of another type", from: eq, columns: storedColumnsWith(storedMainColumns, guardColumn{name: "kind", attnum: 2, typ: 1043, typmod: -1, collation: 100, deterministic: true}), reason: storedType},
			{name: "a column with a type modifier", from: eq, columns: storedColumnsWith(storedMainColumns, guardColumn{name: "kind", attnum: 2, typ: 25, typmod: 9, collation: 100, deterministic: true}), reason: storedType},
			{name: "a result of another type", from: eq, replace: []string{":opresulttype 16 ", ":opresulttype 25 "}, reason: storedType},
			{name: "a constant of another type", from: eq, replace: []string{":consttype 25 ", ":consttype 1043 "}, reason: storedType},
			{name: "a constant by value", from: eq, replace: []string{":constbyval false ", ":constbyval true "}, reason: storedType},
			{name: "a set-returning operator", from: eq, replace: []string{":opretset false ", ":opretset true "}, reason: storedOperator},
			{name: "a column of a nondeterministic collation", from: eq, columns: storedColumnsWith(storedMainColumns, guardColumn{name: "kind", attnum: 2, typ: 25, typmod: -1, collation: 100}), reason: storedCollation},
			{name: "a VAR under another collation than its column's", from: eq, columns: storedColumnsWith(storedMainColumns, guardColumn{name: "kind", attnum: 2, typ: 25, typmod: -1, collation: 950, deterministic: true}), reason: storedCollation},
			{name: "a comparison under another collation than its column's", from: eq, replace: []string{":inputcollid 100 ", ":inputcollid 950 "}, reason: storedCollation},
			{name: "an operator result with a collation", from: eq, replace: []string{":opcollid 0 ", ":opcollid 100 "}, reason: storedCollation},
			{name: "a constant of another collation", from: eq, replace: []string{":constcollid 100 ", ":constcollid 950 "}, reason: storedCollation},
			{name: "an unknown boolean operator", from: "main/t_and", replace: []string{":boolop and ", ":boolop xor "}, reason: storedOperator},
			{name: "a NOT of two arguments", from: "main/t_and", replace: []string{":boolop and ", ":boolop not "}, reason: storedNode},
			{name: "an AND of one argument", from: "main/t_not", replace: []string{":boolop not ", ":boolop and "}, reason: storedNode},
			{name: "an OR of one argument", from: "main/t_not", replace: []string{":boolop not ", ":boolop or "}, reason: storedNode},
			{name: "an unknown null test", from: "main/t_is_null", replace: []string{":nulltesttype 0 ", ":nulltesttype 2 "}, reason: storedOperator},
			{name: "a row null test", from: "main/t_is_null", replace: []string{":argisrow false ", ":argisrow true "}, reason: storedOperator},
			{name: "an empty text", reason: storedUnreadable},
		} {
			text := ""
			if row.from != "" {
				text = stored(t, row.from)
			}
			for i := 0; i+1 < len(row.replace); i += 2 {
				if !strings.Contains(text, row.replace[i]) {
					t.Fatalf("%s: %s holds no %q to replace", row.name, row.from, row.replace[i])
				}
				text = strings.Replace(text, row.replace[i], row.replace[i+1], 1)
			}
			text = text[:len(text)-row.cut] + row.suffix
			columns := row.columns
			if columns == nil {
				columns = storedMainColumns
			}
			guard, refused := storedGuardOf(text, columns)
			if refused == nil || refused.reason != row.reason {
				t.Errorf("%s: decoded %+v, refused %+v; want a refusal of class %d", row.name, guard, refused, row.reason)
			}
			entry := (&installedGuards{columns: columns}).compileTrigger("fixture_guard", 5, false, &text)
			if !strings.Contains(entry.why, "fixture_guard") {
				t.Errorf("%s: compilation must refuse naming fixture_guard, got %q", row.name, entry.why)
			}
		}
	})

	t.Run("triggers", func(t *testing.T) {
		t.Parallel()
		// A row INSERT trigger's compilation: what it refuses names the trigger, and a supported
		// guard compiles with its inputs.
		for _, row := range []struct {
			name, from string
			columns    []guardColumn
			mask       int32
			constraint bool
			refuses    bool
		}{
			{"t_and", "main/t_and", storedMainColumns, 5, false, false},
			{"t_gt", "main/t_gt", storedMainColumns, 5, false, true},
			{"t_upd", "main/t_upd", storedMainColumns, 5, false, true},
			{"t_unguarded", "main/t_unguarded", storedMainColumns, 5, false, true},
			{"t_instead", "main/t_eq", storedMainColumns, 64 | 4 | 1, false, true},
			{"t_constraint", "collations/t_constraint", storedCollationsColumns, 5, true, true},
		} {
			var qual *string
			if text := captured[row.from]; text != "" {
				qual = &text
			} else if _, ok := captured[row.from]; !ok {
				t.Fatalf("%s: no capture %s", row.name, row.from)
			}
			entry := (&installedGuards{columns: row.columns}).compileTrigger(row.name, row.mask, row.constraint, qual)
			switch {
			case row.refuses && !strings.Contains(entry.why, "trigger "+row.name+" "):
				t.Errorf("%s: compiled with why %q, want a refusal naming the trigger", row.name, entry.why)
			case !row.refuses && (entry.why != "" || !reflect.DeepEqual(entry.inputs, []string{"kind", "to_kind"})):
				t.Errorf("%s: compiled with why %q and inputs %q, want the guard's inputs kind and to_kind", row.name, entry.why, entry.inputs)
			}
		}
	})

	t.Run("defaults", func(t *testing.T) {
		t.Parallel()
		// The adbin capture's columns a to i: text under the default collation, but i, under "C"
		// (950), whose default constant still holds the default collation. d has no pg_attrdef row.
		var columns []guardColumn
		for i, name := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i"} {
			column := storedTextColumn(name, int32(i+1))
			if name == "i" {
				column.collation = 950
			}
			if text, ok := captured["adbin/"+name]; !ok {
				t.Fatalf("no capture adbin/%s", name)
			} else if text != "" {
				column.stored = &text
			}
			columns = append(columns, column)
		}
		g := &installedGuards{columns: columns, defaultValues: map[int]guardReading{}}
		for i, want := range []struct {
			known bool
			value guardValue
		}{
			{true, capturedText("waits_on_person")}, {true, capturedText("x")}, {true, capturedText("")},
			{true, capturedNull}, {false, guardValue{}}, {false, guardValue{}}, {false, guardValue{}},
			{false, guardValue{}}, {true, capturedText("y")},
		} {
			for range 2 { // the second read is the call's cached one
				if reading := g.defaultOf(i); reading.known != want.known || reading.value != want.value {
					t.Errorf("the default of %s reads %+v, want known %v, %+v", columns[i].name, reading, want.known, want.value)
				}
			}
		}
		for _, row := range []struct {
			from    string
			replace []string
			reason  storedReason
		}{
			{"adbin/e", nil, storedNode},
			{"adbin/f", nil, storedNode},
			{"adbin/g", nil, storedNode},
			{"adbin/h", nil, storedNode},
			{"adbin/b", []string{":constisnull false ", ":constisnull true ", ":constvalue 5 [ 20 0 0 0 120 ]", ":constvalue <>"}, storedDatum},
			{"adbin/a", []string{"19 [ 76 0 0 0 ", "19 [ 77 0 0 0 "}, storedDatum},
			{"adbin/a", []string{":consttype 25 ", ":consttype 1043 "}, storedType},
			{"adbin/a", []string{":location -1 ", ":location -1 :constextra 0 "}, storedField},
		} {
			text := stored(t, row.from)
			for i := 0; i+1 < len(row.replace); i += 2 {
				if !strings.Contains(text, row.replace[i]) {
					t.Fatalf("%s holds no %q to replace", row.from, row.replace[i])
				}
				text = strings.Replace(text, row.replace[i], row.replace[i+1], 1)
			}
			if value, refused := storedDefaultOf(text); refused == nil || refused.reason != row.reason {
				t.Errorf("%s with %q: read %+v, refused %+v; want a refusal of class %d", row.from, row.replace, value, refused, row.reason)
			}
		}
	})
}
