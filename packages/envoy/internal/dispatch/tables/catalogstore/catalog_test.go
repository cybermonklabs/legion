package catalogstore_test

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/internal/dispatch/tables/catalogstore"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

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
		if err := checkTableRecords(readMigratedSchema(t).Tables, loadRecords(t).Records); err != nil {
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
		if err := checkFunctionOwners(readMigratedSchema(t).Functions, loadRecords(t).FunctionOwners); err != nil {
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

func sameTrigger(a, b tables.Trigger) bool {
	return a.Name == b.Name && a.Function == b.Function && a.Owner == b.Owner &&
		slices.Equal(a.Writes, b.Writes) && slices.Equal(a.Notifies, b.Notifies)
}

func TestNoTriggerOrFunctionWritesATableItsOwnerDoesNotOwn(t *testing.T) {
	fn := definition(1, "write_entry", "sql", `create function write_entry() returns void language sql as $$ insert into entries values (1) $$`)
	dynamic := plantedDynamic(t)
	dynamic.OID = 20
	mutual := definition(2, "inner", "plpgsql", `create function inner() returns void language plpgsql as $$ begin perform outer_fn(); insert into entries values(1); end $$`)
	oneOverload := definition(2, "overload", "sql", `create function overload(int) returns integer language sql as $$ select 1 $$`)
	otherOverload := definition(3, "overload", "sql", `create function overload(text) returns integer language sql as $$ insert into entries values(1) returning 1 $$`)
	helper := definition(2, "foreign_writer", "sql", `create function foreign_writer() returns integer language sql as $$ insert into entries values(1) returning 1 $$`)
	for _, tc := range []struct {
		name       string
		definition catalogstore.Definition
		owner      string
		listed     map[string][]string
		wantError  string
		related    []catalogstore.Definition
		trigger    bool
	}{
		{"owned write", fn, "issues", nil, "", nil, false},
		{"foreign write", fn, "posts", nil, "function write_entry (posts) writes entries owned by issues", nil, false},
		{"listed write", fn, "posts", map[string][]string{"write_entry": {"entries"}}, "", nil, false},
		{"unlisted write", fn, "posts", map[string][]string{"write_entry": {"other"}}, "function write_entry (posts) writes entries owned by issues", nil, false},
		{"dynamic execute", dynamic, "issues", nil, "unreadable body", nil, false},
		{"dynamic execute in called function", definition(1, "outer_fn", "plpgsql", `create function outer_fn() returns void language plpgsql as $$ begin perform planted_dynamic_execute(); end $$`), "issues", nil, "unreadable body of planted_dynamic_execute: EXECUTE uses a non-constant string", []catalogstore.Definition{dynamic}, false},
		{"dynamic execute in trigger", definition(1, "trigger_fn", "plpgsql", `create function trigger_fn() returns trigger language plpgsql as $$ begin execute new.source; return new; end $$`), "issues", nil, "EXECUTE uses a non-constant string", nil, true},
		{"mutually recursive write", definition(1, "outer_fn", "plpgsql", `create function outer_fn() returns void language plpgsql as $$ begin perform inner(); end $$`), "posts", nil, "function outer_fn (posts) writes entries owned by issues", []catalogstore.Definition{mutual}, false},
		{"unresolved overload writes", definition(1, "outer_fn", "sql", `create function outer_fn() returns integer language sql as $$ select overload(1) $$`), "posts", nil, "function outer_fn (posts) writes entries owned by issues", []catalogstore.Definition{oneOverload, otherOverload}, false},
		{"perform a foreign write", definition(1, "outer_fn", "plpgsql", `create function outer_fn() returns void language plpgsql as $$ begin perform foreign_writer(); end $$`), "posts", nil, "function outer_fn (posts) writes entries owned by issues", []catalogstore.Definition{helper}, false},
		{"insert selects a foreign write", definition(1, "outer_fn", "sql", `create function outer_fn() returns void language sql as $$ insert into owned select foreign_writer(); $$`), "posts", nil, "function outer_fn (posts) writes entries owned by issues", []catalogstore.Definition{helper}, false},
		{"built-in call", definition(1, "outer_fn", "sql", `create function outer_fn() returns uuid language sql as $$ select gen_random_uuid() $$`), "issues", nil, "", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			schema := catalogstore.Schema{
				Functions: []catalogstore.Function{tc.definition.Function},
				Effects:   catalogstore.AnalyzeFunctions(append([]catalogstore.Definition{tc.definition}, tc.related...)),
			}
			set := &tables.Set{
				FunctionOwners: map[string]string{tc.definition.Name: tc.owner},
				Records: map[string]tables.Record{
					"entries": {Table: "entries", Owner: "issues"},
					"owned":   {Table: "owned", Owner: tc.owner},
				},
			}
			if tc.trigger {
				schema.Triggers = []catalogstore.Trigger{{Name: "planted", Table: "entries", Function: tc.definition.Name, FunctionOID: tc.definition.OID}}
				_, err := schema.Derived("entries", set.FunctionOwners, false)
				wantError(t, err, tc.wantError)
			}
			wantError(t, checkFunctionWrites(schema, set, tc.listed), tc.wantError)
		})
	}
	t.Run("migrated schema", func(t *testing.T) {
		schema := readMigratedSchema(t)
		set := loadRecords(t)
		listed, err := tables.ReadFunctionBaseline(os.DirFS("../baseline"))
		if err != nil {
			t.Fatal(err)
		}
		if err := checkFunctionWrites(schema, set, listed); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("free sequence effects in a scratch schema", func(t *testing.T) {
		ctx := testwait.Context(t)
		db := storetest.OpenFrom(t, "function-sequence-owner-fixture", func(dsn string) error {
			conn, err := pgx.Connect(ctx, dsn)
			if err != nil {
				return err
			}
			defer conn.Close(ctx)
			_, err = conn.Exec(ctx, `
				create sequence merge_window_queue_requests;
				create function bump_request() returns bigint language sql as
					$$ select nextval('merge_window_queue_requests') $$;
				create function reset_request() returns bigint language sql as
					$$ select setval('merge_window_queue_requests', 1) $$;
				create function request_through_helper() returns bigint language sql as
					$$ select bump_request() $$;`)
			return err
		})
		schema, err := catalogstore.ReadSchema(ctx, db.Pool)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range []struct{ name, foreign, diagnostic string }{
			{"sequence owner", "", ""},
			{"foreign nextval", "bump_request", `function bump_request (issues) writes sequence "merge_window_queue_requests" owned by deploys`},
			{"foreign setval", "reset_request", `function reset_request (issues) writes sequence "merge_window_queue_requests" owned by deploys`},
			{"foreign call through helper", "request_through_helper", `function request_through_helper (issues) writes sequence "merge_window_queue_requests" owned by deploys`},
		} {
			t.Run(row.name, func(t *testing.T) {
				set := &tables.Set{
					FunctionOwners: map[string]string{"bump_request": "deploys", "reset_request": "deploys", "request_through_helper": "deploys"},
					SequenceOwners: map[string]string{"merge_window_queue_requests": "deploys"},
				}
				if row.foreign != "" {
					set.FunctionOwners[row.foreign] = "issues"
				}
				wantError(t, checkFunctionWrites(schema, set, nil), row.diagnostic)
			})
		}
	})
	t.Run("extension sequence effects in a scratch schema", func(t *testing.T) {
		ctx := testwait.Context(t)
		db := storetest.OpenFrom(t, "function-extension-sequence-fixture", func(dsn string) error {
			conn, err := pgx.Connect(ctx, dsn)
			if err != nil {
				return err
			}
			defer conn.Close(ctx)
			// The test role owns this extension, so it can add a sequence to it.
			_, err = conn.Exec(ctx, `
				create schema extension_objects;
				create extension tsm_system_rows schema extension_objects;
				create sequence extension_sequence;
				alter extension tsm_system_rows add sequence extension_sequence;
				create function bump_extension_sequence() returns bigint language sql as
					$$ select nextval('extension_sequence') $$;`)
			return err
		})
		schema, err := catalogstore.ReadSchema(ctx, db.Pool)
		if err != nil {
			t.Fatal(err)
		}
		// An extension's sequence is no free sequence of an owner file, so no owner can be named for it.
		set := &tables.Set{FunctionOwners: map[string]string{"bump_extension_sequence": "deploys"}}
		wantError(t, checkFunctionWrites(schema, set, nil), `cannot attribute nextval target "extension_sequence" to a table or free sequence`)
	})
}

func checkFunctionWrites(schema catalogstore.Schema, set *tables.Set, listed map[string][]string) error {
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
			if record.Owner != owner && !slices.Contains(listed[fn.Name], written) {
				errs = append(errs, fmt.Errorf("function %s (%s) writes %s owned by %s and not listed in baseline/_functions.txt", fn.Name, owner, written, record.Owner))
			}
		}
		for _, sequence := range effects.SequenceWrites {
			sequenceOwner := set.SequenceOwners[sequence]
			switch {
			case sequenceOwner == "":
				errs = append(errs, fmt.Errorf("function %s (%s) writes sequence %q, which has no owner file", fn.Name, owner, sequence))
			case sequenceOwner != owner:
				errs = append(errs, fmt.Errorf("function %s (%s) writes sequence %q owned by %s", fn.Name, owner, sequence, sequenceOwner))
			}
		}
	}
	return errors.Join(errs...)
}

var migratedSchema struct {
	sync.Mutex
	value *catalogstore.Schema
}

func readMigratedSchema(t *testing.T) catalogstore.Schema {
	t.Helper()
	migratedSchema.Lock()
	defer migratedSchema.Unlock()
	if migratedSchema.value == nil {
		// Open can skip the test; only remember a schema we actually read.
		db := storetest.Open(t)
		schema, err := catalogstore.ReadSchema(testwait.Context(t), db.Pool)
		if err != nil {
			t.Fatal(err)
		}
		migratedSchema.value = &schema
	}
	return *migratedSchema.value
}

func loadRecords(t *testing.T) *tables.Set {
	t.Helper()
	set, err := tables.Load(os.DirFS(testcheckout.In(t, "../../../../../..")))
	if err != nil {
		t.Fatal(err)
	}
	return set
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
