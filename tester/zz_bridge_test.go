//go:build twobuild

package main

import (
	"context"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

const zzOwedBuilds = `select count(*) from index_build_declarations d
	where d.version > 0 and not exists (
		select from pg_index i join pg_class c on c.oid = i.indexrelid
		where i.indrelid = to_regclass(format('%I.%I', d.schema, d.table_name)) and c.relname = d.index_name
			and i.indisvalid and i.indisready and i.indislive and (i.indisunique or not d.unique_build))`

func zzOnThePreviousSchema(t *testing.T) *twoBuilds {
	t.Helper()
	if os.Getenv("ZZ_BRIDGE_BUILD") == "" {
		return newTwoBuildsOnThePreviousSchema(t)
	}
	bridge := openBuild(t, "ZZ_BRIDGE_BUILD", "--commit legion-envoy-v80.1.0")
	b := unmigratedPair(t, openPreviousBuild(t))
	finishLaneMigrate(t, startLaneMigrate(t, bridge.executable(), b.databaseURL(t), bridge.path("web"), nil), 0)
	owed := func() int {
		var n int
		if err := b.database.Pool.QueryRow(context.Background(), zzOwedBuilds).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := owed()
	if before > 0 {
		old := b.build
		b.build = bridge
		p := b.startPrevious(t, nil)
		testwait.Until(t, "the bridge release to build every index it owes", func() (int, bool) { n := owed(); return n, n == 0 })
		stop(t, p)
		b.build = old
	}
	var versions, newest int64
	if err := b.database.Pool.QueryRow(context.Background(), `select count(*), max(version) from schema_migrations`).Scan(&versions, &newest); err != nil {
		t.Fatal(err)
	}
	t.Logf("the bridge release %.10s migrated the empty database: %d versions, the newest %d; it owed %d index builds and now owes %d", bridge.commit, versions, newest, before, owed())
	return b
}

func zzOnBothSchemas(t *testing.T) *twoBuilds {
	t.Helper()
	if os.Getenv("ZZ_BRIDGE_BUILD") == "" {
		return newTwoBuilds(t)
	}
	b := zzOnThePreviousSchema(t)
	b.migrateLane(t, b.executable)
	return b
}
