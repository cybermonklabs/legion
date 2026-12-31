#!/usr/bin/env bash
# people-shared-1.sh PROBE...: vet, the count of commits red and green, the three packages' tests, and the probe of a wave at the database alone for each number of batches at once
set -uo pipefail
export GOMAXPROCS=8
cd packages/envoy
P=(./internal/cipher/logindb/ ./internal/cipher/sessionpath/ ./internal/cipher/sessionlist/ ./internal/cipher/natscallout/ ./cmd/cipherd/)
go vet "${P[@]}"; printf 'SHARED_VET_plain %d\n' "$?"
go vet -tags testhooks "${P[@]}"; printf 'SHARED_VET_testhooks %d\n' "$?"
W=internal/cipher/logindb/writes.go
cp "$W" /tmp/writes.go
T='^TestTheSignInsThatWaitAtTheSameMomentShareOneCommit$'
one() { go test -tags testhooks -count=1 -timeout 5m -v -run "$T" "$@" ./internal/cipher/logindb/ 2>&1 | grep -aE '^\s*--- |^(ok|FAIL|PASS|panic)|_test\.go:|expected|actual|Messages|WARNING: DATA RACE' | cut -c1-300; }
echo SHARED_RED; sed -i 's/if err := with.send(ctx, w); err == nil || ctx.Err() != nil {/if err := error(nil); false {/' "$W"; git diff --quiet HEAD -- "$W" 2>/dev/null; cmp -s "$W" /tmp/writes.go && echo "the red edit did not apply"
sed -i 's/testwait.Eventually(t, "each sign-in to wait.*$/testwait.Pause(time.Second)/' internal/cipher/logindb/writes_test.go; one; cp /tmp/writes.go "$W"; git checkout -- internal/cipher/logindb/writes_test.go
echo SHARED_GREEN; one -race
go test -tags testhooks -count=1 -timeout 15m ./internal/cipher/logindb/ ./internal/cipher/sessionpath/ ./internal/cipher/sessionlist/ 2>&1 | grep -aE '^\s*--- FAIL|^(ok|FAIL|panic)|_test\.go:[0-9]+: ' | cut -c1-300; printf 'SHARED_PACKAGES_EXIT %d\n' "${PIPESTATUS[0]}"
cat > internal/cipher/logindb/probe_test.go <<'GO'
package logindb_test

import (
	"context"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

func TestProbe(t *testing.T) {
	const sessions, slots, size = 21700, 64, 8
	ctx := t.Context()
	admin, err := pgx.Connect(ctx, os.Getenv("BROKER_TEST_DATABASE_URL"))
	require.NoError(t, err)
	for _, s := range []string{"alter system set fsync = on", "alter system set commit_siblings = 0", "select pg_reload_conf()"} {
		_, err = admin.Exec(ctx, s)
		require.NoError(t, err)
	}
	time.Sleep(time.Second)
	for _, delay := range []int{0, 700} {
		login := open(t, storetest.URL(t, fmt.Sprintf("commit_delay=%d", delay), "synchronous_commit=on"))
		var fsync, sync1, delayed string
		require.NoError(t, login.Pool.QueryRow(ctx, "select current_setting('fsync'), current_setting('synchronous_commit'), current_setting('commit_delay')").Scan(&fsync, &sync1, &delayed))
		_, err = login.Pool.Exec(ctx, "create table if not exists probe_commit (n int)")
		require.NoError(t, err)
		began := time.Now()
		for range 300 {
			_, err = login.Pool.Exec(ctx, "insert into probe_commit values (1)")
			require.NoError(t, err)
		}
		fmt.Printf("PROBE delay=%d fsync=%s sync=%s set=%s one_commit_ms=%.3f\n", delay, fsync, sync1, delayed, time.Since(began).Seconds()*1000/300)
		type side struct {
			name   string
			paths  [2]sessionpath.Store
			lists  [2]sessionlist.Store
			native bool
		}
		build := func(name string, native, shared bool) side {
			s := side{name: name, native: native}
			for i := range 2 {
				pool, err := login.OpenPool(name, size, func(ctx context.Context, conn *pgx.Conn) error {
					if err := (sessionpath.Store{Schema: login.Schema}).PrepareAdmit(ctx, conn); err != nil {
						return err
					}
					if err := (sessionlist.Store{Schema: login.Schema}).PrepareHold(ctx, conn); err != nil {
						return err
					}
					return logindb.PrepareWrites(ctx, conn)
				})
				require.NoError(t, err)
				t.Cleanup(pool.Close)
				openAll(t, pool)
				var writes *logindb.Writes
				if shared {
					writes = logindb.NewWrites(pool)
				}
				s.paths[i] = sessionpath.Store{Pool: pool, Schema: login.Schema, Writes: writes}
				s.lists[i] = sessionlist.Store{Pool: pool, Schema: login.Schema, Writes: writes}
			}
			return s
		}
		sides := []side{build("old", false, false), build("alone", true, false), build("shared", true, true)}
		rules := sessionpath.Rules{Offer: sessionpath.Offered}
		both := []sessionpath.Path{sessionpath.Legacy, sessionpath.Native}
		wave := func(s side) (time.Duration, int64, int64) {
			var late, failed atomic.Int64
			work := make(chan int, sessions)
			for n := range sessions {
				work <- n
			}
			close(work)
			var all sync.WaitGroup
			began := time.Now()
			for i := range 2 {
				for range slots {
					all.Go(func() {
						for n := range work {
							session := fmt.Sprintf("ses_%06d", n)
							for {
								told := sessionpath.Told{Path: sessionpath.Legacy}
								if s.native {
									told.Path = sessionpath.Native
								}
								bound, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
								_, refused, err := s.paths[i].Admit(bound, rules, sessionpath.Login{Session: session, Holder: "person:example-owner", Told: told, Programs: both})
								cancel()
								if err == nil && refused == nil && s.native {
									var id string
									bound, cancel = context.WithTimeout(ctx, 200*time.Millisecond)
									id, _, err = s.lists[i].Hold(bound, session, sessionlist.List{Access: "person", Projects: []string{"ACME", "PRIV"}, Identity: "person:example-owner"}, 10*time.Minute)
									cancel()
									if err == nil && id == "" {
										failed.Add(1)
									}
								}
								if refused != nil {
									failed.Add(1)
									fmt.Printf("PROBE refused %+v\n", refused)
									break
								}
								if err == nil {
									break
								}
								late.Add(1)
							}
						}
					})
				}
			}
			all.Wait()
			return time.Since(began), late.Load(), failed.Load()
		}
		exec := func(sql string) {
			_, err := login.Pool.Exec(ctx, sql)
			require.NoError(t, err)
		}
		commits := func() (n int64) {
			var f int64
			require.NoError(t, admin.QueryRow(ctx, "select (select sum(xact_commit) from pg_stat_database)::bigint, (select coalesce(sum(fsyncs),0) from pg_stat_io where object='wal')::bigint").Scan(&n, &f))
			return n<<24 | f
		}
		for round := range 4 {
			for k := range sides {
				s := sides[(round+k)%len(sides)]
				exec("truncate session_paths, session_lists")
				for _, kind := range []string{"first", "known", "over"} {
					if kind == "over" {
						exec("update session_lists set ends_at = clock_timestamp() - interval '1 second'")
						exec("vacuum session_lists")
					}
					time.Sleep(1200 * time.Millisecond)
					before := commits()
					took, late, failed := wave(s)
					time.Sleep(1200 * time.Millisecond)
					after := commits()
					fmt.Printf("PROBE delay=%d round=%d side=%s kind=%s s=%.2f late=%d failed=%d commits=%d fsyncs=%d\n", delay, round, s.name, kind, took.Seconds(), late, failed, after>>24-before>>24, after&0xffffff-before&0xffffff)
				}
			}
		}
	}
	_ = pgxpool.Config{}
}
GO
for lanes in "$@"; do
  sed -i "s/^const batchesAtOnce = .*/const batchesAtOnce = $lanes/" "$W"; echo "PROBE_LANES $lanes"
  go test -tags testhooks -count=1 -timeout 25m -v -run '^TestProbe$' ./internal/cipher/logindb/ 2>&1 | grep -aE '^PROBE|^\s*--- |^(ok|FAIL|panic)|_test\.go:|Error:' | cut -c1-260
done
nproc; echo SHARED_DONE
