// Package checkwords holds an enumeration check of a test's database to the words of the Go code.
package checkwords

import (
	"context"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

type rowQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

// Words is what the Go code says of an enumeration check: the words it writes, the words the
// check keeps that no Go code writes, how many words the check keeps that neither names (a
// retired word the previous release still writes while a release rolls), whether the column
// takes null, and whether the check joins another clause to its words.
type Words struct {
	Go         []string
	Reserved   []string
	Retired    int
	AllowsNull bool
	HasClause  bool
}

// Hold fails t unless the enumeration check id of db, named <table>.<constraint>, admits the words
// of Go and of Reserved and, beyond them, exactly Retired others.
func Hold(t testing.TB, db rowQuerier, id string, words Words) {
	t.Helper()
	table, constraint, _ := strings.Cut(id, ".")
	var definition string
	if err := db.QueryRow(t.Context(), `
		select pg_get_constraintdef(oid) from pg_constraint
		where contype = 'c' and conrelid = ('public.' || quote_ident($1))::regclass and conname = $2
	`, table, constraint).Scan(&definition); err != nil {
		t.Fatalf("%s: read constraint: %v", id, err)
	}
	column, parsed, ok := parseCheckWords(definition, words.HasClause)
	if !ok {
		t.Fatalf("%s: cannot parse enumeration definition %q", id, definition)
	}
	var nullable bool
	if err := db.QueryRow(t.Context(), `
		select not attnotnull from pg_attribute
		where attrelid = ('public.' || quote_ident($1))::regclass and attname = $2
	`, table, column).Scan(&nullable); err != nil {
		t.Fatalf("%s: read nullability of %s: %v", id, column, err)
	}
	if nullable != words.AllowsNull {
		t.Errorf("%s: allows NULL: postgres=%t go=%t", id, nullable, words.AllowsNull)
	}
	want := make(map[string]bool)
	for _, value := range words.Go {
		want[value] = true
	}
	for _, value := range words.Reserved {
		if want[value] {
			t.Errorf("%s: reserved value %q is now in Go", id, value)
		}
		want[value] = true
	}
	for _, value := range slices.Sorted(maps.Keys(want)) {
		if !slices.Contains(parsed, value) {
			t.Errorf("%s: Go or reserved value %q is missing from Postgres", id, value)
		}
	}
	var unnamed []string
	for _, value := range parsed {
		if !want[value] {
			unnamed = append(unnamed, value)
		}
	}
	if len(unnamed) != words.Retired {
		t.Errorf("%s: Postgres values %q are missing from Go and reserved values, and the check has %d retired values", id, unnamed, words.Retired)
	}
}

var (
	checkWord = regexp.MustCompile(`^'((?:[^']|'')*)'::text$`)
	wordCheck = regexp.MustCompile(`^\(([a-z_][a-z_0-9]*) (?:= ANY \(ARRAY\[(.*)\]\)|<@ ARRAY\[(.*)\]|= ('.*'::text))\)$`)
	nullCheck = regexp.MustCompile(`^\(\(([a-z_][a-z_0-9]*) IS NULL\) OR (.*)\)$`)
)

func parseCheckWords(definition string, hasClause bool) (column string, values []string, ok bool) {
	definition = strings.TrimSuffix(definition, " NOT VALID")
	if !strings.HasPrefix(definition, "CHECK (") || !strings.HasSuffix(definition, ")") {
		return "", nil, false
	}
	expr := definition[len("CHECK (") : len(definition)-1]
	var nullColumn string
	if match := nullCheck.FindStringSubmatch(expr); match != nil {
		nullColumn, expr = match[1], match[2]
	}
	if hasClause {
		if !strings.HasPrefix(expr, "(") || !strings.HasSuffix(expr, ")") {
			return "", nil, false
		}
		first, _, found := strings.Cut(expr[1:len(expr)-1], ") AND ")
		if !found {
			return "", nil, false
		}
		expr = first + ")"
	}
	match := wordCheck.FindStringSubmatch(expr)
	if match == nil || nullColumn != "" && match[1] != nullColumn {
		return "", nil, false
	}
	list := match[2] + match[3] + match[4]
	for _, literal := range strings.Split(list, ", ") {
		word := checkWord.FindStringSubmatch(literal)
		if word == nil {
			return "", nil, false
		}
		values = append(values, strings.ReplaceAll(word[1], "''", "'"))
	}
	return match[1], values, true
}
