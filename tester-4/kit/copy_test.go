package mergewindow_test

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const botScope = "broker:" + brokertokens.GITHUB_DISPATCH_CHECKS

const unlocked = "the copy takes no lock and compares nothing"

// copying runs the migration that copies the rows, and holds it inside the copy for slow, so that
// what the older build does meets it.
type copying struct {
	x       *world
	slow    time.Duration
	absent  bool
	done    chan struct{}
	ended   time.Time
	mu      sync.Mutex
	waiting map[string]int
	order   []string
}

func loaded(t *testing.T, db *store.Store, want func(int) bool) {
	t.Helper()
	if _, err := db.MigrateLoaded(context.Background(), store.EmbeddedMigrations, want); err != nil {
		t.Errorf("a migration beside the older build: %v", err)
	}
}

// late says whether the database holds every other migration already.
func late() bool { return os.Getenv("PROOF_ARRIVES_LATE") != "" }

func newCopying(x *world, slow time.Duration, absent bool) *copying {
	x.t.Helper()
	c := &copying{x: x, slow: slow, absent: absent, done: make(chan struct{}), waiting: map[string]int{}}
	if absent {
		close(c.done)
		return c
	}
	loaded(x.t, x.h.Store, func(v int) bool { return v <= firstOfTheChange || (late() && v != lastOfTheChange) })
	if err := storetest.RunScript(x.t.Context(), x.h.Store.Pool, fmt.Sprintf(`create sequence proof_slow;
		create function proof_slow() returns trigger language plpgsql as $$ begin
			if nextval('public.proof_slow') = 1 then perform pg_sleep(%f); end if; return null; end $$;
		create trigger proof_slow before insert on check_run_verdicts for each statement execute function proof_slow()`, slow.Seconds())); err != nil {
		x.t.Fatal(err)
	}
	return c
}

func (c *copying) run() {
	t, h := c.x.t, c.x.h
	if os.Getenv("PROOF_VARIANT") != unlocked {
		loaded(t, h.Store, func(v int) bool { return v <= lastOfTheChange || late() })
		return
	}
	text, err := os.ReadFile("../store/migrations/20270101063133_check_run_journal_mirror.up.sql")
	if err != nil {
		t.Error(err)
		return
	}
	before, rest, found := strings.Cut(string(text), "lock table public.merge_window_verdicts")
	_, after, ended := strings.Cut(rest, ";")
	if !found || !ended || strings.Count(after, "if apart > 0 then") != 2 {
		t.Error("the migration's text is not the one that this control changes")
		return
	}
	if err := storetest.RunScript(context.Background(), h.Store.Pool, before+strings.ReplaceAll(after, "if apart > 0 then", "if false then")); err != nil {
		t.Errorf("the copy without a lock: %v", err)
	}
}

func (c *copying) start() {
	if c.absent {
		return
	}
	go func() {
		defer close(c.done)
		c.run()
		c.ended = time.Now()
	}()
	go func() {
		for {
			select {
			case <-c.done:
				return
			case <-time.After(2 * time.Millisecond):
			}
			rows, err := c.x.h.Store.Pool.Query(context.Background(), `select l.relation::regclass::text || ': ' || left(regexp_replace(a.query, '\s+', ' ', 'g'), 70)
				from pg_locks l join pg_stat_activity a using (pid) where not l.granted and l.locktype = 'relation' and a.datname = current_database()`)
			if err != nil {
				continue
			}
			for rows.Next() {
				var line string
				if rows.Scan(&line) == nil {
					c.mu.Lock()
					if c.waiting[line]++; c.waiting[line] == 1 {
						c.order = append(c.order, line)
					}
					c.mu.Unlock()
				}
			}
			rows.Close()
		}
	}()
}

func (c *copying) until(what, sql string) {
	if c.absent {
		return
	}
	for at := time.Now(); time.Since(at) < 20*time.Second; time.Sleep(time.Millisecond) {
		var n int
		if err := c.x.h.Store.Pool.QueryRow(context.Background(), sql).Scan(&n); err == nil && n > 0 {
			return
		}
	}
	c.x.t.Errorf("waited 20s for %s", what)
}

// begin starts the copy and returns once it is inside its first insert.
func (c *copying) begin() {
	c.start()
	c.until("the copy", `select count(*) from pg_stat_activity where datname = current_database() and wait_event = 'PgSleep'`)
}

func (c *copying) met() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.order)
}

type scene struct {
	name    string
	prepare func(x *world)
	// act is what the older build does during the copy. Its answer is part of the comparison.
	act func(x *world, writer *proc, c *copying) string
	// then is what the other build answers afterwards.
	then func(x *world) string
	// slow is how long the copy stays open, where two seconds is not right.
	slow time.Duration
}

func granted(answer string) string {
	first, _, _ := strings.Cut(answer, " due")
	return first
}

func scenes() []scene {
	newHead := func(x *world) { x.heads["free2"] = x.push(3, "r.txt", "r2") }
	return []scene{
		{name: "reserves five writes", act: func(_ *world, writer *proc, c *copying) string {
			c.begin()
			return granted(writer.do("reserve", "installation:88", "5"))
		}, then: func(x *world) string { return granted(x.b.do("reserve", "installation:88", "60")) }},
		{name: "posts at a new head", prepare: newHead, act: func(x *world, _ *proc, c *copying) string {
			c.begin()
			return x.a.do("pass")
		}},
		{name: "gets the answer to its post", prepare: newHead, act: func(x *world, _ *proc, c *copying) string {
			x.h.GitHub.FaultNextCheckCreate(mergewindowtest.CheckCreateFault{Head: x.heads["free2"], Conclusion: "success", After: c.begin})
			return x.a.do("pass")
		}},
		{name: "dies while the answer to its post waits", prepare: newHead, act: func(x *world, _ *proc, c *copying) string {
			kill := func() { _ = x.a.cmd.Process.Kill() }
			fault := mergewindowtest.CheckCreateFault{Head: x.heads["free2"], Conclusion: "success", After: c.begin}
			if c.absent {
				fault.After, fault.LoseResponse = kill, true
			} else {
				go func() {
					for range 10000 {
						if len(c.met()) > 0 {
							break
						}
						time.Sleep(time.Millisecond)
					}
					kill()
				}()
			}
			x.h.GitHub.FaultNextCheckCreate(fault)
			x.a.do("pass")
			x.a.kill()
			<-c.done
			x.leaseGone()
			return "died"
		}},
		{name: "changes two conclusions", prepare: func(x *world) { x.h.Issue("ACME-1", "ACME", 2, "0001") }, act: func(x *world, _ *proc, c *copying) string {
			c.begin()
			return x.a.do("pass")
		}},
		{name: "posts at a merge group", prepare: func(x *world) {
			x.heads["group"] = strings.Repeat("f", 40)
			x.h.MergeGroup(x.heads["group"])
		}, act: func(x *world, _ *proc, c *copying) string {
			c.begin()
			return x.a.do("pass")
		}, then: func(x *world) string {
			x.heads["group2"] = strings.Repeat("e", 40)
			x.h.MergeGroup(x.heads["group2"])
			x.b.do("pass")
			x.note("the other build at a second group")
			x.a.do("pass")
			x.note("the older build at both groups")
			return ""
		}},
		{name: "posts another check", act: func(x *world, writer *proc, c *copying) string {
			c.begin()
			return writer.do("publish", "Dispatch verification", x.heads["low"], "another check")
		}, then: func(x *world) string {
			return x.b.do("publish", "Dispatch verification", x.heads["low"], "another check")
		}},
		// The merge bot gives its cancellation one second.
		{name: "cancels a reserved write", slow: 600 * time.Millisecond, act: func(x *world, writer *proc, c *copying) string {
			refuse := filepath.Join(x.t.TempDir(), "refuse")
			answer := make(chan string, 1)
			go func() { answer <- writer.do("cancel", x.heads["low"], refuse) }()
			reserved := time.Now()
			for x.ask(`select count(*) from merge_window_post_attempts where installation = $1`, botScope) == "0" && time.Since(reserved) < 3*time.Second {
				time.Sleep(time.Millisecond)
			}
			c.begin()
			if err := os.WriteFile(refuse, nil, 0o600); err != nil {
				x.t.Error(err)
			}
			return <-answer
		}, then: func(x *world) string { return granted(x.b.do("reserve", botScope, "60")) }},
	}
}

// playCopy judges three pull requests with the older build, lets the scene meet the copy, and then
// lets both builds look at what it left: at once, after three minutes and after eight.
func playCopy(t *testing.T, s scene, other string, slow time.Duration, absent bool) (*world, *copying) {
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
	older := os.Getenv("PROOF_OLDER")
	x.a, x.b = launch(t, h, "older", older), launch(t, h, "other", other)
	writer := launch(t, h, "writer", older)
	x.a.do("pass")
	x.note("the older build judges")
	if x.a.sent.Load() == 0 {
		t.Fatal("the older build wrote nothing")
	}
	x.advance(4 * time.Minute)
	if s.prepare != nil {
		s.prepare(x)
	}
	c := newCopying(x, slow, absent)
	answer := s.act(x, writer, c)
	answered := time.Now()
	<-c.done
	if !absent {
		t.Logf("the older build's command ended %s after the copy; it waited for %q", answered.Sub(c.ended).Round(time.Millisecond), c.met())
	}
	x.mirrored = !absent
	x.note("the older build " + s.name)
	x.lines = append(x.lines, "answer: "+answer)
	x.b.do("pass")
	x.note("the other build at once")
	if s.then != nil {
		x.lines = append(x.lines, "then: "+s.then(x))
	}
	for _, d := range []time.Duration{3 * time.Minute, 5 * time.Minute} {
		x.advance(d)
		x.b.do("pass")
		x.note(fmt.Sprintf("the other build %s later", d))
		if x.a.dead {
			x.a.start()
		}
		x.a.do("pass")
		x.note(fmt.Sprintf("the older build %s later", d))
	}
	if !absent {
		x.settled(keptRows)
		x.settled("merge_window_verdicts where true")
		for _, p := range []*proc{x.a, x.b, writer} {
			for line, n := range p.errors() {
				t.Logf("%s logged %d times: %s", p.name, n, line)
			}
		}
	}
	return x, c
}

func stands() string {
	if beside := os.Getenv("PROOF_BESIDE"); beside != "" {
		return beside
	}
	return os.Getenv("PROOF_OLDER")
}

func sameAnswers(t *testing.T, reference, x *world) {
	t.Helper()
	compared := func(line string) string {
		if strings.HasPrefix(line, "answer: ") || strings.HasPrefix(line, "then: ") {
			return line
		}
		return posts(line)
	}
	for i := range max(len(reference.lines), len(x.lines)) {
		var want, got string
		if i < len(reference.lines) {
			want = reference.lines[i]
		}
		if i < len(x.lines) {
			got = x.lines[i]
		}
		if compared(got) != compared(want) {
			t.Errorf("DIFFERS\n  before the change: %s\n  with the copy:     %s", want, got)
		} else if got != want {
			t.Logf("only patches differ\n  before the change: %s\n  with the copy:     %s", want, got)
		}
	}
	_, repeated := reference.doubles()
	n, d := x.doubles()
	if d != repeated {
		t.Errorf("%d posts repeat a conclusion, want %d", d, repeated)
	}
	t.Logf("COPY %d posts, %d repeat a conclusion", n, d)
}

// TestCopyMeetsAWriteOfTheOlderBuild holds the copy open for two seconds while the older build
// stores a write, and compares every answer with the same play on the tables as they were.
func TestCopyMeetsAWriteOfTheOlderBuild(t *testing.T) {
	for _, s := range scenes() {
		t.Run(strings.ReplaceAll(s.name, " ", "_"), func(t *testing.T) {
			reference, _ := playCopy(t, s, stands(), 0, true)
			slow := 2 * time.Second
			if s.slow > 0 {
				slow = s.slow
			}
			x, c := playCopy(t, s, os.Getenv("PROOF_HEAD"), slow, false)
			if slices.Contains(x.lines, "answer: no guard") {
				t.Skip("the older build's merge bot cancels nothing")
			}
			if os.Getenv("PROOF_VARIANT") != unlocked && len(c.met()) == 0 {
				t.Error("no statement of the older build waited for the copy")
			}
			sameAnswers(t, reference, x)
		})
	}
}

// TestCopyAtEveryMomentOfAPass begins a short copy at 24 moments of the last part of a pass of the
// older build that changes two conclusions: a pass writes nothing before it has judged.
func TestCopyAtEveryMomentOfAPass(t *testing.T) {
	var changes scene
	for _, s := range scenes() {
		if s.name == "changes two conclusions" {
			changes = s
		}
	}
	var took, lead time.Duration
	timed := changes
	timed.act = func(x *world, _ *proc, _ *copying) string {
		at := time.Now()
		defer func() { took = time.Since(at) }()
		return x.a.do("pass")
	}
	reference, _ := playCopy(t, timed, stands(), 0, true)
	// lead is how long the migration runs before it holds its locks, so that a copy that should hold
	// them early in a pass begins before the pass.
	ahead := changes
	ahead.act = func(x *world, _ *proc, c *copying) string {
		at := time.Now()
		c.begin()
		lead = time.Since(at)
		return x.a.do("pass")
	}
	playCopy(t, ahead, os.Getenv("PROOF_HEAD"), 150*time.Millisecond, false)
	t.Logf("a pass takes %s, and the copy holds its locks %s after its start", took, lead)
	const moments = 36
	met := map[string]int{}
	// The first twelve plays go over the whole pass. The others step to where the pass writes: later
	// after a copy that held back the pass's first write, earlier after one that held back none.
	moment := took * 4 / 10
	var last string
	step := 16 * time.Millisecond
	for n := range moments {
		wait := moment - lead
		at := changes
		at.act = func(x *world, _ *proc, c *copying) string {
			var begun sync.WaitGroup
			begun.Go(func() {
				time.Sleep(wait)
				c.start()
			})
			time.Sleep(-wait)
			answer := x.a.do("pass")
			begun.Wait()
			return answer
		}
		x, c := playCopy(t, at, os.Getenv("PROOF_HEAD"), 150*time.Millisecond, false)
		sameAnswers(t, reference, x)
		first := "nothing"
		if waited := c.met(); len(waited) > 0 {
			first = waited[0]
		}
		met[first]++
		switch {
		case n < 11:
			moment += took * 14 / 10 / 12
		case n == 11:
			moment = took
		default:
			// The writes stand between the last moment that held back the first write and the first
			// moment that held back none: each change of direction halves the step.
			if n > 12 && (first == "nothing") != (last == "nothing") {
				step = max(step/2, 2*time.Millisecond)
			}
			if first == "nothing" {
				moment -= step
			} else {
				moment += step
			}
		}
		last = first
		t.Logf("PLAY %d: the next copy holds its locks %s after the start of the pass", n+1, moment.Round(time.Millisecond))
	}
	for _, first := range slices.Sorted(maps.Keys(met)) {
		t.Logf("MOMENTS %d of %d: the first statement that waited was %s", met[first], moments, first)
	}
	if moments-met["nothing"] < 10 || len(met) < 4 {
		t.Errorf("the copy met a write in %d of %d plays, at %d different statements: too few to speak of every moment", moments-met["nothing"], moments, len(met))
	}
}

// TestCopyTheQueueCountsTheOlderBuildsSuccess asks the head which queued pull requests hold a
// success that the older build posted.
func TestCopyTheQueueCountsTheOlderBuildsSuccess(t *testing.T) {
	h := mergewindowtest.NewHarness(t, storetest.Open(t), mergewindowtest.CountGitHub())
	h.RequireChecks("ci-ok", "merge-window")
	base := h.Origin.SHA("main")
	heads := map[int]string{}
	for n, pr := range map[int]struct{ file, rank string }{1: {"s.txt", "0035"}, 2: {"s.txt", "0025"}, 3: {"r.txt", "0045"}} {
		key := fmt.Sprintf("ACME-%d", n)
		heads[n] = h.Commit(base, key, map[string]string{pr.file: key + "\n"})
		h.Issue(key, "ACME", 2, pr.rank)
		h.Open(n, key, heads[n], fmt.Sprintf("b%d", n), "main")
		h.Approve(n, heads[n])
		h.Settle(n, heads[n])
	}
	if os.Getenv("PROOF_VARIANT") == "no trigger keeps the journals equal" {
		if err := storetest.RunScript(t.Context(), h.Store.Pool, `drop trigger merge_window_verdicts_mirror on merge_window_verdicts; drop trigger merge_window_post_attempts_mirror on merge_window_post_attempts`); err != nil {
			t.Fatal(err)
		}
	}
	caps, err := mergewindow.ParseQueueCaps("o/r=1", []string{mergewindowtest.Repo})
	if err != nil {
		t.Fatal(err)
	}
	h.Evaluator.QueueCaps = caps
	h.Reconcile()
	older := launch(t, h, "older", os.Getenv("PROOF_OLDER"))
	older.do("pass")
	for _, p := range h.Posted() {
		for n, head := range heads {
			if head == p.Head {
				t.Logf("the older build: %s #%d %s %q", p.Method, n, p.Conclusion, p.Title)
			}
		}
	}
	h.MoveUnread(1, true)
	h.MoveUnread(2, true)
	var published []string
	h.Evaluator.OnEvaluation = func(_ context.Context, _ string, s mergewindow.Snapshot, _ mergewindow.Evaluation) {
		published = s.Published
	}
	h.Pass()
	if want := []string{heads[2]}; !slices.Equal(published, want) {
		t.Errorf("the head's queue counts the successes at %v, want the older build's at %v alone", published, want)
	}
}

// TestCancelledWritesSpendNoBudget has the merge bot of one build cancel more writes than a minute
// holds, and then asks the other build for the whole minute.
func TestCancelledWritesSpendNoBudget(t *testing.T) {
	for _, pair := range []struct{ name, cancels, other string }{
		{"the_older_build_cancels", os.Getenv("PROOF_OLDER"), os.Getenv("PROOF_HEAD")},
		{"the_head_cancels", os.Getenv("PROOF_HEAD"), os.Getenv("PROOF_OLDER")},
	} {
		t.Run(pair.name, func(t *testing.T) {
			h := mergewindowtest.NewHarness(t, storetest.Open(t), mergewindowtest.CountGitHub())
			x := &world{t: t, h: h}
			if os.Getenv("PROOF_VARIANT") == "a cancellation is not mirrored" {
				if err := storetest.RunScript(t.Context(), h.Store.Pool, `drop trigger merge_window_post_attempts_mirror on merge_window_post_attempts;
					create trigger merge_window_post_attempts_mirror after insert or update on merge_window_post_attempts
						for each row when (pg_trigger_depth() = 0) execute function merge_window_post_attempts_mirror()`); err != nil {
					t.Fatal(err)
				}
			}
			cancels, other := launch(t, h, "cancels", pair.cancels), launch(t, h, "other", pair.other)
			if got := granted(other.do("reserve", botScope, "10")); got != "granted 10" {
				t.Fatalf("the other build's first ten writes: %s", got)
			}
			answers := map[string]int{}
			for range 70 {
				answers[cancels.do("cancel", strings.Repeat("a", 40), "")]++
			}
			if answers["no guard"] == 70 {
				t.Skip("this build's merge bot cancels nothing")
			}
			t.Logf("CANCELS %v", answers)
			if answers["cancelled"] != 70 {
				t.Errorf("70 cancelled writes were answered %v: a cancelled write stays in the budget", answers)
			}
			for _, table := range []string{"merge_window_post_attempts", "check_run_post_attempts"} {
				if n := x.ask(`select count(*) from ` + table); n != "10" && !(table == "merge_window_post_attempts" && pair.other == os.Getenv("PROOF_HEAD") && n == "0") {
					t.Errorf("%s holds %s attempts, want the other build's 10", table, n)
				}
			}
			if got := granted(other.do("reserve", botScope, "60")); got != "granted 50" {
				t.Errorf("after 10 writes and 70 cancelled ones the other build is %s, want granted 50", got)
			}
		})
	}
}
