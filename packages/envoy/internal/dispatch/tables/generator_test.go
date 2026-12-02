package tables_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/internal/dispatch/tables/catalogstore"
)

func TestTheGeneratorWritesOnlyDerivedFields(t *testing.T) {
	definitions := []catalogstore.Definition{
		definition(1, "entry_trigger", "plpgsql", `create function entry_trigger() returns trigger language plpgsql as $$ begin perform helper(); return null; end $$`),
		definition(2, "helper", "sql", `create function helper() returns void language sql as $$ update entry_log set seen = true; notify entered; $$`),
	}
	schema := catalogstore.Schema{
		Functions: []catalogstore.Function{definitions[0].Function, definitions[1].Function},
		Triggers:  []catalogstore.Trigger{{Table: "entries", Name: "entries_changed", Function: "entry_trigger", FunctionOID: 1}},
		Effects:   catalogstore.AnalyzeFunctions(definitions, nil),
	}
	owners := map[string]string{"entry_trigger": "platform"}
	derived, err := schema.Derived("entries", owners, false)
	if err != nil {
		t.Fatal(err)
	}
	log, err := schema.Derived("entry_log", owners, false)
	if err != nil || !slices.Equal(log.WrittenBy, []string{"entry_trigger", "helper"}) {
		t.Fatalf("entry_log written_by: got %v, %v", log.WrittenBy, err)
	}
	const before = `---
# Keep the hand-written style and the order of all fields.
table: "entries"
owner: 'platform' # deliberate quote and comment
functions: [old_function]
written_by: [old_function]
class: backfill
lifecycle: one-time
lifecycle_reason: >-
  The row finishes after the old reader stops.
  Keep this exact representation.
retire: |
  Retire after the old reader stops.
  Check that each row has landed.
as_of: refused-under-cut
triggers:
  - name: old_trigger
    function: old_function
    owner: platform

# This reader is not generated.
readers: [{package: sampleaudit, reason: "An audit reads these rows."}]
over_census_limit: true
measured: {date: '2026-12-01', source: "Initial reading"}
...
`
	const oldTrigger = "triggers:\n  - name: old_trigger\n    function: old_function\n    owner: platform\n"
	const newTrigger = `triggers:
    - name: entries_changed
      function: entry_trigger
      owner: platform
      writes:
        - entry_log
      notifies:
        - entered
`
	t.Run("update", func(t *testing.T) {
		dir := t.TempDir()
		file := filepath.Join(dir, "entries.yaml")
		if err := os.WriteFile(file, []byte(before), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := tables.WriteDerived(dir, "entries", derived, false); err != nil {
			t.Fatal(err)
		}
		want := strings.Replace(before, "functions: [old_function]\n", "functions:\n    - entry_trigger\n    - helper\n", 1)
		want = strings.Replace(want, oldTrigger, newTrigger, 1)
		want = strings.Replace(want, "written_by: [old_function]\n", "written_by: []\n", 1)
		checkWrittenRecord(t, file, want)
		if err := tables.WriteDerived(dir, "entries", derived, false); err != nil {
			t.Fatal(err)
		}
		checkWrittenRecord(t, file, want)
	})
	t.Run("add fields before document end", func(t *testing.T) {
		dir := t.TempDir()
		file := filepath.Join(dir, "entries.yaml")
		const hand = "table: entries\r\nowner: 'platform'\r\nretire: |+\r\n  Keep the terminal blank lines.\r\n\r\n"
		const suffix = "... # end\r\n"
		if err := os.WriteFile(file, []byte(hand+suffix), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := tables.WriteDerived(dir, "entries", tables.Derived{}, false); err != nil {
			t.Fatal(err)
		}
		checkWrittenRecord(t, file, hand+"triggers: []\r\nfunctions: []\r\nwritten_by: []\r\n"+suffix)
	})
	t.Run("new record", func(t *testing.T) {
		dir := t.TempDir()
		file := filepath.Join(dir, "entry_log.yaml")
		if err := tables.WriteDerived(dir, "entry_log", log, true); err != nil {
			t.Fatal(err)
		}
		checkWrittenRecord(t, file, "table: entry_log\nowner: TODO\ntriggers: []\nfunctions: []\nwritten_by:\n    - entry_trigger\n    - helper\n")
	})
}

func checkWrittenRecord(t *testing.T, file, want string) {
	t.Helper()
	got, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Fatalf("record bytes:\n%s\nwant:\n%s", got, want)
	}
}
