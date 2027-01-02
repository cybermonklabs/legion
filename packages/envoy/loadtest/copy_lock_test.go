package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const copyProcessDSNEnv = "LOADTEST_TEST_COPY_PROCESS_DSN"

func copyLockOptions() copyOptions {
	opts := scrubRulesOptions()
	opts.CopyID, opts.Multiple = "first-copy", 1
	return opts
}

func (c scrubRulesCopy) start(opts copyOptions) <-chan error {
	c.Helper()
	ended, target := make(chan error, 1), newStoreTestCopyTarget(c.T, c.database)
	go func() {
		_, err := copyDatabase(c.Context(), target, opts)
		ended <- err
	}()
	return ended
}

// hold locks a table, so that a copy waits where it first needs it until the transaction ends.
func (c scrubRulesCopy) hold(table, mode string) pgx.Tx {
	c.Helper()
	holder, err := c.database.Pool.Begin(c.Context())
	if err != nil {
		c.Fatal(err)
	}
	c.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(c.Context(), "lock table "+table+" in "+mode+" mode"); err != nil {
		c.Fatal(err)
	}
	return holder
}

func (c scrubRulesCopy) waiting(holder pgx.Tx) int {
	c.Helper()
	waiting, err := storetest.LockWaiters(c.Context(), holder)
	if err != nil {
		c.Fatal(err)
	}
	return waiting
}

func (c scrubRulesCopy) read(sql string) (value string) {
	c.Helper()
	if err := c.database.Pool.QueryRow(c.Context(), sql).Scan(&value); err != nil {
		c.Fatalf("%s: %v", sql, err)
	}
	return value
}

// holders names each session that holds the database for a copy command.
func (c scrubRulesCopy) holders() string {
	c.Helper()
	return c.read(`select coalesce(string_agg(a.application_name, ', '), 'none') from pg_locks l join pg_stat_activity a using (pid)
		where l.locktype = 'advisory' and l.granted and a.datname = current_database() and a.application_name like 'loadgen-copy %'`)
}

// TestASecondCopyIsRefusedWhileTheFirstRuns holds a first copy after its look for other censuses and
// before it writes its own, and starts a second one there, under another copy id and under the same.
// The second is refused while the first still waits, and names it. Once the first has stopped, with
// its census alone in the database, nothing holds the database: the other id is refused for that
// census, and the first goes on to its end.
func TestASecondCopyIsRefusedWhileTheFirstRuns(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"second-copy", "first-copy"} {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			c, opts := openScrubRulesCopy(t), copyLockOptions()
			if err := (copyProgress{pool: c.database.Pool, copyID: opts.CopyID}).ensure(t.Context()); err != nil {
				t.Fatal(err)
			}
			c.exec(`alter table public.loadtest_copy_progress add constraint loadtest_stop check (step <> 'owed')`)
			other := opts
			other.CopyID = id

			holder := c.hold("issues", "access exclusive")
			first := c.start(opts)
			testwait.UntilBeforeAnswer(t, "the first copy to wait at its census", "the first copy", first, func() (int, bool) {
				waiting := c.waiting(holder)
				return waiting, waiting == 1
			})
			second := c.start(other)
			testwait.Until(t, "the second copy to end, or to wait at its census beside the first", func() (int, bool) {
				waiting := c.waiting(holder)
				return waiting, len(second) > 0 || waiting > 1
			})
			passed := len(second) == 0
			if passed {
				t.Errorf("a second copy, %s, found no census and took its own while the first was between the two", id)
			} else if err := <-second; err == nil || !strings.Contains(err.Error(), fmt.Sprintf("copy %q", id)) || !strings.Contains(err.Error(), "loadgen-copy first-copy") {
				t.Errorf("a second copy, %s, beside the first ended with %v, want a refusal that names both", id, err)
			}
			if err := holder.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the first copy to stop after its census", first); err == nil || !strings.Contains(err.Error(), "loadtest_stop") {
				t.Fatalf("the first copy ended with %v, want its stop after its census", err)
			}
			if passed {
				_ = testwait.Receive(t, "the second copy to stop after its census", second)
			}
			if held := c.read(`select coalesce(string_agg(copy_id, ', ' order by copy_id), 'none') from public.loadtest_copy_progress where step = 'census'`); held != opts.CopyID {
				t.Fatalf("the database holds the censuses of %s, want the first copy's alone", held)
			}
			if held := c.holders(); held != "none" {
				t.Errorf("the stopped copy left the database held by %s", held)
			}
			c.exec(`alter table public.loadtest_copy_progress drop constraint loadtest_stop`)
			if id != opts.CopyID {
				if err := c.run(other); err == nil || !strings.Contains(err.Error(), `go on with -copy-id "first-copy"`) {
					t.Errorf("copy %s after the first had stopped ended with %v, want the refusal for the first's census", id, err)
				}
			}
			if err := c.run(opts); err != nil {
				t.Errorf("the first copy could not go on: %v", err)
			}
		})
	}
}

// TestACopyProcess is the copy command whose process TestACopyThatIsCutOffFreesItsDatabase kills.
func TestACopyProcess(t *testing.T) {
	t.Parallel()
	dsn := os.Getenv(copyProcessDSNEnv)
	if dsn == "" {
		t.Skip("subprocess of TestACopyThatIsCutOffFreesItsDatabase")
	}
	database, err := store.Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Pool.Close()
	t.Fatalf("the copy to be killed ended with %v", scrubRulesCopy{t, database}.run(copyLockOptions()))
}

// TestACopyThatIsCutOffFreesItsDatabase cuts a copy off in its scrub, by the death of its process and
// by the end of the session that holds the database for it. The copy ends there in both, though the
// table it waits for stays locked: without its session it cancels itself, and does not work on until
// a statement times out. Postgres keeps nothing held for it, and the same copy id then goes on from
// the census that it had saved.
func TestACopyThatIsCutOffFreesItsDatabase(t *testing.T) {
	t.Parallel()
	const killed, ended = "its process is killed", "its session is ended"
	for name, says := range map[string][]string{killed: {"signal: killed"}, ended: {"57P01", "context canceled"}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, opts := openScrubRulesCopy(t), copyLockOptions()
			holder := c.hold("issues", "share row exclusive")
			var copied <-chan error
			var cut func()
			if name == ended {
				copied = c.start(opts)
				cut = func() {
					c.exec(`select pg_terminate_backend(pid) from pg_stat_activity where datname = current_database() and application_name = 'loadgen-copy first-copy'`)
				}
			} else {
				process := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestACopyProcess$", "-test.v")
				process.Env = append(os.Environ(), storetest.DatabaseURLEnv+"=", copyProcessDSNEnv+"="+c.database.Pool.Config().ConnString())
				var said strings.Builder
				process.Stdout, process.Stderr = &said, &said
				if err := process.Start(); err != nil {
					t.Fatal(err)
				}
				exit := make(chan error, 1)
				go func() {
					if err := process.Wait(); err != nil {
						exit <- fmt.Errorf("%w\n%s", err, &said)
						return
					}
					exit <- nil
				}()
				copied = exit
				cut = func() {
					if err := process.Process.Kill(); err != nil {
						t.Fatal(err)
					}
				}
			}
			testwait.UntilBeforeAnswer(t, "the copy to wait in its scrub", "the copy", copied, func() (int, bool) {
				waiting := c.waiting(holder)
				return waiting, waiting > 0
			})
			const census = `select coalesce(string_agg(copy_id || ' at ' || done_at, ', '), 'none') from public.loadtest_copy_progress where step = 'census'`
			counted := c.read(census)
			if !strings.HasPrefix(counted, "first-copy at ") {
				t.Fatalf("the copy in its scrub has saved the censuses of %s, want its own", counted)
			}
			if held := c.holders(); held != "loadgen-copy first-copy" {
				t.Fatalf("while the copy runs, its database is held by %s, want the copy", held)
			}
			cut()
			err := testwait.Receive(t, "the copy to end once it is cut off", copied)
			for _, part := range says {
				if err == nil || !strings.Contains(err.Error(), part) {
					t.Errorf("the copy that was cut off ended with %v, want %s", err, part)
				}
			}
			testwait.Eventually(t, "Postgres to free the database of the copy that was cut off", func() bool { return c.holders() == "none" })
			if err := holder.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := c.run(opts); err != nil {
				t.Fatalf("the copy that was cut off could not go on: %v", err)
			}
			if after := c.read(census); after != counted {
				t.Errorf("the copy went on with the census of %s, want the one it had saved, of %s", after, counted)
			}
		})
	}
}
