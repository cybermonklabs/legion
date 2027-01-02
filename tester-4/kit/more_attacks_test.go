package mergewindow_test

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMoreConclusionsUnderLoad changes the top of four conflicting pull requests in each step, three
// minutes apart, while four processes judge without a pause and answers get lost.
func TestMoreConclusionsUnderLoad(t *testing.T) {
	older, head := os.Getenv("PROOF_OLDER"), os.Getenv("PROOF_HEAD")
	before := older
	if beside := os.Getenv("PROOF_BESIDE"); beside != "" {
		before = beside
	}
	for _, row := range []struct {
		name    string
		drivers []string
		migrate bool
	}{
		{"before the change", []string{older, older, before, before}, false},
		{"both builds", []string{older, older, head, head}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := mergewindowtest.NewHarness(t, openBefore(t), mergewindowtest.CountGitHub())
			base := h.Origin.SHA("main")
			x := &world{t: t, h: h, w: &writes{h: h}, heads: map[string]string{}, runs: map[int64]string{}}
			for n := 1; n <= 4; n++ {
				sha := h.Commit(base, fmt.Sprint(n), map[string]string{"s.txt": fmt.Sprintln(n)})
				x.heads[fmt.Sprint(n)] = sha
				key := fmt.Sprintf("ACME-%d", n)
				h.Issue(key, "ACME", 2, fmt.Sprintf("00%d0", n))
				h.Open(n, key, sha, fmt.Sprintf("b%d", n), "main")
				h.Approve(n, sha)
				h.Settle(n, sha)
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
			var stop atomic.Bool
			var clocks sync.RWMutex
			var busy sync.WaitGroup
			for _, p := range all {
				busy.Go(func() {
					for !stop.Load() {
						clocks.RLock()
						p.do("loop", "60ms")
						p.do("reserve", "installation:77", "3")
						clocks.RUnlock()
						time.Sleep(2 * time.Millisecond)
					}
				})
			}
			advance := func(d time.Duration) {
				clocks.Lock()
				defer clocks.Unlock()
				h.Clock.Advance(d)
				read(h)
				for _, p := range all {
					p.do("advance", d.String())
				}
			}
			time.Sleep(time.Second)
			for i := range 40 {
				top, was := i%4+1, (i+3)%4+1
				switch i % 3 {
				case 0:
					h.GitHub.FaultNextCheckCreate(mergewindowtest.CheckCreateFault{Head: x.heads[fmt.Sprint(top)], Conclusion: "success", LoseResponse: true})
				case 1:
					h.GitHub.FaultNextCheckCreate(mergewindowtest.CheckCreateFault{Head: x.heads[fmt.Sprint(was)], Conclusion: "failure", LoseResponse: true})
				}
				h.Issue(fmt.Sprintf("ACME-%d", was), "ACME", 2, fmt.Sprintf("00%d0", was))
				h.Issue(fmt.Sprintf("ACME-%d", top), "ACME", 2, "0001")
				time.Sleep(300 * time.Millisecond)
				advance(3 * time.Minute)
				time.Sleep(300 * time.Millisecond)
				advance(3 * time.Minute)
			}
			stop.Store(true)
			busy.Wait()
			h.GitHub.FaultNextCheckCreate(mergewindowtest.CheckCreateFault{Head: "none"})
			for range 4 {
				advance(4 * time.Minute)
				for _, p := range all {
					p.do("pass")
				}
			}
			x.settled(journal)
			if all[0].sent.Load()+all[1].sent.Load() == 0 || all[2].sent.Load()+all[3].sent.Load() == 0 {
				t.Error("one of the two builds wrote nothing")
			}
			n, d := x.doubles()
			lost, refused := 0, 0
			for _, p := range all {
				for line, k := range p.errors() {
					if strings.Contains(line, "with no run id") {
						lost += k
					}
					if strings.Contains(line, "deadlock") || strings.Contains(line, "SQLSTATE") || strings.Contains(line, "panic") {
						refused += k
						t.Errorf("%s logged %d times: %s", p.name, k, line)
					}
				}
			}
			turns, last := map[string]int{}, map[string]string{}
			for _, p := range h.Posted() {
				if p.Method == "POST" {
					turns[last[p.Head]+" -> "+p.Conclusion]++
					last[p.Head] = p.Conclusion
				}
			}
			t.Logf("LOAD turns: %v", turns)
			t.Logf("LOAD %d posts of %d writes, %d repeat the conclusion before them, %d answers lost, %d refused by the database", n, len(h.Posted()), d, lost, refused)
			if d > 0 {
				t.Errorf("%d posts repeat a conclusion", d)
			}
			if n < 60 {
				t.Errorf("only %d posts: the load changed too few conclusions to prove anything", n)
			}
			if row.migrate {
				if got := apart(&stage{h: h}, t); got != "0 0" {
					t.Errorf("rows apart in the two pairs (verdicts attempts): %s", got)
				}
			}
		})
	}
}

// TestMoreTheLockPreventsDeadlocks writes the same rows through both pairs at once, as the builds
// do: a verdict, and an attempt's unresolved alone, only on the session that holds the window's
// lease, and every other write of an attempt also beside it. Without the lock, those others lock the
// two pairs in opposite orders.
func TestMoreTheLockPreventsDeadlocks(t *testing.T) {
	const lease = "777001"
	for _, lock := range []bool{true, false} {
		t.Run(fmt.Sprintf("lock %t", lock), func(t *testing.T) {
			db := openBefore(t)
			migrateNow(t, db)
			run := func(sql string) {
				if err := storetest.RunScript(context.Background(), db.Pool, sql); err != nil {
					t.Fatal(err)
				}
			}
			run(`insert into check_run_verdicts (repo, head_sha, check_name, check_run_id, conclusion, title, summary_sha256, posted_at)
					select 'o/r', 'h' || n, 'merge-window', n, 'success', '', '', now() from generate_series(1, 3) n;
				insert into check_run_post_attempts (installation, attempted_at, repo, head_sha, check_name, unresolved)
					select 'installation:1', now(), 'o/r', kind || n, 'merge-window', true from generate_series(1, 3) n, unnest(array['own-merge_window-', 'own-check_run-', 'lost-']) kind`)
			if !lock {
				run(`create or replace function public.check_run_journal_lock() returns trigger language plpgsql as $f$ begin return null; end $f$`)
			}
			var done, deadlocks atomic.Int64
			var other sync.Map
			until := time.Now().Add(20 * time.Second)
			var all sync.WaitGroup
			for w := range 8 {
				pair := []string{"merge_window", "check_run"}[w%2]
				named := map[string]string{"merge_window": "", "check_run": ", check_name"}[pair]
				window := map[string]string{"merge_window": "", "check_run": ", 'merge-window'"}[pair]
				all.Go(func() {
					conn, err := db.Pool.Acquire(context.Background())
					if err != nil {
						other.Store(err.Error(), true)
						return
					}
					defer conn.Release()
					for n := w; time.Now().Before(until); n++ {
						row := n%3 + 1
						verdict := fmt.Sprintf(`update %s_verdicts set title = '%d' where head_sha = 'h%d';`, pair, n, row)
						answered := fmt.Sprintf(`update %s_post_attempts set unresolved = not unresolved where head_sha = 'own-%s-%d';`, pair, pair, row)
						received := fmt.Sprintf(`update %s_post_attempts set received_run_id = %d, observe_after = null where head_sha = 'lost-%d' and unresolved;`, pair, n, row)
						pruned := fmt.Sprintf(`delete from %s_post_attempts where installation = 'installation:2' and not unresolved;`, pair)
						reserved := fmt.Sprintf(`insert into %s_post_attempts (installation, attempted_at%s) values ('installation:2', now()%s);`, pair, named, window)
						leased := w < 4
						sql := []string{received, pruned + reserved}[n/2%2]
						if leased {
							sql = []string{verdict + answered, answered + verdict, received + verdict}[n/2%3]
							if _, err := conn.Exec(context.Background(), `select pg_advisory_lock(`+lease+`)`); err != nil {
								other.Store(err.Error(), true)
								return
							}
						}
						_, err := conn.Exec(context.Background(), "begin;"+sql+"commit")
						if err != nil {
							_, _ = conn.Exec(context.Background(), "rollback")
						}
						if leased {
							_, _ = conn.Exec(context.Background(), `select pg_advisory_unlock(`+lease+`)`)
						}
						switch {
						case err == nil:
							done.Add(1)
						case strings.Contains(err.Error(), "40P01"):
							deadlocks.Add(1)
						default:
							other.Store(err.Error(), true)
						}
					}
				})
			}
			all.Wait()
			other.Range(func(k, _ any) bool { t.Errorf("another error: %s", k); return true })
			t.Logf("LOCK %t: %d transactions done, %d deadlocks", lock, done.Load(), deadlocks.Load())
			if lock && deadlocks.Load() > 0 {
				t.Errorf("%d deadlocks with the lock", deadlocks.Load())
			}
			if !lock && deadlocks.Load() == 0 {
				t.Error("no deadlock without the lock, so this test proves nothing about it")
			}
			if got := apart(&stage{h: &mergewindowtest.Harness{Store: db}}, t); got != "0 0" {
				t.Errorf("rows apart in the two pairs (verdicts attempts): %s", got)
			}
		})
	}
}

// TestMoreEachBuildPrunesTheRowsOfBoth has each build prune what each build wrote for closed heads.
func TestMoreEachBuildPrunesTheRowsOfBoth(t *testing.T) {
	h := mergewindowtest.NewHarness(t, openBefore(t), mergewindowtest.CountGitHub())
	x := &world{t: t, h: h, w: &writes{h: h}, heads: map[string]string{}, runs: map[int64]string{}}
	sha := h.Commit(h.Origin.SHA("main"), "p", map[string]string{"s.txt": "p\n"})
	h.Issue("ACME-1", "ACME", 1, "0010")
	h.Open(1, "ACME-1", sha, "b1", "main")
	h.Approve(1, sha)
	h.Settle(1, sha)
	x.a, x.b = launch(t, h, "older", os.Getenv("PROOF_OLDER")), launch(t, h, "head", os.Getenv("PROOF_HEAD"))
	migrateNow(t, h.Store)
	const held = `select concat_ws(' | ',
		(select string_agg(head_sha, ' ' order by head_sha) from merge_window_verdicts where head_sha like 'x%'),
		(select string_agg(head_sha, ' ' order by head_sha) from check_run_verdicts where head_sha like 'x%'),
		(select string_agg(head_sha, ' ' order by head_sha) from merge_window_post_attempts where head_sha like 'x%'),
		(select string_agg(head_sha, ' ' order by head_sha) from check_run_post_attempts where head_sha like 'x%'))`
	for _, p := range []*proc{x.a, x.b} {
		h.Exec(`delete from check_run_verdicts where head_sha like 'x%'`)
		h.Exec(`delete from check_run_post_attempts where head_sha like 'x%'`)
		for _, row := range []struct{ head, age string }{{"x-gone", "8 days"}, {"x-young", "6 days"}} {
			h.Exec(`insert into merge_window_verdicts (repo, head_sha, check_run_id, conclusion, title, summary_sha256, posted_at) values ($1, $2, 1, 'success', '', '', now() - $3::interval)`, mergewindowtest.Repo, row.head+"-older", row.age)
			h.Exec(`insert into check_run_verdicts (repo, head_sha, check_name, check_run_id, conclusion, title, summary_sha256, posted_at) values ($1, $2, 'merge-window', 1, 'success', '', '', now() - $3::interval)`, mergewindowtest.Repo, row.head+"-head", row.age)
			h.Exec(`insert into merge_window_post_attempts (installation, attempted_at, repo, head_sha, unresolved, creates_run, observe_after) values ('installation:9', now() - $3::interval, $1, $2, true, true, 'infinity')`, mergewindowtest.Repo, row.head+"-older", row.age)
			h.Exec(`insert into check_run_post_attempts (installation, attempted_at, repo, head_sha, check_name, unresolved, creates_run, observe_after) values ('installation:9', now() - $3::interval, $1, $2, 'merge-window', true, true, 'infinity')`, mergewindowtest.Repo, row.head+"-head", row.age)
		}
		if got, want := x.ask(held), strings.Join([]string{"x-gone-head x-gone-older x-young-head x-young-older", "x-gone-head x-gone-older x-young-head x-young-older", "x-gone-head x-gone-older x-young-head x-young-older", "x-gone-head x-gone-older x-young-head x-young-older"}, " | "); got != want {
			t.Fatalf("before the pass: %s", got)
		}
		// A pass whose facts are those of the last finished pass judges nothing and prunes nothing.
		h.Issue("ACME-1", "ACME", 1, map[string]string{"older": "0011", "head": "0012"}[p.name])
		x.advance(10 * time.Minute)
		p.do("pass")
		got, want := x.ask(held), strings.Join([]string{"x-young-head x-young-older", "x-young-head x-young-older", "x-young-head x-young-older", "x-young-head x-young-older"}, " | ")
		t.Logf("PRUNE after a pass of the %s: %s", p.name, got)
		if got != want {
			t.Errorf("after a pass of the %s: %s, want %s", p.name, got, want)
		}
	}
}

// TestMoreTheOlderBuildCountsTheWindowWritesOfTheHead has the head write as the window's check, so
// that its attempts are mirrored, and the older build spend what is left of the minute.
func TestMoreTheOlderBuildCountsTheWindowWritesOfTheHead(t *testing.T) {
	h := mergewindowtest.NewHarness(t, openBefore(t), mergewindowtest.CountGitHub())
	x := &world{t: t, h: h}
	older, head := launch(t, h, "older", os.Getenv("PROOF_OLDER")), launch(t, h, "head", os.Getenv("PROOF_HEAD"))
	migrateNow(t, h.Store)
	for n := range 20 {
		if got := head.do("publish", "merge-window", fmt.Sprintf("%040x", n+1), "a window run"); !strings.HasPrefix(got, "created 1 ") {
			t.Fatalf("write %d of the head: %s", n+1, got)
		}
	}
	if os.Getenv("PROOF_VARIANT") == "the mirrored row has the plain installation" {
		if err := storetest.RunScript(context.Background(), h.Store.Pool, `set local session_replication_role = replica; update merge_window_post_attempts set installation = replace(installation, 'mirrored:', '')`); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("COUNT rows: %s", x.ask(`select string_agg(x, '; ') from (select 'new ' || check_name || ' ' || installation || ' ' || count(*) x from check_run_post_attempts group by check_name, installation
		union all select 'old ' || installation || ' ' || count(*) from merge_window_post_attempts group by installation) r`))
	var theirs, ours int
	fmt.Sscanf(older.do("reserve", "installation:1", "60"), "granted %d", &theirs)
	fmt.Sscanf(head.do("reserve", "installation:1", "60"), "granted %d", &ours)
	t.Logf("COUNT after 20 window writes of the head, the older build got %d and the head %d more", theirs, ours)
	if theirs != 40 || ours != 0 {
		t.Errorf("the older build got %d writes and the head %d more, want 40 and 0", theirs, ours)
	}
}

// TestMoreTheOlderBuildStartsAlone ends every process of the head after its last writes, one of
// them with its answer lost, and starts a new process of the older build with no other build there.
func TestMoreTheOlderBuildStartsAlone(t *testing.T) {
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
	older, head := launch(t, h, "older", os.Getenv("PROOF_OLDER")), launch(t, h, "head", os.Getenv("PROOF_HEAD"))
	advance := func(p *proc, d time.Duration) {
		h.Clock.Advance(d)
		read(h)
		older.offset += d
		head.offset += d
		p.do("advance", d.String())
	}
	older.do("pass")
	x.note("1 the older build judges")
	if older.sent.Load() == 0 {
		t.Fatal("the older build wrote nothing")
	}
	migrateNow(t, h.Store)
	older.kill()
	if os.Getenv("PROOF_VARIANT") == "no trigger keeps the journals equal" {
		if err := storetest.RunScript(t.Context(), h.Store.Pool, `drop trigger merge_window_verdicts_mirror on merge_window_verdicts; drop trigger check_run_verdicts_mirror on check_run_verdicts;
			drop trigger merge_window_post_attempts_mirror on merge_window_post_attempts; drop trigger check_run_post_attempts_mirror on check_run_post_attempts`); err != nil {
			t.Fatal(err)
		}
	}
	h.Issue("ACME-1", "ACME", 2, "0001")
	advance(head, 4*time.Minute)
	head.do("pass")
	x.note("2 the head alone, after the order changes")
	for range 12 {
		head.do("reserve", "installation:1", "1")
	}
	t.Log("3 the head posts another check: " + head.do("publish", "Dispatch verification", x.heads["low"], "another check"))
	x.note("3 the head posts another check")
	x.heads["free2"] = x.push(3, "r.txt", "r2")
	h.GitHub.FaultNextCheckCreate(mergewindowtest.CheckCreateFault{Head: x.heads["free2"], Conclusion: "success", LoseResponse: true})
	head.do("pass")
	x.note("4 the head's last post, its answer lost")
	head.kill()
	x.leaseGone()
	before := len(h.Posted())

	older.start()
	var left int
	fmt.Sscanf(older.do("reserve", "installation:1", "60"), "granted %d", &left)
	var counted int
	if err := h.Store.Pool.QueryRow(t.Context(), `select count(*) from check_run_post_attempts where attempted_at > now() - interval '1 minute' and regexp_replace(installation, '^mirrored:', '') = 'installation:1'`).Scan(&counted); err != nil {
		t.Fatal(err)
	}
	t.Logf("ALONE the older build got %d writes of the minute; %d attempts stand in it", left, counted)
	if os.Getenv("PROOF_VARIANT") == "" && left+12 > 60 {
		t.Errorf("the older build got %d writes of the minute and misses the head's 12 or more", left)
	}
	for _, d := range []time.Duration{2 * time.Minute, 3 * time.Minute, 8 * time.Minute} {
		advance(older, d)
		older.do("pass")
		x.note(fmt.Sprintf("5 the older build alone, %s later, the same facts", d))
	}
	t.Log("6 the older build posts the same other check: " + older.do("publish", "Dispatch verification", x.heads["low"], "another check"))
	x.note("6 the older build posts the same other check")
	for _, p := range h.Posted()[before:] {
		if p.Method == "POST" {
			t.Errorf("the older build posted %s %q at %s again", p.Name, p.Title, p.Head[:8])
		}
	}
	x.settled("merge_window_verdicts where true")
	h.Issue("ACME-1", "ACME", 2, "0035")
	advance(older, 4*time.Minute)
	older.do("pass")
	x.note("7 the older build alone, after the order changes back")
	x.settled("merge_window_verdicts where true")
	n, d := x.doubles()
	t.Logf("ALONE %d posts, %d repeat a conclusion", n, d)
	if d > 0 {
		t.Errorf("%d posts repeat a conclusion", d)
	}
}

// TestMoreTheLongestWaitOfAWrite writes to each of the four tables without a pause, through
// connections of its own, while the migrations copy as many rows as production holds.
func TestMoreTheLongestWaitOfAWrite(t *testing.T) {
	for play := range 5 {
		db := openBefore(t)
		if err := storetest.RunScript(t.Context(), db.Pool, `
			insert into merge_window_verdicts (repo, head_sha, check_run_id, conclusion, title, summary_sha256, posted_at, confirmed)
				select 'o/r', encode(sha256(n::text::bytea), 'hex'), n, (array['success','failure','action_required'])[n % 3 + 1], repeat('Held by #2 ', 8), encode(sha256('s'||n::text::bytea), 'hex'), now() - n * interval '10 seconds', n % 50 <> 0
				from generate_series(1, 22569) n;
			insert into merge_window_post_attempts (installation, attempted_at, repo, head_sha, unresolved, creates_run, received_run_id, observe_after)
				select 'installation:1', now() - n * interval '7 minutes', 'o/r', encode(sha256(n::text::bytea), 'hex'), true, true, 0, 'infinity' from generate_series(1, 396) n;
			insert into check_run_verdicts (repo, head_sha, check_name, check_run_id, conclusion, title, summary_sha256, posted_at)
				select 'o/r', encode(sha256(n::text::bytea), 'hex'), 'Merge order', n, 'success', '', '', now() from generate_series(1, 1000) n;
			select setval(pg_get_serial_sequence('check_run_post_attempts', 'id'), 100000);
			insert into check_run_post_attempts (installation, attempted_at, repo, head_sha, check_name)
				select 'installation:1', now(), 'o/r', encode(sha256(n::text::bytea), 'hex'), 'Merge order' from generate_series(1, 1000) n;
			analyze merge_window_verdicts; analyze merge_window_post_attempts; analyze check_run_verdicts; analyze check_run_post_attempts`); err != nil {
			t.Fatal(err)
		}
		writes := map[string]string{
			"merge_window_verdicts":      `update merge_window_verdicts set title = $1 where check_run_id = 7`,
			"merge_window_post_attempts": `update merge_window_post_attempts set observe_after = now() + length($1) * interval '1 hour' where id = (select min(id) from merge_window_post_attempts)`,
			"check_run_verdicts":         `update check_run_verdicts set title = $1 where check_name = 'Merge order' and check_run_id = 7`,
			"check_run_post_attempts":    `update check_run_post_attempts set observe_after = now() + length($1) * interval '1 hour' where check_name = 'Merge order' and id = (select min(id) from check_run_post_attempts where check_name = 'Merge order')`,
		}
		var stop atomic.Bool
		var mu sync.Mutex
		slow, count := map[string]time.Duration{}, map[string]int{}
		var all sync.WaitGroup
		for table, sql := range writes {
			all.Go(func() {
				for n := 0; !stop.Load(); n++ {
					time.Sleep(4 * time.Millisecond)
					at := time.Now()
					_, err := db.Pool.Exec(context.Background(), sql, strings.Repeat("x", n%9+1))
					took := time.Since(at)
					mu.Lock()
					slow[table], count[table] = max(slow[table], took), count[table]+1
					mu.Unlock()
					if err != nil {
						t.Errorf("a write to %s: %v", table, err)
						return
					}
				}
			})
		}
		time.Sleep(time.Second)
		mu.Lock()
		before := fmt.Sprint(slow)
		slow = map[string]time.Duration{}
		mu.Unlock()
		migrateNow(t, db)
		time.Sleep(time.Second)
		stop.Store(true)
		all.Wait()
		t.Logf("WAIT play %d: longest write before the migrations %s; from their start to a second after them %v; writes %v", play+1, before, slow, count)
		if got := apart(&stage{h: &mergewindowtest.Harness{Store: db}}, t); got != "0 0" {
			t.Errorf("rows apart in the two pairs (verdicts attempts): %s", got)
		}
	}
}
