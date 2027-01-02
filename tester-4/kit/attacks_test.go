package mergewindow_test

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Every actor here is a process of its own, compiled from one commit: PROOF_OLDER or PROOF_HEAD.

type proc struct {
	t      *testing.T
	h      *mergewindowtest.Harness
	driver string
	worker string
	name   string
	github string
	dsn    string // the database's own where it is empty
	sent   *atomic.Int64
	offset time.Duration

	mu   sync.Mutex
	cmd  *exec.Cmd
	in   io.WriteCloser
	out  *bufio.Scanner
	log  *bytes.Buffer
	logs []string
	dead bool
}

// counted answers a URL in front of GitHub's for one process, and the count of the check runs that
// this process wrote through it.
func counted(t *testing.T, github, name string) (string, *atomic.Int64) {
	t.Helper()
	target, err := url.Parse(github)
	if err != nil {
		t.Fatal(err)
	}
	sent := &atomic.Int64{}
	proxy := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(target)
		if r.In.Method != http.MethodGet && strings.Contains(r.In.URL.Path, "/check-runs") {
			sent.Add(1)
		}
	}}
	front := httptest.NewServer(proxy)
	t.Cleanup(func() {
		front.Close()
		t.Logf("SENT %s: %d writes of a check run", name, sent.Load())
	})
	return front.URL, sent
}

func launch(t *testing.T, h *mergewindowtest.Harness, name, driver string) *proc {
	t.Helper()
	if driver == "" {
		t.Fatalf("no driver for %s", name)
	}
	worker := httptest.NewServer(conflicts.NewHandler(t.TempDir(), h.Origin.URL(), 4))
	t.Cleanup(worker.Close)
	p := &proc{t: t, h: h, driver: driver, worker: worker.URL, name: name, dead: true}
	p.github, p.sent = counted(t, h.Counter.URL(), name)
	p.start()
	t.Cleanup(func() {
		p.kill()
		for line, n := range p.errors() {
			if strings.Contains(line, "SQLSTATE") || strings.Contains(line, "deadlock") {
				t.Logf("ERRORCODE %s logged %d times: %s", p.name, n, line)
			}
		}
	})
	return p
}

func (p *proc) start() {
	p.cmd = exec.Command(p.driver, "-dsn", cmp.Or(p.dsn, p.h.Store.Pool.Config().ConnString()), "-github", p.github, "-worker", p.worker)
	p.in, _ = p.cmd.StdinPipe()
	out, _ := p.cmd.StdoutPipe()
	p.log = &bytes.Buffer{}
	p.cmd.Stderr = p.log
	if err := p.cmd.Start(); err != nil {
		p.t.Fatal(err)
	}
	p.out, p.dead = bufio.NewScanner(out), false
	if p.offset > 0 {
		p.do("advance", p.offset.String())
	}
}

// do answers "" where the process died in the middle of the command.
func (p *proc) do(words ...string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.dead {
		return ""
	}
	fmt.Fprintln(p.in, strings.Join(words, "\t"))
	if !p.out.Scan() || !strings.HasPrefix(p.out.Text(), "= ") {
		if text := p.out.Text(); text != "" {
			p.t.Errorf("%s answered %q to %q; log:\n%s", p.name, text, words, p.log)
		}
		return ""
	}
	return strings.TrimPrefix(p.out.Text(), "= ")
}

func (p *proc) kill() {
	if p.dead {
		return
	}
	_ = p.cmd.Process.Kill()
	_ = p.cmd.Wait()
	p.dead = true
	p.logs = append(p.logs, strings.Split(p.log.String(), "\n")...)
}

func (p *proc) revive() {
	p.kill()
	p.start()
}

var ids = regexp.MustCompile(`[0-9a-f]{40}|\b\d{3,}\b|time=\S+`)

func (p *proc) errors() map[string]int {
	found := map[string]int{}
	lines := p.logs
	if !p.dead {
		lines = append(slices.Clone(lines), strings.Split(p.log.String(), "\n")...)
	}
	for _, line := range lines {
		if strings.Contains(line, "level=ERROR") || strings.Contains(line, "SQLSTATE") || strings.Contains(line, "deadlock") || strings.Contains(line, "panic") {
			found[ids.ReplaceAllString(line, "#")]++
		}
	}
	return found
}

type world struct {
	t     *testing.T
	h     *mergewindowtest.Harness
	w     *writes
	a, b  *proc
	heads map[string]string
	runs  map[int64]string
	lines []string
	// mirrored compares the two pairs after every step.
	mirrored bool
}

// read records that GitHub was read now, so that no build gives way after GitHubReadBound.
func read(h *mergewindowtest.Harness) {
	h.Exec(`update merge_window_repositories set read_at = $1`, h.Clock.Now())
}

func (x *world) advance(d time.Duration) {
	x.h.Clock.Advance(d)
	read(x.h)
	for _, p := range []*proc{x.a, x.b} {
		p.offset += d
		p.do("advance", d.String())
	}
}

// note writes down what GitHub took since the last note, sorted, since the order of two heads in
// one pass is no part of the comparison.
func (x *world) note(step string) {
	var got []string
	for _, p := range x.w.since() {
		name := p.Head[:8]
		for k, v := range x.heads {
			if v == p.Head {
				name = k
			}
		}
		if x.runs[p.ID] == "" {
			n := 1
			for id := range x.runs {
				if p.ID != id && strings.HasPrefix(x.runs[id], name+"#") {
					n++
				}
			}
			x.runs[p.ID] = fmt.Sprintf("%s#%d", name, n)
		}
		got = append(got, strings.TrimSpace(fmt.Sprintf("%s %s %s %q", p.Method, x.runs[p.ID], p.Conclusion, p.Title)))
	}
	slices.Sort(got)
	line := step + ": " + strings.Join(got, "; ")
	x.lines = append(x.lines, line)
	x.t.Log(line)
	if x.mirrored {
		if got := apart(&stage{h: x.h}, x.t); got != "0 0" {
			x.t.Errorf("rows apart in the two pairs (verdicts attempts) after %q: %s", step, got)
		}
	}
}

// leaseGone waits until PostgreSQL ended the killed process's session: until then the other process
// finds the window's lease held and skips its pass.
func (x *world) leaseGone() {
	const held = `select count(*) from pg_locks where locktype = 'advisory' and granted
		and database = (select oid from pg_database where datname = current_database())`
	first, at := x.ask(held), time.Now()
	for x.ask(held) != "0" && time.Since(at) < 10*time.Second {
		time.Sleep(time.Millisecond)
	}
	x.t.Logf("LEASE of the killed process: %s advisory locks held after its death, %s held %s later", first, x.ask(held), time.Since(at))
}

func (x *world) push(n int, file, text string) string {
	head := x.h.Commit(x.h.Origin.SHA("main"), text, map[string]string{file: text + "\n"})
	x.h.Push(n, head)
	x.h.Approve(n, head)
	x.h.Settle(n, head)
	return head
}

// takeover lets b, then a, look at what a left: at once, after three minutes and after eight.
func (x *world) takeover(step string) {
	x.a.do("pass")
	x.note(step + ", a")
	x.b.do("pass")
	x.note(step + ", b takes over at once")
	x.advance(3 * time.Minute)
	x.b.do("pass")
	x.note(step + ", b after three minutes")
	x.advance(5 * time.Minute)
	x.b.do("pass")
	x.note(step + ", b after eight minutes")
	if x.a.dead {
		x.a.start()
	}
	x.a.do("pass")
	x.note(step + ", a again")
}

func faults(t *testing.T, a, b string, migrate bool) *world {
	h := mergewindowtest.NewHarness(t, openBefore(t), mergewindowtest.CountGitHub())
	x := &world{t: t, h: h, w: &writes{h: h}, heads: map[string]string{}, runs: map[int64]string{}}
	base := h.Origin.SHA("main")
	for n, pr := range []struct{ head, file, issue, rank string }{
		{"low", "s.txt", "ACME-1", "0035"}, {"top", "s.txt", "ACME-2", "0020"}, {"free", "r.txt", "ACME-3", "0040"}, {"tail", "s.txt", "ACME-4", "0050"},
	} {
		x.heads[pr.head] = h.Commit(base, pr.head, map[string]string{pr.file: pr.head + "\n"})
		h.Issue(pr.issue, "ACME", min(n+1, 3), pr.rank)
		h.Open(n+1, pr.issue, x.heads[pr.head], "b"+pr.head, "main")
		h.Approve(n+1, x.heads[pr.head])
		h.Settle(n+1, x.heads[pr.head])
	}
	// #5 names no issue.
	x.heads["unknown"] = h.Commit(base, "unknown", map[string]string{"u.txt": "u\n"})
	h.Open(5, "", x.heads["unknown"], "bunknown", "main")
	h.Settle(5, x.heads["unknown"])
	h.GitHub.FaultNextCheckCreate(mergewindowtest.CheckCreateFault{Head: x.heads["free"], Conclusion: "success", LoseResponse: true})
	x.a, x.b = launch(t, h, "a", a), launch(t, h, "b", b)
	if migrate {
		migrateNow(t, h.Store)
		x.mirrored = true
		if os.Getenv("PROOF_VARIANT") == "no trigger keeps the journals equal" {
			if err := storetest.RunScript(t.Context(), h.Store.Pool, `drop trigger merge_window_verdicts_mirror on merge_window_verdicts; drop trigger check_run_verdicts_mirror on check_run_verdicts;
				drop trigger merge_window_post_attempts_mirror on merge_window_post_attempts; drop trigger check_run_post_attempts_mirror on check_run_post_attempts`); err != nil {
				t.Fatal(err)
			}
		}
	}
	if migrate && os.Getenv("PROOF_VARIANT") == "the older build's observation and hold times are not mirrored" {
		if err := storetest.RunScript(t.Context(), h.Store.Pool, `drop trigger merge_window_post_attempts_mirror on merge_window_post_attempts;
			create trigger merge_window_post_attempts_mirror after insert or update of attempted_at, repo, head_sha, unresolved, creates_run, received_run_id or delete
				on merge_window_post_attempts for each row when (pg_trigger_depth() = 0) execute function merge_window_post_attempts_mirror()`); err != nil {
			t.Fatal(err)
		}
	}
	x.takeover("1 a loses the answer of a success")

	x.heads["free2"] = x.push(3, "r.txt", "r2")
	h.GitHub.FaultNextCheckCreate(mergewindowtest.CheckCreateFault{Head: x.heads["free2"], Conclusion: "success", After: func() { _ = x.a.cmd.Process.Kill() }, LoseResponse: true})
	x.a.do("pass")
	x.a.kill()
	x.leaseGone()
	x.takeover("2 a dies after GitHub took its post")

	x.heads["free3"] = x.push(3, "r.txt", "r3")
	h.GitHub.RefuseWrites(http.MethodPost, http.StatusBadGateway, 1)
	x.takeover("3 GitHub refuses a's post with 502")

	x.heads["free4"] = x.push(3, "r.txt", "r4")
	h.GitHub.FaultNextCheckCreate(mergewindowtest.CheckCreateFault{Head: x.heads["free4"], Conclusion: "success", Status: http.StatusBadGateway})
	x.takeover("4 GitHub takes a's post and answers 502")

	// #4 becomes the top: top turns to a failure, tail to a success, and low keeps its conclusion
	// under another title.
	h.Issue("ACME-4", "ACME", 0, "0001")
	h.GitHub.RefuseWrites(http.MethodPatch, http.StatusNotFound, 1)
	x.takeover("5 the ranks change and GitHub has no run for a's patch")

	h.Issue("ACME-4", "ACME", 3, "0050")
	h.GitHub.FaultNextCheckCreate(mergewindowtest.CheckCreateFault{Head: x.heads["tail"], Conclusion: "failure", LoseResponse: true})
	x.takeover("6 the ranks change back and a loses the answer of a failure")

	h.Issue("ACME-4", "ACME", 0, "0001")
	if run, ok := h.GitHub.LatestCheckRun(x.heads["low"]); ok {
		h.GitHub.SetRunApp(run.ID, 99)
	}
	h.GitHub.RefuseWrites(http.MethodPatch, http.StatusForbidden, 1)
	x.takeover("7 the ranks change again and another App owns the run that a patches")

	h.Issue("ACME-4", "ACME", 3, "0050")
	h.GitHub.FaultNextCheckCreate(mergewindowtest.CheckCreateFault{Head: x.heads["tail"], Conclusion: "failure", After: func() { _ = x.a.cmd.Process.Kill() }, LoseResponse: true})
	x.a.do("pass")
	x.a.kill()
	x.leaseGone()
	x.takeover("8 a dies after GitHub took a failure that revokes a success")

	x.a.revive()
	x.b.revive()
	x.advance(6 * time.Minute)
	x.a.do("pass")
	x.b.do("pass")
	x.note("9 both start again")
	return x
}

func (x *world) ask(sql string, args ...any) string {
	x.t.Helper()
	var text string
	if err := x.h.Store.Pool.QueryRow(context.Background(), `select coalesce((`+sql+`)::text, '')`, args...).Scan(&text); err != nil {
		x.t.Fatalf("%s: %v", sql, err)
	}
	return text
}

// settled compares the journal with the last run that GitHub holds of each head.
func (x *world) settled(table string) {
	x.t.Helper()
	latest := map[string]mergewindowtest.PostedCheckRun{}
	for _, p := range x.h.Posted() {
		if p.Method == http.MethodPost && p.Name == checknames.MergeWindowCheck {
			latest[p.Head] = p
		}
	}
	for head, run := range latest {
		got := x.ask(`select check_run_id || ' ' || conclusion || ' ' || confirmed from `+table+` and head_sha = $1`, head)
		if want := fmt.Sprintf("%d %s true", run.ID, run.Conclusion); got != want {
			x.t.Errorf("%s holds %q for %s, want %q, GitHub's last run", table, got, head[:8], want)
		}
	}
}

// doubles counts the posts that repeat the conclusion of the post before them at one head.
func (x *world) doubles() (posts, doubled int) {
	last := map[string]string{}
	for _, p := range x.h.Posted() {
		if p.Method != http.MethodPost {
			continue
		}
		posts++
		if last[p.Head+p.Name] == p.Conclusion {
			doubled++
		}
		last[p.Head+p.Name] = p.Conclusion
	}
	return posts, doubled
}

const keptRows = `check_run_verdicts where check_name = 'merge-window'`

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

// TestAttackFaultsAcrossTheTwoBuilds plays eight faults of one build that the other build must
// take over, in both directions, and compares GitHub's writes with the older build beside itself
// on the tables as they were.
func TestAttackFaultsAcrossTheTwoBuilds(t *testing.T) {
	older, head := os.Getenv("PROOF_OLDER"), os.Getenv("PROOF_HEAD")
	// Before the change, the newest older build stands in the head's place.
	before := map[string]string{older: older, head: older}
	if beside := os.Getenv("PROOF_BESIDE"); beside != "" {
		before[head] = beside
	}
	for _, pair := range []struct{ name, a, b string }{{"the head fails, the older takes over", head, older}, {"the older fails, the head takes over", older, head}} {
		t.Run(pair.name, func(t *testing.T) {
			reference := faults(t, before[pair.a], before[pair.b], false)
			posted, doubled := reference.doubles()
			if reference.a.sent.Load() == 0 {
				t.Error("the build whose faults are played wrote nothing before the change")
			}
			t.Logf("reference: %d posts, %d repeat a conclusion; errors %v", posted, doubled, reference.a.errors())
			x := faults(t, pair.a, pair.b, true)
			for i, want := range reference.lines {
				got := ""
				if i < len(x.lines) {
					got = x.lines[i]
				}
				if posts(got) != posts(want) {
					t.Errorf("POSTS DIFFER\n  before the change: %s\n  both builds:       %s", want, got)
				} else if got != want {
					t.Logf("only patches differ\n  before the change: %s\n  both builds:       %s", want, got)
				}
			}
			if x.a.sent.Load() == 0 {
				t.Error("the build whose faults are played wrote nothing")
			}
			x.settled(keptRows)
			if got := apart(&stage{h: x.h}, t); got != "0 0" {
				t.Errorf("rows apart in the two pairs (verdicts attempts): %s", got)
			}
			n, d := x.doubles()
			t.Logf("%d posts, %d repeat a conclusion", n, d)
			for _, p := range []*proc{x.a, x.b} {
				for line, n := range p.errors() {
					t.Logf("%s logged %d times: %s", p.name, n, line)
				}
			}
		})
	}
}

// TestAttackTwoProcessesOfEachBuildWhileConclusionsChange runs four processes at once while the
// ranks change each conclusion and answers get lost.
func TestAttackTwoProcessesOfEachBuildWhileConclusionsChange(t *testing.T) {
	older, head := os.Getenv("PROOF_OLDER"), os.Getenv("PROOF_HEAD")
	type run struct {
		name    string
		drivers []string
		migrate bool
		stale   bool
	}
	var runs []run
	for _, stale := range []bool{false, true} {
		reads := map[bool]string{false: ", GitHub read", true: ", GitHub unread"}[stale]
		runs = append(runs, run{"before the change, four processes of the older build" + reads, []string{older, older, older, older}, false, stale},
			run{"two processes of each build" + reads, []string{older, older, head, head}, true, stale})
		if beside := os.Getenv("PROOF_BESIDE"); beside != "" {
			runs = append(runs, run{"before the change, the older build beside the newest" + reads, []string{older, older, beside, beside}, false, stale})
		}
	}
	for _, row := range runs {
		t.Run(row.name, func(t *testing.T) {
			h := mergewindowtest.NewHarness(t, openBefore(t), mergewindowtest.CountGitHub())
			base := h.Origin.SHA("main")
			x := &world{t: t, h: h, w: &writes{h: h}, heads: map[string]string{}, runs: map[int64]string{}}
			for n := 1; n <= 4; n++ {
				head := h.Commit(base, fmt.Sprint(n), map[string]string{"s.txt": fmt.Sprintln(n)})
				x.heads[fmt.Sprint(n)] = head
				key := fmt.Sprintf("ACME-%d", n)
				h.Issue(key, "ACME", min(n, 3), fmt.Sprintf("00%d0", n))
				h.Open(n, key, head, fmt.Sprintf("b%d", n), "main")
				h.Approve(n, head)
				h.Settle(n, head)
			}
			var all []*proc
			for i, d := range row.drivers {
				all = append(all, launch(t, h, fmt.Sprint("process ", i+1), d))
			}
			x.a, x.b = all[0], all[2]
			journal := "merge_window_verdicts where true"
			if row.migrate {
				migrateNow(t, h.Store)
				journal = keptRows
			}
			until := time.Now().Add(40 * time.Second)
			var busy sync.WaitGroup
			var clocks sync.RWMutex // every process has the same time at any moment
			for i, p := range all {
				busy.Go(func() {
					for n := 0; time.Now().Before(until); n++ {
						clocks.RLock()
						p.do("loop", "100ms")
						p.do("reserve", "installation:77", "3")
						if i%2 == 0 {
							p.do("publish", checknames.DispatchVerificationCheck, x.heads[fmt.Sprint(i/2+1)], fmt.Sprintf("title %d", n/8))
						}
						clocks.RUnlock()
						time.Sleep(2 * time.Millisecond)
					}
				})
			}
			lost := 0
			for i := 0; time.Now().Before(until); i++ {
				if i%3 == 0 {
					lost++
					h.GitHub.FaultNextCheckCreate(mergewindowtest.CheckCreateFault{Head: x.heads[fmt.Sprint(i%4+1)], Conclusion: []string{"failure", "success"}[i%2], LoseResponse: true})
				}
				h.Issue(fmt.Sprintf("ACME-%d", i%4+1), "ACME", 0, fmt.Sprintf("00%d5", i%4))
				h.Issue(fmt.Sprintf("ACME-%d", (i+3)%4+1), "ACME", 3, fmt.Sprintf("00%d0", (i+3)%4+1))
				time.Sleep(400 * time.Millisecond)
				clocks.Lock()
				h.Clock.Advance(20 * time.Second)
				if !row.stale {
					read(h)
				}
				for _, p := range all {
					p.do("advance", "20s")
				}
				clocks.Unlock()
			}
			busy.Wait()
			h.GitHub.FaultNextCheckCreate(mergewindowtest.CheckCreateFault{Head: "none"})
			for range 4 {
				h.Clock.Advance(4 * time.Minute)
				if !row.stale {
					read(h)
				}
				for _, p := range all {
					p.do("advance", "4m")
				}
				for _, p := range all {
					p.do("pass")
				}
			}
			x.settled(journal)
			n, d := x.doubles()
			t.Logf("%d posts of %d writes, %d repeat the conclusion before them, %d lost answers planted", n, len(h.Posted()), d, lost)
			turns, last := map[string]int{}, map[string]string{}
			for _, p := range h.Posted() {
				if p.Method == http.MethodPost {
					title, _, _ := strings.Cut(p.Title, ":")
					title, _, _ = strings.Cut(title, "#")
					now := p.Conclusion + " " + title
					turns[p.Name+": "+last[p.Head+p.Name]+" -> "+now]++
					last[p.Head+p.Name] = now
				}
			}
			for _, turn := range slices.Sorted(maps.Keys(turns)) {
				t.Logf("TURN %3d x %s", turns[turn], turn)
			}
			if d > 0 {
				last := map[string]mergewindowtest.PostedCheckRun{}
				for _, p := range h.Posted() {
					if p.Method == http.MethodPost {
						if was := last[p.Head+p.Name]; was.Conclusion == p.Conclusion {
							t.Logf("DOUBLE %s %s: run %d (attempt %s, %q), then run %d (attempt %s, %q)", p.Name, p.Head[:8], was.ID, was.ExternalID, was.Title, p.ID, p.ExternalID, p.Title)
						}
						last[p.Head+p.Name] = p
					}
				}
				t.Errorf("%d posts repeat a conclusion", d)
			}
			if row.migrate {
				if got := apart(&stage{h: h}, t); got != "0 0" {
					t.Errorf("rows apart in the two pairs (verdicts attempts): %s", got)
				}
			}
			for _, p := range all {
				for line, n := range p.errors() {
					if strings.Contains(line, "deadlock") || strings.Contains(line, "SQLSTATE") || strings.Contains(line, "panic") {
						t.Errorf("%s logged %d times: %s", p.name, n, line)
					} else {
						t.Logf("%s logged %d times: %s", p.name, n, line)
					}
				}
			}
		})
	}
}

// TestAttackBothBuildsShareOneHour fills the hour in eight minutes of 60 writes each.
func TestAttackBothBuildsShareOneHour(t *testing.T) {
	h := mergewindowtest.NewHarness(t, openBefore(t), mergewindowtest.CountGitHub())
	old, head := launch(t, h, "older", os.Getenv("PROOF_OLDER")), launch(t, h, "head", os.Getenv("PROOF_HEAD"))
	const scope = "installation:9"
	granted := func(p *proc, tries int) int {
		t.Helper()
		var n int
		if answer := p.do("reserve", scope, fmt.Sprint(tries)); answer != "" {
			fmt.Sscanf(answer, "granted %d", &n)
		}
		return n
	}
	shift := func(by string) {
		t.Helper()
		sql := `set local session_replication_role = replica; update merge_window_post_attempts set attempted_at = attempted_at - interval '` + by + `';
			update check_run_post_attempts set attempted_at = attempted_at - interval '` + by + `'`
		if err := storetest.RunScript(t.Context(), h.Store.Pool, sql); err != nil {
			t.Fatal(err)
		}
	}
	if n := granted(old, 60); n != 60 {
		t.Fatalf("the older build took %d of its first 60", n)
	}
	migrateNow(t, h.Store)
	shift("61 seconds")
	for minute := 2; minute <= 8; minute++ {
		first, second := old, head
		if minute%2 == 0 {
			first, second = head, old
		}
		if a, b := granted(first, 25), granted(second, 60); a != 25 || b != 35 {
			t.Errorf("minute %d: %s took %d of 25, %s took %d of 60, want 25 and 35", minute, first.name, a, second.name, b)
		}
		shift("61 seconds")
	}
	if a, b := granted(old, 5), granted(head, 5); a != 0 || b != 0 {
		t.Errorf("after 480 writes in the hour the older build took %d and the head %d, want none", a, b)
	}
	shift("53 minutes") // the first 60 are older than an hour now
	if a := granted(old, 20); a != 20 {
		t.Errorf("once the first minute is an hour old the older build took %d of 20", a)
	}
	if b := granted(head, 60); b != 40 {
		t.Errorf("once the first minute is an hour old the head took %d of 60, want the 40 that are left", b)
	}
	if got := apart(&stage{h: h}, t); got != "0 0" {
		t.Errorf("rows apart in the two pairs (verdicts attempts): %s", got)
	}
}

// TestAttackTheMigrationAtProductionsSize copies 25,000 verdicts and 500 attempts while the older
// build posts, and compares the time of a pass before and after.
func TestAttackTheMigrationAtProductionsSize(t *testing.T) {
	h := mergewindowtest.NewHarness(t, openBefore(t), mergewindowtest.CountGitHub())
	base := h.Origin.SHA("main")
	for n := 1; n <= 3; n++ {
		head := h.Commit(base, fmt.Sprint(n), map[string]string{fmt.Sprintf("f%d.txt", n): "x\n"})
		key := fmt.Sprintf("ACME-%d", n)
		h.Issue(key, "ACME", min(n, 3), fmt.Sprintf("00%d0", n))
		h.Open(n, key, head, fmt.Sprintf("b%d", n), "main")
		h.Approve(n, head)
		h.Settle(n, head)
	}
	if err := storetest.RunScript(t.Context(), h.Store.Pool, `
		insert into merge_window_verdicts (repo, head_sha, check_run_id, conclusion, title, summary_sha256, posted_at, confirmed)
			select case when n % 5 = 0 then 'o/other' else 'o/r' end, encode(sha256(n::text::bytea), 'hex'), n, (array['success','failure','action_required'])[n % 3 + 1], repeat('Held by #2 ', 8), encode(sha256('s'||n::text::bytea), 'hex'), now() - n * interval '10 seconds', n % 50 <> 0
			from generate_series(1, 25000) n;
		insert into merge_window_post_attempts (installation, attempted_at, repo, head_sha, unresolved, creates_run, received_run_id, observe_after)
			select 'installation:1', now() - n * interval '7 minutes', 'o/r', encode(sha256(n::text::bytea), 'hex'), true, true, 0, 'infinity' from generate_series(1, 500) n;
		analyze merge_window_verdicts; analyze merge_window_post_attempts`); err != nil {
		t.Fatal(err)
	}
	old, writer, head := launch(t, h, "older", os.Getenv("PROOF_OLDER")), launch(t, h, "writer", os.Getenv("PROOF_OLDER")), launch(t, h, "head", os.Getenv("PROOF_HEAD"))
	old.do("pass")
	if n := old.sent.Load(); n != 3 {
		t.Errorf("the older build made %d writes, want the first 3", n)
	}
	t.Logf("the older build on the old tables: %s", old.do("loop", "6s"))

	// A transaction that holds a row of each old table for two seconds: the migration must come
	// after it, and the writers must go on.
	holder, err := h.Store.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(t.Context(), `update merge_window_verdicts set title = 'held' where check_run_id = 7`); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(t.Context(), `insert into check_run_verdicts (repo, head_sha, check_name, check_run_id, conclusion, title, summary_sha256, posted_at)
		values ('o/r', repeat('b', 40), 'Merge order', 42, 'failure', 'held too', '', now())`); err != nil {
		t.Fatal(err)
	}
	held2s := time.Now()
	var both sync.WaitGroup
	var passes, reserves string
	both.Go(func() { passes = old.do("loop", "8s") })
	both.Go(func() { reserves = writer.do("reserve", "installation:88", "1500") })
	both.Go(func() { time.Sleep(2 * time.Second); _ = holder.Commit(context.Background()) })
	migrateNow(t, h.Store)
	if took := time.Since(held2s); took < 2*time.Second {
		t.Errorf("the migrations ended after %s, before the transaction that holds a row of both verdict tables", took)
	}
	both.Wait()
	t.Logf("while the migrations ran: the older build's passes %s; its reservations %s", passes, reserves)
	if got := apart(&stage{h: h}, t); got != "0 0" {
		t.Errorf("rows apart in the two pairs (verdicts attempts): %s", got)
	}
	x := &world{t: t, h: h}
	if held := x.ask(`select title from check_run_verdicts where check_run_id = 7`); held != "held" {
		t.Errorf("the row that a transaction held during the migration is %q in the new table", held)
	}
	if held := x.ask(`select title from check_run_verdicts where check_name = 'Merge order'`); held != "held too" {
		t.Errorf("the row of the other check that a transaction held during the migration is %q", held)
	}
	head.do("pass")
	t.Logf("the head on the new tables: %s", head.do("loop", "6s"))
	t.Logf("the older build after the migrations: %s", old.do("loop", "6s"))
	// Builds that word a text differently write their own text over the other's; that makes no run.
	byMethod := map[string]int{}
	for _, p := range h.Posted() {
		byMethod[p.Method]++
	}
	t.Logf("GitHub took %v", byMethod)
	if posted, doubled := x.doubles(); posted != 3 || doubled != 0 {
		t.Errorf("GitHub took %d new runs, %d with the conclusion of the run before it, want the first 3", posted, doubled)
	}
}
