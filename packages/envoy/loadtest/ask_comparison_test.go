package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

const askComparisonTestEmbedder = "azure:127.0.0.1:8443/example-embed"

type askComparisonFixture struct {
	pool *store.Pool
	pg   string
}

const askComparisonTestIssues = 24

func seedAskComparison(t *testing.T) askComparisonFixture {
	t.Helper()
	database := storetest.Open(t)
	f := askComparisonFixture{pool: database.Pool, pg: database.Pool.Config().ConnString()}
	f.exec(t, `insert into people (email) values ('dana@example.com')`)
	f.exec(t, `insert into projects (key, name, default_assignee) values ('DEMO', 'Demo', 'dana@example.com'), ('OTHER', 'Other', 'dana@example.com')`)
	if err := database.EnsureMeaningVectorPartitions(t.Context()); err != nil {
		t.Fatal(err)
	}
	const issues = `insert into issues (key, project_key, number, title, created_by, rank, closed_at)
		select $1 || '-' || n, $1, n, 'Example ' || n, '{"kind":"user","id":"dana@example.com"}', 'U' || lpad(n::text, 4, '0'), case when n > $3 then now() end
		  from generate_series(1, $2::int) n`
	f.exec(t, issues, "DEMO", askComparisonTestIssues+1, askComparisonTestIssues)
	f.exec(t, issues, "OTHER", 3, 3)
	f.exec(t, `insert into asks (issue_key, author, question, state, answer)
		select key, '{"kind":"session","id":"earlier"}', 'Keep the old export of ' || key || '?', 'answered', '{"text":"Yes"}'
		  from issues where key in ('DEMO-1', 'DEMO-2', 'OTHER-1')`)
	f.exec(t, `insert into embeddings (kind, id, text_snapshot, content_hash)
		select 'ask_part', 'ask/' || id || '#q', question, md5(question) from asks on conflict do nothing`)
	f.exec(t, `update embeddings set embedding = array_fill(0.01::real, array[1536])::vector, model = $1, embedded_hash = content_hash, embedded_at = now()`, askComparisonTestEmbedder)
	f.exec(t, `update meaning_vectors_fill set paused = true`)
	return f
}

func (f askComparisonFixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

type fakeAskComparisonDispatch struct {
	*httptest.Server
	pool *store.Pool
	log  string
	acts map[int]string

	mu       sync.Mutex
	logged   *os.File
	starts   []map[string]any
	creates  []map[string]any
	unscoped int
	asked    map[string]int
	reads    map[string]int
	named    int
}

func startFakeAskComparisonDispatch(t *testing.T, f askComparisonFixture, acts map[int]string) *fakeAskComparisonDispatch {
	t.Helper()
	fake := &fakeAskComparisonDispatch{pool: f.pool, acts: acts, log: credentialFileAt(t, "dispatch.log", ""), asked: map[string]int{}, reads: map[string]int{}}
	logged, err := os.OpenFile(fake.log, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	fake.logged = logged
	mux := http.NewServeMux()
	mux.HandleFunc("GET /verdicts", func(w http.ResponseWriter, _ *http.Request) {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		_ = json.NewEncoder(w).Encode(stubModelTally{Named: int64(fake.named)})
	})
	mux.HandleFunc("POST /api/v2/issues/{key}/ask-comparisons", fake.handle("/api/v2/issues/{key}/ask-comparisons", fake.start))
	mux.HandleFunc("GET /api/v2/ask-comparisons/{id}", fake.handle("/api/v2/ask-comparisons/{id}", fake.read))
	mux.HandleFunc("POST /api/v2/issues/{key}/asks", fake.handle("/api/v2/issues/{key}/asks", fake.create))
	fake.Server = httptest.NewServer(mux)
	t.Cleanup(func() {
		fake.Close()
		if err := logged.Close(); err != nil {
			t.Error(err)
		}
	})
	return fake
}

type fakeAskComparisonAnswer struct {
	status            int
	elapsedMs, waitMs int
	body              map[string]any
}

func (f *fakeAskComparisonDispatch) handle(route string, answer func(r *http.Request, body map[string]any) fakeAskComparisonAnswer) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if r.Method == http.MethodPost {
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
		}
		f.mu.Lock()
		a := answer(r, body)
		_, _ = fmt.Fprintf(f.logged, "time=2026-01-04T00:00:00Z level=INFO msg=\"dispatch: request\" method=%s route=%s path=%s status=%d elapsed_ms=%d db_ms=1 db_wait_ms=%d\n",
			r.Method, route, r.URL.EscapedPath(), a.status, a.elapsedMs, a.waitMs)
		f.mu.Unlock()
		if a.status == accesslog.StatusClientClosed {
			<-r.Context().Done()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(a.status)
		_ = json.NewEncoder(w).Encode(a.body)
	}
}

func askComparisonNumber(session string) int {
	n, err := strconv.Atoi(session[strings.LastIndex(session, "-")+1:])
	if err != nil {
		return -1
	}
	return n
}

func sessionOfAskComparison(body map[string]any) string {
	actor, _ := body["actor"].(map[string]any)
	session, _ := actor["id"].(string)
	return session
}

func (f *fakeAskComparisonDispatch) start(_ *http.Request, body map[string]any) fakeAskComparisonAnswer {
	f.starts = append(f.starts, body)
	id, _ := body["id"].(string)
	at := askComparisonNumber(sessionOfAskComparison(body))
	f.asked[id] = at
	state := map[string]any{"id": id, "state": "running"}
	switch f.acts[at] {
	case "repeat", "named too late":
		f.named++
	case "not made at the start":
		state["state"], state["reason"] = "not_made", "model"
	}
	return fakeAskComparisonAnswer{status: http.StatusCreated, elapsedMs: 30, body: state}
}

func (f *fakeAskComparisonDispatch) read(r *http.Request, _ map[string]any) fakeAskComparisonAnswer {
	id := r.PathValue("id")
	at, known := f.asked[id]
	if !known || askComparisonNumber(r.URL.Query().Get("session")) != at {
		f.unscoped++
	}
	f.reads[id]++
	state := map[string]any{"id": id, "state": "running"}
	switch act := f.acts[at]; {
	case act == "the read fails":
		return fakeAskComparisonAnswer{status: http.StatusInternalServerError, body: map[string]any{"error": map[string]any{"code": "INTERNAL"}}}
	case act == "the read hangs":
		return fakeAskComparisonAnswer{status: accesslog.StatusClientClosed, elapsedMs: 14500}
	case act == "named too late" || f.reads[id] < 2:
	case act == "repeat":
		state["state"], state["would_go_to"] = "repeat", "dana@example.com"
	case act == "not made":
		state["state"], state["reason"] = "not_made", "search"
	default:
		state["state"] = "clear"
	}
	return fakeAskComparisonAnswer{status: http.StatusOK, elapsedMs: 10, body: state}
}

const fakeAskComparisonSearchMs = 40

func (f *fakeAskComparisonDispatch) create(r *http.Request, body map[string]any) fakeAskComparisonAnswer {
	body["issue"] = r.PathValue("key")
	f.creates = append(f.creates, body)
	session := sessionOfAskComparison(body)
	at := askComparisonNumber(session)
	act := f.acts[at]
	failed := fakeAskComparisonAnswer{status: http.StatusInternalServerError, body: map[string]any{"error": map[string]any{"code": "INTERNAL"}}}
	if act == "the create fails" {
		return failed
	}
	id := uuid.NewString()
	question, _ := body["question"].(string)
	if _, err := f.pool.Exec(context.Background(), `insert into asks (id, issue_key, author, question) values ($1::uuid, $2, jsonb_build_object('kind', 'session', 'id', $3::text), $4)`,
		id, r.PathValue("key"), session, question); err != nil {
		failed.body["detail"] = err.Error()
		return failed
	}
	if _, err := f.pool.Exec(context.Background(), `insert into embedding_queue (kind, id, text_snapshot, content_hash) values ('ask_part', 'ask/' || $1::text || '#q', $2, md5($2)) on conflict do nothing`, id, question); err != nil {
		failed.body["detail"] = err.Error()
		return failed
	}
	if act != "no related check" {
		if _, err := f.pool.Exec(context.Background(), `insert into related_checks (project_key, source_kind, source_issue_key, source_ask_id, actor_kind, actor_id, outcome, search, total_ms)
			values ('DEMO', 'ask', $1, $2::uuid, 'session', $3, 'none', 'keywords_only', $4)`, r.PathValue("key"), id, session, fakeAskComparisonSearchMs); err != nil {
			failed.body["detail"] = err.Error()
			return failed
		}
	}
	answer := map[string]any{"id": id}
	if body["comparison"] != nil {
		comparison := map[string]any{"outcome": "no_match"}
		switch act {
		case "repeat":
			comparison["outcome"] = "refused"
		case "not made at the start":
			comparison["outcome"], comparison["reason"] = "not_made", "model"
		case "not made":
			comparison["outcome"], comparison["reason"] = "not_made", "search"
		case "named too late":
			comparison["outcome"], comparison["reason"] = "not_made", "time"
		}
		answer["comparison"] = comparison
	}
	made := fakeAskComparisonAnswer{status: http.StatusCreated, elapsedMs: 100 + at, body: answer}
	if act == "waits for a connection" {
		made.waitMs = poolWaitMs
	}
	return made
}

type askComparisonTestRun struct {
	code           int
	stdout, stderr string
	out            string
	block          askComparisonBlock
}

func (f askComparisonFixture) runBlock(t *testing.T, fake *fakeAskComparisonDispatch, run clock.Clock, side string, creates int) askComparisonTestRun {
	t.Helper()
	return f.runBlockAt(t, fake, askComparisonClocks{run: run, question: func() clock.Clock { return movingClock(t) }}, side, creates)
}

func (f askComparisonFixture) runBlockAt(t *testing.T, fake *fakeAskComparisonDispatch, clocks askComparisonClocks, side string, creates int) askComparisonTestRun {
	t.Helper()
	out := filepath.Join(t.TempDir(), "block.json")
	var stderr, stdout bytes.Buffer
	opts, code := askComparisonBlockArgs([]string{"-side", side, "-build", "example-build", "-creates", strconv.Itoa(creates), "-rate", "180", "-url", fake.URL,
		"-pg-file", credentialFileAt(t, "pg", f.pg+"\n"), "-token-file", credentialFileAt(t, "token", "example-token\n"),
		"-log", fake.log, "-embedder", askComparisonTestEmbedder, "-model-url", fake.URL, "-out", out}, io.Discard, &stderr)
	if code >= 0 {
		t.Fatalf("the arguments of a block exited %d: %s", code, stderr.String())
	}
	got := askComparisonTestRun{out: out}
	got.code = runAskComparisonBlock(t.Context(), opts, clocks, &stdout, &stderr)
	got.stdout, got.stderr = stdout.String(), stderr.String()
	if _, err := os.Stat(out); err == nil {
		if err := readJSONFile(out, &got.block); err != nil {
			t.Fatal(err)
		}
	}
	return got
}

func movingClock(t *testing.T) *clocktest.Fake {
	c := clocktest.New(time.Date(2026, 1, 4, 0, 0, 0, 0, time.UTC))
	c.MoveAtEachArm(t)
	return c
}

func TestAskComparisonMeasuresABlockOfEachSide(t *testing.T) {
	t.Parallel()
	f := seedAskComparison(t)
	head := startFakeAskComparisonDispatch(t, f, map[int]string{0: "repeat", 1: "repeat", 2: "not made at the start", 3: "not made", 4: "named too late", 5: "waits for a connection"})
	const creates = 12
	got := f.runBlock(t, head, movingClock(t), askComparisonHead, creates)
	if got.code != 0 {
		t.Fatalf("a block at the head exited %d: %s", got.code, got.stderr)
	}

	issues := map[any]bool{}
	for _, body := range head.creates {
		at := askComparisonNumber(sessionOfAskComparison(body))
		issues[body["issue"]] = true
		id, _ := body["comparison"].(string)
		if _, err := uuid.Parse(id); err != nil || head.asked[id] != at {
			t.Errorf("create %d carries comparison %v, want the id its comparison was started with", at, body["comparison"])
		}
		if forced := body["force"] == true; forced != (head.acts[at] == "repeat") {
			t.Errorf("create %d (%s) carries force %v", at, head.acts[at], body["force"])
		}
		if body["unread"] != nil {
			t.Errorf("create %d carries unread, and no read failed", at)
		}
		if question, _ := body["question"].(string); len(question) == 0 || len(question) > 1000 {
			t.Errorf("create %d asks %d characters, want 1 to 1,000", at, len(question))
		}
	}
	if len(issues) != creates || len(head.starts) != creates || head.unscoped != 0 {
		t.Errorf("%d creates went to %d issues after %d starts, with %d reads that named another session; want each to an issue and a start of its own, and 0", len(head.creates), len(issues), len(head.starts), head.unscoped)
	}
	b := got.block
	if b.Side != askComparisonHead || b.Build != "example-build" || b.Project != "DEMO" || b.OpenIssues != askComparisonTestIssues || b.Answered != 3 || b.AnsweredInProject != 2 {
		t.Errorf("the block describes %s %s on %s with %d open issues, %d and %d answered questions", b.Side, b.Build, b.Project, b.OpenIssues, b.Answered, b.AnsweredInProject)
	}
	if b.Asked != creates || b.Created != creates || b.Late != 0 || b.ReachedPerMinute < 179 || b.ReachedPerMinute > 181 {
		t.Errorf("the block asked %d, created %d, %d late, at %v a minute; want 12, 12, none and 180", b.Asked, b.Created, b.Late, b.ReachedPerMinute)
	}
	var all, alone []int64
	for at := range int64(creates) {
		all, alone = append(all, 100+at), append(alone, 100+at-fakeAskComparisonSearchMs)
	}
	if !slices.Equal(b.CreateMs, all) || !slices.Equal(b.CreateAloneMs, alone) || len(b.StartMs) != creates || len(b.ReadMs) < 2*(creates-2) || b.PoolWaits != 1 || b.NoRelatedCheck != 0 {
		t.Errorf("the block holds creates %v, without the search %v, %d starts, %d reads, %d that waited, %d with no related check", b.CreateMs, b.CreateAloneMs, len(b.StartMs), len(b.ReadMs), b.PoolWaits, b.NoRelatedCheck)
	}
	if b.Compared != creates || b.Named != 3 || b.Refusals != 2 || len(b.NotMade) != 3 || b.NotMade["model"] != 1 || b.NotMade["search"] != 1 || b.NotMade["time"] != 1 {
		t.Errorf("the block holds %d compared, %d named, %d refusals, not made %v; want 12, 3, 2 and one each of model, search and time", b.Compared, b.Named, b.Refusals, b.NotMade)
	}

	base := startFakeAskComparisonDispatch(t, f, nil)
	got = f.runBlock(t, base, movingClock(t), askComparisonBase, creates)
	if got.code != 0 {
		t.Fatalf("a block at the merge base, after the head's left questions that wait for a vector, exited %d: %s", got.code, got.stderr)
	}
	for _, body := range base.creates {
		if !issues[body["issue"]] || body["comparison"] != nil || body["force"] != nil {
			t.Errorf("the merge base was sent a create on %v with comparison %v and force %v, want the head's issues and neither field", body["issue"], body["comparison"], body["force"])
		}
	}
	if len(base.starts) != 0 || got.block.Compared != 0 || len(got.block.CreateAloneMs) != creates {
		t.Errorf("the merge base was sent %d starts and the block holds %d compared and %d creates", len(base.starts), got.block.Compared, len(got.block.CreateAloneMs))
	}

	got = f.runBlock(t, base, movingClock(t), askComparisonControl, creates)
	if got.code != 1 || !strings.Contains(got.stderr, "holds two creates on DEMO-") {
		t.Errorf("a block whose log holds another block's creates exited %d: %s", got.code, got.stderr)
	}
}

type slowClock struct {
	clock.Clock
	least time.Duration
}

func (c slowClock) Sleep(ctx context.Context, d time.Duration) error {
	return c.Clock.Sleep(ctx, max(d, c.least))
}

func TestAskComparisonFailsADriverHeldToTwoThirdsOfItsRate(t *testing.T) {
	t.Parallel()
	f := seedAskComparison(t)
	fake := startFakeAskComparisonDispatch(t, f, nil)
	got := f.runBlock(t, fake, slowClock{Clock: movingClock(t), least: 500 * time.Millisecond}, askComparisonBase, 20)
	if got.code != 1 || !strings.Contains(got.stderr, "the driver did not keep its rate: 20 questions started more than 100ms late") {
		t.Errorf("a driver held to 120 of 180 questions a minute exited %d: %s", got.code, got.stderr)
	}
	if got.block.Created != 20 || got.block.ReachedPerMinute < 119 || got.block.ReachedPerMinute > 121 {
		t.Errorf("it created %d and reached %v a minute, want 20 and 120", got.block.Created, got.block.ReachedPerMinute)
	}
	if !strings.Contains(got.stdout, "| 20 / 20 | 180.0 | 120.0 |") {
		t.Errorf("its table does not say the number and the rate it reached:\n%s", got.stdout)
	}
}

func TestAskComparisonFailsOnAFailedRequest(t *testing.T) {
	t.Parallel()
	f := seedAskComparison(t)
	fake := startFakeAskComparisonDispatch(t, f, map[int]string{1: "the create fails", 2: "the read fails", 3: "no related check"})
	got := f.runBlock(t, fake, movingClock(t), askComparisonHead, 6)
	if got.code != 1 {
		t.Errorf("a block with a failed create and a failed read exited %d", got.code)
	}
	for _, want := range []string{"/asks: HTTP 500", "the read of a comparison: GET /api/v2/ask-comparisons/", "2 requests failed", "5 of the 6 questions asked for were created", "1 create has no row in related_checks"} {
		if !strings.Contains(got.stderr, want) {
			t.Errorf("its errors do not say %q:\n%s", want, got.stderr)
		}
	}
	if want := []int64{60, 62, 103, 64, 65}; !slices.Equal(got.block.CreateAloneMs, want) {
		t.Errorf("the creates without their search took %v, want %v: the one with no row in related_checks counts with its whole time", got.block.CreateAloneMs, want)
	}
	for _, body := range fake.creates {
		at := askComparisonNumber(sessionOfAskComparison(body))
		if unread := body["unread"] == true; unread != (at == 2) || body["comparison"] == nil {
			t.Errorf("create %d carries unread %v and comparison %v; want unread after a failed read alone, and the comparison always", at, body["unread"], body["comparison"])
		}
	}
}

func TestAskComparisonCountsAReadThatTheServerNeverAnswers(t *testing.T) {
	t.Parallel()
	f := seedAskComparison(t)
	const creates = 6
	hangs := map[int]string{}
	for at := range creates {
		hangs[at] = "the read hangs"
	}
	head := startFakeAskComparisonDispatch(t, f, hangs)
	almostLate := func() clock.Clock {
		return slowClock{Clock: movingClock(t), least: askComparisonLimit - time.Second}
	}
	slow := f.runBlockAt(t, head, askComparisonClocks{run: movingClock(t), question: almostLate}, askComparisonHead, creates)
	if slow.code != 0 || !slices.Equal(slow.block.ReadMs, slices.Repeat([]int64{14500}, creates)) {
		t.Fatalf("a block whose reads the server never answers exited %d and holds the reads %v, want 0 and six of 14500 ms: %s", slow.code, slow.block.ReadMs, slow.stderr)
	}
	base := f.runBlock(t, startFakeAskComparisonDispatch(t, f, nil), movingClock(t), askComparisonBase, creates)
	if base.code != 0 {
		t.Fatalf("a block at the merge base exited %d: %s", base.code, base.stderr)
	}
	var stdout, stderr bytes.Buffer
	code := runAskComparison([]string{"report", "-judge", "-side", "head=6", "-side", "base=6", slow.out, base.out}, &stdout, &stderr)
	if want := "the read took 14500 ms at p95, over 300"; code != 3 || !strings.Contains(stdout.String(), want) {
		t.Errorf("the report exited %d, want 3 and %q:\n%s%s", code, want, &stdout, &stderr)
	}
}

func TestAskComparisonSaysWhatAReadyDatabaseHolds(t *testing.T) {
	t.Parallel()
	f := seedAskComparison(t)
	pg, out := credentialFileAt(t, "pg", f.pg+"\n"), filepath.Join(t.TempDir(), "ready.json")
	ready := func() (int, string) {
		var stdout, stderr bytes.Buffer
		opts, code := askComparisonReadyArgs([]string{"-pg-file", pg, "-embedder", askComparisonTestEmbedder, "-out", out}, io.Discard, &stderr)
		if code < 0 {
			code = runAskComparisonReady(t.Context(), opts, askComparisonClocks{run: movingClock(t)}, &stdout, &stderr)
		}
		return code, stdout.String() + stderr.String()
	}
	if code, said := ready(); code != 0 || !strings.Contains(said, "ask-comparison: before the check of the database: the database is quiet: 30 reads in a row") {
		t.Fatalf("a ready database exited %d: %s", code, said)
	}
	var site askComparisonSite
	if err := readJSONFile(out, &site); err != nil {
		t.Fatal(err)
	}
	if site.Project != "DEMO" || site.OpenIssues != askComparisonTestIssues || site.Answered != 3 || site.AnsweredInProject != 2 {
		t.Errorf("it says %+v, want DEMO with 24 open issues and 2 of 3 answered questions", site)
	}
	f.exec(t, `insert into embedding_queue (kind, id, text_snapshot, content_hash) select kind, id, text_snapshot, content_hash from embeddings where kind = 'ask_part'`)
	if code, said := ready(); code != 1 || !strings.Contains(said, "3 texts that no block wrote wait for a vector") {
		t.Errorf("a database whose rows wait exited %d: %s", code, said)
	}
}

func TestABlockWaitsForABacklogAndNotForAServersPeriodicWork(t *testing.T) {
	t.Parallel()
	const statement = "select coalesce(sum(n), 0) from"
	repeated := func(times, busy, quiet int) (reads [][]string) {
		for range times {
			reads = slices.Concat(reads, scriptReads(busy, statement), scriptReads(quiet))
		}
		return reads
	}
	periodic := repeated(200, 1, 7)
	for _, c := range []struct {
		name      string
		reads     [][]string
		busyReads int
		after     int
		want      string
	}{
		{"periodic work", periodic, askComparisonBusyReads, 30, "4 of the last 30 reads saw another backend active, and none of the last 5"},
		{"periodic work after a backlog", slices.Concat(scriptReads(180, statement), periodic), askComparisonBusyReads, 210, "4 of the last 30 reads saw another backend active"},
		{"a backlog with gaps of 5 quiet reads", repeated(200, 5, 5), askComparisonBusyReads, 0, "15 of its last 30 reads saw a statement active"},
		{"periodic work where no read may see any", periodic, 0, 0, "short of the 30 it waits for"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var said bytes.Buffer
			gate := scriptedQuietGate(time.Date(2026, 12, 4, 7, 8, 38, 0, time.UTC), askComparisonQuietWait, c.reads, &said)
			gate.busyReads = c.busyReads
			_, err := gate.wait(t.Context(), "a block at the head")
			if err != nil {
				said.WriteString(err.Error())
			}
			if quiet := c.after > 0; quiet != (err == nil) || quiet && gate.waits[0].Reads != c.after || !strings.Contains(said.String(), c.want) {
				t.Errorf("the wait ended with %v after %d reads and said:\n%s\nwant quiet %t after %d reads, and %q", err, gate.waits[0].Reads, &said, quiet, c.after, c.want)
			}
		})
	}
}

func TestAskComparisonRefusesADatabaseThatIsNotReady(t *testing.T) {
	t.Parallel()
	f := seedAskComparison(t)
	fake := startFakeAskComparisonDispatch(t, f, nil)
	const settle = `update meaning_vectors_fill set paused = true`
	for _, c := range []struct {
		name, spoil, mend string
		creates           int
		want              string
	}{
		{"more questions than open issues", settle, settle, askComparisonTestIssues + 1, "a block of 25 questions is larger than the 24 open issues of DEMO"},
		{"an answered question with the vector of another embedder", `update embeddings set model = 'another' where kind = 'ask_part' and text_snapshot like '%OTHER-1?'`,
			`update embeddings set model = '` + askComparisonTestEmbedder + `'`, 1, "1 answered question has no vector of the embedder " + askComparisonTestEmbedder},
		{"a seeded text in the queue of the embedder", `insert into embedding_queue (kind, id, text_snapshot, content_hash) select kind, id, text_snapshot, content_hash from embeddings where text_snapshot like '%OTHER-1?'`,
			`delete from embedding_queue`, 1, "1 text that no block wrote waits for a vector"},
		{"a seeded text whose vector is of an earlier text", `update embeddings set embedded_hash = null where kind = 'ask_part' and text_snapshot like '%OTHER-1?'`,
			`update embeddings set embedded_hash = content_hash`, 1, "1 text that no block wrote waits for a vector"},
		{"a fill of the meaning vectors that would run", `update meaning_vectors_fill set paused = false, done = false`, settle, 1, "the meaning vectors have work left"},
	} {
		f.exec(t, c.spoil)
		got := f.runBlock(t, fake, movingClock(t), askComparisonHead, c.creates)
		f.exec(t, c.mend)
		if got.code != 1 || !strings.Contains(got.stderr, c.want) {
			t.Errorf("%s: exit %d, want 1 and %q: %s", c.name, got.code, c.want, got.stderr)
		}
	}
	if len(fake.starts)+len(fake.creates) != 0 {
		t.Errorf("a database that is not ready was asked %d comparisons and %d questions", len(fake.starts), len(fake.creates))
	}
}

func TestAskComparisonAllowsAFewLateQuestionsAndMissingRows(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		ofSide, late, noRow int
		want                string
	}{
		{ofSide: 20, late: 1},
		{ofSide: 20, late: 2, want: "a side of 20 may have 1"},
		{ofSide: 5000, late: 50},
		{ofSide: 5000, late: 51, want: "a side of 5000 may have 50"},
		{ofSide: 5000, noRow: 5},
		{ofSide: 5000, noRow: 6, want: "6 creates have no row in related_checks"},
		{ofSide: 200, noRow: 1, want: "1 create has no row in related_checks"},
	} {
		costs := askComparisonCosts{Asked: 100, Created: 100, Late: c.late, NoRelatedCheck: c.noRow}
		why := strings.Join(costs.failed(c.ofSide), "; ")
		if (why == "") != (c.want == "") || !strings.Contains(why, c.want) {
			t.Errorf("%d late and %d without a row of a side of %d fail as %q, want %q", c.late, c.noRow, c.ofSide, why, c.want)
		}
	}
}

func askComparisonReportBlock(side string, pair int) askComparisonBlock {
	b := askComparisonBlock{Side: side, Build: side + "-build", Pair: pair, RatePerMinute: 180, ReachedPerMinute: 180, Embedder: askComparisonTestEmbedder,
		askComparisonSite: askComparisonSite{Project: "DEMO", OpenIssues: 490, Answered: 11042, AnsweredInProject: 5735}}
	b.Asked, b.Created = 100, 100
	for range 100 {
		b.CreateMs, b.CreateAloneMs = append(b.CreateMs, 160), append(b.CreateAloneMs, 100)
	}
	if side == askComparisonHead {
		b.Compared, b.Named, b.Refusals, b.NotMade = 100, 20, 20, map[string]int{}
		for range 100 {
			b.StartMs, b.ReadMs = append(b.StartMs, 40), append(b.ReadMs, 10)
		}
	}
	if side == askComparisonControl {
		for i := range b.CreateAloneMs {
			b.CreateAloneMs[i] = 2100
		}
	}
	return b
}

func setLast(times []int64, n int, ms int64) {
	for i := range n {
		times[len(times)-1-i] = ms
	}
}

func TestAskComparisonReportJudgesTheSides(t *testing.T) {
	t.Parallel()
	const head, base, control = 0, 2, 4
	atToday := func(b []askComparisonBlock) {
		for i := range b {
			b[i].RatePerMinute = askComparisonShareRate
		}
	}
	allNeeds := []string{"-need", "comparisons-made,refusal,slow-control-median,slow-control-p95"}
	for _, c := range []struct {
		name   string
		args   []string
		change func(b []askComparisonBlock)
		code   int
		want   string
	}{
		{"every bound holds", append([]string{"-judge"}, allNeeds...), nil, 0, "Result: pass, inside every bound"},
		{"nothing is judged", nil, func(b []askComparisonBlock) { setLast(b[head].StartMs, 90, 9000) }, 0, "Result: pass; no bound was judged"},
		{"at a bound", []string{"-judge"}, func(b []askComparisonBlock) {
			setLast(b[head].StartMs, 90, 500)
			setLast(b[head].ReadMs, 90, 300)
			setLast(b[head].CreateAloneMs, 90, 120)
		}, 0, "Result: pass, inside every bound"},
		{"a slow start", []string{"-judge"}, func(b []askComparisonBlock) { setLast(b[head].StartMs, 11, 501) }, 3, "the start took 501 ms at p95, over 500"},
		{"a few very slow starts", []string{"-judge"}, func(b []askComparisonBlock) { setLast(b[head].StartMs, 3, 2001) }, 3, "the start took 2001 ms at p99, over 2000"},
		{"a slow read", []string{"-judge"}, func(b []askComparisonBlock) { setLast(b[head].ReadMs, 11, 301) }, 3, "the read took 301 ms at p95, over 300"},
		{"a few very slow reads", []string{"-judge"}, func(b []askComparisonBlock) { setLast(b[head].ReadMs, 3, 1001) }, 3, "the read took 1001 ms at p99, over 1000"},
		{"a slow create", []string{"-judge"}, func(b []askComparisonBlock) {
			setLast(b[head].CreateAloneMs, 11, 501)
			setLast(b[base].CreateAloneMs, 6, 501)
			setLast(b[base+1].CreateAloneMs, 6, 501)
		}, 3, "the create without its search took 501 ms at p95, over 500"},
		{"a few very slow creates", []string{"-judge"}, func(b []askComparisonBlock) { setLast(b[head].CreateAloneMs, 3, 2001) }, 3, "the create without its search took 2001 ms at p99, over 2000"},
		{"a create slower than at the merge base", []string{"-judge"}, func(b []askComparisonBlock) { setLast(b[head].CreateAloneMs, 11, 121) }, 3, "took 21 ms more at the head than at the merge base at p95, over 20"},
		{"a merge base whose blocks lie at the bound", []string{"-judge"}, func(b []askComparisonBlock) { setLast(b[base+1].CreateAloneMs, 6, 120) }, 0, "base: the create without its search took 100 to 120 ms at p95 from block to block."},
		{"a merge base that is not steady", []string{"-judge"}, func(b []askComparisonBlock) { setLast(b[base+1].CreateAloneMs, 6, 121) }, 1, "the merge base was not steady: its create without its search took 100 to 121 ms at p95 from block to block, 21 apart and not at most 20"},
		{"shares outside their bounds at ten times today's rate", []string{"-judge"}, func(b []askComparisonBlock) { b[head].NotMade["time"], b[head].Refusals = 50, 1 }, 0, "comparisons not made: 50 of 200 (25.0%); time: 50."},
		{"shares at their bounds", []string{"-judge"}, func(b []askComparisonBlock) { atToday(b); b[head].NotMade["time"], b[head].Refusals = 10, 16 }, 0, "Result: pass, inside every bound"},
		{"too many comparisons not made", []string{"-judge"}, func(b []askComparisonBlock) { atToday(b); b[head].NotMade["time"] = 11 }, 3, "comparisons not made: 11 of 200 (5.5%), over 1 in 20"},
		{"too few refusals in time", []string{"-judge"}, func(b []askComparisonBlock) { atToday(b); b[head].Refusals = 15 }, 3, "refusals that came in time: 35 of 40 (87.5%), under 9 in 10"},
		{"fewer questions than asked for", nil, func(b []askComparisonBlock) { b[base].Created-- }, 1, "base: 199 of the 200 questions asked for were created"},
		{"a side late as a whole", nil, func(b []askComparisonBlock) { b[head].Late, b[head+1].Late = 2, 1 }, 1, "head: the driver did not keep its rate: 3 questions started"},
		{"a comparison not made that must be", allNeeds, func(b []askComparisonBlock) { b[head].NotMade["time"] = 1 }, 1, "comparisons not made at the head: 1 of 200"},
		{"a comparison not made for time, which may be", []string{"-need", "made-but-for-time"}, func(b []askComparisonBlock) { b[head].NotMade["time"] = 1 }, 0, "Result: pass"},
		{"a comparison not made for another reason", []string{"-need", "made-but-for-time"}, func(b []askComparisonBlock) { b[head].NotMade["search"] = 1 }, 1, "for another reason than time: 1 of 200"},
		{"no verdict that names a question", allNeeds, func(b []askComparisonBlock) {
			for i := range 2 {
				b[head+i].Named, b[head+i].Refusals = 0, 0
			}
		}, 1, "no verdict named a question"},
		{"a named question that gave no refusal", allNeeds, func(b []askComparisonBlock) { b[head].Refusals-- }, 1, "refusals 39 of 40"},
		{"a control that is quick at its median", allNeeds, func(b []askComparisonBlock) { setLast(b[control].CreateAloneMs, 60, 500) }, 1, "took 500 ms at p50, not over 500"},
		{"a control that is quick at p95", allNeeds, func(b []askComparisonBlock) { setLast(b[control].CreateAloneMs, 100, 500) }, 1, "took 500 ms at p95, not over 500"},
		{"blocks at two rates", nil, func(b []askComparisonBlock) { b[base].RatePerMinute = 18 }, 1, "does not compare with the first"},
		{"a block given twice", nil, func(b []askComparisonBlock) { b[head+1].Pair = 1 }, 1, "block 1 of head is given twice"},
		{"an overlap that nobody judges", nil, func(b []askComparisonBlock) { b[head].PoolWaits, b[base].PoolWaits = 4, 1 }, 0, "+3 creates that waited for a connection, +0 ms at the median of the create without its search."},
		{"an overlap at its bounds", []string{"-judge-overlap"}, func(b []askComparisonBlock) {
			b[head].PoolWaits, b[base].PoolWaits = 3, 1
			setLast(b[head].CreateAloneMs, 60, 120)
			setLast(b[head+1].CreateAloneMs, 60, 120)
		}, 0, "Result: pass, inside every bound"},
		{"creates that waited for a connection", []string{"-judge-overlap"}, func(b []askComparisonBlock) { b[head].PoolWaits, b[base].PoolWaits = 4, 1 }, 3, "3 more creates waited for a connection at the head than at the merge base, not fewer than 3"},
		{"creates slower at the median", []string{"-judge-overlap"}, func(b []askComparisonBlock) {
			setLast(b[head].CreateAloneMs, 60, 121)
			setLast(b[head+1].CreateAloneMs, 60, 121)
		}, 3, "took 21 ms more at the head than at the merge base at the median, over 20"},
	} {
		t.Run(c.name, func(t *testing.T) {
			blocks := []askComparisonBlock{askComparisonReportBlock(askComparisonHead, 1), askComparisonReportBlock(askComparisonHead, 2),
				askComparisonReportBlock(askComparisonBase, 1), askComparisonReportBlock(askComparisonBase, 2), askComparisonReportBlock(askComparisonControl, 1)}
			if c.change != nil {
				c.change(blocks)
			}
			args := append([]string{"report", "-side", "head=200", "-side", "base=200", "-side", "control=100", "-note", "the server has 16 CPUs"}, c.args...)
			for i, block := range blocks {
				encoded, err := json.Marshal(block)
				if err != nil {
					t.Fatal(err)
				}
				args = append(args, credentialFileAt(t, fmt.Sprintf("block-%d.json", i), string(encoded)))
			}
			var stdout, stderr bytes.Buffer
			code := runAskComparison(args, &stdout, &stderr)
			said := stdout.String() + stderr.String()
			if code != c.code || !strings.Contains(said, c.want) {
				t.Errorf("exit %d, want %d and %q:\n%s", code, c.code, c.want, said)
			}
			if code == 0 && (!strings.Contains(said, "- the server has 16 CPUs") || !strings.Contains(said, "- 11042 answered questions, 5735 of them in DEMO")) {
				t.Errorf("the report does not begin with its notes:\n%s", said)
			}
		})
	}
}

func TestAskComparisonRefusesWrongArguments(t *testing.T) {
	t.Parallel()
	pg, token := credentialFileAt(t, "pg", "postgres://127.0.0.1/example\n"), credentialFileAt(t, "token", "example-token\n")
	block := func(args ...string) []string {
		return append([]string{"block", "-side", "head", "-creates", "20", "-rate", "180", "-url", "http://127.0.0.1:1", "-pg-file", pg, "-token-file", token,
			"-log", "dispatch.log", "-embedder", askComparisonTestEmbedder, "-model-url", "http://127.0.0.1:2", "-out", "block.json"}, args...)
	}
	for _, c := range []struct {
		args []string
		want string
	}{
		{nil, "usage: loadgen ask-comparison (ready"},
		{[]string{"measure"}, "usage: loadgen ask-comparison (ready"},
		{[]string{"ready", "-pg-file", pg, "-out", "ready.json"}, "-embedder and -out are required"},
		{block("-side", "tail"), `-side must be one of head, base, control, not "tail"`},
		{block("-creates", "0"), "-creates must be more than 0"},
		{block("-of", "10"), "-of no less than it"},
		{block("-rate", "0"), "-rate must be more than 0"},
		{block("-url", "https://dispatch.example.com"), "-url"},
		{block("-model-url", ""), "-model-url is required at the head"},
		{block("-out", ""), "are required"},
		{[]string{"report"}, "give each side as -side"},
		{[]string{"report", "-side", "tail=1", pg}, "want one of head, base, control"},
		{[]string{"report", "-side", "head=1", "-need", "luck", pg}, `"luck" is none of`},
	} {
		var stdout, stderr bytes.Buffer
		if code := runAskComparison(c.args, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), c.want) {
			t.Errorf("%q exited %d, want 2 and %q: %s", c.args, code, c.want, stderr.String())
		}
	}
}

func TestEachAskComparisonStepDescribesItsFlags(t *testing.T) {
	t.Parallel()
	for step, flag := range map[string]string{"ready": "-quiet-wait", "block": "-creates", "report": "-judge"} {
		var stdout, stderr bytes.Buffer
		if code := runAskComparison([]string{step, "-h"}, &stdout, &stderr); code != 0 || stderr.Len() != 0 || !strings.Contains(stdout.String(), "\n  "+flag) {
			t.Errorf("ask-comparison %s -h: exit %d, stdout %q, stderr %q; want exit 0 and its flags on stdout alone", step, code, &stdout, &stderr)
		}
	}
}
