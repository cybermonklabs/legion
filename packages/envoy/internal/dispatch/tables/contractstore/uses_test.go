package contractstore

import (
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
