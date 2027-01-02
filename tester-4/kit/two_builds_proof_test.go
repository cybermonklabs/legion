package mergewindow_test

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	firstOfTheChange = 20270101063132
	lastOfTheChange  = 20270101063133
)

type olderBuild struct {
	t      *testing.T
	in     io.WriteCloser
	out    *bufio.Scanner
	log    *bytes.Buffer
	mu     sync.Mutex
	stop   func()
	closed bool
	// lost is how many posts of its own the scenario leaves without GitHub's answer.
	lost int
}

func startOlder(t *testing.T, h *mergewindowtest.Harness) *olderBuild {
	t.Helper()
	return startBuild(t, h, os.Getenv("PROOF_OLDER"))
}

func startBuild(t *testing.T, h *mergewindowtest.Harness, driver string) *olderBuild {
	t.Helper()
	worker := httptest.NewServer(conflicts.NewHandler(t.TempDir(), h.Origin.URL(), 4))
	t.Cleanup(worker.Close)
	github, _ := counted(t, h.Counter.URL(), filepath.Base(driver))
	cmd := exec.Command(driver, "-dsn", h.Store.Pool.Config().ConnString(), "-github", github, "-worker", worker.URL)
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	log := &bytes.Buffer{}
	cmd.Stderr = log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	o := &olderBuild{t: t, in: in, out: bufio.NewScanner(out), log: log}
	o.stop = func() {
		if !o.closed {
			o.closed = true
			_ = in.Close()
			_ = cmd.Wait()
			for _, line := range strings.Split(log.String(), "\n") {
				if strings.Contains(line, "answered 201 with no run id") && o.lost > 0 {
					o.lost--
					continue
				}
				if strings.Contains(line, "does not exist") || strings.Contains(line, "SQLSTATE") || strings.Contains(line, "level=ERROR") {
					t.Errorf("the older build logged: %s", line)
				}
			}
			if o.lost != 0 {
				t.Errorf("%d lost answers the scenario planted stand in no log line", o.lost)
			}
		}
	}
	t.Cleanup(o.stop)
	return o
}

func (o *olderBuild) do(words ...string) string {
	o.mu.Lock()
	defer o.mu.Unlock()
	fmt.Fprintln(o.in, strings.Join(words, "\t"))
	if !o.out.Scan() || !strings.HasPrefix(o.out.Text(), "= ") {
		o.t.Errorf("the older build answered %q to %q; log:\n%s", o.out.Text(), words, o.log)
		return ""
	}
	return strings.TrimPrefix(o.out.Text(), "= ")
}

type stage struct {
	h     *mergewindowtest.Harness
	w     *writes
	older *olderBuild
	// beside is the newest release, which takes the new build's steps on the tables as they were.
	beside  *olderBuild
	heads   map[string]string
	alone   bool
	newer   *mergewindow.Evaluator
	record  []string
	runs    map[int64]string
	variant string
}

func (s *stage) pass(build string) {
	if build == "new" && s.beside != nil {
		s.beside.do("pass")
		return
	}
	if build == "old" || s.alone {
		s.older.do("pass")
		return
	}
	s.newer.PassUnder(context.Background(), s.h.Store.Pool, 2*time.Second)
}

func (s *stage) note(t *testing.T, step string) []mergewindowtest.PostedCheckRun {
	t.Helper()
	got := s.w.since()
	lines := make([]string, 0, len(got))
	for _, p := range got {
		name := p.Head
		for k, v := range s.heads {
			if v == p.Head {
				name = k
			}
		}
		if s.runs[p.ID] == "" {
			s.runs[p.ID] = "run" + strconv.Itoa(len(s.runs)+1)
		}
		lines = append(lines, fmt.Sprintf("%s %s %s %s %q", p.Method, name, s.runs[p.ID], p.Conclusion, p.Title))
	}
	line := step + ": " + strings.Join(lines, "; ")
	s.record = append(s.record, line)
	t.Log(line)
	return got
}

func (s *stage) advance(d time.Duration) {
	s.h.Clock.Advance(d)
	s.older.do("advance", d.String())
	if s.beside != nil {
		s.beside.do("advance", d.String())
	}
}

func (s *stage) sql(t *testing.T, sql string) {
	t.Helper()
	if err := storetest.RunScript(context.Background(), s.h.Store.Pool, sql); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func (s *stage) ask(t *testing.T, sql string, args ...any) string {
	t.Helper()
	var text string
	if err := s.h.Store.Pool.QueryRow(t.Context(), `select coalesce((`+sql+`)::text, '')`, args...).Scan(&text); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return text
}

// openBefore also reads, once every process of the test has ended, how many deadlocks PostgreSQL
// itself counted in the test's database: a build can try again and log nothing.
func openBefore(t *testing.T) *store.Store {
	db := databaseBefore(t)
	t.Cleanup(func() {
		// A connection adds to the count when it ends, or after ten idle seconds.
		if strings.Contains(t.Name(), "TestMoreTheLockPreventsDeadlocks") {
			time.Sleep(11 * time.Second)
		}
		time.Sleep(500 * time.Millisecond)
		var deadlocks, transactions int64
		var changed bool
		if err := db.Pool.QueryRow(context.Background(), `select deadlocks, xact_commit, to_regprocedure('public.check_run_journal_lock()') is not null from pg_stat_database where datname = current_database()`).Scan(&deadlocks, &transactions, &changed); err != nil {
			t.Errorf("read the server's count of deadlocks: %v", err)
			return
		}
		t.Logf("DEADLOCKS %d by the server's own count, in %d transactions; the change is in the database: %t", deadlocks, transactions, changed)
		unlocked := strings.HasSuffix(t.Name(), "lock_false")
		if changed && (deadlocks > 0) != unlocked {
			t.Errorf("%d deadlocks by the server's own count", deadlocks)
		}
	})
	return db
}

func databaseBefore(t *testing.T) *store.Store {
	if os.Getenv("PROOF_ARRIVES_LATE") != "" {
		return storetest.OpenFrom(t, "every migration but the change's", func(databaseURL string) error {
			db, err := store.Open(context.Background(), databaseURL)
			if err != nil {
				return err
			}
			storetest.WithBuildDeadline(db)
			defer db.Pool.Close()
			_, err = db.MigrateLoaded(context.Background(), store.EmbeddedMigrations, func(v int) bool { return v != firstOfTheChange && v != lastOfTheChange })
			return err
		})
	}
	return storetest.OpenThrough(t, storetest.MigrationBefore(t, firstOfTheChange))
}

func migrateNow(t *testing.T, db *store.Store) {
	t.Helper()
	at := time.Now()
	if os.Getenv("PROOF_ARRIVES_LATE") != "" {
		var newest int
		if err := db.Pool.QueryRow(context.Background(), `select max(version) from schema_migrations`).Scan(&newest); err != nil || newest <= lastOfTheChange {
			t.Fatalf("the newest applied migration is %d (%v), not above the change's", newest, err)
		}
		applied, err := db.MigrateLoaded(context.Background(), store.EmbeddedMigrations, func(int) bool { return true })
		if err != nil || len(applied) != 2 {
			t.Fatalf("the migrations beside the older build: applied %v: %v", applied, err)
		}
		t.Logf("applied %v below %d, which stood already", applied, newest)
	} else if err := storetest.MigrateThrough(context.Background(), db, lastOfTheChange); err != nil {
		t.Fatalf("the migrations beside the older build: %v", err)
	}
	t.Logf("the migrations took %s beside the serving older build", time.Since(at).Round(time.Millisecond))
}

func publish(t *testing.T, s *stage, build, check, head, title string) string {
	t.Helper()
	if build == "new" && s.beside != nil {
		return s.beside.do("publish", check, head, title)
	}
	if build == "old" || s.alone {
		return s.older.do("publish", check, head, title)
	}
	p := &mergewindow.CheckPublisher{Pool: s.h.Store.Pool, GitHub: s.newer.GitHub, CheckName: check, Tables: mergewindow.CheckRunTables, LogPrefix: "proof:", Clock: s.h.Clock}
	pool, err := pgxpool.New(t.Context(), s.h.Store.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	lease, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	out, err := p.Publish(t.Context(), lease, mergewindowtest.Repo, []mergewindow.HeadPost{{Head: head, Conclusion: "failure", Title: title, Summary: title, Revision: 1}})
	return fmt.Sprintf("created %d updated %d patched %d kept %d complete %t err %v", out.Created, out.Updated, out.Patched, out.Kept, out.Complete, err)
}

// play runs the steps. Alone, the older build runs each of them and nothing migrates.
func play(t *testing.T, alone bool, variant string) *stage {
	h := mergewindowtest.NewHarness(t, openBefore(t), mergewindowtest.CountGitHub())
	base := h.Origin.SHA("main")
	s := &stage{h: h, w: &writes{h: h}, heads: map[string]string{}, runs: map[int64]string{}, alone: alone, variant: variant, newer: replica(h.Evaluator)}
	s.older = startOlder(t, h)
	s.older.lost = 1
	if driver := os.Getenv("PROOF_BESIDE"); alone && driver != "" {
		s.beside = startBuild(t, h, driver)
	}
	s.heads["fails"] = h.Commit(base, "p", map[string]string{"s.txt": "p\n"})
	s.heads["passes"] = h.Commit(base, "q", map[string]string{"s.txt": "q\n"})
	s.heads["unanswered"] = h.Commit(base, "r", map[string]string{"r.txt": "r\n"})
	h.Issue("ACME-1", "ACME", 2, "0035")
	h.Issue("ACME-2", "ACME", 1, "0020")
	h.Issue("ACME-3", "ACME", 3, "0040")
	for n, name := range []string{"fails", "passes", "unanswered"} {
		h.Open(n+1, fmt.Sprintf("ACME-%d", n+1), s.heads[name], fmt.Sprintf("b%d", n+1), "main")
		h.Approve(n+1, s.heads[name])
		h.Settle(n+1, s.heads[name])
	}
	h.GitHub.FaultNextCheckCreate(mergewindowtest.CheckCreateFault{Head: s.heads["unanswered"], Conclusion: "success", LoseResponse: true})
	s.pass("old")
	first := s.note(t, "1 the older build judges three heads")
	old := map[string]int64{}
	for _, p := range first {
		old[p.Head] = p.ID
	}
	journal := "merge_window_verdicts where head_sha = $1"
	if n := s.ask(t, `select count(*) from merge_window_verdicts where head_sha = $1`, s.heads["unanswered"]); n != "0" {
		t.Fatalf("the unanswered post has %s verdicts, want none yet", n)
	}
	unresolved := s.ask(t, `select id from merge_window_post_attempts where head_sha = $1 and unresolved`, s.heads["unanswered"])
	if unresolved == "" {
		t.Fatal("the unanswered post left no open attempt")
	}
	if variant == "the old rows are deleted in place of moved" {
		s.sql(t, `delete from merge_window_verdicts; delete from merge_window_post_attempts`)
	}
	if !alone {
		served := make(chan string)
		go func() { served <- s.older.do("loop", "3s") }()
		migrateNow(t, h.Store)
		t.Logf("while it served: %s", <-served)
		journal = "check_run_verdicts where check_name = 'merge-window' and head_sha = $1"
	}
	switch variant {
	case "the moved rows are numbered again":
		s.sql(t, `set local session_replication_role = replica; alter table merge_window_post_attempts alter column id set generated by default; alter table check_run_post_attempts alter column id set generated by default; update merge_window_post_attempts set id = id + 1000; update check_run_post_attempts set id = id + 1000; alter table merge_window_post_attempts alter column id set generated always; alter table check_run_post_attempts alter column id set generated always`)
	case "no trigger keeps the journals equal":
		s.sql(t, `drop trigger merge_window_verdicts_mirror on merge_window_verdicts; drop trigger check_run_verdicts_mirror on check_run_verdicts;
			drop trigger merge_window_post_attempts_mirror on merge_window_post_attempts; drop trigger check_run_post_attempts_mirror on check_run_post_attempts`)
	}
	s.pass("new")
	s.note(t, "2 the new build, the same facts")
	s.advance(3 * time.Minute)
	s.pass("new")
	s.note(t, "3 the new build, three minutes later")
	s.advance(5 * time.Minute)
	s.pass("new")
	s.note(t, "4 the new build, eight minutes later")
	if got := s.ask(t, `select check_run_id from `+journal, s.heads["unanswered"]); got != fmt.Sprint(old[s.heads["unanswered"]]) {
		t.Errorf("the unanswered post is run %q in the journal, want run %d, which GitHub holds as attempt %s", got, old[s.heads["unanswered"]], unresolved)
	}
	s.older.do("restart")
	s.pass("old")
	s.note(t, "5 the older build again, the same facts")

	h.Issue("ACME-3", "ACME", 0, "0040")
	s.pass("new")
	s.note(t, "6 the new build, after a change that keeps each conclusion")
	s.pass("old")
	s.note(t, "7 the older build, the same facts")
	h.Issue("ACME-3", "ACME", 3, "0040")
	s.pass("old")
	s.note(t, "8 the older build, after a change that keeps each conclusion")
	s.pass("new")
	s.note(t, "9 the new build, the same facts")

	h.Issue("ACME-1", "ACME", 0, "0010")
	s.pass("new")
	s.note(t, "10 the new build, after the two conclusions change places")
	s.pass("old")
	s.note(t, "11 the older build, the same facts")
	h.Issue("ACME-1", "ACME", 2, "0035")
	s.pass("old")
	s.note(t, "12 the older build, after they change back")
	s.pass("new")
	s.note(t, "13 the new build, the same facts")

	s.heads["pushed"] = h.Commit(base, "r again", map[string]string{"r.txt": "r2\n"})
	h.Push(3, s.heads["pushed"])
	h.Approve(3, s.heads["pushed"])
	h.Settle(3, s.heads["pushed"])
	var both sync.WaitGroup
	both.Go(func() { s.pass("old") })
	both.Go(func() { s.pass("new") })
	both.Wait()
	s.pass("new")
	s.pass("old")
	s.note(t, "14 both builds at one new head at the same time")
	// The race rewrites a text as often as the builds take turns, and each rewrite spends the minute.
	s.advance(2 * time.Minute)

	s.record = append(s.record, "15 the new build posts another check: "+publish(t, s, "new", checknames.DispatchVerificationCheck, s.heads["pushed"], "another check"))
	s.note(t, "15 the new build posts another check")
	s.record = append(s.record, "16 the older build posts the same: "+publish(t, s, "old", checknames.DispatchVerificationCheck, s.heads["pushed"], "another check"))
	s.note(t, "16 the older build posts the same")
	s.pass("old")
	s.pass("new")
	s.note(t, "17 both builds, the window's check at that head")
	s.older.stop()
	return s
}

// apart counts the rows that differ in any mirrored column, the installation without its mark.
func apart(s *stage, t *testing.T) string {
	return s.ask(t, `select concat_ws(' ', (select count(*) from (
			select to_jsonb(v)::text r from (select repo, head_sha, check_run_id, conclusion, title, summary_sha256, posted_at, confirmed from merge_window_verdicts) v) o
		full join (select to_jsonb(v)::text r from (select repo, head_sha, check_run_id, conclusion, title, summary_sha256, posted_at, confirmed from check_run_verdicts where check_name = 'merge-window') v) n
			using (r) where o is null or n is null),
		(select count(*) from (select to_jsonb(a)::text r from (select id, regexp_replace(installation, '^mirrored:', '') i, attempted_at, repo, head_sha, unresolved, creates_run, received_run_id, observe_after, success_held_until from merge_window_post_attempts) a) o
		full join (select to_jsonb(a)::text r from (select id, regexp_replace(installation, '^mirrored:', '') i, attempted_at, repo, head_sha, unresolved, creates_run, received_run_id, observe_after, success_held_until from check_run_post_attempts where check_name = 'merge-window') a) n
			using (r) where o is null or n is null))`)
}

// TestRaceRewritesBeforeAndAfter counts how often the builds write their own text over each other's
// in the race for one head, on the tables as they were and on the new ones.
func TestRaceRewritesBeforeAndAfter(t *testing.T) {
	for _, alone := range []bool{true, false} {
		var patches, runs []int
		for range 6 {
			for _, r := range play(t, alone, "").record {
				if strings.HasPrefix(r, "14 ") {
					patches, runs = append(patches, strings.Count(r, "PATCH ")), append(runs, strings.Count(r, "POST "))
				}
			}
		}
		t.Logf("RACE before the change %t: rewrites %v, new runs %v", alone, patches, runs)
		for _, n := range runs {
			if n != 1 {
				t.Errorf("the race made %d runs at one head, want 1", n)
			}
		}
	}
}

func TestProofTwoBuildsKeepOneRun(t *testing.T) {
	variant := os.Getenv("PROOF_VARIANT")
	reference := play(t, true, "")
	mixed := play(t, false, variant)
	same := true
	for i := range max(len(reference.record), len(mixed.record)) {
		var a, b string
		if i < len(reference.record) {
			a = reference.record[i]
		}
		if i < len(mixed.record) {
			b = mixed.record[i]
		}
		// Both builds race for one new head at step 14, and the floor writes its own title over a run.
		// Which build wrote last in that race decides what step 17 writes over, so there too only a
		// new run must be the same.
		if (strings.HasPrefix(a, "14 ") || strings.HasPrefix(a, "17 ")) && a != b && posts(a) == posts(b) {
			t.Logf("only patches differ at the race for one head, or after it\n  %s\n  %s", a, b)
			continue
		}
		if a != b {
			same = false
			t.Errorf("the releases before the change wrote\n  %s\nboth builds wrote\n  %s", a, b)
		}
	}
	if same {
		t.Logf("both builds wrote to GitHub what the releases before the change write, in %d recorded steps", len(mixed.record))
	}
	if got := apart(mixed, t); got != "0 0" {
		t.Errorf("rows apart in the two pairs (verdicts attempts): %s", got)
	}
	t.Logf("check_run_verdicts: %s", mixed.ask(t, `select string_agg(check_name || ' run ' || check_run_id || ' app ' || app_id, ', ' order by check_run_id) from check_run_verdicts`))
}

func TestProofBothBuildsShareOneMinute(t *testing.T) {
	variant := os.Getenv("PROOF_VARIANT")
	h := mergewindowtest.NewHarness(t, openBefore(t), mergewindowtest.CountGitHub())
	s := &stage{h: h, newer: h.Evaluator}
	s.older = startOlder(t, h)
	if got := s.older.do("reserve", "installation:9", "10"); !strings.HasPrefix(got, "granted 10 ") {
		t.Fatal(got)
	}
	migrateNow(t, h.Store)
	if variant == "no trigger keeps the journals equal" {
		s.sql(t, `drop trigger merge_window_post_attempts_mirror on merge_window_post_attempts; drop trigger check_run_post_attempts_mirror on check_run_post_attempts`)
	}
	granted, slow := 0, time.Duration(0)
	var mu sync.Mutex
	var both sync.WaitGroup
	for range 3 {
		both.Go(func() {
			for range 20 {
				at := time.Now()
				id, _, err := mergewindow.ReserveCheckWrite(context.Background(), h.Store.Pool, "installation:9")
				mu.Lock()
				slow = max(slow, time.Since(at))
				if err != nil {
					t.Error(err)
				}
				if id != 0 {
					granted++
				}
				mu.Unlock()
			}
		})
	}
	var older string
	both.Go(func() { older = s.older.do("reserve", "installation:9", "60") })
	both.Wait()
	var theirs int
	fmt.Sscanf(older, "granted %d", &theirs)
	t.Logf("before the migration 10; then the new build %d (slowest %s) and the older build %s", granted, slow, older)
	if total := 10 + granted + theirs; total != mergewindow.PostsPerMinute {
		t.Errorf("both builds together made %d writes in the minute, want the limit of %d and no write held back before it", total, mergewindow.PostsPerMinute)
	}
	if got := apart(s, t); got != "0 0" {
		t.Errorf("rows apart in the two pairs (verdicts attempts): %s", got)
	}
}

func TestProofEachBuildCountsEachWriteOnce(t *testing.T) {
	variant := os.Getenv("PROOF_VARIANT")
	h := mergewindowtest.NewHarness(t, openBefore(t), mergewindowtest.CountGitHub())
	s := &stage{h: h, newer: h.Evaluator}
	s.older = startOlder(t, h)
	older := func(installation string, tries int) int {
		t.Helper()
		var n int
		got := s.older.do("reserve", installation, strconv.Itoa(tries))
		if _, err := fmt.Sscanf(got, "granted %d", &n); err != nil {
			t.Fatalf("%q: %v", got, err)
		}
		return n
	}
	newer := func(installation string, tries int) int {
		t.Helper()
		n := 0
		for range tries {
			id, _, err := mergewindow.ReserveCheckWrite(t.Context(), h.Store.Pool, installation)
			if err != nil {
				t.Fatal(err)
			}
			if id != 0 {
				n++
			}
		}
		return n
	}
	for _, installation := range []string{"installation:7", "installation:8"} {
		if n := older(installation, 10); n != 10 {
			t.Fatalf("the older build took %d of its first 10 writes", n)
		}
	}
	migrateNow(t, h.Store)
	switch variant {
	case "no trigger keeps the journals equal":
		s.sql(t, `drop trigger merge_window_post_attempts_mirror on merge_window_post_attempts; drop trigger check_run_post_attempts_mirror on check_run_post_attempts`)
	case "the copy has the plain installation":
		s.sql(t, `set local session_replication_role = replica; update check_run_post_attempts set installation = replace(installation, 'mirrored:', '')`)
	}
	if n := newer("installation:8", 20); n != 20 {
		t.Errorf("the new build took %d of 20 writes after the older build's 10", n)
	}
	if n := older("installation:8", 60); n != 30 {
		t.Errorf("the older build, last in the minute, took %d writes after its own 10 and the new build's 20, want 30", n)
	}
	if n := older("installation:7", 20); n != 20 {
		t.Errorf("the older build took %d of 20 writes after its own 10", n)
	}
	if n := newer("installation:7", 60); n != 30 {
		t.Errorf("the new build, last in the minute, took %d writes after the older build's 30, want 30", n)
	}
	t.Logf("rows: %s", s.ask(t, `select string_agg(x, '; ') from (select 'new ' || check_name || ' ' || installation || ' ' || count(*) x from check_run_post_attempts group by check_name, installation
		union all select 'old ' || installation || ' ' || count(*) from merge_window_post_attempts group by installation) r`))
}

func TestProofBothBuildsWriteTheSameHeadsForThirtySeconds(t *testing.T) {
	h := mergewindowtest.NewHarness(t, openBefore(t), mergewindowtest.CountGitHub())
	base := h.Origin.SHA("main")
	s := &stage{h: h, w: &writes{h: h}, heads: map[string]string{}, runs: map[int64]string{}, newer: h.Evaluator}
	for n := 1; n <= 3; n++ {
		head := h.Commit(base, fmt.Sprint(n), map[string]string{fmt.Sprintf("f%d.txt", n): "x\n"})
		key := fmt.Sprintf("ACME-%d", n)
		h.Issue(key, "ACME", n, fmt.Sprintf("00%d0", n))
		h.Open(n, key, head, fmt.Sprintf("b%d", n), "main")
		h.Approve(n, head)
		h.Settle(n, head)
	}
	olders := []*olderBuild{startOlder(t, h), startOlder(t, h)}
	migrateNow(t, h.Store)
	newers := []*mergewindow.Evaluator{replica(h.Evaluator), replica(h.Evaluator)}
	until := time.Now().Add(30 * time.Second)
	var all sync.WaitGroup
	for _, o := range olders {
		all.Go(func() {
			for time.Now().Before(until) {
				t.Logf("older: %s", o.do("loop", "2s"))
				t.Logf("older: %s", o.do("reserve", fmt.Sprintf("installation:%d", 50), "5"))
			}
		})
	}
	var mu sync.Mutex
	passes, slow := 0, time.Duration(0)
	for _, e := range newers {
		all.Go(func() {
			for time.Now().Before(until) {
				at := time.Now()
				e.PassUnder(context.Background(), h.Store.Pool, 2*time.Second)
				if _, _, err := mergewindow.ReserveCheckWrite(context.Background(), h.Store.Pool, "installation:50"); err != nil {
					t.Error(err)
				}
				mu.Lock()
				passes++
				slow = max(slow, time.Since(at))
				mu.Unlock()
			}
		})
	}
	for i := 0; time.Now().Before(until); i++ {
		h.Issue("ACME-1", "ACME", i%4, "0010")
		time.Sleep(700 * time.Millisecond)
	}
	all.Wait()
	t.Logf("the new build: %d passes, slowest %s", passes, slow)
	runs := map[string]map[int64]bool{}
	for _, p := range h.Posted() {
		if p.Method == "POST" {
			if runs[p.Head] == nil {
				runs[p.Head] = map[int64]bool{}
			}
			runs[p.Head][p.ID] = true
		}
	}
	t.Logf("GitHub took %d writes", len(h.Posted()))
	for _, p := range h.Posted() {
		t.Logf("write: %s run %d at %s %s %q %q", p.Method, p.ID, p.Head[:8], p.Conclusion, p.Title, p.Summary)
	}
	for head, ids := range runs {
		if len(ids) != 1 {
			t.Errorf("%s has %d runs", head, len(ids))
		}
	}
	if len(runs) != 3 {
		t.Errorf("%d heads have a run, want 3", len(runs))
	}
	if slow > 3*time.Second {
		t.Errorf("a pass of the new build took %s", slow)
	}
	if got := apart(s, t); got != "0 0" {
		t.Errorf("rows apart in the two pairs (verdicts attempts): %s", got)
	}
	_ = strconv.Itoa
}
