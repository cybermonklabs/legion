package tables_test

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/tables/catalogstore"
	"github.com/sjawhar/envoy/internal/testwait"
	pgquery "github.com/wasilibs/go-pgquery"
)

var captureCatalog = flag.Bool("capture", false, "replace the catalog fixtures with a freshly migrated test database's catalog")

const catalogFixtures = "testdata/catalog"

var capturedFunctions = []struct{ name, language string }{
	{"delivery_pull_requests_changed", "plpgsql"},
	{"delivery_change_log", "plpgsql"},
	{"events_session_title", "plpgsql"},
	{"issues_open_notify", "plpgsql"},
	{"ask_search_suffix", "sql"},
}

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

func TestCaptureCatalogFixtures(t *testing.T) {
	if *captureCatalog {
		captureCatalogFixtures(t)
		return
	}
	checkCatalogFixtures(t)
}

func captureCatalogFixtures(t *testing.T) {
	t.Helper()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatalf("-capture requires %s", storetest.DatabaseURLEnv)
	}
	db := storetest.Open(t).Pool
	ctx := testwait.Context(t)
	tables, err := catalogstore.ReadTables(ctx, db)
	if err != nil || len(tables) == 0 {
		t.Fatalf("read catalog tables: %d rows, error %v", len(tables), err)
	}
	triggers, err := catalogstore.ReadTriggers(ctx, db)
	if err != nil || len(triggers) == 0 {
		t.Fatalf("read catalog triggers: %d rows, error %v", len(triggers), err)
	}
	functions, err := catalogstore.ReadFunctions(ctx, db)
	if err != nil || len(functions) == 0 {
		t.Fatalf("read catalog functions: %d rows, error %v", len(functions), err)
	}

	definitions := make([]string, len(capturedFunctions))
	bodies := make([]string, len(capturedFunctions))
	for i, want := range capturedFunctions {
		var oid uint32
		for _, fn := range functions {
			if fn.Name != want.name || fn.Language != want.language {
				continue
			}
			if oid != 0 {
				t.Fatalf("multiple %s functions named %s", want.language, want.name)
			}
			oid = fn.OID
		}
		if oid == 0 {
			t.Fatalf("no %s function named %s", want.language, want.name)
		}
		definition, err := catalogstore.ReadFunctionDefinition(ctx, db, oid)
		if err != nil || strings.TrimSpace(definition) == "" {
			t.Fatalf("read definition of %s: %q, error %v", want.name, definition, err)
		}
		definitions[i] = definition
		if want.language == "plpgsql" {
			bodies[i], err = pgquery.ParsePlPgSqlToJSON(definition)
			if err != nil {
				t.Fatalf("parse the PL/pgSQL body of %s: %v", want.name, err)
			}
			checkPLpgSQL(t, want.name, []byte(bodies[i]))
		}
	}

	tableRows := make([][]string, 0, len(tables))
	for _, row := range tables {
		tableRows = append(tableRows, []string{row.Name, row.Parent})
	}
	triggerRows := make([][]string, 0, len(triggers))
	for _, row := range triggers {
		triggerRows = append(triggerRows, []string{row.Table, row.Name, row.Function, row.Timing,
			strings.Join(row.Events, ","), strconv.FormatBool(row.Constraint), strconv.FormatBool(row.Deferrable)})
	}
	functionRows := make([][]string, 0, len(functions))
	for _, row := range functions {
		functionRows = append(functionRows, []string{row.Name, row.Language})
	}
	writeCatalogTSV(t, "tables.tsv", tableRows)
	writeCatalogTSV(t, "triggers.tsv", triggerRows)
	writeCatalogTSV(t, "functions.tsv", functionRows)
	for i, fn := range capturedFunctions {
		writeCatalogFixture(t, "functions/"+fn.name+".sql", []byte(definitions[i]))
		if bodies[i] != "" {
			writeCatalogFixture(t, "plpgsql/"+fn.name+".json", []byte(bodies[i]+"\n"))
		}
	}
	t.Logf("captured %d tables, %d triggers, %d functions and %d function definitions", len(tables), len(triggers), len(functions), len(definitions))
}

func checkCatalogFixtures(t *testing.T) {
	t.Helper()
	readCatalogTSV(t, "tables.tsv", 2, 1)
	triggers := readCatalogTSV(t, "triggers.tsv", 7, 7)
	for _, trigger := range triggers {
		switch trigger[3] {
		case "before", "after", "instead of":
		default:
			t.Errorf("triggers.tsv: %s has invalid timing %q", trigger[1], trigger[3])
		}
		for _, event := range strings.Split(trigger[4], ",") {
			switch event {
			case "insert", "update", "delete", "truncate":
			default:
				t.Errorf("triggers.tsv: %s has invalid event %q", trigger[1], event)
			}
		}
		for _, value := range trigger[5:] {
			if _, err := strconv.ParseBool(value); err != nil {
				t.Errorf("triggers.tsv: %s: %v", trigger[1], err)
			}
		}
	}
	functions := readCatalogTSV(t, "functions.tsv", 2, 2)
	for _, fn := range capturedFunctions {
		found := false
		for _, row := range functions {
			if row[0] == fn.name && row[1] == fn.language {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("functions.tsv: missing %s function %s", fn.language, fn.name)
		}
		name := "functions/" + fn.name + ".sql"
		parsed, err := pgquery.Parse(string(readCatalogFixture(t, name)))
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		if len(parsed.Stmts) != 1 || parsed.Stmts[0].Stmt.GetCreateFunctionStmt() == nil {
			t.Fatalf("%s: expected one CREATE FUNCTION statement", name)
		}
		if fn.language == "plpgsql" {
			name := "plpgsql/" + fn.name + ".json"
			checkPLpgSQL(t, name, readCatalogFixture(t, name))
		}
	}
}

func checkPLpgSQL(t *testing.T, name string, data []byte) {
	t.Helper()
	var tree []struct {
		Function map[string]json.RawMessage `json:"PLpgSQL_function"`
	}
	if err := json.Unmarshal(data, &tree); err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	if len(tree) != 1 || len(tree[0].Function) == 0 {
		t.Fatalf("%s: expected one nonempty PLpgSQL_function node", name)
	}
}

func readCatalogTSV(t *testing.T, name string, fields, required int) [][]string {
	t.Helper()
	r := csv.NewReader(bytes.NewReader(readCatalogFixture(t, name)))
	r.Comma = '\t'
	r.FieldsPerRecord = fields
	rows, err := r.ReadAll()
	if err != nil || len(rows) == 0 {
		t.Fatalf("read %s: %d rows, error %v", name, len(rows), err)
	}
	for i, row := range rows {
		for j, field := range row[:required] {
			if field == "" {
				t.Errorf("%s: row %d field %d is empty", name, i+1, j+1)
			}
		}
	}
	return rows
}

func readCatalogFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(catalogFixtures, name))
	if err != nil {
		t.Fatal(err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		t.Fatalf("%s is empty", name)
	}
	return data
}

func writeCatalogTSV(t *testing.T, name string, rows [][]string) {
	t.Helper()
	var data bytes.Buffer
	w := csv.NewWriter(&data)
	w.Comma = '\t'
	if err := w.WriteAll(rows); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	writeCatalogFixture(t, name, data.Bytes())
}

func writeCatalogFixture(t *testing.T, name string, data []byte) {
	t.Helper()
	file := filepath.Join(catalogFixtures, name)
	if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, data, 0644); err != nil {
		t.Fatal(err)
	}
}
