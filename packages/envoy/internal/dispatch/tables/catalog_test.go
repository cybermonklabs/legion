package tables_test

//ci:reads .dispatch/architecture/** The catalog checks load the table records and the architecture notes through tables.Load.
//ci:reads packages/envoy/internal/dispatch/tables/baseline/functions.txt The function write check reads the function ownership baseline.
//ci:reads packages/envoy/sqlcheck/builtins.txt The catalog function inventory test compares this file with PostgreSQL.

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/internal/dispatch/tables/catalogstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEveryTableHasOneRecord(t *testing.T) {
	for _, tc := range []struct {
		name      string
		live      []catalogstore.Table
		records   map[string]tables.Record
		wantError string
	}{
		{"missing record", []catalogstore.Table{{Name: "live"}}, nil, "tables without records: live"},
		{"record without table", nil, map[string]tables.Record{"gone": {Table: "gone"}}, "records without tables: gone"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantError(t, checkTableRecords(tc.live, tc.records), tc.wantError)
		})
	}
	t.Run("migrated schema", func(t *testing.T) {
		db := storetest.Open(t)
		live, err := catalogstore.ReadTables(testwait.Context(t), db.Pool)
		if err != nil {
			t.Fatal(err)
		}
		if err := checkTableRecords(live, loadRecords(t).Records); err != nil {
			t.Fatal(err)
		}
	})
}

func checkTableRecords(live []catalogstore.Table, recorded map[string]tables.Record) error {
	seen := make(map[string]bool, len(live))
	var missing, extra []string
	for _, table := range live {
		seen[table.Name] = true
		if _, ok := recorded[table.Name]; !ok {
			missing = append(missing, table.Name)
		}
	}
	for name := range recorded {
		if !seen[name] {
			extra = append(extra, name)
		}
	}
	return inventoryErrors("tables without records", missing, "records without tables", extra)
}

func TestEveryFunctionHasOneOwner(t *testing.T) {
	t.Run("missing owner", func(t *testing.T) {
		live := []catalogstore.Function{{Name: "record_entry", Language: "plpgsql"}, {Name: "extension", Language: "c"}}
		wantError(t, checkFunctionOwners(live, nil), "functions without owner files: record_entry")
	})
	t.Run("two owners", func(t *testing.T) {
		_, err := tables.ReadFunctionOwners(fstest.MapFS{
			"alpha.yaml": {Data: []byte("owner: alpha\nfunctions: [record_entry]\n")},
			"beta.yaml":  {Data: []byte("owner: beta\nfunctions: [record_entry]\n")},
		})
		wantError(t, err, `owners/beta.yaml: function "record_entry" is already named in owners/alpha.yaml`)
	})
	t.Run("migrated schema", func(t *testing.T) {
		db := storetest.Open(t)
		live, err := catalogstore.ReadFunctions(testwait.Context(t), db.Pool)
		if err != nil {
			t.Fatal(err)
		}
		if err := checkFunctionOwners(live, loadRecords(t).FunctionOwners); err != nil {
			t.Fatal(err)
		}
	})
}

func checkFunctionOwners(live []catalogstore.Function, owners map[string]string) error {
	seen := make(map[string]bool)
	var missing, extra []string
	for _, fn := range live {
		if !fn.HasSQLBody() || seen[fn.Name] {
			continue
		}
		seen[fn.Name] = true
		if owners[fn.Name] == "" {
			missing = append(missing, fn.Name)
		}
	}
	for name := range owners {
		if !seen[name] {
			extra = append(extra, name)
		}
	}
	return inventoryErrors("functions without owner files", missing, "owner entries without SQL functions", extra)
}

func inventoryErrors(missingLabel string, missing []string, extraLabel string, extra []string) error {
	var errs []error
	if len(missing) > 0 {
		slices.Sort(missing)
		errs = append(errs, fmt.Errorf("%s: %s", missingLabel, strings.Join(missing, ", ")))
	}
	if len(extra) > 0 {
		slices.Sort(extra)
		errs = append(errs, fmt.Errorf("%s: %s", extraLabel, strings.Join(extra, ", ")))
	}
	return errors.Join(errs...)
}

func TestEveryTriggerAndNotifyIsRecorded(t *testing.T) {
	schema := readMigratedSchema(t)
	set := loadRecords(t)
	if err := checkTableRecords(schema.Tables, set.Records); err != nil {
		t.Fatal(err)
	}
	for _, table := range schema.Tables {
		want, err := schema.Derived(table.Name, set.FunctionOwners, false)
		if err != nil {
			t.Error(err)
			continue
		}
		got := set.Records[table.Name]
		if !slices.EqualFunc(got.Triggers, want.Triggers, sameTrigger) ||
			!slices.Equal(got.Functions, want.Functions) || !slices.Equal(got.WrittenBy, want.WrittenBy) {
			t.Errorf("records/%s.yaml has stale generated fields; run tables -update\n got: triggers=%+v functions=%v written_by=%v\nwant: triggers=%+v functions=%v written_by=%v",
				table.Name, got.Triggers, got.Functions, got.WrittenBy, want.Triggers, want.Functions, want.WrittenBy)
		}
	}
}

func TestTheBuiltinFunctionsMatchTheMigratedSchema(t *testing.T) {
	db := storetest.Open(t)
	functions, err := catalogstore.ReadBuiltinFunctions(testwait.Context(t), db.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if len(functions) == 0 {
		t.Fatal("the migrated catalog returned no built-in functions")
	}
	const file = "../../../sqlcheck/builtins.txt"
	got, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	want := catalogstore.FormatBuiltinFunctions(functions)
	if string(got) != want {
		have, live := strings.Split(string(got), "\n"), strings.Split(want, "\n")
		for i := range min(len(have), len(live)) {
			if have[i] != live[i] {
				t.Errorf("%s:%d: file has %q, catalog expects %q", file, i+1, have[i], live[i])
				break
			}
		}
		t.Fatalf("%s does not match the %d catalog functions; regenerate it with the command on line 1", file, len(functions))
	}
}

func sameTrigger(a, b tables.Trigger) bool {
	return a.Name == b.Name && a.Function == b.Function && a.Owner == b.Owner &&
		slices.Equal(a.Writes, b.Writes) && slices.Equal(a.Notifies, b.Notifies)
}

func TestNoTriggerOrFunctionWritesATableItsOwnerDoesNotOwn(t *testing.T) {
	fn := definition(1, "write_entry", "sql", `create function write_entry() returns void language sql as $$ insert into entries values (1) $$`)
	for _, tc := range []struct {
		name       string
		definition catalogstore.Definition
		owner      string
		baseline   string
		wantError  string
	}{
		{"owned write", fn, "issues", "", ""},
		{"foreign write", fn, "posts", "", "function write_entry (posts) writes entries owned by issues"},
		{"listed write", fn, "posts", "owner function write_entry writes=entries\n", ""},
		{"unlisted write", fn, "posts", "owner function write_entry writes=other\n", "function write_entry (posts) writes entries owned by issues"},
		{"dynamic execute", plantedDynamic(t), "issues", "", "unreadable body"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			baseline, err := tables.ParseFunctionBaseline(strings.NewReader(tc.baseline))
			if err != nil {
				t.Fatal(err)
			}
			schema := catalogstore.Schema{
				Functions: []catalogstore.Function{tc.definition.Function},
				Effects:   catalogstore.AnalyzeFunctions([]catalogstore.Definition{tc.definition}, nil),
			}
			set := &tables.Set{
				FunctionOwners: map[string]string{tc.definition.Name: tc.owner},
				Records:        map[string]tables.Record{"entries": {Table: "entries", Owner: "issues"}},
			}
			wantError(t, checkFunctionWrites(schema, set, baseline), tc.wantError)
		})
	}
	t.Run("malformed baseline", func(t *testing.T) {
		_, err := tables.ParseFunctionBaseline(strings.NewReader("owner function write_entry writes=entries,\n"))
		wantError(t, err, "line 1: function write_entry has an empty or repeated table")
	})
	t.Run("migrated schema", func(t *testing.T) {
		schema := readMigratedSchema(t)
		set := loadRecords(t)
		var errs []error
		errs = append(errs, checkTableRecords(schema.Tables, set.Records), checkFunctionOwners(schema.Functions, set.FunctionOwners))
		if err := errors.Join(errs...); err != nil {
			t.Fatal(err)
		}
		if err := checkFunctionWrites(schema, set, loadFunctionBaseline(t)); err != nil {
			t.Fatal(err)
		}
	})
}

func checkFunctionWrites(schema catalogstore.Schema, set *tables.Set, baseline tables.FunctionBaseline) error {
	var errs []error
	for _, fn := range schema.Functions {
		if !fn.HasSQLBody() {
			continue
		}
		effects, read := schema.Effects[fn.OID]
		if !read {
			errs = append(errs, fmt.Errorf("function %s has an unreadable body", fn.Name))
			continue
		}
		if effects.Err != nil {
			errs = append(errs, effects.Err)
			continue
		}
		owner := set.FunctionOwners[fn.Name]
		for _, written := range effects.Writes {
			record, ok := set.Records[written]
			if !ok {
				errs = append(errs, fmt.Errorf("function %s (%s) writes %s, which has no record", fn.Name, owner, written))
				continue
			}
			if record.Owner != owner && !baseline.Allows(fn.Name, written) {
				errs = append(errs, fmt.Errorf("function %s (%s) writes %s owned by %s and not listed in baseline/functions.txt", fn.Name, owner, written, record.Owner))
			}
		}
	}
	return errors.Join(errs...)
}

func readMigratedSchema(t *testing.T) catalogstore.Schema {
	t.Helper()
	db := storetest.Open(t)
	schema, err := catalogstore.ReadSchema(testwait.Context(t), db.Pool)
	if err != nil {
		t.Fatal(err)
	}
	for _, fn := range schema.Functions {
		if err := schema.Effects[fn.OID].Err; err != nil {
			t.Error(err)
		}
	}
	return schema
}

func loadRecords(t *testing.T) *tables.Set {
	t.Helper()
	set, err := tables.Load(os.DirFS("../../../../.."))
	if err != nil {
		t.Fatal(err)
	}
	return set
}

func loadFunctionBaseline(t *testing.T) tables.FunctionBaseline {
	t.Helper()
	file, err := os.Open("baseline/functions.txt")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	baseline, err := tables.ParseFunctionBaseline(file)
	if err != nil {
		t.Fatal(err)
	}
	return baseline
}

func wantError(t *testing.T, err error, want string) {
	t.Helper()
	if want == "" {
		if err != nil {
			t.Fatal(err)
		}
	} else if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("error = %v, want %q", err, want)
	}
}
