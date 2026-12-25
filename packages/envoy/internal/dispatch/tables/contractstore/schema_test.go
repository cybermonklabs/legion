package contractstore

import (
	"reflect"
	"testing"
)

func TestCompareSchemaIdentity(t *testing.T) {
	before := Snapshot{Tables: map[string]Table{
		"entries": {OID: 10, Columns: map[string]Column{
			"id":    {Number: 1, Type: "bigint"},
			"label": {Number: 2, Type: "character varying(80)"},
		}},
	}}
	for _, tc := range []struct {
		name  string
		after Snapshot
		want  []Change
	}{
		{"unchanged", before, nil},
		{"dropped table", Snapshot{}, []Change{{Table: "entries", Kind: "dropped"}}},
		{"renamed table", Snapshot{Tables: map[string]Table{"renamed": before.Tables["entries"]}}, []Change{{Table: "entries", Kind: "dropped"}}},
		{"replacement table", Snapshot{Tables: map[string]Table{"entries": {OID: 11, Columns: before.Tables["entries"].Columns}}}, []Change{{Table: "entries", Kind: "replaced"}}},
		{"dropped column", Snapshot{Tables: map[string]Table{"entries": {OID: 10, Columns: map[string]Column{"id": {Number: 1, Type: "bigint"}}}}}, []Change{{Table: "entries", Column: "label", Kind: "dropped"}}},
		{"shorter varchar", Snapshot{Tables: map[string]Table{"entries": {OID: 10, Columns: map[string]Column{"id": {Number: 1, Type: "bigint"}, "label": {Number: 2, Type: "character varying(40)"}}}}}, []Change{{Table: "entries", Column: "label", Kind: "retyped"}}},
		{"replacement column", Snapshot{Tables: map[string]Table{"entries": {OID: 10, Columns: map[string]Column{"id": {Number: 1, Type: "bigint"}, "label": {Number: 3, Type: "character varying(80)"}}}}}, []Change{{Table: "entries", Column: "label", Kind: "replaced"}}},
		{"partition swap", Snapshot{Tables: map[string]Table{
			"entries":        {OID: 11, Columns: before.Tables["entries"].Columns},
			"entries_legacy": {OID: 10, ParentOID: 11, Columns: before.Tables["entries"].Columns},
		}}, nil},
		{"partition swap still loses a column", Snapshot{Tables: map[string]Table{
			"entries":        {OID: 11, Columns: map[string]Column{"id": {Number: 1, Type: "bigint"}}},
			"entries_legacy": {OID: 10, ParentOID: 11, Columns: before.Tables["entries"].Columns},
		}}, []Change{{Table: "entries", Column: "label", Kind: "dropped"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Compare(before, tc.after); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("contractions = %+v, want %+v", got, tc.want)
			}
		})
	}
}
