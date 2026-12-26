package contractstore

import (
	"strings"
	"testing"
	"testing/fstest"
)

func TestOperationalSQLUsesContractedShape(t *testing.T) {
	change := Change{Table: "entries", Column: "label", Kind: "dropped"}
	for _, row := range []struct {
		sql  string
		want bool
	}{
		{"select id from entries", false},
		{"select label from entries", true},
		{"select e.* from entries e", true},
		{"select other.* from entries e join other on other.id = e.id", false},
		{"select label from entries join other using(id)", true},
		{"insert into entries(id,label) values(1,'text')", true},
		{"update entries set label = 'text'", true},
		{"insert into entries(id) values(1) on conflict(id) do update set label='text'", true},
		{"insert into other(id) values(1) on conflict(id) do update set label='text'", false},
		{"select to_jsonb(e) from entries e", true},
		{"select to_jsonb(other) from entries e join other on other.id=e.id", false},
		{"select entries from entries", true},
		{"select row_to_json(e) from entries e", true},
		{"select label from other", false},
	} {
		t.Run(row.sql, func(t *testing.T) {
			got, err := Uses(row.sql, change)
			if err != nil || got != row.want {
				t.Fatalf("uses = %t, %v; want %t", got, err, row.want)
			}
		})
	}
}

func TestSourcesDistinguishOperationalQueriesFromMigrationInput(t *testing.T) {
	files := fstest.MapFS{
		"packages/envoy/internal/dispatch/audit/read.go":                   {Data: []byte("package audit\nimport _ \"embed\"\n//go:embed query.sql\nvar query string\n")},
		"packages/envoy/internal/dispatch/audit/query.sql":                 {Data: []byte("select label from entries where id = :'entry'")},
		"packages/envoy/internal/dispatch/store/schema.go":                 {Data: []byte("package store\nimport _ \"embed\"\n//go:embed all:migrations\nvar migrations embed.FS\n")},
		"packages/envoy/internal/dispatch/store/migrations/1_shape.up.sql": {Data: []byte("create table entries(id bigint, label text)")},
		"packages/envoy/internal/dispatch/audit/read_test.go":              {Data: []byte("package audit; const sql = `select unused from entries`")},
	}
	uses, err := SourceUses(files, []Change{{Table: "entries", Column: "label", Kind: "dropped"}})
	if err != nil || len(uses) != 1 || uses[0].Source != "packages/envoy/internal/dispatch/audit/query.sql" {
		t.Fatalf("uses = %+v, %v; want only the embedded operational query", uses, err)
	}
	delete(files, "packages/envoy/internal/dispatch/audit/query.sql")
	files["packages/envoy/internal/dispatch/audit/read.go"] = &fstest.MapFile{Data: []byte("package audit; const sql = `select id from entries`")}
	uses, err = SourceUses(files, []Change{{Table: "entries", Column: "label", Kind: "dropped"}})
	if err != nil || len(uses) != 0 {
		t.Fatalf("historical migration was treated as operational SQL: %+v, %v", uses, err)
	}
}

func TestSourcesRefuseUnreadableOperationalSQL(t *testing.T) {
	change := Change{Table: "entries", Column: "label", Kind: "dropped"}
	const source = "packages/envoy/internal/dispatch/audit/read.go"
	for _, row := range []struct {
		name string
		code string
	}{
		{"runtime predicate", "func query(filter string) string { return `select label from entries where ` + filter }"},
		{"runtime table", "func query(table string) string { return `select label from ` + table }"},
		{"formatted table", "func query(table string) string { return fmt.Sprintf(`select label from %s`, table) }"},
		{"runtime select star", "func query(filter string) string { return `select * from entries where ` + filter }"},
		{"runtime table select star", "func query(table string) string { return `select * from ` + table }"},
		{"runtime projection", "func query(columns string) string { return `select ` + columns + ` from entries` }"},
		{"formatted projection", "func query(columns string) string { return fmt.Sprintf(`select %s from entries`, columns) }"},
		{"formatted projection and table", "func query(columns, table string) string { return fmt.Sprintf(`select %s from %s`, columns, table) }"},
		{"runtime projection and table", "func query(columns, table string) string { return `select ` + columns + ` from ` + table }"},
		{"runtime table and predicate", "func query(table, filter string) string { return `select id from ` + table + ` where ` + filter }"},
		{"package constants", "func query(filter string) string { return projection + relation + ` where ` + filter }"},
		{"quoted public relation", "func query(filter string) string { return `select \"label\" from \"public\".\"entries\" where ` + filter }"},
		{"quoted runtime table", "func query(table string) string { return `select \"label\" from \"public\".\"` + table + `\"` }"},
		{"unclosed SQL string", "const query = `select label from entries where label = '`"},
	} {
		t.Run(row.name, func(t *testing.T) {
			files := fstest.MapFS{
				source: {Data: []byte("package audit\n" + row.code)},
				"packages/envoy/internal/dispatch/audit/columns.go": {Data: []byte("package audit\nconst projection = `select label from `\nconst relation = `entries`")},
			}
			uses, err := SourceUses(files, []Change{change})
			if err == nil {
				t.Fatalf("unreadable operational query authorized %s: uses=%+v", change.Target(), uses)
			}
			for _, want := range []string{source, "entries.label", "query"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("refusal %q does not identify %q", err, want)
				}
			}
		})
	}
}

func TestSourcesKeepUnrelatedAndReadableQueries(t *testing.T) {
	for _, row := range []struct {
		name string
		code string
	}{
		{"readable other column", "const query = `select id from entries`"},
		{"readable other table", "const query = `select label from other`"},
		{"readable other alias", "const query = `select other.* from entries e join other on other.id = e.id`"},
		{"readable package constants", "const query = projection + relation"},
		{"runtime other table predicate", "func query(filter string) string { return `select label from other where ` + filter }"},
		{"runtime table other column", "func query(table string) string { return `select id from ` + table }"},
		{"runtime table aggregate", "func query(table string) string { return `select count(*) from ` + table }"},
		{"other schema", "func query(filter string) string { return `select label from archive.entries where ` + filter }"},
		{"other quoted relation", "func query(filter string) string { return `select label from \"Entries\" where ` + filter }"},
		{"other relation suffix", "func query(filter string) string { return `select label from old_entries where ` + filter }"},
		{"SQL string data", "func query(filter string) string { return `select 'entries.label' from other where ` + filter }"},
		{"log message", "func log(err error) { fmt.Printf(`cannot select label from entries: %v`, err) }"},
		{"select log message", "func log(err error) { fmt.Printf(`select failed for entries.label: %v`, err) }"},
		{"SQL word prose", "const message = `select the table to update`"},
		{"helper prefix", "const query = `select label from `"},
	} {
		t.Run(row.name, func(t *testing.T) {
			files := fstest.MapFS{
				"packages/envoy/internal/dispatch/audit/read.go":    {Data: []byte("package audit\n" + row.code)},
				"packages/envoy/internal/dispatch/audit/columns.go": {Data: []byte("package audit\nconst projection = `select label from `\nconst relation = `other`")},
			}
			uses, err := SourceUses(files, []Change{{Table: "entries", Column: "label", Kind: "dropped"}})
			if err != nil || len(uses) != 0 {
				t.Fatalf("unrelated query refused: uses=%+v, err=%v", uses, err)
			}
		})
	}
}

func TestSourcesRefuseUnreadableEmbeddedOperationalSQL(t *testing.T) {
	files := fstest.MapFS{
		"packages/envoy/internal/dispatch/audit/read.go":   {Data: []byte("package audit\nimport _ \"embed\"\n//go:embed query.sql\nvar query string\n")},
		"packages/envoy/internal/dispatch/audit/query.sql": {Data: []byte("select label from public.entries where")},
	}
	uses, err := SourceUses(files, []Change{{Table: "entries", Column: "label", Kind: "dropped"}})
	if err == nil || !strings.Contains(err.Error(), "packages/envoy/internal/dispatch/audit/query.sql") || !strings.Contains(err.Error(), "entries.label") {
		t.Fatalf("embedded operational query needs a source/target refusal: uses=%+v, err=%v", uses, err)
	}
}

func TestSourcesExcludeHistoricalSQLAndSeedCompletionMarks(t *testing.T) {
	files := fstest.MapFS{
		"packages/envoy/internal/dispatch/store/schema.go":                 {Data: []byte("package store\nimport _ \"embed\"\n//go:embed all:migrations all:schema\nvar history embed.FS\n")},
		"packages/envoy/internal/dispatch/store/migrations/1_shape.up.sql": {Data: []byte("select label from entries where")},
		"packages/envoy/internal/dispatch/store/schema/shape.sql":          {Data: []byte("select label from entries where")},
		"packages/envoy/internal/dispatch/audit/read_test.go":              {Data: []byte("package audit\nconst query = `select label from entries where`")},
		"packages/envoy/internal/dispatch/audit/testdata/read.go":          {Data: []byte("package audit\nconst query = `select label from entries where`")},
		"packages/envoy/cmd/dispatch-seed/mark.go":                         {Data: []byte("package main\nconst mark = `insert into entries_fill(done) values(true)`")},
	}
	uses, err := SourceUses(files, []Change{
		{Table: "entries", Column: "label", Kind: "dropped"},
		{Table: "entries_fill", Kind: "dropped"},
	})
	if err != nil || len(uses) != 0 {
		t.Fatalf("historical SQL or seed completion marks refused: uses=%+v, err=%v", uses, err)
	}
}

func TestContractReportRefusesUnreadablePriorSource(t *testing.T) {
	shape := Snapshot{Tables: map[string]Table{"entries": {Columns: map[string]Column{"label": {Type: "text"}}}}}
	report := Report{
		Base: shape,
		Migrations: []MigrationChanges{{
			Migration: "drop_label.up.sql",
			Changes:   []Change{{Table: "entries", Column: "label", Kind: "dropped"}},
		}},
	}
	const source = "packages/envoy/internal/dispatch/audit/read.go"
	files := fstest.MapFS{
		source: {Data: []byte("package audit\nfunc query(filter string) string { return `select label from entries where ` + filter }")},
	}
	for _, tree := range []string{"the change base", "the pinned previous release"} {
		t.Run(tree, func(t *testing.T) {
			control := fstest.MapFS{"packages/envoy/internal/dispatch/audit/unused.go": {Data: []byte("package audit")}}
			base, pinned := control, control
			if tree == "the change base" {
				base = files
			} else {
				pinned = files
			}
			refused, err := CheckReport(report, shape, base, pinned)
			if err == nil {
				t.Fatalf("unreadable prior source authorized contraction: refusals=%v", refused)
			}
			for _, want := range []string{tree, source, "entries.label"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("refusal %q does not identify %q", err, want)
				}
			}
		})
	}
}

func TestSnapshotUseKeepsDroppedBaseViewsAndFunctions(t *testing.T) {
	shape := Snapshot{
		Views:     map[string]string{"entry_labels": "select label from entries"},
		Functions: map[string]string{"entry_label(bigint)": "create function entry_label(bigint) returns text language sql as $$ select label from entries where id=$1 $$"},
	}
	uses, err := SnapshotUses(shape, []Change{{Table: "entries", Column: "label", Kind: "dropped"}})
	if err != nil || len(uses) != 2 {
		t.Fatalf("installed schema uses = %+v, %v; want the old view and function", uses, err)
	}
}
