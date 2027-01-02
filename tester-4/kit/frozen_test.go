package mergewindow_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	journalLock  = "4848207781444862284"
	holdKey      = "424242"
	longestWait  = 3 * time.Second
	endlessIdle  = "the lock does not end an idle transaction"
	onAdvisory   = `l.locktype = 'advisory' and l.database = (select oid from pg_database where datname = current_database()) and ((l.classid::bigint << 32) | l.objid::bigint) = `
	frozenReason = "25P03"
)

// moments are the writes of the journal at which a process freezes: each trigger holds the
// statement of the first process that reaches it, after that statement took the journal's lock.
var moments = []struct{ name, trigger string }{
	{"while it reserves a write", "after insert on %s_post_attempts for each row"},
	{"while it notes that it will post", "after update on %s_post_attempts for each row when (new.unresolved and not old.unresolved)"},
	{"while it stores GitHub's answer", "after insert on %s_verdicts for each row"},
}

func (x *world) await(what, sql string, want func(string) bool, limit time.Duration) string {
	x.t.Helper()
	got := ""
	for at := time.Now(); time.Since(at) < limit; time.Sleep(time.Millisecond) {
		if got = x.ask(sql); want(got) {
			return got
		}
	}
	x.t.Fatalf("waited %s for %s, last %q; the frozen build's log:\n%s", limit, what, got, strings.ReplaceAll(x.a.log.String(), "level=", ""))
	return ""
}

func some(text string) bool { return text != "" }

// playFrozen stops process a with SIGSTOP inside a transaction that wrote the journal. With queued
// 2, another connection of the same process waits for the journal's lock at that moment.
func playFrozen(t *testing.T, a, b, trigger string, queued int, migrate bool) (*world, time.Duration) {
	t.Helper()
	h := mergewindowtest.NewHarness(t, openBefore(t), mergewindowtest.CountGitHub())
	x := &world{t: t, h: h, w: &writes{h: h}, heads: map[string]string{}, runs: map[int64]string{}}
	base := h.Origin.SHA("main")
	for n, pr := range []struct{ head, file, rank string }{{"low", "s.txt", "0035"}, {"top", "s.txt", "0020"}, {"free", "r.txt", "0040"}} {
		x.heads[pr.head] = h.Commit(base, pr.head, map[string]string{pr.file: pr.head + "\n"})
		key := fmt.Sprintf("ACME-%d", n+1)
		h.Issue(key, "ACME", 2, pr.rank)
		h.Open(n+1, key, x.heads[pr.head], "b"+pr.head, "main")
		h.Approve(n+1, x.heads[pr.head])
		h.Settle(n+1, x.heads[pr.head])
	}
	x.a, x.b = launch(t, h, "frozen", a), launch(t, h, "other", b)
	if migrate {
		migrateNow(t, h.Store)
		x.mirrored = true
		if os.Getenv("PROOF_VARIANT") == endlessIdle {
			x.script(`create or replace function public.check_run_journal_lock() returns trigger language plpgsql as $$
				begin perform pg_catalog.pg_advisory_xact_lock(` + journalLock + `); return null; end $$`)
		}
	}
	x.a.do("pass")
	x.note("1 the build judges")
	if x.a.sent.Load() == 0 {
		t.Fatal("the build that freezes wrote nothing before")
	}
	x.advance(4 * time.Minute)
	x.heads["free2"] = x.push(3, "r.txt", "r2")
	x.script(`create function proof_hold() returns trigger language plpgsql as $$ begin
			if pg_trigger_depth() = 1 then perform pg_advisory_lock_shared(` + holdKey + `); perform pg_advisory_unlock_shared(` + holdKey + `); end if; return null; end $$;
		create trigger proof_hold ` + fmt.Sprintf(trigger, "merge_window") + ` execute function proof_hold();
		create trigger proof_hold ` + fmt.Sprintf(trigger, "check_run") + ` execute function proof_hold()`)
	own, err := pgxpool.New(t.Context(), h.Store.Pool.Config().ConnString())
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
	x.a.do("bg", "pass")
	holder := x.await("the build's statement", `select min(l.pid) from pg_locks l where not l.granted and `+onAdvisory+holdKey, some, 20*time.Second)
	if migrate {
		// A write of a verdict takes no lock: it runs on the session of the window's lease.
		want := holder
		if strings.Contains(trigger, "_verdicts") {
			want = ""
		}
		if got := x.ask(`select l.pid from pg_locks l where l.granted and ` + onAdvisory + journalLock); got != want {
			t.Errorf("session %q holds the journal's lock, want %q; the statement that is held runs on %s", got, want, holder)
		}
	}
	for n := 1; n < queued; n++ {
		x.a.do("bg", "reserve", fmt.Sprintf("installation:%d", 70+n))
		if migrate {
			x.await("the build's second connection at the lock", `select count(*) from pg_locks l where not l.granted and `+onAdvisory+journalLock, func(s string) bool { return s == fmt.Sprint(n) }, 20*time.Second)
		} else {
			time.Sleep(200 * time.Millisecond)
		}
	}
	waiting := x.ask(`select coalesce(string_agg(l.pid::text, ','), '') from pg_locks l where not l.granted and ` + onAdvisory + journalLock)
	pid := x.a.cmd.Process.Pid
	if err := x.a.cmd.Process.Signal(syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = x.a.cmd.Process.Signal(syscall.SIGCONT) }()
	state := ""
	for range 2000 {
		stat, _ := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if _, rest, found := strings.Cut(string(stat), ") "); found {
			state, _, _ = strings.Cut(rest, " ")
		}
		if state == "T" {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if state != "T" {
		t.Fatalf("the process is in state %q after SIGSTOP, want T", state)
	}
	if _, err := hold.Exec(t.Context(), `select pg_advisory_unlock(`+holdKey+`)`); err != nil {
		t.Fatal(err)
	}
	from := time.Now()
	state = x.await("the end of the frozen build's statement", `select state from pg_stat_activity where pid = `+holder, func(s string) bool { return s != "active" }, 5*time.Second)
	t.Logf("STATE of the frozen build's session after its statement: %s", state)
	answer := x.b.do("reserve", "installation:2", "1")
	waited := time.Since(from)
	if !strings.HasPrefix(answer, "granted 1 ") {
		t.Errorf("the other build's write of another installation: %q, want it granted", answer)
	}
	sessions := holder
	if waiting != "" {
		sessions += "," + waiting
	}
	x.await("the end of the frozen build's sessions", `select count(*) from pg_stat_activity where state = 'idle in transaction' and pid in (`+sessions+`)`, func(s string) bool { return s == "0" }, 60*time.Second)
	t.Logf("FROZEN sessions %s: another installation's write by the other build waited %s, and the frozen build's transactions had ended after %s", sessions, waited.Round(time.Millisecond), time.Since(from).Round(time.Millisecond))
	x.b.do("pass")
	x.note("2 the other build, while the first stays frozen")
	before := len(x.a.log.String())
	if err := x.a.cmd.Process.Signal(syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
	ended := x.a.do("join")
	// The answer comes through one pipe and the log through another, so the log can arrive later.
	named := func() bool {
		said := x.a.log.String()[before:] + ended
		return strings.Contains(said, frozenReason) || strings.Contains(said, "idle-in-transaction")
	}
	for at := time.Now(); state == "idle in transaction" && !named() && time.Since(at) < 5*time.Second; {
		time.Sleep(5 * time.Millisecond)
	}
	said := x.a.log.String()[before:]
	t.Logf("WOKEN the build answers %q and logs:\n%s", ended, strings.NewReplacer("level=", "", "WARN", "warn", "INFO", "info").Replace(said))
	if open := state == "idle in transaction"; open != named() {
		t.Errorf("the frozen build left a transaction open: %t; it names an ended one: %t", open, !open)
	}
	if strings.Contains(said, "panic") {
		t.Error("the build that went on panicked")
	}
	x.note("3 the frozen build goes on")
	x.a.do("pass")
	x.note("4 the build that was frozen, at once")
	x.b.do("pass")
	x.note("5 the other build, at once")
	for _, d := range []time.Duration{3 * time.Minute, 5 * time.Minute} {
		x.advance(d)
		x.a.do("pass")
		x.note(fmt.Sprintf("6 the build that was frozen, %s later", d))
		x.b.do("pass")
		x.note(fmt.Sprintf("7 the other build, %s later", d))
	}
	if run, found := h.GitHub.LatestCheckRun(x.heads["free2"]); !found || run.Conclusion != "success" {
		t.Errorf("GitHub's last run at the new head is %+v, want a success", run)
	}
	return x, waited
}

func (x *world) script(sql string) {
	x.t.Helper()
	if err := storetest.RunScript(x.t.Context(), x.h.Store.Pool, sql); err != nil {
		x.t.Fatalf("%s: %v", sql, err)
	}
}

// TestFrozenProcessHoldsUpNoOtherWrite freezes each build with the journal's lock held. The
// reference is the same play on the tables before the change, with an older build in the head's place.
func TestFrozenProcessHoldsUpNoOtherWrite(t *testing.T) {
	older, head := os.Getenv("PROOF_OLDER"), os.Getenv("PROOF_HEAD")
	before := map[string]string{older: older, head: older}
	if beside := os.Getenv("PROOF_BESIDE"); beside != "" {
		before[head] = beside
	}
	for _, pair := range []struct{ name, a, b string }{{"the older build freezes", older, head}, {"the head freezes", head, older}} {
		for _, m := range moments {
			t.Run(pair.name+" "+m.name, func(t *testing.T) {
				var reference *world
				t.Run("before the change", func(t *testing.T) {
					reference, _ = playFrozen(t, before[pair.a], before[pair.b], m.trigger, 1, false)
				})
				if reference == nil {
					return
				}
				_, repeated := reference.doubles()
				connections := []int{1, 2}
				if strings.Contains(m.trigger, "_verdicts") {
					connections = []int{1}
				}
				for _, queued := range connections {
					t.Run(fmt.Sprintf("connections at the lock %d", queued), func(t *testing.T) {
						x, waited := playFrozen(t, pair.a, pair.b, m.trigger, queued, true)
						if waited > longestWait {
							t.Errorf("another installation's write waited %s, want at most %s", waited.Round(time.Millisecond), longestWait)
						}
						posted := func(w *world) map[string]string {
							runs := map[string]string{}
							for _, p := range w.h.Posted() {
								if p.Method == "POST" {
									for name, head := range w.heads {
										if head == p.Head {
											runs[name] += " " + p.Conclusion
										}
									}
								}
							}
							return runs
						}
						if got, want := fmt.Sprint(posted(x)), fmt.Sprint(posted(reference)); got != want {
							t.Errorf("new runs at each head: %s, want %s as before the change", got, want)
						}
						n, d := x.doubles()
						t.Logf("FROZEN %d posts, %d repeat a conclusion; before the change %d repeat one", n, d, repeated)
						if d != repeated {
							t.Errorf("%d posts repeat a conclusion, want %d", d, repeated)
						}
						x.settled(keptRows)
						x.settled("merge_window_verdicts where true")
					})
				}
			})
		}
	}
}

// TestDownBesideTheOlderBuild takes the change back with its own down file while the older build
// passes without a pause, and starts it again on the tables as they were.
func TestDownBesideTheOlderBuild(t *testing.T) {
	h := mergewindowtest.NewHarness(t, openBefore(t), mergewindowtest.CountGitHub())
	x := &world{t: t, h: h, w: &writes{h: h}, heads: map[string]string{}, runs: map[int64]string{}}
	older := os.Getenv("PROOF_OLDER")
	x.heads["free"] = h.Commit(h.Origin.SHA("main"), "free", map[string]string{"r.txt": "r\n"})
	h.Issue("ACME-3", "ACME", 2, "0040")
	h.Open(3, "ACME-3", x.heads["free"], "bfree", "main")
	h.Approve(3, x.heads["free"])
	h.Settle(3, x.heads["free"])
	x.a, x.b = launch(t, h, "older", older), launch(t, h, "writer", older)
	migrateNow(t, h.Store)
	x.mirrored = true
	x.a.do("pass")
	x.note("1 the older build judges on the new schema")
	down, err := os.ReadFile("../store/migrations/20270101063133_check_run_journal_mirror.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	loops, reserved := make(chan string, 1), make(chan string, 1)
	go func() { loops <- x.a.do("loop", "4s") }()
	go func() {
		granted := 0
		for range 20 {
			if strings.HasPrefix(x.b.do("reserve", "installation:88", "2"), "granted 2") {
				granted++
			}
			time.Sleep(150 * time.Millisecond)
		}
		reserved <- fmt.Sprintf("%d of 20 pairs granted", granted)
	}()
	time.Sleep(time.Second)
	codes, tries, took := map[string]int{}, 0, time.Now()
	for done := false; !done && tries < 400; tries++ {
		err := storetest.RunScript(context.Background(), h.Store.Pool, "begin;"+string(down)+";commit")
		var refused *pgconn.PgError
		switch {
		case err == nil:
			done = true
		case errors.As(err, &refused):
			codes[refused.Code]++
			time.Sleep(5 * time.Millisecond)
		default:
			t.Fatalf("the way back: %v", err)
		}
	}
	t.Logf("DOWN after %d tries in %s, refused by code %v; the older build meanwhile: %s; %s", tries, time.Since(took).Round(time.Millisecond), codes, <-loops, <-reserved)
	if x.ask(`select to_regprocedure('public.check_run_journal_lock()')`) != "" {
		t.Fatal("the change is still in the database")
	}
	if codes["40P01"] > 0 {
		t.Error("the way back met a deadlock")
	}
	if n := x.ask(`select deadlocks from pg_stat_database where datname = current_database()`); n != "0" {
		t.Errorf("PostgreSQL counted %s deadlocks", n)
	}
	x.mirrored = false
	x.heads["free2"] = x.push(3, "r.txt", "r2")
	x.a.revive()
	x.a.do("pass")
	x.note("2 the older build, started again on the old tables")
	x.advance(5 * time.Minute)
	x.a.do("pass")
	x.note("3 the older build five minutes later")
	x.settled("merge_window_verdicts where true")
	if posts, repeated := x.doubles(); posts != 2 || repeated != 0 {
		t.Errorf("%d posts, %d repeat a conclusion, want 2 and 0", posts, repeated)
	}
	for _, p := range []*proc{x.a, x.b} {
		for line, n := range p.errors() {
			t.Errorf("%s logged %d times: %s", p.name, n, line)
		}
	}
}
