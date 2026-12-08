package pgmigrate

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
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

// storedCaptures reads every row of each tgqual or adbin result set of the captures under
// testdata/stored_nodes, keyed by the capture's name and the row's first column, "main/t_eq": its
// last column, of an unaligned row (field separator " ||| ") or an aligned one (" | "), which is
// the stored node string, "" where psql printed SQL NULL. Every capture file there must be one of
// storedCaptureFiles, and each result set must hold the rows its footer counts, so no captured row
// goes unread.
func storedCaptures(t *testing.T) map[string]string {
	t.Helper()
	names := make(map[string]string, len(storedCaptureFiles))
	for capture, file := range storedCaptureFiles {
		names[file] = capture
	}
	paths, err := filepath.Glob(filepath.Join("testdata", "stored_nodes", "*.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != len(storedCaptureFiles) {
		t.Fatalf("testdata/stored_nodes holds the captures %q, where storedCaptureFiles names %d", paths, len(storedCaptureFiles))
	}
	captured := map[string]string{}
	for _, path := range paths {
		capture, named := names[filepath.Base(path)]
		if !named {
			t.Fatalf("the capture %s is not one of storedCaptureFiles, so none of its rows has an expectation", path)
		}
		text, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read the capture %s: %v", path, err)
		}
		rows, reading := 0, false
		for _, line := range strings.Split(string(text), "\n") {
			separator := " ||| "
			if !strings.Contains(line, separator) {
				separator = " | "
			}
			fields := strings.Split(line, separator)
			last := strings.TrimSpace(fields[len(fields)-1])
			switch {
			case !reading:
				reading, rows = len(fields) > 1 && (last == "tgqual" || last == "adbin"), 0
			case strings.HasPrefix(line, "("):
				if line != fmt.Sprintf("(%d rows)", rows) && (rows != 1 || line != "(1 row)") {
					t.Fatalf("%s: a result set of %d rows ends %q", path, rows, line)
				}
				reading = false
			case len(fields) > 1:
				key := capture + "/" + strings.TrimSpace(fields[0])
				if _, again := captured[key]; again {
					t.Fatalf("%s: the row %s is captured twice", path, key)
				}
				captured[key] = last
				rows++
			}
		}
		if reading {
			t.Fatalf("%s: a result set has no footer", path)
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
	// storedCaptureColumns are the columns each tgqual capture's guards read against.
	storedCaptureColumns = map[string][]guardColumn{
		"main":       storedMainColumns,
		"arrays":     storedMainColumns,
		"collations": storedCollationsColumns,
		"production": storedProductionColumns,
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

// capturedGuard is what one captured tgqual row must read as: guard, where reason is 0; a refusal
// of class reason otherwise; and, where unguarded, no stored condition at all (psql's SQL NULL),
// which a trigger's compilation refuses as running for every row.
type capturedGuard struct {
	guard     insertGuard
	reason    storedReason
	unguarded bool
}

// capturedDefault is what one captured adbin row must read as for an insert that leaves its
// column out: known and value, and for a present default the reader does not take, the class of
// its refusal. A column pg_attrdef holds no row for (psql's SQL NULL) reads as SQL NULL.
type capturedDefault struct {
	known  bool
	value  guardValue
	reason storedReason
}

// Every row each capture holds has an expectation here, and a captured row with none fails, as
// does an expectation of no captured row. Each stored WHEN condition PostgreSQL 18.7 wrote for a
// supported guard decodes to the insertGuard evaluate takes, VARs resolved by attnum against the
// capture's columns, and a row INSERT trigger holding it compiles with the guard's inputs; each
// captured form outside the supported language and value domain refuses with its class of reason,
// and the trigger holding it refuses naming the trigger. Each stored default decodes to the value
// an omitted column takes, or refuses with its class. The checks read behaviour only: the decoded
// guard or value, the refusal's class and the trigger's name, never a refusal's words. No
// database.
func TestTheTriggerQualReaderDecodesEveryCapturedGuard(t *testing.T) {
	t.Parallel()
	captured := storedCaptures(t)
	copiedFrom, ask, other, x := capturedText("copied_from"), capturedText("ask"), capturedText("other"), capturedText("x")
	kindIsCopiedFrom := storedLeaf("=", "kind", copiedFrom)
	decodes := func(guard insertGuard) capturedGuard { return capturedGuard{guard: guard} }
	refuses := func(reason storedReason) capturedGuard { return capturedGuard{reason: reason} }
	guards := map[string]capturedGuard{}
	for _, row := range []struct {
		from string
		want capturedGuard
	}{
		{"main/t_130", refuses(storedNode)},
		{"main/t_and", decodes(storedBoolean("and", kindIsCopiedFrom, storedLeaf("=", "to_kind", ask)))},
		{"main/t_cast_col", refuses(storedNode)},
		{"main/t_collate", refuses(storedNode)},
		{"main/t_const_left", refuses(storedNode)},
		{"main/t_custom_op", refuses(storedOperator)},
		{"main/t_empty", decodes(storedLeaf("=", "kind", capturedText("")))},
		{"main/t_eq", decodes(kindIsCopiedFrom)},
		{"main/t_eq_null", decodes(storedLeaf("=", "kind", capturedNull))},
		{"main/t_func", refuses(storedNode)},
		{"main/t_gt", refuses(storedOperator)},
		{"main/t_in", decodes(storedLeaf("=", "kind", copiedFrom, other))},
		{"main/t_in_null", decodes(storedLeaf("=", "kind", copiedFrom, capturedNull))},
		{"main/t_is_not_null", decodes(storedLeaf("not null", "kind"))},
		{"main/t_is_null", decodes(storedLeaf("null", "kind"))},
		{"main/t_ne", decodes(storedLeaf("<>", "kind", copiedFrom))},
		{"main/t_not", decodes(storedBoolean("not", kindIsCopiedFrom))},
		{"main/t_not_in", decodes(storedLeaf("not in", "kind", copiedFrom, other))},
		{"main/t_not_in_null", decodes(storedLeaf("not in", "kind", capturedNull, copiedFrom))},
		{"main/t_or", decodes(storedBoolean("or", kindIsCopiedFrom, storedLeaf("=", "to_kind", ask)))},
		{"main/t_special", decodes(storedLeaf("=", "kind", capturedText("a b\\c\nd\"'\u00e9")))},
		{"main/t_unguarded", capturedGuard{unguarded: true}},
		{"main/t_upd", refuses(storedColumn)},
		{"arrays/t_all_arr", decodes(storedLeaf("not in", "kind", copiedFrom, capturedNull))},
		{"arrays/t_any_arr", decodes(storedLeaf("=", "kind", copiedFrom, other))},
		{"arrays/t_any_const", refuses(storedNode)},
		{"arrays/t_long", decodes(storedLeaf("=", "kind", capturedText(strings.Repeat("x", 136))))},
		{"collations/t_any_one", decodes(storedLeaf("=", "kind", x))},
		{"collations/t_before", refuses(storedNode)},
		{"collations/t_c_eq", decodes(storedLeaf("=", "c_kind", x))},
		{"collations/t_c_in", decodes(storedLeaf("=", "c_kind", x, capturedText("y")))},
		{"collations/t_constraint", decodes(storedLeaf("=", "kind", x))},
		{"collations/t_in_one", decodes(storedLeaf("=", "kind", x))},
		{"collations/t_int", refuses(storedOperator)},
		{"collations/t_nested", decodes(storedBoolean("not", storedBoolean("and", storedLeaf("=", "kind", x),
			storedBoolean("or", storedLeaf("null", "kind"), storedLeaf("not in", "kind", capturedText("y"), capturedNull)))))},
		{"collations/t_text_cast", decodes(storedLeaf("=", "kind", x))},
		{"collations/t_varchar_cast", refuses(storedNode)},
		{"collations/t_varchar_col", refuses(storedNode)},
		{"production/graph_tuples_question_revisions_changed", refuses(storedColumn)},
		{"production/graph_tuples_question_revisions_deleted", refuses(storedColumn)},
		{"production/graph_tuples_question_revisions_inserted", decodes(storedBoolean("and", kindIsCopiedFrom, storedLeaf("=", "to_kind", ask)))},
	} {
		if _, again := guards[row.from]; again {
			t.Fatalf("%s holds two expectations", row.from)
		}
		guards[row.from] = row.want
	}
	// The adbin capture's columns a to i are text under the default collation, but i, under "C"
	// (950), whose default constant still holds the default collation. d has no pg_attrdef row.
	defaults := map[string]capturedDefault{
		"adbin/a": {known: true, value: capturedText("waits_on_person")},
		"adbin/b": {known: true, value: x},
		"adbin/c": {known: true, value: capturedText("")},
		"adbin/d": {known: true, value: capturedNull},
		"adbin/e": {reason: storedNode},
		"adbin/f": {reason: storedNode},
		"adbin/g": {reason: storedNode},
		"adbin/h": {reason: storedNode},
		"adbin/i": {known: true, value: capturedText("y")},
	}
	for _, from := range slices.Sorted(maps.Keys(captured)) {
		text := captured[from]
		capture, name, _ := strings.Cut(from, "/")
		if want, ok := defaults[from]; ok {
			column := storedTextColumn(name, 1)
			if name == "i" {
				column.collation = 950
			}
			if text != "" {
				column.stored = &text
				value, refused := storedDefaultOf(text)
				switch {
				case want.reason == 0 && (refused != nil || value != want.value):
					t.Errorf("%s: read %+v, refused %+v; want %+v", from, value, refused, want.value)
				case want.reason != 0 && (refused == nil || refused.reason != want.reason):
					t.Errorf("%s: read %+v, refused %+v; want a refusal of class %d", from, value, refused, want.reason)
				}
			}
			g := &installedGuards{columns: []guardColumn{column}, defaultValues: map[int]guardReading{}}
			for range 2 { // the second read is the call's cached one
				if reading := g.defaultOf(0); reading.known != want.known || reading.value != want.value {
					t.Errorf("%s: the default reads %+v, want known %v, %+v", from, reading, want.known, want.value)
				}
			}
			continue
		}
		want, ok := guards[from]
		columns, read := storedCaptureColumns[capture]
		switch {
		case !ok:
			t.Errorf("%s: a captured row with no expectation", from)
			continue
		case !read:
			t.Errorf("%s: a capture with no columns its guards read against", from)
			continue
		case want.unguarded:
			if text != "" {
				t.Errorf("%s: captured %q, where the expectation holds no WHEN condition", from, text)
			}
			if entry := (&installedGuards{columns: columns}).compileTrigger(name, 5, false, nil); !strings.Contains(entry.why, "trigger "+name+" ") {
				t.Errorf("%s: compiled with why %q, want a refusal naming the trigger", from, entry.why)
			}
			continue
		case text == "":
			t.Errorf("%s: captured no WHEN condition, where the expectation reads one", from)
			continue
		}
		guard, refused := storedGuardOf(text, columns)
		entry := (&installedGuards{columns: columns}).compileTrigger(name, 5, false, &text)
		if want.reason == 0 {
			if refused != nil || !reflect.DeepEqual(guard, want.guard) {
				t.Errorf("%s: decoded %+v, refused %+v; want %+v", from, guard, refused, want.guard)
			}
			if entry.why != "" || !reflect.DeepEqual(entry.inputs, want.guard.columns(nil)) {
				t.Errorf("%s: compiled with why %q and inputs %q, want the guard's inputs", from, entry.why, entry.inputs)
			}
			continue
		}
		if refused == nil || refused.reason != want.reason {
			t.Errorf("%s: decoded %+v, refused %+v; want a refusal of class %d", from, guard, refused, want.reason)
		}
		if !strings.Contains(entry.why, "trigger "+name+" ") {
			t.Errorf("%s: compiled with why %q, want a refusal naming the trigger", from, entry.why)
		}
	}
	for _, expected := range [][]string{slices.Collect(maps.Keys(guards)), slices.Collect(maps.Keys(defaults))} {
		for _, from := range expected {
			if _, ok := captured[from]; !ok {
				t.Errorf("%s: an expectation of no captured row", from)
			}
		}
	}

	// Production's inserted guard, as evaluate reads it: true for a copied_from ask tuple, false
	// for the ask migration's waits_on_person value tuple.
	inserted, refused := storedGuardOf(captured["production/graph_tuples_question_revisions_inserted"], storedProductionColumns)
	if refused != nil {
		t.Fatalf("production's inserted guard refused: %+v", refused)
	}
	if truth := inserted.evaluate(map[string]guardValue{"kind": copiedFrom, "to_kind": ask}); truth != guardTrue {
		t.Errorf("production's inserted guard evaluates to %d for a copied_from ask tuple, want true", truth)
	}
	if truth := inserted.evaluate(map[string]guardValue{"kind": capturedText("waits_on_person"), "to_kind": capturedText("value")}); truth != guardFalse {
		t.Errorf("production's inserted guard evaluates to %d for a waits_on_person value tuple, want false", truth)
	}
}

// Controls built from captured rows by one change each (replace, cut or suffix), or read against
// changed column facts: each form outside what the reader takes (an unknown node or field,
// reordered, missing or extra fields, a type modifier, another type or collation, an unknown Datum
// header or length, a non-canonical integer, truncated or trailing text) refuses with its class of
// reason, and a row INSERT trigger holding it refuses naming the trigger. A trigger's own facts, an
// INSTEAD OF mask and a constraint trigger, refuse a captured guard the reader takes, and a changed
// stored default refuses with its class. The checks read behaviour only, never a refusal's words.
// No database.
func TestTheTriggerQualReaderRefusesAnUnknownNodeOrField(t *testing.T) {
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
	// changed is the capture from with each pair of replace (a substring of it and its
	// replacement) made once, cut bytes dropped from its end and suffix appended.
	changed := func(t *testing.T, from string, replace []string, cut int, suffix string) string {
		t.Helper()
		text := ""
		if from != "" {
			text = stored(t, from)
		}
		for i := 0; i+1 < len(replace); i += 2 {
			if !strings.Contains(text, replace[i]) {
				t.Fatalf("%s holds no %q to replace", from, replace[i])
			}
			text = strings.Replace(text, replace[i], replace[i+1], 1)
		}
		return text[:len(text)-cut] + suffix
	}

	t.Run("guards", func(t *testing.T) {
		t.Parallel()
		const eq = "main/t_eq"
		for _, row := range []struct {
			name, from string
			columns    []guardColumn
			replace    []string
			cut        int
			suffix     string
			reason     storedReason
		}{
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
			{name: "a VAR with a type modifier", from: eq, replace: []string{":vartypmod -1 ", ":vartypmod 9 "}, reason: storedType},
			{name: "a column of another type", from: eq, columns: storedColumnsWith(storedMainColumns, guardColumn{name: "kind", attnum: 2, typ: 1043, typmod: -1, collation: 100, deterministic: true}), reason: storedType},
			{name: "a column with a type modifier", from: eq, columns: storedColumnsWith(storedMainColumns, guardColumn{name: "kind", attnum: 2, typ: 25, typmod: 9, collation: 100, deterministic: true}), reason: storedType},
			{name: "a result of another type", from: eq, replace: []string{":opresulttype 16 ", ":opresulttype 25 "}, reason: storedType},
			{name: "a constant of another type", from: eq, replace: []string{":consttype 25 ", ":consttype 1043 "}, reason: storedType},
			{name: "a constant with a type modifier", from: eq, replace: []string{":consttypmod -1 ", ":consttypmod 9 "}, reason: storedType},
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
			text := changed(t, row.from, row.replace, row.cut, row.suffix)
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
		// A row INSERT trigger's own facts refuse a guard the reader takes, naming the trigger:
		// an INSTEAD OF mask, and a constraint trigger, which the census does not prove.
		for _, row := range []struct {
			name, from string
			columns    []guardColumn
			mask       int32
			constraint bool
		}{
			{"t_instead", "main/t_eq", storedMainColumns, 64 | 4 | 1, false},
			{"t_constraint", "collations/t_constraint", storedCollationsColumns, 5, true},
		} {
			qual := stored(t, row.from)
			entry := (&installedGuards{columns: row.columns}).compileTrigger(row.name, row.mask, row.constraint, &qual)
			if !strings.Contains(entry.why, "trigger "+row.name+" ") {
				t.Errorf("%s: compiled with why %q, want a refusal naming the trigger", row.name, entry.why)
			}
		}
	})

	t.Run("defaults", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			from    string
			replace []string
			reason  storedReason
		}{
			{"adbin/b", []string{":constisnull false ", ":constisnull true ", ":constvalue 5 [ 20 0 0 0 120 ]", ":constvalue <>"}, storedDatum},
			{"adbin/a", []string{"19 [ 76 0 0 0 ", "19 [ 77 0 0 0 "}, storedDatum},
			{"adbin/a", []string{":consttype 25 ", ":consttype 1043 "}, storedType},
			{"adbin/a", []string{":location -1 ", ":location -1 :constextra 0 "}, storedField},
		} {
			text := changed(t, row.from, row.replace, 0, "")
			if value, refused := storedDefaultOf(text); refused == nil || refused.reason != row.reason {
				t.Errorf("%s with %q: read %+v, refused %+v; want a refusal of class %d", row.from, row.replace, value, refused, row.reason)
			}
		}
	})
}
