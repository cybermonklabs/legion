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
	"slices"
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

var ofTheChange = []int{20270101142001, 20270101142002, 20270101142003, 20270101142004, 20270101142006}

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
	cmd := exec.Command(driver, "-dsn", h.Store.Pool.Config().ConnString(), "-github", h.Counter.URL(), "-worker", worker.URL)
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

func openBefore(t *testing.T) *store.Store {
	return storetest.OpenFrom(t, "every migration but the change's", func(databaseURL string) error {
		db, err := store.Open(context.Background(), databaseURL)
		if err != nil {
			return err
		}
		storetest.WithBuildDeadline(db)
		defer db.Pool.Close()
		_, err = db.MigrateLoaded(context.Background(), store.EmbeddedMigrations, func(v int) bool { return !slices.Contains(ofTheChange, v) })
		return err
	})
}

func migrateNow(t *testing.T, db *store.Store) {
	t.Helper()
	at := time.Now()
	const standing = `select count(*) from pg_class where relname in ('repo_projects', 'project_role_holder_marks', 'doc_conditional_edit_queue',
		'ci_loss_interior_scan', 'merge_bot_runner_events', 'merge_bot_runner_events_parked', 'merge_bot_runner_event_positions', 'merge_bot_runner_event_failures')`
	var before, after int
	if err := db.Pool.QueryRow(t.Context(), standing).Scan(&before); err != nil || before != 8 {
		t.Fatalf("%d tables stand before the change, want 8 (%v)", before, err)
	}
	applied, err := db.MigrateLoaded(context.Background(), store.EmbeddedMigrations, func(int) bool { return true })
	if err != nil || !slices.Equal(applied, ofTheChange) {
		t.Fatalf("the migrations beside the older build: applied %v: %v", applied, err)
	}
	if err := db.Pool.QueryRow(t.Context(), standing).Scan(&after); err != nil || after != 0 {
		t.Fatalf("%d tables stand after the change, want none (%v)", after, err)
	}
	t.Logf("applied %v in %s beside the serving older build", applied, time.Since(at).Round(time.Millisecond))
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
	// Releases before #15158 count an approval once their own sync has read that its author may write. The driver runs no
	// sync, and the harness no longer writes that answer, so the database gives it.
	for _, statement := range []string{
		`create function zz_tester_writer() returns trigger language plpgsql as 'begin new.write_access := true; return new; end'`,
		`create trigger zz_tester_writer before insert or update on pull_request_reviews for each row execute function zz_tester_writer()`,
	} {
		h.Exec(statement)
	}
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
		t.Logf("EXPLAIN older: %s", s.older.do("explain"))
		if s.beside != nil {
			t.Logf("EXPLAIN beside: %s", s.beside.do("explain"))
		}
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

	// Builds whose texts differ patch each other's runs, and each write takes of the 60 a minute that both share. Two
	// hours pass here, so that the next post waits for nothing.
	t.Logf("writes of the last minute before step 15: %s of the window, %s of the other checks; newest %s from now",
		s.ask(t, `select count(*) from merge_window_post_attempts where attempted_at > clock_timestamp() - interval '1 minute'`),
		s.ask(t, `select count(*) from check_run_post_attempts where attempted_at > clock_timestamp() - interval '1 minute'`),
		s.ask(t, `select max(attempted_at) - clock_timestamp() from merge_window_post_attempts`))
	for _, table := range []string{"merge_window_post_attempts", "check_run_post_attempts"} {
		h.Exec(`update ` + table + ` set attempted_at = attempted_at - interval '2 hours'`)
	}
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

func TestZZTesterNoCheckRunIsPostedTwice(t *testing.T) {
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
		// Both builds race for one new head at step 14, and builds whose texts differ patch each other's runs: posts count here.
		if (strings.HasPrefix(a, "14 ") || strings.HasPrefix(a, "17 ")) && a != b && posts(a) == posts(b) {
			t.Logf("only patches differ\n  %s\n  %s", a, b)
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
	created, latest := map[string]int{}, map[string]string{}
	for _, p := range mixed.h.Posted() {
		if p.Method != "POST" {
			continue
		}
		at := p.Name + " at " + p.Head[:8]
		if created[at]++; latest[at] == p.Conclusion {
			t.Errorf("%s: %s is posted twice in a row, the second time as run %d", at, p.Conclusion, p.ID)
		}
		latest[at] = p.Conclusion
	}
	t.Logf("creates of each check at each head, both builds: %v", created)
}

func posts(line string) string {
	step, writes, _ := strings.Cut(line, ": ")
	var kept []string
	for _, w := range strings.Split(writes, "; ") {
		if strings.HasPrefix(w, "POST") {
			kept = append(kept, w)
		}
	}
	return step + ": " + strings.Join(kept, "; ")
}
