package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testwait"
)

type repairLogins struct {
	db                           *Store
	owner, server, heir, granter string
}

func seedRepairLogins(t *testing.T, ctx context.Context, db *Store) repairLogins {
	t.Helper()
	requireSuperuser(t, db)
	names := strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	logins := repairLogins{db: db, owner: "repair_owner_" + names, server: "repair_server_" + names, heir: "repair_heir_" + names, granter: "repair_granter_" + names}
	for _, login := range []string{logins.owner, logins.server, logins.heir, logins.granter} {
		execFixture(t, ctx, db, "make a login", `create role `+login+` login password '`+names+`'`)
		t.Cleanup(func() {
			for _, statement := range []string{`reassign owned by ` + login + ` to current_user`, `drop owned by ` + login, `drop role ` + login} {
				if _, err := db.Pool.Exec(context.Background(), statement); err != nil {
					t.Errorf("%s: %v", statement, err)
				}
			}
		})
	}
	execFixture(t, ctx, db, "give the tables to the owner", `do $$ declare r record; begin
		for r in select oid::regclass as name from pg_class where relnamespace = 'public'::regnamespace and relkind in ('r', 'p', 'v', 'm') loop
			execute format('alter table %s owner to `+logins.owner+`', r.name);
		end loop;
	end $$`)
	execFixture(t, ctx, db, "give the functions to the owner", `do $$ declare r record; begin
		for r in select p.oid::regprocedure as name from pg_proc p where p.pronamespace = 'public'::regnamespace
			and not exists (select from pg_depend where classid = 'pg_proc'::regclass and objid = p.oid and deptype = 'e') loop
			execute format('alter function %s owner to `+logins.owner+`', r.name);
		end loop;
	end $$`)
	execFixture(t, ctx, db, "let the owner read the start of each transaction", `grant pg_read_all_stats to `+logins.owner)
	execFixture(t, ctx, db, "let the server's login work as the owner", `grant `+logins.owner+` to `+logins.server+` with inherit false, set true`)
	execFixture(t, ctx, db, "give a login the owner's rights alone", `grant `+logins.owner+` to `+logins.heir+` with inherit true, set false`)
	execFixture(t, ctx, db, "let a login only grant the owner's role", `grant `+logins.owner+` to `+logins.granter+` with admin true, inherit false, set false`)
	return logins
}

func (logins repairLogins) pool(t *testing.T, login string) *Pool {
	t.Helper()
	config := logins.db.Pool.Config()
	config.MaxConns, config.MinConns, config.MinIdleConns = 2, 0, 0
	config.ConnConfig.User, config.ConnConfig.Password = login, login[strings.LastIndex(login, "_")+1:]
	if login == logins.server {
		config.ConnConfig.RuntimeParams["role"] = logins.owner
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { testwait.Returns(t, "the connections of "+login+" to come back", pool.Close) })
	return NewPool(pool)
}

func TestARepairWaitsForEachLoginThatWorksAsTheTablesOwner(t *testing.T) {
	t.Parallel()
	for _, side := range []struct {
		name             string
		repairer, writer func(repairLogins) string
	}{
		{"the owner's login repairs beside one that takes its role", func(l repairLogins) string { return l.owner }, func(l repairLogins) string { return l.server }},
		{"the owner's login repairs beside one that has its rights", func(l repairLogins) string { return l.owner }, func(l repairLogins) string { return l.heir }},
		{"a login that takes the owner's role repairs beside the owner's", func(l repairLogins) string { return l.server }, func(l repairLogins) string { return l.owner }},
	} {
		t.Run(side.name, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			logins := seedRepairLogins(t, ctx, db)
			repairer, writer := logins.pool(t, side.repairer(logins)), logins.pool(t, side.writer(logins))
			creator, err := writer.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = creator.Rollback(context.WithoutCancel(ctx)) }()
			readerSQL(t, creator, makeDocument("LABL", "user"))
			execFixture(t, ctx, db, "write the source of the document that nobody sees yet", writeSource)
			observeRepairs(t, ctx, db)
			queued := queuedEntries(t, db)
			if repaired, err := RepairMeaningVectorOwners(ctx, repairer, 10); err != nil || repaired != 0 {
				t.Errorf("beside the open transaction of the other login the pass repaired %d owners, %v; want none", repaired, err)
			}
			if left := queuedEntries(t, db); len(queued) == 0 || !slices.Equal(left, queued) {
				t.Errorf("after that pass the entries %d are queued, want each of %d", left, queued)
			}
			if err := creator.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if repaired, err := RepairMeaningVectorOwners(ctx, repairer, 10); err != nil || repaired != 1 {
				t.Errorf("once the other login has committed the pass repaired %d owners, %v; want 1", repaired, err)
			}
			if held, want := heldCopies(t, db), "b1 LABL "+repairedDocument+" user first 0.5"; held != want {
				t.Errorf("after both passes the copies are %s, want %s", held, want)
			}
		})
	}
}

func TestARepairWaitsForNoLoginThatCannotWorkAsTheTablesOwner(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	logins := seedRepairLogins(t, ctx, db)
	for name, pool := range map[string]*Pool{"a login that may only grant the owner's role": logins.pool(t, logins.granter), "a superuser of another name": db.Pool} {
		open, err := pool.Begin(ctx)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		defer func() { _ = open.Rollback(context.WithoutCancel(ctx)) }()
		readerSQL(t, open, `select 1`)
	}
	seedOwnerToRepair(t, ctx, db, repairedDocument, 1)
	if repaired, err := RepairMeaningVectorOwners(ctx, logins.pool(t, logins.owner), 10); err != nil || repaired != 1 {
		t.Errorf("beside the open transactions of both the pass repaired %d owners, %v; want 1", repaired, err)
	}
}

func TestASessionThatTheRepairMayNotSeeHoldsAClaimBack(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	logins := seedRepairLogins(t, ctx, db)
	execFixture(t, ctx, db, "hide the state of other logins from the owner", `revoke pg_read_all_stats from `+logins.owner)
	repairer := logins.pool(t, logins.owner)
	writer, err := logins.pool(t, logins.server).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback(context.WithoutCancel(ctx)) }()
	readerSQL(t, writer, `select 1`)
	seedOwnerToRepair(t, ctx, db, repairedDocument, 1)
	var hidden bool
	if err := repairer.QueryRow(ctx, `select state is null and xact_start is null from pg_stat_activity where pid = $1`, int32(writer.Conn().PgConn().PID())).Scan(&hidden); err != nil || !hidden {
		t.Fatalf("control: the owner's login sees no state of the other login = %t, %v; want true", hidden, err)
	}
	if repaired, err := RepairMeaningVectorOwners(ctx, repairer, 10); repaired != 0 || !errors.Is(err, ErrMeaningVectorOwnerRepairStatisticsUnavailable) {
		t.Errorf("beside the hidden transaction the pass repaired %d owners, %v; want none and that the statistics are unavailable", repaired, err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if repaired, err := RepairMeaningVectorOwners(ctx, repairer, 10); err != nil || repaired != 1 {
		t.Errorf("once the hidden transaction has ended the pass repaired %d owners, %v; want 1", repaired, err)
	}
}
