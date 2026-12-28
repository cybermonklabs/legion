package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testwait"
)

const legacyBindingOwnerSQL = `select pg_advisory_xact_lock($1, hashtext($2::text)) as owner_lock`

const legacyBindingApprovalsSQL = `select pg_advisory_xact_lock(hashtextextended('machine_login_approvals:' || lower(btrim($1)), 0))`

const legacyBindingApprovalsTrySQL = `select pg_try_advisory_xact_lock(hashtextextended('machine_login_approvals:' || lower(btrim($1)), 0))`

const legacyBindingSnippetSQL = `select pg_advisory_xact_lock(hashtext('dispatch-github-snippet-cache'), 0)`

const legacyBindingSearchSQL = `select pg_advisory_xact_lock(hashtext('dispatch-search-items'), 0)`

const legacyBindingGraphQLKey = `hashtextextended('dispatch/github/graphql:' || $1::bigint::text || ':' || $2::boolean::text, 0)`

const legacyBindingGraphQLSQL = `select pg_advisory_lock(` + legacyBindingGraphQLKey + `)`

const legacyBindingGraphQLTrySQL = `select pg_try_advisory_lock(` + legacyBindingGraphQLKey + `)`

const legacyBindingGraphQLUnlockSQL = `select pg_advisory_unlock(` + legacyBindingGraphQLKey + `)`

const legacyBindingInstallation int64 = 728749

type legacyBindingIdentity struct {
	Class     int64
	Object    int64
	Subobject int32
	Mode      string
}

type legacyBindingLedger map[string]legacyBindingIdentity

func (ledger legacyBindingLedger) see(t *testing.T, family, category string, moves bool, held legacyBindingIdentity) {
	t.Helper()
	key := family + "/" + category
	if first, seen := ledger[key]; seen && first != held {
		t.Fatalf("%s held %v and then %v, want one identity in both directions", key, first, held)
	}
	ledger[key] = held
	if category == "" {
		return
	}
	base, ok := ledger[family+"/"]
	if !ok {
		t.Fatalf("%s ran before its default resolution recorded an identity", key)
	}
	if (held != base) != moves {
		t.Fatalf("%s holds %v against the default %v, want moved=%t", key, held, base, moves)
	}
}

type legacyBindingShadow struct {
	create string
	drop   string
	moves  bool
	probe  string
}

var legacyBindingShadows = map[string]legacyBindingShadow{
	"hashtext": {
		create: `create function public.hashtext(pg_catalog.text) returns pg_catalog.int4 language sql immutable as $$
			select pg_catalog.hashtext($1) OPERATOR(pg_catalog.#) 104729 $$`,
		drop:  `drop function public.hashtext(pg_catalog.text)`,
		moves: true,
	},
	"hashtextextended": {
		create: `create function public.hashtextextended(pg_catalog.text, pg_catalog.int8) returns pg_catalog.int8 language sql immutable as $$
			select pg_catalog.hashtextextended($1, $2) OPERATOR(pg_catalog.#) 104729::pg_catalog.int8 $$`,
		drop:  `drop function public.hashtextextended(pg_catalog.text, pg_catalog.int8)`,
		moves: true,
	},
	"seed overload": {
		create: `create function public.hashtextextended(pg_catalog.text, pg_catalog.int4) returns pg_catalog.int8 language sql immutable as $$
			select pg_catalog.hashtextextended($1, $2::pg_catalog.int8) OPERATOR(pg_catalog.#) 104729::pg_catalog.int8 $$`,
		drop:  `drop function public.hashtextextended(pg_catalog.text, pg_catalog.int4)`,
		moves: true,
	},
	"lower": {
		create: `create function public.lower(pg_catalog.text) returns pg_catalog.text language sql immutable as $$
			select pg_catalog.lower($1) OPERATOR(pg_catalog.||) ':lower' $$`,
		drop:  `drop function public.lower(pg_catalog.text)`,
		moves: true,
	},
	"btrim": {
		create: `create function public.btrim(pg_catalog.text) returns pg_catalog.text language sql immutable as $$
			select pg_catalog.btrim($1) OPERATOR(pg_catalog.||) ':trim' $$`,
		drop:  `drop function public.btrim(pg_catalog.text)`,
		moves: true,
	},
	"operator": {
		create: `create function public.legacy_binding_concat(pg_catalog.text, pg_catalog.text) returns pg_catalog.text language sql immutable as $$
				select $1 OPERATOR(pg_catalog.||) ':operator:' OPERATOR(pg_catalog.||) $2 $$;
			create operator public.|| (leftarg = pg_catalog.text, rightarg = pg_catalog.text, function = public.legacy_binding_concat)`,
		drop:  `drop operator public.|| (pg_catalog.text, pg_catalog.text); drop function public.legacy_binding_concat(pg_catalog.text, pg_catalog.text)`,
		moves: true,
	},
	"two-key advisory": {
		create: `create function public.pg_advisory_xact_lock(pg_catalog.int4, pg_catalog.int4) returns void language sql as $$
			select pg_catalog.pg_advisory_xact_lock($1, $2 OPERATOR(pg_catalog.#) 4096) $$`,
		drop:  `drop function public.pg_advisory_xact_lock(pg_catalog.int4, pg_catalog.int4)`,
		moves: true,
	},
	"one-key advisory": {
		create: `create function public.pg_advisory_xact_lock(pg_catalog.int8) returns void language sql as $$
				select pg_catalog.pg_advisory_xact_lock($1 OPERATOR(pg_catalog.#) 4096::pg_catalog.int8) $$;
			create function public.pg_try_advisory_xact_lock(pg_catalog.int8) returns boolean language sql as $$
				select pg_catalog.pg_try_advisory_xact_lock($1 OPERATOR(pg_catalog.#) 4096::pg_catalog.int8) $$`,
		drop:  `drop function public.pg_advisory_xact_lock(pg_catalog.int8); drop function public.pg_try_advisory_xact_lock(pg_catalog.int8)`,
		moves: true,
	},
	"session advisory": {
		create: `create function public.pg_advisory_lock(pg_catalog.int8) returns void language sql as $$
				select pg_catalog.pg_advisory_lock($1 OPERATOR(pg_catalog.#) 4096::pg_catalog.int8) $$;
			create function public.pg_try_advisory_lock(pg_catalog.int8) returns boolean language sql as $$
				select pg_catalog.pg_try_advisory_lock($1 OPERATOR(pg_catalog.#) 4096::pg_catalog.int8) $$;
			create function public.pg_advisory_unlock(pg_catalog.int8) returns boolean language sql as $$
				select pg_catalog.pg_advisory_unlock($1 OPERATOR(pg_catalog.#) 4096::pg_catalog.int8) $$`,
		drop:  `drop function public.pg_advisory_lock(pg_catalog.int8); drop function public.pg_try_advisory_lock(pg_catalog.int8); drop function public.pg_advisory_unlock(pg_catalog.int8)`,
		moves: true,
	},
	"text domain": {
		create: `create domain public.text as pg_catalog.text check (value OPERATOR(pg_catalog.<>) 'legacy-binding-rejected' and value OPERATOR(pg_catalog.<>) 'issue:legacy-binding-rejected' and value OPERATOR(pg_catalog.<>) '728750')`,
		drop:   `drop domain public.text`,
		probe:  `select 'legacy-binding-rejected'::text`,
	},
}

func legacyBindingCategories(shadows []string) []string {
	return append([]string{""}, shadows...)
}

func legacyBindingPool(t *testing.T, database *Store, publicFirst bool) *Pool {
	t.Helper()
	config := database.Pool.Config()
	config.MaxConns, config.MinConns, config.MinIdleConns = 4, 0, 0
	if publicFirst {
		config.ConnConfig.RuntimeParams["search_path"] = "public, pg_catalog"
	}
	opened, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	pool := NewPool(opened)
	t.Cleanup(pool.Close)
	return pool
}

func legacyBindingInstall(t *testing.T, database *Store, category string) legacyBindingShadow {
	t.Helper()
	shadow := legacyBindingShadows[category]
	if _, err := database.Pool.Exec(t.Context(), shadow.create); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := database.Pool.Exec(context.Background(), shadow.drop); err != nil {
			t.Errorf("remove the %s shadow: %v", category, err)
		}
	})
	return shadow
}

func legacyBindingProbe(t *testing.T, pool *Pool, shadow legacyBindingShadow) {
	t.Helper()
	if shadow.probe == "" {
		return
	}
	var ignored string
	if err := pool.QueryRow(t.Context(), shadow.probe).Scan(&ignored); !ReadSQLState(err).Is("23514") {
		t.Fatalf("the shadow's probe answered %v, want a domain check violation proving the unqualified name resolved to it", err)
	}
}

func legacyBindingLocks(t *testing.T, observer *Pool, pid uint32, granted bool) []legacyBindingIdentity {
	t.Helper()
	rows, err := observer.Query(t.Context(), `select classid::pg_catalog.int8, objid::pg_catalog.int8, objsubid::pg_catalog.int4, mode
		from pg_catalog.pg_locks where locktype = 'advisory' and pid = $1::pg_catalog.int4 and granted = $2::pg_catalog.bool
		order by classid, objid, objsubid, mode`, int32(pid), granted)
	if err != nil {
		t.Fatal(err)
	}
	locks, err := pgx.CollectRows(rows, pgx.RowToStructByPos[legacyBindingIdentity])
	if err != nil {
		t.Fatal(err)
	}
	return locks
}

func legacyBindingBegin(t *testing.T, pool *Pool) pgx.Tx {
	t.Helper()
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func legacyBindingBaseline(t *testing.T, database *Store, statement string, args ...any) legacyBindingIdentity {
	t.Helper()
	conn, err := database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = conn.Conn().Close(context.Background())
	}()
	if _, err := tx.Exec(t.Context(), statement, args...); err != nil {
		t.Fatal(err)
	}
	held := legacyBindingLocks(t, database.Pool, conn.Conn().PgConn().PID(), true)
	if len(held) != 1 {
		t.Fatalf("the ordinary previous statement holds %v, want one advisory identity", held)
	}
	return held[0]
}

func legacyBindingExclude(t *testing.T, database *Store, pool *Pool, hold, wait func(context.Context, pgx.Tx) error, whileHeld func([]legacyBindingIdentity)) legacyBindingIdentity {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	holder := legacyBindingBegin(t, pool)
	waiter := legacyBindingBegin(t, pool)
	if err := hold(ctx, holder); err != nil {
		t.Fatal(err)
	}
	held := legacyBindingLocks(t, database.Pool, holder.Conn().PgConn().PID(), true)
	if len(held) != 1 || held[0].Mode != "ExclusiveLock" {
		t.Fatalf("the holder's advisory identity is %v, want one exclusive lock", held)
	}
	answered, exited := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(exited)
		answered <- wait(ctx, waiter)
	}()
	defer func() {
		cancel()
		_ = holder.Rollback(context.Background())
		<-exited
	}()
	testwait.UntilBeforeAnswer(t, "the other form to wait on the held advisory identity", "the waiting form", answered, func() ([]legacyBindingIdentity, bool) {
		waiting := legacyBindingLocks(t, database.Pool, waiter.Conn().PgConn().PID(), false)
		return waiting, slices.Equal(waiting, held)
	})
	if whileHeld != nil {
		whileHeld(held)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the waiting form to acquire after the release", answered); err != nil {
		t.Fatal(err)
	}
	if got := legacyBindingLocks(t, database.Pool, waiter.Conn().PgConn().PID(), true); !slices.Equal(got, held) {
		t.Fatalf("after the release the waiter holds %v, want %v", got, held)
	}
	if err := waiter.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return held[0]
}

func legacyBindingApprovalTries(t *testing.T, database *Store, pool *Pool, email string, identity []legacyBindingIdentity, free bool) {
	t.Helper()
	for _, current := range []bool{false, true} {
		tx := legacyBindingBegin(t, pool)
		var got bool
		var err error
		if current {
			err = tryMachineLoginApprovals(t.Context(), tx, email)
			got = err == nil
			if !free && errors.Is(err, ErrMachineLoginApprovalInFlight) {
				err = nil
			}
		} else {
			err = tx.QueryRow(t.Context(), legacyBindingApprovalsTrySQL, email).Scan(&got)
		}
		if err != nil || got != free {
			t.Fatalf("the approval try (current=%t) answered held=%t, error=%v, want held=%t", current, got, err, free)
		}
		locks := legacyBindingLocks(t, database.Pool, tx.Conn().PgConn().PID(), true)
		if !free && len(locks) != 0 || free && !slices.Equal(locks, identity) {
			t.Fatalf("the approval try (current=%t) holds %v, want held=%t on %v", current, locks, free, identity)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRestoredTransactionLocksExcludeTheirPreviousForms(t *testing.T) {
	t.Parallel()
	t.Log("previous statements: release 854c264ee3aa8477c7c4077acd9e76796c06094d")
	database := openTestStore(t)
	owner := IssueOwner("legacy-binding-owner")
	const email = "  MiXeD@Example.TEST  "
	retake := func(ctx context.Context, tx pgx.Tx) error {
		return RunWrite(ctx, tx, func(batch *WriteBatch) error {
			QueueLockOwner(batch, owner)
			return nil
		})
	}
	approvals := func(ctx context.Context, tx pgx.Tx) error {
		return LockMachineLoginApprovals(ctx, tx, email)
	}
	families := []struct {
		name      string
		previous  string
		args      []any
		current   func(context.Context, pgx.Tx) error
		shadows   []string
		readPhase bool
		tries     bool
	}{
		{name: "queued owner retake", previous: legacyBindingOwnerSQL, args: []any{int32(0x4F574E52), "issue:legacy-binding-owner"}, current: retake, shadows: []string{"hashtext", "two-key advisory", "text domain"}, readPhase: true},
		{name: "machine approvals", previous: legacyBindingApprovalsSQL, args: []any{email}, current: approvals, shadows: []string{"hashtextextended", "seed overload", "lower", "btrim", "operator", "one-key advisory"}, tries: true},
		{name: "snippet publication", previous: legacyBindingSnippetSQL, current: lockSnippetCachePublication, shadows: []string{"hashtext", "two-key advisory"}},
		{name: "search items", previous: legacyBindingSearchSQL, current: lockSearchItems, shadows: []string{"hashtext", "two-key advisory"}},
	}
	ledger := legacyBindingLedger{}
	for _, family := range families {
		t.Run(family.name, func(t *testing.T) {
			ledger[family.name+"/"] = legacyBindingBaseline(t, database, family.previous, family.args...)
			previous := func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, family.previous, family.args...)
				return err
			}
			for _, category := range legacyBindingCategories(family.shadows) {
				name := category
				if category == "" {
					name = "default catalog resolution"
				}
				t.Run(name, func(t *testing.T) {
					var shadow legacyBindingShadow
					if category != "" {
						shadow = legacyBindingInstall(t, database, category)
					}
					pool := legacyBindingPool(t, database, category != "")
					legacyBindingProbe(t, pool, shadow)
					for _, currentHolds := range []bool{false, true} {
						direction := "previous holds and current waits"
						hold, wait := previous, family.current
						if currentHolds {
							direction, hold, wait = "current holds and previous waits", family.current, previous
						}
						t.Run(direction, func(t *testing.T) {
							var whileHeld func([]legacyBindingIdentity)
							if family.tries {
								whileHeld = func(held []legacyBindingIdentity) {
									legacyBindingApprovalTries(t, database, pool, email, held, false)
								}
							}
							held := legacyBindingExclude(t, database, pool, hold, wait, whileHeld)
							ledger.see(t, family.name, category, shadow.moves, held)
							if family.tries {
								legacyBindingApprovalTries(t, database, pool, email, []legacyBindingIdentity{held}, true)
							}
						})
					}
					if !family.readPhase {
						return
					}
					t.Run("the shipped read-phase lock keeps its catalog binding", func(t *testing.T) {
						for _, primary := range []struct {
							name string
							take func(context.Context, pgx.Tx) error
						}{
							{"separate primary and retake", func(ctx context.Context, tx pgx.Tx) error {
								if err := LockOwner(ctx, tx, owner); err != nil {
									return err
								}
								base := ledger[family.name+"/"]
								if held := legacyBindingLocks(t, database.Pool, tx.Conn().PgConn().PID(), true); len(held) != 1 || held[0] != base {
									return fmt.Errorf("the read-phase lock holds %v, want the catalog identity %v", held, base)
								}
								return retake(ctx, tx)
							}},
							{"queued primary and retake", func(ctx context.Context, tx pgx.Tx) error {
								return RunWrite(ctx, tx, func(batch *WriteBatch) error {
									QueueLockOwners(batch, "", owner)
									QueueLockOwner(batch, owner)
									return nil
								})
							}},
						} {
							t.Run(primary.name, func(t *testing.T) {
								tx := legacyBindingBegin(t, pool)
								if err := primary.take(t.Context(), tx); err != nil {
									t.Fatal(err)
								}
								base := ledger[family.name+"/"]
								want := 1
								if shadow.moves {
									want = 2
								}
								if after := legacyBindingLocks(t, database.Pool, tx.Conn().PgConn().PID(), true); len(after) != want || !slices.Contains(after, base) {
									t.Fatalf("the primary and retake leave %v, want the catalog identity %v and %d identities", after, base, want)
								}
							})
						}
					})
					if category == "text domain" {
						t.Run("both queued owner forms enforce the unqualified text domain", func(t *testing.T) {
							for _, current := range []bool{false, true} {
								tx := legacyBindingBegin(t, pool)
								var err error
								if current {
									err = RunWrite(t.Context(), tx, func(batch *WriteBatch) error {
										QueueLockOwner(batch, IssueOwner("legacy-binding-rejected"))
										return nil
									})
								} else {
									_, err = tx.Exec(t.Context(), legacyBindingOwnerSQL, int32(0x4F574E52), "issue:legacy-binding-rejected")
								}
								if !ReadSQLState(err).Is("23514") {
									t.Fatalf("the queued owner form (current=%t) answered %v, want the text domain's check violation", current, err)
								}
								if err := tx.Rollback(t.Context()); err != nil {
									t.Fatal(err)
								}
							}
						})
					}
				})
			}
		})
	}
}

func legacyBindingSession(t *testing.T, pool *Pool) *pgxpool.Conn {
	t.Helper()
	conn, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = conn.Conn().Close(context.Background())
		conn.Release()
	})
	return conn
}

func legacyBindingLaneLock(t *testing.T, observer *Pool, bulk bool) legacyBindingIdentity {
	t.Helper()
	application := "dispatch-github-graphql-targeted"
	if bulk {
		application = "dispatch-github-graphql-bulk"
	}
	var lock legacyBindingIdentity
	if err := observer.QueryRow(t.Context(), `select l.classid::pg_catalog.int8, l.objid::pg_catalog.int8, l.objsubid::pg_catalog.int4, l.mode
		from pg_catalog.pg_locks l join pg_catalog.pg_stat_activity a on a.pid = l.pid
		where l.locktype = 'advisory' and l.granted and a.application_name = $1
			and a.datname = pg_catalog.current_database()`, application).Scan(&lock.Class, &lock.Object, &lock.Subobject, &lock.Mode); err != nil {
		t.Fatal(err)
	}
	return lock
}

func legacyBindingGraphQLFree(t *testing.T, conn *pgxpool.Conn, bulk bool) {
	t.Helper()
	var free bool
	if err := conn.QueryRow(t.Context(), legacyBindingGraphQLTrySQL, legacyBindingInstallation, bulk).Scan(&free); err != nil || !free {
		t.Fatalf("the released GraphQL key is free=%t: %v", free, err)
	}
	if err := conn.QueryRow(t.Context(), legacyBindingGraphQLUnlockSQL, legacyBindingInstallation, bulk).Scan(&free); err != nil || !free {
		t.Fatalf("the independent probe's release answered %t: %v", free, err)
	}
}

func legacyBindingGraphQLPreviousHolds(t *testing.T, database *Store, pool *Pool, bulk bool) legacyBindingIdentity {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	previous := legacyBindingSession(t, pool)
	if _, err := previous.Exec(ctx, legacyBindingGraphQLSQL, legacyBindingInstallation, bulk); err != nil {
		t.Fatal(err)
	}
	held := legacyBindingLocks(t, database.Pool, previous.Conn().PgConn().PID(), true)
	if len(held) != 1 || held[0].Mode != "ExclusiveLock" {
		t.Fatalf("the earlier GraphQL session holds %v, want one exclusive lock", held)
	}
	var slot struct {
		release func()
		err     error
	}
	took, exited := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(exited)
		slot.release, slot.err = pool.TakeGraphQLSlot(ctx, legacyBindingInstallation, bulk)
		took <- slot.err
	}()
	defer func() {
		cancel()
		_ = previous.Conn().Close(context.Background())
		<-exited
		if slot.release != nil {
			slot.release()
		}
	}()
	testwait.UntilBeforeAnswer(t, "TakeGraphQLSlot to queue on the earlier key", "TakeGraphQLSlot", took, func() (bool, bool) {
		var queued bool
		if err := database.Pool.QueryRow(ctx, `select exists (select from pg_catalog.pg_locks
			where locktype = 'advisory' and not granted and classid::pg_catalog.int8 = $1 and objid::pg_catalog.int8 = $2
				and objsubid::pg_catalog.int4 = $3 and $4::pg_catalog.int4 = any(pg_catalog.pg_blocking_pids(pid)))`,
			held[0].Class, held[0].Object, held[0].Subobject, int32(previous.Conn().PgConn().PID())).Scan(&queued); err != nil {
			t.Fatal(err)
		}
		return queued, queued
	})
	var unlocked bool
	if err := previous.QueryRow(ctx, legacyBindingGraphQLUnlockSQL, legacyBindingInstallation, bulk).Scan(&unlocked); err != nil || !unlocked {
		t.Fatalf("release the earlier GraphQL slot: %t, %v", unlocked, err)
	}
	if err := testwait.Receive(t, "TakeGraphQLSlot after the earlier release", took); err != nil {
		t.Fatal(err)
	}
	if lane := legacyBindingLaneLock(t, database.Pool, bulk); lane != held[0] {
		t.Fatalf("the current lane holds %v, want %v", lane, held[0])
	}
	slot.release()
	slot.release = nil
	legacyBindingGraphQLFree(t, previous, bulk)
	return held[0]
}

func legacyBindingGraphQLCurrentHolds(t *testing.T, database *Store, pool *Pool, bulk bool) legacyBindingIdentity {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	release, err := pool.TakeGraphQLSlot(ctx, legacyBindingInstallation, bulk)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if release != nil {
			release()
		}
	}()
	held := legacyBindingLaneLock(t, database.Pool, bulk)
	previous := legacyBindingSession(t, pool)
	answered, exited := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(exited)
		_, err := previous.Exec(ctx, legacyBindingGraphQLSQL, legacyBindingInstallation, bulk)
		answered <- err
	}()
	defer func() {
		cancel()
		if release != nil {
			release()
			release = nil
		}
		<-exited
	}()
	testwait.UntilBeforeAnswer(t, "the earlier GraphQL form to queue on the current key", "the earlier lock", answered, func() ([]legacyBindingIdentity, bool) {
		waiting := legacyBindingLocks(t, database.Pool, previous.Conn().PgConn().PID(), false)
		return waiting, slices.Equal(waiting, []legacyBindingIdentity{held})
	})
	release()
	release = nil
	if err := testwait.Receive(t, "the earlier GraphQL form after the current release", answered); err != nil {
		t.Fatal(err)
	}
	if got := legacyBindingLocks(t, database.Pool, previous.Conn().PgConn().PID(), true); !slices.Equal(got, []legacyBindingIdentity{held}) {
		t.Fatalf("the earlier waiter holds %v, want %v", got, held)
	}
	var unlocked bool
	if err := previous.QueryRow(ctx, legacyBindingGraphQLUnlockSQL, legacyBindingInstallation, bulk).Scan(&unlocked); err != nil || !unlocked {
		t.Fatalf("release the earlier GraphQL slot: %t, %v", unlocked, err)
	}
	release, err = pool.TakeGraphQLSlot(ctx, legacyBindingInstallation, bulk)
	if err != nil {
		t.Fatal(err)
	}
	if again := legacyBindingLaneLock(t, database.Pool, bulk); again != held {
		t.Fatalf("the next current acquisition holds %v, want %v", again, held)
	}
	release()
	release = nil
	legacyBindingGraphQLFree(t, previous, bulk)
	return held
}

func TestRestoredGraphQLSlotExcludesItsPreviousForm(t *testing.T) {
	t.Parallel()
	t.Log("previous statements: main 69fb9505be6f08b24993bef3f2ac4f61ff609cd4")
	database := openTestStore(t)
	ledger := legacyBindingLedger{}
	for _, bulk := range []bool{false, true} {
		family := fmt.Sprintf("GraphQL bulk=%t", bulk)
		ledger[family+"/"] = legacyBindingBaseline(t, database, legacyBindingGraphQLSQL, legacyBindingInstallation, bulk)
	}
	for _, category := range legacyBindingCategories([]string{"hashtextextended", "seed overload", "operator", "session advisory", "text domain"}) {
		name := category
		if category == "" {
			name = "default catalog resolution"
		}
		t.Run(name, func(t *testing.T) {
			var shadow legacyBindingShadow
			if category != "" {
				shadow = legacyBindingInstall(t, database, category)
			}
			pool := legacyBindingPool(t, database, category != "")
			legacyBindingProbe(t, pool, shadow)
			for _, bulk := range []bool{false, true} {
				family := fmt.Sprintf("GraphQL bulk=%t", bulk)
				t.Run(family, func(t *testing.T) {
					t.Run("previous holds and current waits", func(t *testing.T) {
						held := legacyBindingGraphQLPreviousHolds(t, database, pool, bulk)
						ledger.see(t, family, category, shadow.moves, held)
					})
					t.Run("current holds, previous waits, and the next acquisition succeeds", func(t *testing.T) {
						held := legacyBindingGraphQLCurrentHolds(t, database, pool, bulk)
						ledger.see(t, family, category, shadow.moves, held)
					})
				})
			}
			if category == "text domain" {
				t.Run("both session forms enforce the unqualified text domain", func(t *testing.T) {
					for _, current := range []bool{false, true} {
						var err error
						if current {
							var release func()
							release, err = pool.TakeGraphQLSlot(t.Context(), 728750, false)
							if release != nil {
								release()
							}
						} else {
							previous := legacyBindingSession(t, pool)
							_, err = previous.Exec(t.Context(), legacyBindingGraphQLSQL, int64(728750), false)
						}
						if !ReadSQLState(err).Is("23514") {
							t.Fatalf("the GraphQL form (current=%t) answered %v, want the text domain's check violation", current, err)
						}
					}
				})
			}
			t.Run("normal and bulk keys stay separate", func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				normal, err := pool.TakeGraphQLSlot(ctx, legacyBindingInstallation, false)
				if err != nil {
					t.Fatal(err)
				}
				defer normal()
				bulk, err := pool.TakeGraphQLSlot(ctx, legacyBindingInstallation, true)
				if err != nil {
					t.Fatal(err)
				}
				defer bulk()
				if normalLock, bulkLock := legacyBindingLaneLock(t, database.Pool, false), legacyBindingLaneLock(t, database.Pool, true); normalLock == bulkLock {
					t.Fatalf("normal and bulk slots share advisory identity %v", normalLock)
				}
			})
		})
	}
}
