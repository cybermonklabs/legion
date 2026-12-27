package store

import (
	"testing"

	"github.com/jackc/pgx/v5"
)

func plantRowSecurityOwedMark(t *testing.T, database *Store, table string) func() {
	t.Helper()
	conn, err := database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	tables, err := seedTables(t.Context(), conn.Conn())
	if err != nil {
		t.Fatal(err)
	}
	var metadata *seedTable
	for _, candidate := range tables {
		if candidate.schema == "public" && candidate.relname == table {
			metadata = candidate
			break
		}
	}
	if metadata == nil {
		t.Fatalf("owed table %s has no catalog seed metadata", table)
	}
	relation := pgx.Identifier{"public", table}.Sanitize()
	var count int
	if err := conn.QueryRow(t.Context(), "select count(*) from "+relation).Scan(&count); err != nil || count != 0 {
		t.Fatalf("owed table %s holds %d rows before seeding one: %v", table, count, err)
	}
	values := map[string]string{}
	for _, column := range metadata.columns {
		switch column.typeName {
		case "date":
			values[column.name] = "current_date + 365"
		case "timestamp", "timestamptz":
			values[column.name] = "now() + interval '1 year'"
		}
	}
	if err := seedContentTableWith(t, t.Context(), conn.Conn(), metadata, func(name string) map[string]string {
		merged := contentSeedOverrides(name)
		for column, value := range values {
			merged[column] = value
		}
		return merged
	}); err != nil {
		t.Fatalf("seed owed table %s: %v", table, err)
	}
	remove := func() { changeRow(t, database, "delete from "+relation) }
	t.Cleanup(remove)
	if err := conn.QueryRow(t.Context(), "select count(*) from "+relation).Scan(&count); err != nil || count != 1 {
		t.Fatalf("owed table %s holds %d rows after seeding one: %v", table, count, err)
	}
	return remove
}
