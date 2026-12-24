package main

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// TestPGStatsReadsIOAndRelationSizesFromARealServer: on the test server, the catalogue names the
// bytes column pg_stat_io gives, pg_stat_io's read answers the client backends' rows, and the
// size read answers a table and its index by name, schema-qualified or not, and nothing for a
// relation the database does not hold.
func TestPGStatsReadsIOAndRelationSizesFromARealServer(t *testing.T) {
	admin := shapeTestAdmin(t)
	ctx := context.Background()
	dsn := testdb.DatabaseOn(t, admin, "", "pgstats_test")
	db, err := openPGStats(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.close()
	conn := db.(*pgxStatsDB).conn
	if _, err := conn.Exec(ctx, `create table hot (id bigint primary key, body text);
		insert into hot select g, repeat('x', 200) from generate_series(1, 2000) g`); err != nil {
		t.Fatal(err)
	}
	var heapBytes, indexBytes int64
	if err := conn.QueryRow(ctx, `select pg_relation_size('hot'), pg_relation_size('hot_pkey')`).Scan(&heapBytes, &indexBytes); err != nil {
		t.Fatal(err)
	}
	sizes, err := db.relationSizes(ctx, []string{"public.hot", "hot_pkey", "absent"})
	if err != nil {
		t.Fatalf("relationSizes: %v", err)
	}
	if len(sizes) != 3 || sizes[0].Name != "public.hot" || sizes[1].Name != "hot_pkey" || sizes[2].Name != "absent" {
		t.Fatalf("the sizes are %+v, want one answer for each name, in order", sizes)
	}
	if sizes[0].Bytes == nil || *sizes[0].Bytes != heapBytes || sizes[0].TotalBytes == nil || *sizes[0].TotalBytes < heapBytes+indexBytes {
		t.Errorf("hot is %v bytes, %v in total; want %d and at least its index's %d more", shown(sizes[0].Bytes), shown(sizes[0].TotalBytes), heapBytes, indexBytes)
	}
	if sizes[1].Bytes == nil || *sizes[1].Bytes != indexBytes {
		t.Errorf("hot_pkey is %v bytes, want %d", shown(sizes[1].Bytes), indexBytes)
	}
	if sizes[2].Bytes != nil || sizes[2].TotalBytes != nil {
		t.Errorf("a relation the database does not hold has sizes %v and %v, want none", shown(sizes[2].Bytes), shown(sizes[2].TotalBytes))
	}

	var major int
	if err := conn.QueryRow(ctx, `select current_setting('server_version_num')::int / 10000`).Scan(&major); err != nil {
		t.Fatal(err)
	}
	cols, err := db.relationColumns(ctx, "pg_stat_io")
	if err != nil {
		t.Fatal(err)
	}
	source := pgIOBytesSource(cols)
	if want := map[bool]string{true: "read_bytes", false: "op_bytes"}[major >= 18]; source != want {
		t.Errorf("pg_stat_io of Postgres %d gives bytes from %q, want %q", major, source, want)
	}
	rows, err := db.statIO(ctx, source)
	if err != nil {
		t.Fatalf("statIO: %v", err)
	}
	if !slices.ContainsFunc(rows, func(r pgIOReading) bool {
		return r.BackendType == "client backend" && r.Object == "relation" && r.Context == "normal" && r.ReadBytes != nil
	}) {
		t.Errorf("pg_stat_io answered %+v, want the client backends' relation reads with their bytes", rows)
	}
	if _, err := db.ioTiming(ctx); err != nil {
		t.Errorf("ioTiming: %v", err)
	}
	exts, err := db.extensions(ctx)
	if err != nil || !slices.ContainsFunc(exts, func(e pgExtension) bool { return e.Name == "plpgsql" && e.Version != "" }) {
		t.Errorf("extensions answered %+v (%v), want plpgsql with its version", exts, err)
	}
	var setting int64
	if err := conn.QueryRow(ctx, `select setting::bigint * current_setting('block_size')::bigint from pg_settings where name = 'shared_buffers'`).Scan(&setting); err != nil {
		t.Fatal(err)
	}
	if buffers, err := db.sharedBuffers(ctx); err != nil || buffers != setting {
		t.Errorf("sharedBuffers answered %d (%v), want shared_buffers' %d bytes", buffers, err, setting)
	}
	if s, err := db.activity(ctx); err != nil || s.Waiting == nil || s.At.IsZero() {
		t.Errorf("activity answered %+v (%v), want a sample with its waits", s, err)
	}
}
