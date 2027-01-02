package mergewindow_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

// heldPause is longer than the limit that the journal's lock sets and far below the older one.
const heldPause = 1300 * time.Millisecond

const (
	everyIdleEnd = "the lock ends every idle transaction after a second"
	noWriteLocks = "no write takes the lock"
)

// stalledWrite is one of the three writes that an older build makes in two statements after GitHub's
// answer. Between them, the build stops for heldPause.
type stalledWrite struct {
	name string
	// table and when choose the first of the two statements.
	table, when string
	// before brings the world to the pass that makes the write. after changes the facts once the
	// build goes on.
	before, after func(x *world)
	// failures is how many runs of a failure GitHub holds at low in the end.
	failures int
}

var stalledWrites = []stalledWrite{
	{
		name:  "the confirmation, while a lost success is held",
		table: "verdicts",
		when:  "new.confirmed and new.check_run_id is distinct from old.check_run_id",
		before: func(x *world) {
			x.a.do("pass")
			x.note("1 top holds low")
			x.h.GitHub.RefuseWrites(http.MethodPost, http.StatusBadGateway, 1)
			x.h.Settle(2, x.heads["top"], "ci-ok")
			x.a.do("pass")
			x.note("2 low's success is answered 502")
			x.h.Settle(2, x.heads["top"])
			x.advance(10 * time.Second)
		},
		failures: 2,
	},
	{
		name:  "the recovery of a lost answer",
		table: "post_attempts",
		when:  "new.received_run_id > 0 and old.received_run_id = 0",
		before: func(x *world) {
			x.lowPasses()
			x.h.GitHub.FaultNextCheckCreate(mergewindowtest.CheckCreateFault{Head: x.heads["low"], Conclusion: "failure", LoseResponse: true})
			x.a.do("pass")
			x.note("1 top holds low, and the answer is lost")
			x.advance(10 * time.Second)
		},
		failures: 1,
	},
	{
		name:  "the return after a refusal",
		table: "post_attempts",
		when:  "old.unresolved and not new.unresolved",
		before: func(x *world) {
			x.a.do("pass")
			x.note("1 top holds low")
			x.advance(10 * time.Second)
			x.h.GitHub.RefuseWrites(http.MethodPost, http.StatusUnprocessableEntity, 1)
			x.h.Settle(2, x.heads["top"], "ci-ok")
		},
		after:    func(x *world) { x.h.Settle(2, x.heads["top"]) },
		failures: 1,
	},
}

// lowAndTop opens two pull requests that conflict, so that top holds low.
func lowAndTop(t *testing.T, a, b string, migrate bool) *world {
	t.Helper()
	h := mergewindowtest.NewHarness(t, openBefore(t), mergewindowtest.CountGitHub())
	x := &world{t: t, h: h, w: &writes{h: h}, heads: map[string]string{}, runs: map[int64]string{}}
	base := h.Origin.SHA("main")
	for n, pr := range []struct{ head, rank string }{{"low", "0035"}, {"top", "0020"}} {
		x.heads[pr.head] = h.Commit(base, pr.head, map[string]string{"s.txt": pr.head + "\n"})
		key := fmt.Sprintf("ACME-%d", n+1)
		h.Issue(key, "ACME", 2, pr.rank)
		h.Open(n+1, key, x.heads[pr.head], "b"+pr.head, "main")
		h.Approve(n+1, x.heads[pr.head])
		h.Settle(n+1, x.heads[pr.head])
	}
	x.a, x.b = launch(t, h, "stopped", a), launch(t, h, "next", b)
	if migrate {
		migrateNow(t, h.Store)
		x.mirrored = true
		const everyWrite = `create trigger a_proof_every_write before insert or update or delete on %s for each statement execute function public.check_run_journal_lock();`
		switch os.Getenv("PROOF_VARIANT") {
		case endlessIdle:
			x.script(`create or replace function public.check_run_journal_lock() returns trigger language plpgsql as $$
				begin perform pg_catalog.pg_advisory_xact_lock(` + journalLock + `); return null; end $$`)
		case everyIdleEnd:
			for _, table := range []string{"merge_window_verdicts", "merge_window_post_attempts", "check_run_verdicts", "check_run_post_attempts"} {
				x.script(fmt.Sprintf(everyWrite, table))
			}
		case noWriteLocks:
			x.script(`drop trigger merge_window_post_attempts_journal_lock on public.merge_window_post_attempts;
				drop trigger check_run_post_attempts_journal_lock on public.check_run_post_attempts`)
		}
	}
	return x
}

// lowPasses gives low the run of a success before top holds it. A build that cannot read its journal
// posts a failure only at a head that has a run.
func (x *world) lowPasses() {
	x.t.Helper()
	x.h.Settle(2, x.heads["top"], "ci-ok")
	x.a.do("pass")
	x.note("0 low passes")
	if run, found := x.h.GitHub.LatestCheckRun(x.heads["low"]); !found || run.Conclusion != "success" {
		x.t.Fatalf("low has the run %+v, want a success, so this play proves nothing", run)
	}
	x.h.Settle(2, x.heads["top"])
	x.advance(10 * time.Second)
}

// stopAfter has p pass and stops it once the statement that table and when choose has run, for
// pause. It answers the session, the session's state after the statement, and whether the session
// stood at the end. meanwhile runs while p stands still.
func (x *world) stopAfter(p *proc, table, when string, pause time.Duration, meanwhile func(session string)) (session, state string, stood bool) {
	x.t.Helper()
	const at = `create trigger proof_hold after update on %s_%s for each row when (new.head_sha = '%s' and %s) execute function proof_hold();`
	x.script(`create function proof_hold() returns trigger language plpgsql as $$ begin
			if pg_trigger_depth() = 1 then perform pg_advisory_lock_shared(` + holdKey + `); perform pg_advisory_unlock_shared(` + holdKey + `); end if; return null; end $$;
		` + fmt.Sprintf(at, "merge_window", table, x.heads["low"], when) + fmt.Sprintf(at, "check_run", table, x.heads["low"], when))
	own, err := pgxpool.New(x.t.Context(), x.h.Store.Pool.Config().ConnString())
	if err != nil {
		x.t.Fatal(err)
	}
	defer own.Close()
	hold, err := own.Acquire(x.t.Context())
	if err != nil {
		x.t.Fatal(err)
	}
	defer hold.Release()
	if _, err := hold.Exec(x.t.Context(), `select pg_advisory_lock(`+holdKey+`)`); err != nil {
		x.t.Fatal(err)
	}
	p.do("bg", "pass")
	for since := time.Now(); session == ""; time.Sleep(time.Millisecond) {
		session = x.ask(`select min(l.pid) from pg_locks l where not l.granted and ` + onAdvisory + holdKey)
		if time.Since(since) > 20*time.Second {
			x.t.Fatalf("%s did not reach the statement in 20 s, so this play proves nothing; its log:\n%s", p.name, strings.ReplaceAll(p.log.String(), "level=", ""))
		}
	}
	if err := p.cmd.Process.Signal(syscall.SIGSTOP); err != nil {
		x.t.Fatal(err)
	}
	defer func() { _ = p.cmd.Process.Signal(syscall.SIGCONT) }()
	stopped := func() bool {
		stat, _ := os.ReadFile(fmt.Sprintf("/proc/%d/stat", p.cmd.Process.Pid))
		_, rest, found := strings.Cut(string(stat), ") ")
		return found && strings.HasPrefix(rest, "T")
	}
	for since := time.Now(); !stopped(); time.Sleep(time.Millisecond) {
		if time.Since(since) > 5*time.Second {
			x.t.Fatal("the process did not stop")
		}
	}
	if _, err := hold.Exec(x.t.Context(), `select pg_advisory_unlock(`+holdKey+`)`); err != nil {
		x.t.Fatal(err)
	}
	state = x.await("the end of the statement", `select state from pg_stat_activity where pid = `+session, func(s string) bool { return s != "active" }, 5*time.Second)
	from := time.Now()
	if meanwhile != nil {
		meanwhile(session)
	}
	time.Sleep(time.Until(from.Add(pause)))
	stood = x.ask(`select count(*) from pg_stat_activity where pid = `+session) == "1"
	said := len(p.log.String())
	if err := p.cmd.Process.Signal(syscall.SIGCONT); err != nil {
		x.t.Fatal(err)
	}
	ended := p.do("join")
	time.Sleep(200 * time.Millisecond)
	x.script(`drop function proof_hold() cascade`)
	x.t.Logf("WOKEN %s after %s, its session was %q after the statement and stood at the end: %t, answer %q, log:\n%s", p.name, pause, state, stood, ended,
		strings.NewReplacer("level=", "", "WARN", "warn", "INFO", "info").Replace(p.log.String()[said:]))
	return session, state, stood
}

// later has both builds pass at once, after the hold of a lost success and after five minutes.
func (x *world) later(from int) {
	for n, d := range []time.Duration{2 * time.Second, 20 * time.Second, 5 * time.Minute} {
		x.advance(d)
		x.b.do("pass")
		x.note(fmt.Sprintf("%d the next build, %s later", from+2*n, d))
		x.a.do("pass")
		x.note(fmt.Sprintf("%d the other build", from+2*n+1))
	}
}

// failuresAtLow counts the runs of a failure that GitHub holds at low.
func (x *world) failuresAtLow() (n int) {
	for _, p := range x.h.Posted() {
		if p.Method == http.MethodPost && p.Head == x.heads["low"] && p.Conclusion == "failure" {
			n++
		}
	}
	return n
}

var ofTheWindow = map[bool]string{true: keptRows, false: "merge_window_verdicts where true"}

// TestHeldStallPostsOnce stops each build in each of the three writes. GitHub must get as many
// failures at the head as it gets from the older build alone on the tables before the change.
func TestHeldStallPostsOnce(t *testing.T) {
	older, head := os.Getenv("PROOF_OLDER"), os.Getenv("PROOF_HEAD")
	for _, s := range stalledWrites {
		t.Run(s.name, func(t *testing.T) {
			for _, c := range []struct {
				name, a, b string
				migrate    bool
			}{
				{"before the change", older, older, false},
				{"the head stops and goes on", head, head, true},
				{"the head stops, the older build goes on", head, older, true},
				{"the older build stops, the head goes on", older, head, true},
				{"the older build stops and goes on", older, older, true},
			} {
				t.Run(c.name, func(t *testing.T) {
					x := lowAndTop(t, c.a, c.b, c.migrate)
					s.before(x)
					_, state, stood := x.stopAfter(x.a, s.table, s.when, heldPause, nil)
					x.note("3 the build stopped between its two statements")
					if s.after != nil {
						s.after(x)
					}
					x.later(4)
					n := x.failuresAtLow()
					t.Logf("STALL GitHub holds %d failures at low, want %d; the session was %q and stood: %t", n, s.failures, state, stood)
					if n != s.failures {
						t.Errorf("GitHub holds %d failures at the head, want %d", n, s.failures)
					}
					x.settled(ofTheWindow[c.migrate])
				})
			}
		})
	}
}

// longest samples the age of each open transaction but those of except, until its answer is called.
func (x *world) longest(except string) func() time.Duration {
	done, answer := make(chan struct{}), make(chan time.Duration)
	go func() {
		var most time.Duration
		for {
			select {
			case <-done:
				answer <- most
				return
			case <-time.After(5 * time.Millisecond):
			}
			var seconds float64
			if err := x.h.Store.Pool.QueryRow(context.Background(), `select coalesce(max(extract(epoch from clock_timestamp() - xact_start)), 0)::float8 from pg_stat_activity
				where datname = current_database() and pid <> pg_backend_pid() and pid::text <> $1 and state <> 'idle' and backend_type = 'client backend'`, except).Scan(&seconds); err == nil {
				most = max(most, time.Duration(seconds*float64(time.Second)))
			}
		}
	}()
	return func() time.Duration { close(done); return <-answer }
}

// lateAnswer has a post a failure at low whose answer waits for the function that it returns, and
// ends the session of a's lease.
func (x *world) lateAnswer() (arrive func()) {
	x.t.Helper()
	x.lowPasses()
	taken, answer := make(chan struct{}), make(chan struct{})
	arrive = sync.OnceFunc(func() { close(answer) })
	x.t.Cleanup(arrive)
	x.h.GitHub.FaultNextCheckCreate(mergewindowtest.CheckCreateFault{Head: x.heads["low"], Conclusion: "failure", After: func() { close(taken); <-answer }})
	x.a.do("bg", "pass")
	select {
	case <-taken:
	case <-time.After(20 * time.Second):
		x.t.Fatalf("GitHub got no failure at low; log:\n%s", x.a.log.String())
	}
	const lease = `from pg_locks where locktype = 'advisory' and granted and database = (select oid from pg_database where datname = current_database())`
	if n := x.ask(`select count(distinct pid) ` + lease); n != "1" {
		x.t.Fatalf("%s sessions hold a lease, want one", n)
	}
	x.ask(`select pg_terminate_backend(min(pid)) ` + lease)
	x.leaseGone()
	return arrive
}

// playReceipt has b find the run of a's late answer, and stops b for stop between the two
// statements that record it. Meanwhile a gets its answer and writes the receipt through its pool, to
// the row that b has written.
func playReceipt(t *testing.T, a, b string, migrate bool, stop time.Duration) (waited time.Duration, refused, failures int) {
	t.Helper()
	x := lowAndTop(t, a, b, migrate)
	arrive := x.lateAnswer()
	var read func() time.Duration
	x.stopAfter(x.b, "post_attempts", "new.received_run_id > 0 and old.received_run_id = 0", stop, func(session string) {
		read = x.longest(session)
		arrive()
	})
	x.a.do("join")
	waited = read()
	x.note("1 a's answer came late, after b had found the run")
	refused = strings.Count(x.a.log.String(), "record an unconfirmed write's receipt")
	x.later(2)
	x.settled(ofTheWindow[migrate])
	failures = x.failuresAtLow()
	t.Logf("RECEIPT the longest other transaction took %s; %d receipts refused; GitHub holds %d failures at low", waited.Round(time.Millisecond), refused, failures)
	return waited, refused, failures
}

// TestHeldLateReceipt compares the late receipt with the older build alone, before the change.
func TestHeldLateReceipt(t *testing.T) {
	older, head := os.Getenv("PROOF_OLDER"), os.Getenv("PROOF_HEAD")
	const stop = 4 * time.Second
	var waited time.Duration
	var refused, failures int
	if !t.Run("before the change", func(t *testing.T) { waited, refused, failures = playReceipt(t, older, older, false, stop) }) {
		return
	}
	for _, c := range []struct{ name, a, b string }{
		{"the older build is late, the head found the run", older, head},
		{"the head is late, the older build found the run", head, older},
		{"both are the older build", older, older},
		{"both are the head", head, head},
	} {
		t.Run(c.name, func(t *testing.T) {
			w, r, f := playReceipt(t, c.a, c.b, true, stop)
			if w > max(longestWait, waited+300*time.Millisecond) {
				t.Errorf("a transaction took %s, want at most %s, or %s as before the change", w, longestWait, waited)
			}
			if r > refused || f != failures {
				t.Errorf("%d receipts refused and %d failures at the head, want %d and %d as before the change", r, f, refused, failures)
			}
		})
	}
}

// playCross has b record the run that it found while a writes the receipt of the same attempt. Each
// of the two statements has its row before either goes on. PostgreSQL ends the one of victim if they
// wait for each other.
func playCross(t *testing.T, a, b string, migrate bool, victim string) (failures, deadlocks int) {
	t.Helper()
	x := lowAndTop(t, a, b, migrate)
	arrive := x.lateAnswer()
	const at = `create trigger a_proof_cross before update on %s for each row when (new.head_sha = '%s' and new.received_run_id > 0 and old.received_run_id = 0) execute function proof_cross();`
	tables := []string{"merge_window_post_attempts"}
	if migrate {
		tables = append(tables, "check_run_post_attempts")
	}
	sql := `create sequence proof_order; create function proof_cross() returns trigger language plpgsql as $$ begin
		if pg_trigger_depth() = 1 then
			perform set_config('deadlock_timeout', case when (nextval('proof_order') = 1) = (` + fmt.Sprintf("'%s' = 'the recovery'", victim) + `) then '50ms' else '20s' end, true);
			while not pg_try_advisory_lock_shared(` + holdKey + `) loop perform pg_sleep(0.002); end loop;
			perform pg_advisory_unlock_shared(` + holdKey + `);
		end if; return new; end $$;`
	for _, table := range tables {
		sql += fmt.Sprintf(at, table, x.heads["low"])
	}
	x.script(sql)
	own, err := pgxpool.New(t.Context(), x.h.Store.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer own.Close()
	hold, err := own.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Release()
	if _, err := hold.Exec(t.Context(), `select pg_advisory_lock(`+holdKey+`)`); err != nil {
		t.Fatal(err)
	}
	const halted = `select count(*) from pg_stat_activity where datname = current_database() and state = 'active' and (wait_event = 'PgSleep' or wait_event_type = 'Lock')`
	x.b.do("bg", "pass")
	x.await("the recovery at its row", halted, func(s string) bool { return s == "1" }, 20*time.Second)
	arrive()
	x.await("the receipt at its row or behind the recovery", halted, func(s string) bool { return s == "2" }, 20*time.Second)
	t.Logf("CROSS %s", x.ask(`select string_agg(wait_event || ': ' || left(regexp_replace(query, '\s+', ' ', 'g'), 70), '; ') from pg_stat_activity
		where datname = current_database() and state = 'active' and (wait_event = 'PgSleep' or wait_event_type = 'Lock')`))
	if _, err := hold.Exec(t.Context(), `select pg_advisory_unlock(`+holdKey+`)`); err != nil {
		t.Fatal(err)
	}
	x.b.do("join")
	x.a.do("join")
	time.Sleep(200 * time.Millisecond)
	x.script(`drop function proof_cross() cascade; drop sequence proof_order`)
	x.note("1 the recovery and the receipt met")
	x.later(2)
	x.settled(ofTheWindow[migrate])
	failures = x.failuresAtLow()
	deadlocks = strings.Count(x.a.log.String()+x.b.log.String(), "40P01")
	t.Logf("CROSS %d deadlocks in the builds' logs, GitHub holds %d failures at low", deadlocks, failures)
	return failures, deadlocks
}

// TestHeldRecoveryMeetsTheReceipt lets the two writes of one attempt meet in each order of the
// builds. GitHub must hold as many failures as with the older build alone before the change.
func TestHeldRecoveryMeetsTheReceipt(t *testing.T) {
	older, head := os.Getenv("PROOF_OLDER"), os.Getenv("PROOF_HEAD")
	var failures, deadlocks int
	if !t.Run("before the change", func(t *testing.T) { failures, deadlocks = playCross(t, older, older, false, "the recovery") }) {
		return
	}
	for _, c := range []struct{ name, a, b string }{
		{"the head is late, the older build found the run", head, older},
		{"the older build is late, the head found the run", older, head},
		{"both are the older build", older, older},
		{"both are the head", head, head},
	} {
		for _, victim := range []string{"the recovery", "the receipt"} {
			t.Run(c.name+", "+victim+" is ended first", func(t *testing.T) {
				f, d := playCross(t, c.a, c.b, true, victim)
				if f != failures {
					t.Errorf("GitHub holds %d failures at the head, want %d as before the change", f, failures)
				}
				if d > deadlocks {
					t.Errorf("%d deadlocks, want %d as before the change", d, deadlocks)
				}
			})
		}
	}
}

// TestHeldAppIDIsKept runs the head with a client id and no App id configured. A run that it found
// again has its App's id in the journal, and the next write of that run keeps it. The next write
// of a copied row stores it too.
func TestHeldAppIDIsKept(t *testing.T) {
	h := mergewindowtest.NewHarness(t, openBefore(t), mergewindowtest.CountGitHub())
	x := &world{t: t, h: h, w: &writes{h: h}, heads: map[string]string{}, runs: map[int64]string{}}
	base := h.Origin.SHA("main")
	for n, name := range []string{"copied", "found"} {
		x.heads[name] = h.Commit(base, name, map[string]string{name + ".txt": name + "\n"})
		key := fmt.Sprintf("ACME-%d", n+1)
		h.Issue(key, "ACME", 2, fmt.Sprintf("00%d0", n+2))
		h.Open(n+1, key, x.heads[name], "b"+name, "main")
		h.Approve(n+1, x.heads[name])
		h.Settle(n+1, x.heads[name])
	}
	// A pull request of higher rank that is not approved conflicts with both, so each run's text
	// names the rank of its own pull request.
	rest := h.Commit(base, "rest", map[string]string{"copied.txt": "rest\n", "found.txt": "rest\n"})
	h.Issue("ACME-3", "ACME", 1, "0010")
	h.Open(3, "ACME-3", rest, "brest", "main")
	h.Settle(3, rest)
	x.a = launch(t, h, "older", os.Getenv("PROOF_OLDER"))
	t.Setenv("PROOF_APP_ID", "0")
	x.b = launch(t, h, "head", os.Getenv("PROOF_HEAD"))
	x.a.do("pass")
	x.note("1 the older build posts")
	migrateNow(t, h.Store)
	x.mirrored = true
	x.advance(time.Minute)
	x.heads["found"] = x.push(2, "found.txt", "found2")
	h.GitHub.FaultNextCheckCreate(mergewindowtest.CheckCreateFault{Head: x.heads["found"], Conclusion: "success", LoseResponse: true})
	x.b.do("pass")
	x.note("2 the head loses the answer of its success")
	for _, d := range []time.Duration{3 * time.Minute, 5 * time.Minute} {
		x.advance(d)
		x.b.do("pass")
		x.note(fmt.Sprintf("3 the head, %s later", d))
	}
	stored := func(name string) string {
		return x.ask(`select app_id from check_run_verdicts where check_name = 'merge-window' and head_sha = $1`, x.heads[name])
	}
	found, copied := stored("found"), stored("copied")
	if found == "" || found == "0" {
		t.Fatalf("the run that the head found again has App id %q, so this play proves nothing", found)
	}
	before := len(h.Posted())
	h.Issue("ACME-1", "ACME", 3, "M")
	h.Issue("ACME-2", "ACME", 3, "N")
	x.b.do("pass")
	x.note("4 the head writes both runs again")
	changed := map[string]int{}
	for _, p := range h.Posted()[before:] {
		if p.Method == http.MethodPatch {
			changed[p.Head]++
		}
	}
	if changed[x.heads["copied"]] != 1 || changed[x.heads["found"]] != 1 {
		t.Fatalf("the head changed the runs %v, want one change of each, so this play proves nothing", changed)
	}
	t.Logf("APP the found run: %s, then %s; the copied row: %s, then %s", found, stored("found"), copied, stored("copied"))
	for _, name := range []string{"found", "copied"} {
		if got := stored(name); got != found {
			t.Errorf("after the head's next write, %q has App id %q, want %s", name, got, found)
		}
	}
}
