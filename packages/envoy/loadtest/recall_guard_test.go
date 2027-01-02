package main

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheSessionGuardTakesAClonesMarkAndNoOther(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	var address, database string
	if err := pool.QueryRow(ctx, `select coalesce(host(inet_server_addr()), ''), current_database()`).Scan(&address, &database); err != nil {
		t.Fatal(err)
	}
	if address == "" {
		t.Skip("the test server answers on a socket, which has no address")
	}
	target := recallBackendTarget{Instance: "scratch-run", Address: address, ProductionAddress: "192.0.2.9", InstancePrefix: "scratch-", NeighbourPrefix: "loadtest_neighbour_"}
	guard := func(target recallBackendTarget) error {
		sql := strings.ReplaceAll(recallObserveGuardSQL(target), "current_database()='dispatch'", "current_database()="+observeSQLString(database))
		sql = strings.ReplaceAll(sql, "from pg_database where", "from pg_database where datname="+observeSQLString(database)+" and false and")
		conn, err := pool.Acquire(ctx)
		if err != nil {
			return err
		}
		defer conn.Release()
		_, err = conn.Conn().PgConn().Exec(ctx, sql+" rollback;").ReadAll()
		if err != nil {
			_, _ = conn.Conn().PgConn().Exec(ctx, "rollback").ReadAll()
		}
		return err
	}
	mark := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	mark(`create schema copy_scratch; create table copy_scratch.marker (instance text primary key)`)
	if guard(target) == nil {
		t.Error("the guard passed on a copy with no mark")
	}
	mark(`insert into copy_scratch.marker values ('scratch-copy')`)
	if err := guard(target); err != nil {
		t.Errorf("the guard refused a clone that keeps its copy's mark: %v", err)
	}
	production := target
	production.ProductionAddress = address
	if guard(production) == nil {
		t.Error("the guard passed on production's address")
	}
	mark(`update copy_scratch.marker set instance = 'production'`)
	if guard(target) == nil {
		t.Error("the guard passed on the mark of no scratch instance")
	}
	mark(`update copy_scratch.marker set instance = 'scratch-copy'; insert into copy_scratch.marker values ('scratch-other')`)
	if guard(target) == nil {
		t.Error("the guard passed on two marks")
	}
}
