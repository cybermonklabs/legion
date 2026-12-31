#!/usr/bin/env bash
# people-beside-cleanup.sh: how long Admit and Stored take while the clean-up of the paths runs on the same pool, with this tree's code and with main's
cat > /tmp/zz_beside_test.go <<'EOF'
package logindb_test

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

func TestBesideTheCleanUp(t *testing.T) {
	const poolSize, live, old = 8, 20000, 10000
	code := os.Getenv("BESIDE_CODE")
	for _, counted := range []string{"counted at 1 row", "counted when full"} {
		for _, readers := range []int{1, 8} {
			for _, kind := range []string{"Admit, a session in use", "Stored, a session in use", "Admit, a session unused for 40 days"} {
				t.Run(fmt.Sprintf("%s/%d/%s", counted, readers, kind), func(t *testing.T) {
					ctx := t.Context()
					url := storetest.URL(t)
					login, err := logindb.Open(ctx, "TEST_DATABASE_URL", url, time.Minute)
					if err != nil {
						t.Fatal(err)
					}
					defer login.Close()
					pool, err := login.OpenPool("the paths", poolSize, sessionpath.Store{Schema: login.Schema}.PrepareAdmit)
					if err != nil {
						t.Fatal(err)
					}
					defer pool.Close()
					admin, err := pgx.Connect(ctx, url)
					if err != nil {
						t.Fatal(err)
					}
					defer admin.Close(context.Background())
					do := func(sql string) {
						t.Helper()
						if _, err := admin.Exec(ctx, sql); err != nil {
							t.Fatalf("%s: %v", sql, err)
						}
					}
					fill := func(prefix, used string, rows int) {
						t.Helper()
						do(fmt.Sprintf(`insert into session_paths (session, path, link, set_at, used_at, programs)
							select '%s'||i, 'legacy', repeat('ab', 32), now(), %s, '{legacy}' from generate_series(1,%d) i`, prefix, used, rows))
					}
					paths := sessionpath.Store{Pool: pool, Schema: login.Schema}
					do(`alter table session_paths set (autovacuum_enabled = false)`)
					fill("few", "now()", 1)
					do(`analyze session_paths, session_path_changes`)
					together := func(n int, run func(i int) error) {
						t.Helper()
						var all sync.WaitGroup
						for i := range n {
							all.Go(func() {
								if err := run(i); err != nil {
									t.Error(err)
								}
							})
						}
						all.Wait()
					}
					warm := func() {
						for range 150 {
							together(poolSize, func(int) error {
								_, _, err := paths.Admit(ctx, sessionpath.Rules{}, sessionpath.Login{Session: "few1"})
								return err
							})
							together(poolSize, func(int) error {
								_, err := paths.Stored(ctx, sessionpath.Rules{}, sessionpath.Login{Session: "few1"})
								return err
							})
							together(poolSize, func(int) error { return paths.Sweep(ctx) })
						}
					}
					warm()
					keptPlans := 0
					var conns []*pgxpool.Conn
					for range poolSize {
						conn, err := pool.Acquire(ctx)
						if err != nil {
							t.Fatal(err)
						}
						conns = append(conns, conn)
						var kept bool
						if err := conn.QueryRow(ctx, `select coalesce(bool_or(generic_plans > 0), false) from pg_prepared_statements where statement like '%delete from%session_paths%' and statement not like '%pg_prepared%'`, pgx.QueryExecModeSimpleProtocol).Scan(&kept); err != nil {
							t.Fatal(err)
						}
						if kept {
							keptPlans++
						}
					}
					for _, conn := range conns {
						conn.Release()
					}
					fill("live", "now()", live)
					if counted == "counted when full" {
						fill("early", "now() - interval '40 days'", old)
						do(`analyze session_paths`)
						do(`delete from session_paths where session like 'early%'`)
						warm()
					}

					read := func(i int) error {
						var err error
						switch kind {
						case "Admit, a session in use":
							_, _, err = paths.Admit(ctx, sessionpath.Rules{}, sessionpath.Login{Session: fmt.Sprintf("live%d", i%live+1)})
						case "Stored, a session in use":
							_, err = paths.Stored(ctx, sessionpath.Rules{}, sessionpath.Login{Session: fmt.Sprintf("live%d", i%live+1)})
						default:
							_, _, err = paths.Admit(ctx, sessionpath.Rules{}, sessionpath.Login{Session: fmt.Sprintf("old%d-%d", i/1000000, i%1000000%old+1)})
						}
						return err
					}
					type span struct{ from, to time.Time }
					var alone, beside []time.Duration
					var sweeping time.Duration
					passes, waits, samples := 0, 0, 0
					var blocked = map[string]int{}
					measure := func(pass int, sweep bool) {
						var mu sync.Mutex
						var spans []span
						var stop atomic.Bool
						var reading sync.WaitGroup
						for r := range readers {
							reading.Go(func() {
								for i := 0; !stop.Load(); i++ {
									from := time.Now()
									if err := read(pass*1000000 + (r*1237+i*7919)%old); err != nil {
										t.Error(err)
										return
									}
									mu.Lock()
									spans = append(spans, span{from, time.Now()})
									mu.Unlock()
									time.Sleep(time.Millisecond)
								}
							})
						}
						time.Sleep(50 * time.Millisecond)
						began := time.Now()
						if sweep {
							done := make(chan error, 1)
							go func() { done <- paths.Sweep(ctx) }()
						watching:
							for {
								select {
								case err := <-done:
									if err != nil {
										t.Error(err)
									}
									break watching
								case <-time.After(5 * time.Millisecond):
									var waiting int
									var whose string
									if err := admin.QueryRow(ctx, `select count(*), coalesce(min(left(b.query, 40)), '') from pg_stat_activity a
										left join pg_stat_activity b on b.pid = any(pg_blocking_pids(a.pid)) where a.wait_event_type = 'Lock' and a.datname = current_database()`).Scan(&waiting, &whose); err != nil {
										t.Error(err)
									}
									samples++
									if waiting > 0 {
										waits++
										blocked[strings.Join(strings.Fields(whose), " ")]++
									}
								}
							}
						} else {
							time.Sleep(time.Second)
						}
						ended := time.Now()
						stop.Store(true)
						reading.Wait()
						for _, s := range spans {
							if s.from.Before(ended) && s.to.After(began) {
								if sweep {
									beside = append(beside, s.to.Sub(s.from))
								} else {
									alone = append(alone, s.to.Sub(s.from))
								}
							}
						}
						if sweep {
							sweeping += ended.Sub(began)
							passes++
						}
					}
					fill("old0-", "now() - interval '40 days'", old)
					if kind != "Admit, a session unused for 40 days" {
						measure(0, false)
					}
					for pass := 0; pass < 20 && sweeping < 3*time.Second; pass++ {
						if pass > 0 {
							fill(fmt.Sprintf("old%d-", pass), "now() - interval '40 days'", old)
						}
						measure(pass, true)
					}
					say := func(all []time.Duration) string {
						if len(all) == 0 {
							return "-"
						}
						slices.Sort(all)
						over := 0
						for _, d := range all {
							if d > 200*time.Millisecond {
								over++
							}
						}
						return fmt.Sprintf("median %.1f ms, slowest %.0f ms, over 0.2 s: %d of %d", float64(all[len(all)/2].Microseconds())/1000, float64(all[len(all)-1].Microseconds())/1000, over, len(all))
					}
					fmt.Printf("B|%s|%s|%d readers|%s|kept delete on %d of %d connections|%d passes of the clean-up, %.2f s each|alone: %s|beside: %s|lock waits in %d of %d looks %v\n",
						code, counted, readers, kind, keptPlans, poolSize, passes, sweeping.Seconds()/float64(passes), say(alone), say(beside), waits, samples, blocked)
				})
			}
		}
	}
}
EOF
cat > /tmp/login.patch <<'EOF'
diff --git a/packages/envoy/internal/cipher/logindb/logindb.go b/packages/envoy/internal/cipher/logindb/logindb.go
index 0bff4afe4dd..6ade8cb9c0d 100644
--- a/packages/envoy/internal/cipher/logindb/logindb.go
+++ b/packages/envoy/internal/cipher/logindb/logindb.go
@@ -123,6 +123,8 @@ func (d *Database) OpenPool(use string, size int, ready func(context.Context, *p
 	config := d.Pool.Config()
 	config.MaxConns, config.MinConns, config.MinIdleConns = int32(size), int32(size), 0
 	config.MaxConnLifetimeJitter = max(config.MaxConnLifetimeJitter, config.MaxConnLifetime)
+	// A login finds each row by a key. A plan kept while a table was nearly empty would read all of it at each login once it is full.
+	pgdsn.SetRuntimeParam(config.ConnConfig.RuntimeParams, "enable_seqscan", "off")
 	config.ShouldPing = func(_ context.Context, params pgxpool.ShouldPingParams) bool {
 		return params.IdleDuration > time.Second && params.Conn.PgConn().CheckConn() != nil
 	}
diff --git a/packages/envoy/internal/cipher/logindb/rows.go b/packages/envoy/internal/cipher/logindb/rows.go
index 7f1f1b93efb..f3287a7bc69 100644
--- a/packages/envoy/internal/cipher/logindb/rows.go
+++ b/packages/envoy/internal/cipher/logindb/rows.go
@@ -5,6 +5,7 @@ import (
 	"crypto/rand"
 	"encoding/hex"
 
+	"github.com/jackc/pgx/v5"
 	"github.com/jackc/pgx/v5/pgxpool"
 )
 
@@ -19,9 +20,16 @@ const deleteBatch = 1000
 
 // DeleteInBatches runs statement, which deletes at most $1 rows, until none is left for it, and at most
 // 10,000 rows.
+//
+// The statement has to pick those rows in a "with ... as materialized", which runs once. PostgreSQL may run a
+// limited subquery once for each row of the table, which takes seconds, and one that skips locked rows picks
+// others each time, so that more than $1 go.
+//
+// No connection keeps the plan: one that was made while the table held a single row takes seconds for each
+// round once the table is full.
 func DeleteInBatches(ctx context.Context, pool *pgxpool.Pool, statement string) error {
 	for range 10 {
-		tag, err := pool.Exec(ctx, statement, deleteBatch)
+		tag, err := pool.Exec(ctx, statement, pgx.QueryExecModeExec, deleteBatch)
 		if err != nil || tag.RowsAffected() < deleteBatch {
 			return err
 		}
diff --git a/packages/envoy/internal/cipher/sessionlist/sessionlist.go b/packages/envoy/internal/cipher/sessionlist/sessionlist.go
index 9b671ce5b86..e6cb4351e44 100644
--- a/packages/envoy/internal/cipher/sessionlist/sessionlist.go
+++ b/packages/envoy/internal/cipher/sessionlist/sessionlist.go
@@ -149,11 +149,13 @@ func (s Store) Differs(ctx context.Context, session string, l List) ([]string, e
 	return differs, nil
 }
 
-// Sweep deletes the lists that are over, the oldest first and at most 10,000. It asks for their end
-// once more at the delete: a login can renew its list while the delete waits for the row.
+// Sweep deletes the lists that are over, the oldest first and at most 10,000. It leaves a row that a login
+// has locked to a later sweep: that login can be renewing its list, and a sweep that waits for one row
+// while it has others locked could hold up a batch of logins.
 func (s Store) Sweep(ctx context.Context) error {
-	err := logindb.DeleteInBatches(ctx, s.Pool, `delete from `+s.table()+` where session in (select session from `+s.table()+`
-		where ends_at <= clock_timestamp() order by ends_at limit $1) and ends_at <= clock_timestamp()`)
+	err := logindb.DeleteInBatches(ctx, s.Pool, `with over as materialized (select session from `+s.table()+`
+		where ends_at <= clock_timestamp() order by ends_at limit $1 for update skip locked)
+		delete from `+s.table()+` held using over where held.session = over.session`)
 	if err != nil {
 		return fmt.Errorf("sessionlist: delete the lists that are over: %w", err)
 	}
diff --git a/packages/envoy/internal/cipher/sessionpath/store.go b/packages/envoy/internal/cipher/sessionpath/store.go
index 9d8ae54fc4a..2c5526745bb 100644
--- a/packages/envoy/internal/cipher/sessionpath/store.go
+++ b/packages/envoy/internal/cipher/sessionpath/store.go
@@ -130,8 +130,9 @@ func (s Store) selectRowAndNewestChange() string {
 	return `select p.session is not null, coalesce(p.path, ''), coalesce(p.link, ''), coalesce(p.holder, ''), p.programs,
 			coalesce(p.actor, false), coalesce(p.used_at <= clock_timestamp() - interval '1 day', false),
 			coalesce(c.place, 0), coalesce(c.link, ''), coalesce(c.to_path, ''),
-			case when p.session is null then (select p.path from unnest($3::text[]) with ordinality as replaced (session, place)
-				join ` + s.table("session_paths") + ` p on p.session = replaced.session and p.holder = $2 and ` + countsAtTheStart + `
+			case when p.session is null then (select stored.path from unnest($3::text[]) with ordinality as replaced (session, place)
+				cross join lateral (select p.path from ` + s.table("session_paths") + ` p where p.session = replaced.session and p.holder = $2
+					and ` + countsAtTheStart + ` limit 1) stored
 				order by replaced.place limit 1) end
 		from (select $1::text as session) asked
 		left join ` + s.table("session_paths") + ` p on p.session = asked.session and ` + countsAtTheStart + `
@@ -405,11 +406,13 @@ func (s Store) storeFirst(ctx context.Context, l Login, path Path, link string,
 	return tag.RowsAffected() == 1, nil
 }
 
-// Sweep deletes the rows that count as none, the longest unused first and at most 10,000. It asks for
-// their age once more at the delete: a connection can renew its path while the delete waits for the row.
+// Sweep deletes the rows that count as none, the longest unused first and at most 10,000. It leaves a row
+// that another transaction has locked to a later sweep: a connection can be renewing its path, and a sweep
+// that waits for one row while it has others locked could hold up a batch of logins.
 func (s Store) Sweep(ctx context.Context) error {
-	err := logindb.DeleteInBatches(ctx, s.Pool, `delete from `+s.table("session_paths")+` p where p.session in (select p.session from `+s.table("session_paths")+` p
-		where not `+counts+` order by p.used_at limit $1) and not `+counts)
+	err := logindb.DeleteInBatches(ctx, s.Pool, `with over as materialized (select p.session from `+s.table("session_paths")+` p
+		where not `+counts+` order by p.used_at limit $1 for update skip locked)
+		delete from `+s.table("session_paths")+` kept using over where kept.session = over.session`)
 	if err != nil {
 		return fmt.Errorf("sessionpath: delete the paths that count as none: %w", err)
 	}
EOF
t=packages/envoy/internal/cipher/logindb/zz_beside_test.go
run() { cp /tmp/zz_beside_test.go $t; (cd packages/envoy && BESIDE_CODE=$1 go test -tags testhooks -count=1 -timeout 20m -run TestBesideTheCleanUp ./internal/cipher/logindb/ -v 2>&1 | grep -E "^B\||FAIL|panic|^ok|_test.go:[0-9]+:|cannot|undefined"); rm $t; }
rm -f packages/envoy/internal/cipher/logindb/kept_plan_test.go
nproc
run "this change"
patch -R -p1 < /tmp/login.patch || exit 1
run main
echo "BESIDE_EXIT 0"
