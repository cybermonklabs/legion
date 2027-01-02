package mergebot_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
)

type ownCIPaidWorld struct {
	*ownCIWorld
	pool *store.Pool

	mu          sync.Mutex
	tokens      int
	listsFail   int
	asked, paid map[string]int
}

func newOwnCIPaidWorld(t *testing.T) *ownCIPaidWorld {
	t.Helper()
	return &ownCIPaidWorld{ownCIWorld: newOwnCIWorld(), pool: storetest.Open(t).Pool, asked: map[string]int{}, paid: map[string]int{}}
}

func (w *ownCIPaidWorld) serve(t *testing.T) func(http.ResponseWriter, *http.Request) {
	world := w.ownCIWorld.serve(t)
	return func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		defer w.mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/access_tokens") {
			w.tokens++
			rw.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprintf(rw, `{"token":"ghs_read_%d","expires_at":%q}`, w.tokens, time.Now().Add(time.Hour).Format(time.RFC3339))
			return
		}
		kind := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		w.asked[kind]++
		answer := httptest.NewRecorder()
		if kind == "runs" && w.listsFail != 0 {
			answer.WriteHeader(w.listsFail)
		} else {
			world(answer, r)
		}
		maps.Copy(rw.Header(), answer.Header())
		if answer.Code == http.StatusOK {
			digest := sha256.Sum256([]byte(r.Header.Get("Accept") + ":" + r.Header.Get("Authorization") + ":" + answer.Body.String()))
			etag := `"` + hex.EncodeToString(digest[:]) + `"`
			rw.Header().Set("ETag", etag)
			if strings.TrimPrefix(r.Header.Get("If-None-Match"), "W/") == etag {
				rw.WriteHeader(http.StatusNotModified)
				return
			}
		}
		w.paid[kind]++
		rw.WriteHeader(answer.Code)
		_, _ = rw.Write(answer.Body.Bytes())
	}
}

func (w *ownCIPaidWorld) take(kind string) (asked, paid int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	asked, paid = w.asked[kind], w.paid[kind]
	w.asked[kind], w.paid[kind] = 0, 0
	return asked, paid
}

func (w *ownCIPaidWorld) change(change func()) {
	w.ownCIWorld.mu.Lock()
	defer w.ownCIWorld.mu.Unlock()
	change()
}

func (w *ownCIPaidWorld) startProcess(t *testing.T) mergebotgithub.Reads {
	t.Helper()
	_, pem := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.ownci", PEM: pem}, githubtest.Server(t, githubtest.Spec{Handle: w.serve(t)}))
	if err != nil {
		t.Fatal(err)
	}
	return mergebotgithub.New(client).WithOwnCIRecords(mergebotstore.New(w.pool))
}

func (w *ownCIPaidWorld) storedList(t *testing.T, number int) (head, body string) {
	t.Helper()
	rows, err := w.pool.Query(t.Context(), `select head_sha, body from merge_bot_own_ci_lists where repo = $1 and number = $2`, ownCIRepo, number)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var packed []byte
		if err := rows.Scan(&head, &packed); err != nil {
			t.Fatal(err)
		}
		unpacked, err := gzip.NewReader(bytes.NewReader(packed))
		if err != nil {
			t.Fatal(err)
		}
		plain, err := io.ReadAll(unpacked)
		if err != nil {
			t.Fatal(err)
		}
		body = string(plain)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return head, body
}

func ownCIHeadOf(number int) string { return fmt.Sprintf("%040x", number) }

func ownCIRunEnded(id int64, attempt int, head, conclusion string, ago time.Duration) map[string]any {
	ended := time.Now().UTC().Add(-ago)
	run := ownCIRunOf(id, attempt, head, "a-branch", "completed", conclusion, ended.Add(-30*time.Minute))
	run["updated_at"] = ended.Format(time.RFC3339)
	return run
}

func ownCIDraftJobs(head string) map[string]any {
	return map[string]any{"total_count": 1, "jobs": []any{map[string]any{"name": "plan", "run_attempt": 1, "head_sha": head,
		"status": "completed", "conclusion": "skipped", "check_run_url": "https://api.github.com/repos/" + ownCIRepo + "/check-runs/9"}}}
}

func TestANewProcessReadsNoFinishedAttemptAgain(t *testing.T) {
	t.Parallel()
	for _, count := range []int{3, 30} {
		t.Run(fmt.Sprintf("%d pull requests", count), func(t *testing.T) {
			t.Parallel()
			w := newOwnCIPaidWorld(t)
			want := map[int]mergebot.OwnCI{}
			for number := 1; number <= count; number++ {
				id, head := int64(1000+number), ownCIHeadOf(number)
				switch number % 3 {
				case 0:
					w.finished(ownCIRunEnded(id, 1, head, "failure", time.Hour), ciJobs(1, head, "failure", id+7, otherStepFailed...))
					want[number] = mergebot.OwnCI{State: mergebot.OwnCINotPassed, Run: id, Why: "other_step"}
				case 1:
					w.finished(ownCIRunEnded(id, 1, head, "success", time.Hour), ciJobs(1, head, "success", id+7, passedSteps...))
					want[number] = mergebot.OwnCI{State: mergebot.OwnCIPassed, Run: id}
				case 2:
					w.finished(ownCIRunEnded(id, 1, head, "skipped", time.Hour), ownCIDraftJobs(head))
					want[number] = mergebot.OwnCI{State: mergebot.OwnCINotPassed, Run: id, Why: "no_ci_job"}
				}
			}
			for process, paid := range []int{count, 0, 0} {
				reads := w.startProcess(t)
				for number, fact := range want {
					if got := reads.OwnCI(t.Context(), ownCIRepo, number, ownCIHeadOf(number), "main"); got != fact {
						t.Errorf("process %d reads #%d's own ci as %+v, want %+v", process+1, number, got, fact)
					}
				}
				listsAsked, listsPaid := w.take("runs")
				jobsAsked, jobsPaid := w.take("jobs")
				t.Logf("process %d paid %d run lists and %d job lists for %d pull requests", process+1, listsPaid, jobsPaid, count)
				if listsAsked != count || listsPaid != paid || jobsAsked != paid || jobsPaid != paid {
					t.Errorf("process %d asked for %d run lists and paid %d, and asked for %d job lists and paid %d; want %d, %d, %d and %d",
						process+1, listsAsked, listsPaid, jobsAsked, jobsPaid, count, paid, paid, paid)
				}
			}
		})
	}
}

func wantJobLists(t *testing.T, w *ownCIPaidWorld, want mergebot.OwnCI, byProcess ...int) {
	t.Helper()
	for process, lists := range byProcess {
		reads := w.startProcess(t)
		for range 2 {
			if got := reads.OwnCI(t.Context(), ownCIRepo, 1, ownCIHeadOf(1), "main"); got != want {
				t.Errorf("process %d reads %+v, want %+v", process+1, got, want)
			}
		}
		if _, paid := w.take("jobs"); paid != lists {
			t.Errorf("process %d paid %d job lists, want %d", process+1, paid, lists)
		}
	}
}

func TestAFreshFailureIsReadAgainByTheNextProcess(t *testing.T) {
	t.Parallel()
	head := ownCIHeadOf(1)
	passed := mergebot.OwnCI{State: mergebot.OwnCIPassed, Run: 1001}
	failed := mergebot.OwnCI{State: mergebot.OwnCINotPassed, Run: 1001, Why: "other_step"}
	skipped := mergebot.OwnCI{State: mergebot.OwnCINotPassed, Run: 1001, Why: "no_ci_job"}
	for _, row := range []struct {
		name       string
		conclusion string
		ago        time.Duration
		jobs       map[string]any
		want       mergebot.OwnCI
		next       int
	}{
		{"a failure that ended 9 minutes ago", "failure", 9 * time.Minute, ciJobs(1, head, "failure", 7, otherStepFailed...), failed, 1},
		{"a failure that ended 10 minutes ago", "failure", 10 * time.Minute, ciJobs(1, head, "failure", 7, otherStepFailed...), failed, 0},
		{"a skipped draft that ended 9 minutes ago", "skipped", 9 * time.Minute, ownCIDraftJobs(head), skipped, 1},
		{"a skipped draft that ended 10 minutes ago", "skipped", 10 * time.Minute, ownCIDraftJobs(head), skipped, 0},
		{"a pass that ended now", "success", 0, ciJobs(1, head, "success", 7, passedSteps...), passed, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newOwnCIPaidWorld(t)
			w.finished(ownCIRunEnded(1001, 1, head, row.conclusion, row.ago), row.jobs)
			wantJobLists(t, w, row.want, 1, row.next)
		})
	}
}

func TestAnUnreadFactIsNotStored(t *testing.T) {
	t.Parallel()
	w, head := newOwnCIPaidWorld(t), ownCIHeadOf(1)
	w.annotations[7] = []any{map[string]any{"annotation_level": "failure", "message": ownCITimeoutNote}}
	w.finished(ownCIRunEnded(1001, 2, head, "failure", time.Hour), ciJobs(2, head, "failure", 7, onlyBuildFailed...))
	wantJobLists(t, w, mergebot.OwnCI{State: mergebot.OwnCIUnread, Run: 1001, Why: "rerun"}, 1, 1)
}

func TestTheBotReadsGitHubWhereTheTableDoesNotAnswer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, statement string
		uses            int
	}{
		{"no tables", `alter table merge_bot_own_ci_attempts rename to gone; alter table merge_bot_own_ci_lists rename to also_gone`, 4},
		{"a locked table", `lock table merge_bot_own_ci_attempts in access exclusive mode`, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w, head := newOwnCIPaidWorld(t), ownCIHeadOf(1)
			w.finished(ownCIRunEnded(1001, 1, head, "success", time.Hour), ciJobs(1, head, "success", 7, passedSteps...))
			tx, err := w.pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
			if _, err := tx.Exec(t.Context(), row.statement); err != nil {
				t.Fatal(err)
			}
			if row.name == "no tables" {
				if err := tx.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			var logs logtest.Buffer
			reads := w.startProcess(t).ForStaging(slog.New(slog.NewTextHandler(&logs, nil)))
			if got, want := reads.OwnCI(t.Context(), ownCIRepo, 1, head, "main"), (mergebot.OwnCI{State: mergebot.OwnCIPassed, Run: 1001}); got != want {
				t.Errorf("OwnCI = %+v, want %+v", got, want)
			}
			_, lists := w.take("runs")
			_, jobs := w.take("jobs")
			if lists != 1 || jobs != 1 {
				t.Errorf("the read paid %d run lists and %d job lists, want one of each", lists, jobs)
			}
			if lines := strings.Count(logs.String(), "level=WARN"); lines != row.uses {
				t.Errorf("%d warnings, want one for each of the %d uses that failed:\n%s", lines, row.uses, logs.String())
			}
		})
	}
}

func TestANewAttemptIsReadBesideAStoredOne(t *testing.T) {
	t.Parallel()
	const run = 1001
	w, head := newOwnCIPaidWorld(t), ownCIHeadOf(1)
	expect := func(step string, want mergebot.OwnCI, lists, jobs int) {
		t.Helper()
		if got := w.startProcess(t).OwnCI(t.Context(), ownCIRepo, 1, head, "main"); got != want {
			t.Errorf("%s: a new process reads %+v, want %+v", step, got, want)
		}
		_, listsPaid := w.take("runs")
		_, jobsPaid := w.take("jobs")
		if listsPaid != lists || jobsPaid != jobs {
			t.Errorf("%s: a new process paid %d run lists and %d job lists, want %d and %d", step, listsPaid, jobsPaid, lists, jobs)
		}
	}
	running := func(attempt int) map[string]any {
		return ownCIRunOf(run, attempt, head, "a-branch", "in_progress", "", time.Now().UTC().Add(-2*time.Hour))
	}
	unfinished := mergebot.OwnCI{State: mergebot.OwnCINotPassed, Run: run, Why: "unfinished"}

	w.change(func() { w.runs = []map[string]any{running(1)} })
	expect("attempt 1 runs", unfinished, 1, 0)
	expect("attempt 1 still runs", unfinished, 0, 0)
	w.change(func() {
		w.runs = nil
		w.finished(ownCIRunEnded(run, 1, head, "failure", time.Hour), ciJobs(1, head, "failure", 7, otherStepFailed...))
	})
	expect("attempt 1 failed", mergebot.OwnCI{State: mergebot.OwnCINotPassed, Run: run, Why: "other_step"}, 1, 1)
	w.change(func() { w.runs = []map[string]any{running(2)} })
	expect("attempt 2 runs", unfinished, 1, 0)
	w.change(func() {
		w.runs, w.annotations[8] = nil, []any{}
		w.finished(ownCIRunEnded(run, 2, head, "failure", time.Hour), ciJobs(2, head, "failure", 8, onlyBuildFailed...))
	})
	expect("attempt 2 failed too", mergebot.OwnCI{State: mergebot.OwnCINotPassed, Run: run, Why: "no_timeout"}, 1, 1)
	w.change(func() {
		w.runs = nil
		w.finished(ownCIRunEnded(run, 3, head, "success", 0), ciJobs(3, head, "success", 9, passedSteps...))
	})
	expect("attempt 3 passed", mergebot.OwnCI{State: mergebot.OwnCIPassed, Run: run}, 1, 1)
	expect("nothing changed", mergebot.OwnCI{State: mergebot.OwnCIPassed, Run: run}, 0, 0)
}

func TestAFactOfAnotherRuleVersionIsReadAgain(t *testing.T) {
	t.Parallel()
	w, head := newOwnCIPaidWorld(t), ownCIHeadOf(1)
	w.finished(ownCIRunEnded(1001, 1, head, "success", time.Hour), ciJobs(1, head, "success", 7, passedSteps...))
	attempt := mergebot.OwnCIAttempt{Repo: ownCIRepo, Head: head, BaseRef: "main", Number: 1, Run: 1001, Attempt: 1, Conclusion: "success"}
	records := mergebotstore.New(w.pool)
	stale := mergebot.OwnCIAttemptFact{OwnCI: mergebot.OwnCI{State: mergebot.OwnCINotPassed, Run: 1001, Why: "an older rule"}}
	if err := records.KeepAttemptFact(t.Context(), attempt, mergebotgithub.OwnCIRule-1, stale); err != nil {
		t.Fatal(err)
	}

	passed := mergebot.OwnCI{State: mergebot.OwnCIPassed, Run: 1001}
	if got := w.startProcess(t).OwnCI(t.Context(), ownCIRepo, 1, head, "main"); got != passed {
		t.Errorf("OwnCI beside a fact of another rule = %+v, want %+v", got, passed)
	}
	if _, jobs := w.take("jobs"); jobs != 1 {
		t.Errorf("a fact of another rule cost %d job lists, want 1", jobs)
	}
	if fact, held, err := records.AttemptFact(t.Context(), attempt, mergebotgithub.OwnCIRule); err != nil || !held || fact.OwnCI != passed {
		t.Errorf("the stored fact is %+v, held %t, %v; want %+v", fact, held, err, passed)
	}
	var rows int
	if err := w.pool.QueryRow(t.Context(), `select count(*) from merge_bot_own_ci_attempts`).Scan(&rows); err != nil || rows != 1 {
		t.Errorf("%d stored facts, %v; want the older rule's replaced", rows, err)
	}
}

func (w *ownCIPaidWorld) stored(t *testing.T, query string) string {
	t.Helper()
	var rows string
	if err := w.pool.QueryRow(t.Context(), query).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestAFactGoesFourteenDaysAfterItsRead(t *testing.T) {
	t.Parallel()
	w := newOwnCIPaidWorld(t)
	reads := w.startProcess(t)
	for number := 1; number <= 4; number++ {
		id, head := int64(1000+number), ownCIHeadOf(number)
		if number == 4 {
			if _, err := w.pool.Exec(t.Context(), `update merge_bot_own_ci_attempts set read_at = now() - make_interval(days => 11 + 2 * number::int)`); err != nil {
				t.Fatal(err)
			}
		}
		w.change(func() {
			w.finished(ownCIRunEnded(id, 1, head, "success", time.Hour), ciJobs(1, head, "success", id+7, passedSteps...))
		})
		reads.OwnCI(t.Context(), ownCIRepo, number, head, "main")
	}
	if left := w.stored(t, `select string_agg(number::text, ' ' order by number) from merge_bot_own_ci_attempts`); left != "1 4" {
		t.Errorf("after a write the facts of #%s are stored, want those of #1, 13 days old, and #4", left)
	}
}

func TestARunListGoesWithItsPullRequest(t *testing.T) {
	t.Parallel()
	w := newOwnCIPaidWorld(t)
	reads := w.startProcess(t)
	read := func(number, head int) {
		w.change(func() {
			id := int64(1000 + head)
			w.finished(ownCIRunEnded(id, 1, ownCIHeadOf(head), "success", time.Hour), ciJobs(1, ownCIHeadOf(head), "success", id+7, passedSteps...))
		})
		reads.OwnCI(t.Context(), ownCIRepo, number, ownCIHeadOf(head), "main")
	}
	const lists = `select string_agg(number || ':' || ltrim(head_sha, '0'), ' ' order by number) from merge_bot_own_ci_lists`
	for number := 1; number <= 6; number++ {
		read(number, number)
	}
	if stored := w.stored(t, lists); stored != "1:1 2:2 3:3 4:4 5:5 6:6" {
		t.Fatalf("the stored lists are %q", stored)
	}
	if _, err := w.pool.Exec(t.Context(), `insert into pull_request_heads (repo, number, head_sha, state)
		select $1, number, 'head', state from (values (2, 'open'), (3, 'closed'), (4, 'merged')) h (number, state)`, ownCIRepo); err != nil {
		t.Fatal(err)
	}
	if _, err := w.pool.Exec(t.Context(), `update merge_bot_own_ci_lists set read_at = now() - make_interval(days => 3 + 2 * number::int) where number in (5, 6)`); err != nil {
		t.Fatal(err)
	}
	read(1, 10)
	if stored := w.stored(t, lists); stored != "1:a 2:2 5:5" {
		t.Errorf("after #1's list at another head the stored lists are %q, want #1's new one, #2's and #5's, 13 days old", stored)
	}
}

func TestANewProcessAsksForAKeptRunListWithItsETag(t *testing.T) {
	t.Parallel()
	w, head := newOwnCIPaidWorld(t), ownCIHeadOf(1)
	w.finished(ownCIRunEnded(1001, 1, head, "failure", time.Hour), ciJobs(1, head, "failure", 7, otherStepFailed...))
	const readAt = `select read_at::text from merge_bot_own_ci_lists`
	want := func(what string, fact mergebot.OwnCI, lists int) {
		t.Helper()
		if got := w.startProcess(t).OwnCI(t.Context(), ownCIRepo, 1, head, "main"); got != fact {
			t.Errorf("%s: OwnCI = %+v, want %+v", what, got, fact)
		}
		if asked, paid := w.take("runs"); asked != 1 || paid != lists {
			t.Errorf("%s: a new process asked for %d run lists and paid %d, want 1 and %d", what, asked, paid, lists)
		}
	}
	failed := mergebot.OwnCI{State: mergebot.OwnCINotPassed, Run: 1001, Why: "other_step"}
	want("the first process", failed, 1)
	first := w.stored(t, readAt)
	want("the second process", failed, 0)
	if second := w.stored(t, readAt); second != first {
		t.Errorf("a 304 wrote the list again: read at %s and then at %s", first, second)
	}
	w.change(func() {
		w.finished(ownCIRunEnded(1002, 1, head, "success", 0), ciJobs(1, head, "success", 8, passedSteps...))
	})
	want("a process after a new run", mergebot.OwnCI{State: mergebot.OwnCIPassed, Run: 1002}, 1)
}

func TestAMissingOrDamagedRunListIsReadWhole(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, damage string }{
		{"a changed byte", `update merge_bot_own_ci_lists set body = set_byte(body, length(body) / 2, get_byte(body, length(body) / 2) # 255)`},
		{"a cut end", `update merge_bot_own_ci_lists set body = substring(body for length(body) - 9)`},
		{"no gzip", `update merge_bot_own_ci_lists set body = 'a body'::bytea`},
		{"no byte", `update merge_bot_own_ci_lists set body = ''::bytea`},
		{"another pull request's list", `update merge_bot_own_ci_lists set body = (select body from merge_bot_own_ci_lists where number = 2) where number = 1`},
		{"no row", `delete from merge_bot_own_ci_lists`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w, head := newOwnCIPaidWorld(t), ownCIHeadOf(1)
			for number, conclusion := range map[int]string{1: "success", 2: "failure"} {
				id := int64(1000 + number)
				w.finished(ownCIRunEnded(id, 1, ownCIHeadOf(number), conclusion, time.Hour), ciJobs(1, ownCIHeadOf(number), conclusion, id+7, otherStepFailed...))
			}
			w.jobs["1001/1"] = ciJobs(1, head, "success", 7, passedSteps...)
			first := w.startProcess(t)
			for number := range 2 {
				first.OwnCI(t.Context(), ownCIRepo, number+1, ownCIHeadOf(number+1), "main")
			}
			_, whole := w.storedList(t, 1)
			w.take("runs")
			if tag, err := w.pool.Exec(t.Context(), row.damage); err != nil || tag.RowsAffected() == 0 {
				t.Fatalf("damage the stored list: %v, %v", tag, err)
			}
			if got, want := w.startProcess(t).OwnCI(t.Context(), ownCIRepo, 1, head, "main"), (mergebot.OwnCI{State: mergebot.OwnCIPassed, Run: 1001}); got != want {
				t.Errorf("OwnCI = %+v, want %+v", got, want)
			}
			if asked, paid := w.take("runs"); asked != 1 || paid != 1 {
				t.Errorf("the read asked for %d run lists and paid %d, want one paid", asked, paid)
			}
			if _, stored := w.storedList(t, 1); stored != whole {
				t.Errorf("the read left the list %q stored, want %q", stored, whole)
			}
		})
	}
}

func TestAKeptRunListNeverAnswersWithoutGitHub(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusBadGateway, http.StatusInternalServerError, http.StatusNotFound} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			w, head := newOwnCIPaidWorld(t), ownCIHeadOf(1)
			w.finished(ownCIRunEnded(1001, 1, head, "success", time.Hour), ciJobs(1, head, "success", 7, passedSteps...))
			passed := mergebot.OwnCI{State: mergebot.OwnCIPassed, Run: 1001}
			if got := w.startProcess(t).OwnCI(t.Context(), ownCIRepo, 1, head, "main"); got != passed {
				t.Fatalf("OwnCI = %+v, want %+v", got, passed)
			}
			w.mu.Lock()
			w.listsFail = status
			w.mu.Unlock()
			reads := w.startProcess(t)
			for range 2 {
				if got, want := reads.OwnCI(t.Context(), ownCIRepo, 1, head, "main"), (mergebot.OwnCI{State: mergebot.OwnCIUnread, Why: "runs"}); got != want {
					t.Errorf("while GitHub answers %d, OwnCI = %+v, want %+v", status, got, want)
				}
			}
			if stored, _ := w.storedList(t, 1); stored != head {
				t.Errorf("the refusal left a list of head %q, want the kept one", stored)
			}
		})
	}
}

func TestAHeadOfElevenRunsLeavesNoList(t *testing.T) {
	t.Parallel()
	w, head := newOwnCIPaidWorld(t), ownCIHeadOf(1)
	for i := range 10 {
		id := int64(1001 + i)
		w.finished(ownCIRunEnded(id, 1, head, "success", time.Duration(60-i)*time.Minute), ciJobs(1, head, "success", id+7, passedSteps...))
	}
	reads := w.startProcess(t)
	reads.OwnCI(t.Context(), ownCIRepo, 1, head, "main")
	if stored, _ := w.storedList(t, 1); stored != head {
		t.Fatalf("ten runs left a list of head %q, want %q", stored, head)
	}
	w.change(func() {
		w.finished(ownCIRunEnded(1011, 1, head, "success", 0), ciJobs(1, head, "success", 1018, passedSteps...))
	})
	want := mergebot.OwnCI{State: mergebot.OwnCIPassed, Run: 1011}
	for name, reads := range map[string]mergebotgithub.Reads{"the same process": reads, "a new process": w.startProcess(t)} {
		if got := reads.OwnCI(t.Context(), ownCIRepo, 1, head, "main"); got != want {
			t.Errorf("%s reads %+v at eleven runs, want %+v", name, got, want)
		}
		if stored, _ := w.storedList(t, 1); stored != "" {
			t.Errorf("%s left a list of head %q at eleven runs, want none", name, stored)
		}
	}
}

func TestTwoProcessesThatStoreAtOnceLeaveOneWholeList(t *testing.T) {
	t.Parallel()
	w := newOwnCIPaidWorld(t)
	lists := map[string]string{}
	for i := range 2 {
		lists[ownCIHeadOf(i)] = strings.Repeat(ownCIHeadOf(i), 5000*(i+1))
	}
	var stores sync.WaitGroup
	for head, body := range lists {
		records := mergebotstore.New(w.pool)
		stores.Go(func() {
			for range 50 {
				if err := records.KeepRunList(t.Context(), ownCIRepo, 1, head, []byte(body)); err != nil {
					t.Error(err)
				}
			}
		})
	}
	stores.Wait()
	head, body := w.storedList(t, 1)
	if want, known := lists[head]; !known || body != want {
		t.Errorf("the stored list of head %q has %d bytes, want one process's whole list", head, len(body))
	}
	var rows int
	if err := w.pool.QueryRow(t.Context(), `select count(*) from merge_bot_own_ci_lists`).Scan(&rows); err != nil || rows != 1 {
		t.Errorf("%d rows, %v; want one", rows, err)
	}
}
