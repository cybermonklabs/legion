package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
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

	mu      sync.Mutex
	logged  *os.File
	tries   []map[string]any
	creates []map[string]any
	named   int
	hung    int
	onHang  func(hung int)
}

func startFakeAskComparisonDispatch(t *testing.T, f askComparisonFixture, acts map[int]string) *fakeAskComparisonDispatch {
	t.Helper()
	fake := &fakeAskComparisonDispatch{pool: f.pool, acts: acts, log: credentialFileAt(t, "dispatch.log", "")}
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
	mux.HandleFunc("POST /api/v2/issues/{key}/asks", fake.ask)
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
	tryMs             string
	unlogged          bool
	body              map[string]any
}

func (f *fakeAskComparisonDispatch) ask(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	answer := f.create
	if r.URL.RawQuery == "dry_run=true" {
		answer = f.try
	}
	f.mu.Lock()
	a := answer(r, body)
	if !a.unlogged {
		_, _ = fmt.Fprintf(f.logged, "time=2026-01-04T00:00:00Z level=INFO msg=\"dispatch: request\" method=%s route=/api/v2/issues/{key}/asks path=%s%s status=%d elapsed_ms=%d db_ms=1 db_wait_ms=%d\n",
			r.Method, r.URL.EscapedPath(), a.tryMs, a.status, a.elapsedMs, a.waitMs)
	}
	hung := f.hung
	f.mu.Unlock()
	if a.status == accesslog.StatusClientClosed {
		f.onHang(hung)
		<-r.Context().Done()
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(a.status)
	_ = json.NewEncoder(w).Encode(a.body)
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

const fakeAskComparisonTryMs = 3000

func (f *fakeAskComparisonDispatch) try(_ *http.Request, body map[string]any) fakeAskComparisonAnswer {
	f.tries = append(f.tries, body)
	act := f.acts[askComparisonNumber(sessionOfAskComparison(body))]
	said := map[string]any{"id": body["comparison"], "outcome": "passed"}
	switch act {
	case "the try fails":
		return fakeAskComparisonAnswer{status: http.StatusInternalServerError, tryMs: " dry_run=true", body: map[string]any{"error": map[string]any{"code": "INTERNAL"}}}
	case "the try hangs":
		f.hung++
		return fakeAskComparisonAnswer{status: accesslog.StatusClientClosed, elapsedMs: 15500, tryMs: " dry_run=true"}
	case "repeat":
		f.named++
		said["outcome"], said["would_go_to"] = "refused", "dana@example.com"
	case "a refusal is forgotten":
		said["outcome"] = "refused"
	case "named too late":
		f.named++
		said["outcome"], said["reason"] = "not_made", "time"
	case "the model fails":
		said["outcome"], said["reason"] = "not_made", "model"
	case "not made":
		said["outcome"], said["reason"] = "not_made", "search"
	case "the embedder is late":
		said["outcome"], said["reason"] = "not_made", "search"
		return fakeAskComparisonAnswer{status: http.StatusOK, elapsedMs: fakeAskComparisonTryMs, tryMs: " dry_run=true embed_ms=2900", body: said}
	case "no turn to search":
		said["outcome"], said["reason"] = "not_made", "time"
		return fakeAskComparisonAnswer{status: http.StatusOK, elapsedMs: fakeAskComparisonTryMs, tryMs: " dry_run=true embed_ms=600 search_ms=2300", body: said}
	case "the search takes 0 ms":
		return fakeAskComparisonAnswer{status: http.StatusOK, elapsedMs: fakeAskComparisonTryMs, tryMs: " dry_run=true embed_ms=600 search_ms=0 model_ms=2300 search_read=graph_cold", body: said}
	}
	return fakeAskComparisonAnswer{status: http.StatusOK, elapsedMs: fakeAskComparisonTryMs, tryMs: " dry_run=true embed_ms=600 search_ms=200 model_ms=2100 search_read=index", unlogged: act == "no line of its try", body: said}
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
		comparison := map[string]any{"outcome": "passed"}
		if body["unread"] == true {
			comparison["outcome"], comparison["reason"] = "not_made", "unread"
		}
		switch act {
		case "repeat":
			comparison["outcome"] = "forced"
		case "the model fails":
			comparison["outcome"], comparison["reason"] = "not_made", "model"
		case "not made", "the embedder is late":
			comparison["outcome"], comparison["reason"] = "not_made", "search"
		case "named too late", "no turn to search":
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

func (f askComparisonFixture) runBlock(t *testing.T, fake *fakeAskComparisonDispatch, run clock.Clock, side string, creates int, more ...string) askComparisonTestRun {
	t.Helper()
	return f.runBlockAt(t, fake, askComparisonClocks{run: run, question: func() clock.Clock { return clocktest.New(askComparisonTestStart) }}, side, creates, more...)
}

func (f askComparisonFixture) runBlockAt(t *testing.T, fake *fakeAskComparisonDispatch, clocks askComparisonClocks, side string, creates int, more ...string) askComparisonTestRun {
	t.Helper()
	out := filepath.Join(t.TempDir(), "block.json")
	var stderr, stdout bytes.Buffer
	opts, code := askComparisonBlockArgs(append([]string{"-side", side, "-build", "example-build", "-creates", strconv.Itoa(creates), "-rate", "180", "-url", fake.URL,
		"-pg-file", credentialFileAt(t, "pg", f.pg+"\n"), "-token-file", credentialFileAt(t, "token", "example-token\n"),
		"-log", fake.log, "-embedder", askComparisonTestEmbedder, "-model-url", fake.URL, "-out", out}, more...), io.Discard, &stderr)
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

var askComparisonTestStart = time.Date(2026, 1, 4, 0, 0, 0, 0, time.UTC)

func movingClock(t *testing.T) *clocktest.Fake {
	c := clocktest.New(askComparisonTestStart)
	c.MoveAtEachArm(t)
	return c
}

func TestAskComparisonMeasuresABlockOfEachSide(t *testing.T) {
	t.Parallel()
	f := seedAskComparison(t)
	head := startFakeAskComparisonDispatch(t, f, map[int]string{0: "repeat", 1: "repeat", 2: "the model fails", 3: "not made", 4: "named too late", 5: "waits for a connection", 6: "the embedder is late", 7: "no turn to search", 8: "the search takes 0 ms"})
	const creates = 12
	got := f.runBlock(t, head, movingClock(t), askComparisonHead, creates)
	if got.code != 0 {
		t.Fatalf("a block at the head exited %d: %s", got.code, got.stderr)
	}

	tried := map[any]any{}
	for _, body := range head.tries {
		tried[body["comparison"]] = body["question"]
		if body["force"] != nil || body["unread"] != nil {
			t.Errorf("a try carries force %v and unread %v, and only a create says either", body["force"], body["unread"])
		}
	}
	issues := map[any]bool{}
	for _, body := range head.creates {
		at := askComparisonNumber(sessionOfAskComparison(body))
		issues[body["issue"]] = true
		id, _ := body["comparison"].(string)
		if _, err := uuid.Parse(id); err != nil || tried[id] != body["question"] {
			t.Errorf("create %d carries comparison %v, want the id that the try of its question had", at, body["comparison"])
		}
		if forced := body["force"] == true; forced != (head.acts[at] == "repeat") {
			t.Errorf("create %d (%s) carries force %v", at, head.acts[at], body["force"])
		}
		if body["unread"] != nil {
			t.Errorf("create %d carries unread, and every try was answered", at)
		}
		if question, _ := body["question"].(string); len(question) == 0 || len(question) > 1000 {
			t.Errorf("create %d asks %d characters, want 1 to 1,000", at, len(question))
		}
	}
	if len(issues) != creates || len(head.tries) != creates || len(tried) != creates {
		t.Errorf("%d creates went to %d issues after %d tries with %d ids; want an issue, a try and an id for each", len(head.creates), len(issues), len(head.tries), len(tried))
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
	if !slices.Equal(b.CreateMs, all) || !slices.Equal(b.CreateAloneMs, alone) || !slices.Equal(b.TryMs, slices.Repeat([]int64{fakeAskComparisonTryMs}, creates)) || !slices.Equal(b.TryOwnMs, slices.Repeat([]int64{100}, creates)) || b.Unanswered != 0 || b.PoolWaits != 1 || b.NoRelatedCheck != 0 {
		t.Errorf("the block holds creates %v, without the search %v, tries %v and %v of their own work, %d without an answer, %d that waited, %d with no related check", b.CreateMs, b.CreateAloneMs, b.TryMs, b.TryOwnMs, b.Unanswered, b.PoolWaits, b.NoRelatedCheck)
	}
	if b.Compared != creates || b.Named != 3 || b.Refusals != 2 || len(b.NotMade) != 3 || b.NotMade["model"] != 1 || b.NotMade["search"] != 2 || b.NotMade["time"] != 2 {
		t.Errorf("the block holds %d compared, %d named, %d refusals, not made %v; want 12, 3, 2, and one of model, two of search and two of time", b.Compared, b.Named, b.Refusals, b.NotMade)
	}
	for _, step := range []struct {
		name        string
		times, want []int64
	}{
		{"embedder", b.TryEmbedMs, append(slices.Repeat([]int64{600}, creates-1), 2900)},
		{"search", b.TrySearchMs, slices.Concat([]int64{0}, slices.Repeat([]int64{200}, creates-3), []int64{2300})},
		{"model", b.TryModelMs, append(slices.Repeat([]int64{2100}, creates-3), 2300)},
	} {
		if got := slices.Sorted(slices.Values(step.times)); !slices.Equal(got, step.want) {
			t.Errorf("the block holds the times %v of the %s, want %v: those of the tries that began it", got, step.name, step.want)
		}
	}
	if want := map[string]int{"graph_cold": 1, "index": creates - 3}; !maps.Equal(b.TrySearchRead, want) {
		t.Errorf("the block counts how the searches read as %v, want %v", b.TrySearchRead, want)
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
	if len(base.tries) != 0 || got.block.Compared != 0 || len(got.block.CreateAloneMs) != creates {
		t.Errorf("the merge base was sent %d tries and the block holds %d compared and %d creates", len(base.tries), got.block.Compared, len(got.block.CreateAloneMs))
	}

	got = f.runBlock(t, base, movingClock(t), askComparisonControl, creates)
	if got.code != 1 || !strings.Contains(got.stderr, "holds two creates on DEMO-") {
		t.Errorf("a block whose log holds another block's creates exited %d: %s", got.code, got.stderr)
	}
}

func TestAskComparisonTriesTheQuestionsOfAMergeBaseThatComparesThem(t *testing.T) {
	t.Parallel()
	f := seedAskComparison(t)
	fake := startFakeAskComparisonDispatch(t, f, map[int]string{0: "repeat", 1: "no turn to search"})
	got := f.runBlock(t, fake, movingClock(t), askComparisonBase, 6, "-try")
	if b := got.block; got.code != 0 || b.Side != askComparisonBase || len(fake.tries) != 6 || b.Compared != 6 || b.Refusals != 1 || b.NotMade["time"] != 1 || len(b.TrySearchMs) != 6 {
		t.Errorf("the block exited %d after %d tries and holds %d compared, %d refusals, not made %v and searches of %v; want 0, 6, 6, 1, one of time and 6: %s",
			got.code, len(fake.tries), b.Compared, b.Refusals, b.NotMade, b.TrySearchMs, got.stderr)
	}
}

func TestAskComparisonQuestionsStartAtRandomMomentsThatBothSidesShare(t *testing.T) {
	t.Parallel()
	const questions, mean = 500, 333 * time.Millisecond
	starts := askComparisonStarts(1, questions, mean)
	if !slices.Equal(starts, askComparisonStarts(1, questions, mean)) || slices.Equal(starts, askComparisonStarts(2, questions, mean)) {
		t.Error("two blocks of a pair start their questions at other moments, or those of two pairs at the same")
	}
	if last := starts[questions-1]; starts[0] != 0 || (last-(questions-1)*mean).Abs() > time.Millisecond {
		t.Errorf("the questions start from %s to %s, want from 0 to %s: the rate asked for", starts[0], last, (questions-1)*mean)
	}
	var close, far int
	for at := 1; at < questions; at++ {
		switch gap := starts[at] - starts[at-1]; {
		case gap < mean/10:
			close++
		case gap > 2*mean:
			far++
		}
	}
	if close < 30 || close > 70 || far < 45 || far > 95 {
		t.Errorf("%d of %d gaps are under a tenth of the mean and %d over twice the mean; independent questions leave about 48 and 68", close, questions-1, far)
	}
}

func TestAskComparisonQuestionsHaveAsManyPiecesAsThoseOfProduction(t *testing.T) {
	t.Parallel()
	const questions = 2400
	held := map[int]int{}
	for at := range questions {
		body := askComparisonBody(askComparisonHead, 1, at)
		question, options := body["question"].(string), body["options"].([]model.AskOption)
		if units := len(question); units > asking.MaxQuestionUnits {
			t.Fatalf("question %d has %d characters, over the %d that Dispatch takes", at, units, asking.MaxQuestionUnits)
		}
		held[len(refs.ItemWindows(question, refs.AskParts(model.Ask{Question: question, Options: options}), nil))]++
	}
	for pieces, want := range map[int]int{1: 1100, 2: 500, 3: 700, 5: 100} {
		if got := held[pieces]; got < want-want/5-10 || got > want+want/5+10 {
			t.Errorf("%d of %d questions have %d pieces, want about %d: %v", got, questions, pieces, want, held)
		}
		delete(held, pieces)
	}
	if len(held) > 0 {
		t.Errorf("questions have other numbers of pieces: %v", held)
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
	if got.code != 1 || got.block.Late < 15 || !strings.Contains(got.stderr, fmt.Sprintf("the driver did not keep its rate: %d questions started more than 100ms late", got.block.Late)) {
		t.Errorf("a driver held to 120 of 180 questions a minute exited %d with %d late: %s", got.code, got.block.Late, got.stderr)
	}
	if got.block.Created != 20 || got.block.ReachedPerMinute > 121 {
		t.Errorf("it created %d and reached %v a minute, want 20 and no more than 120", got.block.Created, got.block.ReachedPerMinute)
	}
	if want := fmt.Sprintf("| 20 / 20 | 180.0 | %s |", num(got.block.ReachedPerMinute, 1)); !strings.Contains(got.stdout, want) {
		t.Errorf("its table does not hold %q, the number and the rate it reached:\n%s", want, got.stdout)
	}
}

func TestAskComparisonFailsOnAFailedRequest(t *testing.T) {
	t.Parallel()
	f := seedAskComparison(t)
	fake := startFakeAskComparisonDispatch(t, f, map[int]string{1: "the create fails", 2: "the try fails", 3: "no related check", 4: "a refusal is forgotten", 5: "no line of its try"})
	got := f.runBlock(t, fake, movingClock(t), askComparisonHead, 6)
	if got.code != 1 {
		t.Errorf("a block with a failed create and a failed try exited %d", got.code)
	}
	for _, want := range []string{"/asks: HTTP 500", "/asks?dry_run=true: HTTP 500", `/asks: the outcome of its comparison is "passed", and the try was refused: true`, "holds the lines of 4 tries, and 6 were sent", "3 requests failed", "5 of the 6 questions asked for were created", "1 create has no row in related_checks"} {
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
			t.Errorf("create %d carries unread %v and comparison %v; want unread after a failed try alone, and the comparison always", at, body["unread"], body["comparison"])
		}
	}
}

func TestAskComparisonGoesOnWithoutATryThatTheServerNeverAnswers(t *testing.T) {
	t.Parallel()
	f := seedAskComparison(t)
	const creates = 6
	hangs := map[int]string{}
	for at := range creates {
		hangs[at] = "the try hangs"
	}
	head := startFakeAskComparisonDispatch(t, f, hangs)
	limits := clocktest.New(askComparisonTestStart)
	head.onHang = func(hung int) {
		if hung == creates {
			limits.Advance(askComparisonLimit)
		}
	}
	got := f.runBlockAt(t, head, askComparisonClocks{run: movingClock(t), question: func() clock.Clock { return limits }}, askComparisonHead, creates)
	if got.code != 0 || !slices.Equal(got.block.TryMs, slices.Repeat([]int64{15500}, creates)) || got.block.Unanswered != creates || got.block.NotMade["unread"] != creates {
		t.Fatalf("a block whose tries the server never answers exited %d and holds the tries %v, %d without an answer, not made %v; want 0, six of 15500 ms, 6 and 6 unread: %s",
			got.code, got.block.TryMs, got.block.Unanswered, got.block.NotMade, got.stderr)
	}
	for _, body := range head.creates {
		if body["unread"] != true || body["force"] != nil {
			t.Errorf("a create after a try without an answer carries unread %v and force %v, want true and neither", body["unread"], body["force"])
		}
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

func TestAskComparisonWaitsForTheGraphsOfADatabaseThatIsKept(t *testing.T) {
	t.Parallel()
	f := seedAskComparison(t)
	f.exec(t, `update meaning_vectors_fill set paused = false, done = false`)
	opts := askComparisonOptions{pg: f.pg, embedder: askComparisonTestEmbedder, out: filepath.Join(t.TempDir(), "ready.json"), quietWait: 40 * time.Second}
	var stdout, stderr bytes.Buffer
	code := runAskComparisonReady(t.Context(), opts, askComparisonClocks{run: movingClock(t)}, &stdout, &stderr)
	if want := "this one 41 reads over 40 s, still active at its last read: `"; code != 1 || !strings.Contains(stderr.String(), want) || !strings.Contains(stderr.String(), askComparisonUnsettled) {
		t.Errorf("it exited %d, want 1 after %q and that the meaning vectors have work left: %s", code, want, stderr.String())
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
	if len(fake.tries)+len(fake.creates) != 0 {
		t.Errorf("a database that is not ready was sent %d tries and %d questions", len(fake.tries), len(fake.creates))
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
		b.TryMs, b.TryEmbedMs, b.TrySearchMs = slices.Repeat([]int64{4000}, 100), slices.Repeat([]int64{700}, 100), slices.Repeat([]int64{200}, 100)
		b.TrySearchRead = map[string]int{"index": 99, "graph_cold": 1}
		b.TryModelMs, b.TryOwnMs = slices.Repeat([]int64{3000}, 100), slices.Repeat([]int64{100}, 100)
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
	slowBase := func(b []askComparisonBlock) {
		for i := range 2 {
			b[base+i].Compared = 100
			b[base+i].TrySearchMs = slices.Concat(slices.Repeat([]int64{200}, 90), slices.Repeat([]int64{3000}, 10))
		}
		b[base].NotMade = map[string]int{"time": 101}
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
		{"nothing is judged", nil, func(b []askComparisonBlock) { setLast(b[head].CreateAloneMs, 90, 9000) }, 0, "Result: pass; no bound was judged"},
		{"how the searches read", nil, nil, 0, "head: tries whose search said how it read: 200; graph_cold: 2; index: 198.\n"},
		{"at a bound", []string{"-judge"}, func(b []askComparisonBlock) {
			setLast(b[head].CreateAloneMs, 90, 120)
		}, 0, "Result: pass, inside every bound"},
		{"slow tries, which are bound by the comparisons they leave out", []string{"-judge"}, func(b []askComparisonBlock) {
			setLast(b[head].TryMs, 11, 14900)
			setLast(b[head+1].TryMs, 1, 15500)
			b[head+1].Unanswered = 1
		}, 0, "| whole | 200 | 4,000 | 14,900 | 14,900 | 15,500 |\n| the embedder | 200 | 700 | 700 | 700 | 700 |\n| the search and its wait for a turn | 200 | 200 | 200 | 200 | 200 |\n| the model | 200 | 3,000 | 3,000 | 3,000 | 3,000 |\n| its own work | 200 | 100 |"},
		{"a try whose own work is at its bounds", []string{"-judge"}, func(b []askComparisonBlock) {
			setLast(b[head].TryOwnMs, 90, 500)
			setLast(b[head].TryOwnMs, 2, 2000)
		}, 0, "Result: pass, inside every bound"},
		{"a try whose own work is slow", []string{"-judge"}, func(b []askComparisonBlock) { setLast(b[head].TryOwnMs, 11, 501) }, 3, "the own work of a try took 501 ms at p95, over 500"},
		{"a few tries whose own work is very slow", []string{"-judge"}, func(b []askComparisonBlock) { atToday(b); setLast(b[head].TryOwnMs, 3, 2001) }, 3, "the own work of a try took 2001 ms at p99, over 2000"},
		{"a head that was never tried", []string{"-judge"}, func(b []askComparisonBlock) { b[head].TryOwnMs, b[head+1].TryOwnMs = nil, nil }, 1, "the head has no time of the own work of a try to judge"},
		{"a slow search at ten times today's rate", []string{"-judge"}, func(b []askComparisonBlock) { setLast(b[head].TrySearchMs, 90, 4000) }, 0, "| the search and its wait for a turn | 200 | 200 | 4,000 | 4,000 | 4,000 |"},
		{"a search at its bound", []string{"-judge"}, func(b []askComparisonBlock) { atToday(b); setLast(b[head].TrySearchMs, 90, 1000) }, 0, "Result: pass, inside every bound"},
		{"a slow search", []string{"-judge"}, func(b []askComparisonBlock) { atToday(b); setLast(b[head].TrySearchMs, 11, 1001) }, 3, "the search of a try took 1001 ms at p95, over 1000"},
		{"tries without an answer", nil, func(b []askComparisonBlock) { b[head].Unanswered, b[head+1].Unanswered = 1, 2 }, 0, "head: tries that Dispatch did not answer within 15.5s: 3."},
		{"a slow create", []string{"-judge"}, func(b []askComparisonBlock) {
			setLast(b[head].CreateAloneMs, 11, 501)
			setLast(b[base].CreateAloneMs, 6, 501)
			setLast(b[base+1].CreateAloneMs, 6, 501)
		}, 3, "the create without its search took 501 ms at p95, over 500"},
		{"a few very slow creates", []string{"-judge"}, func(b []askComparisonBlock) { setLast(b[head].CreateAloneMs, 3, 2001) }, 3, "the create without its search took 2001 ms at p99, over 2000"},
		{"a create slower than at the merge base", []string{"-judge"}, func(b []askComparisonBlock) { setLast(b[head].CreateAloneMs, 11, 121) }, 3, "took 21 ms more at the head than at the merge base at p95, over 20"},
		{"a difference at the lower end of the margin", []string{"-judge", "-margin", "4"}, func(b []askComparisonBlock) { setLast(b[head].CreateAloneMs, 11, 116) }, 0, "Result: pass, inside every bound"},
		{"a difference within the margin, under the bound", []string{"-judge", "-margin", "4"}, func(b []askComparisonBlock) { setLast(b[head].CreateAloneMs, 11, 117) }, 5, "took 17 ms more at the head than at the merge base at p95, within 4 of 20"},
		{"a difference within the margin, over the bound", []string{"-judge", "-margin", "4"}, func(b []askComparisonBlock) { setLast(b[head].CreateAloneMs, 11, 123) }, 5, "Result: more blocks must decide"},
		{"a difference at the upper end of the margin", []string{"-judge", "-margin", "4"}, func(b []askComparisonBlock) { setLast(b[head].CreateAloneMs, 11, 124) }, 3, "took 24 ms more at the head than at the merge base at p95, over 20"},
		{"a difference within the margin and a create over its own bound", []string{"-judge", "-margin", "4"}, func(b []askComparisonBlock) {
			setLast(b[head].CreateAloneMs, 11, 120)
			setLast(b[head].CreateAloneMs, 3, 2001)
		}, 3, "the create without its search took 2001 ms at p99, over 2000"},
		{"a merge base whose blocks lie at the bound", []string{"-judge"}, func(b []askComparisonBlock) { setLast(b[base+1].CreateAloneMs, 6, 120) }, 0, "base: the create without its search took 100 to 120 ms at p95 from block to block."},
		{"a merge base that is not steady", []string{"-judge"}, func(b []askComparisonBlock) { setLast(b[base+1].CreateAloneMs, 6, 121) }, 1, "the merge base was not steady: its create without its search took 100 to 121 ms at p95 from block to block, 21 apart and not at most 20"},
		{"shares outside their bounds at ten times today's rate", []string{"-judge"}, func(b []askComparisonBlock) { b[head].NotMade["time"], b[head].Refusals = 50, 1 }, 0, "comparisons not made: 50 of 200 (25.0%); time: 50."},
		{"shares at their bounds", []string{"-judge"}, func(b []askComparisonBlock) { atToday(b); b[head].NotMade["time"], b[head].Refusals = 10, 16 }, 0, "Result: pass, inside every bound"},
		{"too many comparisons not made", []string{"-judge"}, func(b []askComparisonBlock) { atToday(b); b[head].NotMade["time"] = 11 }, 3, "comparisons not made: 11 of 200 (5.5%), over 1 in 20"},
		{"too many tries without an answer", []string{"-judge"}, func(b []askComparisonBlock) { atToday(b); b[head].NotMade["unread"] = 11 }, 3, "comparisons not made: 11 of 200 (5.5%), over 1 in 20"},
		{"too few refusals in time", []string{"-judge"}, func(b []askComparisonBlock) { atToday(b); b[head].Refusals = 15 }, 3, "refusals that came in time: 35 of 40 (87.5%), under 9 in 10"},
		{"fewer questions than asked for", nil, func(b []askComparisonBlock) { b[base].Created-- }, 1, "base: 199 of the 200 questions asked for were created"},
		{"a side late as a whole", nil, func(b []askComparisonBlock) { b[head].Late, b[head+1].Late = 2, 1 }, 1, "head: the driver did not keep its rate: 3 questions started"},
		{"a slow search, judged by its own bounds", []string{"-judge-search"}, func(b []askComparisonBlock) { setLast(b[head].TrySearchMs, 11, 1001) }, 3, "the search of a try took 1001 ms at p95, over 1000"},
		{"a search and a share at the search's bounds", []string{"-judge-search"}, func(b []askComparisonBlock) {
			setLast(b[head].TrySearchMs, 90, 1000)
			setLast(b[head].TrySearchMs, 10, 2500)
			b[head].NotMade["time"] = 2
		}, 0, "Result: pass, inside every bound"},
		{"a few very slow searches", []string{"-judge-search"}, func(b []askComparisonBlock) { setLast(b[head].TrySearchMs, 3, 2501) }, 3, "the search of a try took 2501 ms at p99, over 2500"},
		{"a share over the search's bound", []string{"-judge-search"}, func(b []askComparisonBlock) { b[head].NotMade["time"] = 3 }, 3, "comparisons not made: 3 of 200 (1.5%), over 1 in 100"},
		{"creates slow beside the searches", []string{"-judge-search"}, func(b []askComparisonBlock) { setLast(b[head].CreateAloneMs, 11, 501) }, 3, "the create without its search took 501 ms at p95, over 500"},
		{"a merge base whose searches are slow", []string{"-need", "slow-base-search"}, func(b []askComparisonBlock) { slowBase(b) }, 0, "| the search and its wait for a turn | 200 | 200 | 3,000 | 3,000 | 3,000 |"},
		{"a merge base whose searches are quicker", []string{"-need", "slow-base-search"}, func(b []askComparisonBlock) {
			slowBase(b)
			setLast(b[base].TrySearchMs, 100, 2999)
			setLast(b[base+1].TrySearchMs, 100, 2999)
		}, 1, "the search took 2999 ms at p95 at the merge base"},
		{"a merge base that makes half of its comparisons", []string{"-need", "slow-base-search"}, func(b []askComparisonBlock) { slowBase(b); b[base].NotMade["time"] = 100 }, 1, "comparisons not made there are 100 of 200"},
		{"a merge base that was never tried", []string{"-need", "slow-base-search"}, nil, 1, "no try began a search at the merge base"},
		{"a comparison not made that must be", allNeeds, func(b []askComparisonBlock) { b[head].NotMade["time"] = 1 }, 1, "comparisons not made at the head: 1 of 200"},
		{"a comparison not made for time, which may be", []string{"-need", "made-but-for-time"}, func(b []askComparisonBlock) { b[head].NotMade["time"], b[head].NotMade["unread"] = 1, 1 }, 0, "Result: pass"},
		{"a comparison not made for another reason", []string{"-need", "made-but-for-time"}, func(b []askComparisonBlock) { b[head].NotMade["search"] = 1 }, 1, "for another reason than time: 1 of 200"},
		{"no verdict that names a question", allNeeds, func(b []askComparisonBlock) {
			for i := range 2 {
				b[head+i].Named, b[head+i].Refusals = 0, 0
			}
		}, 1, "no verdict named a question"},
		{"a named question that gave no refusal", allNeeds, func(b []askComparisonBlock) { b[head].Refusals-- }, 1, "refusals 39 of 40"},
		{"a control that is quick at its median", allNeeds, func(b []askComparisonBlock) { setLast(b[control].CreateAloneMs, 60, 500) }, 1, "took 500 ms at p50, not over 500"},
		{"a control that is quick at p95", allNeeds, func(b []askComparisonBlock) { setLast(b[control].CreateAloneMs, 100, 500) }, 1, "took 500 ms at p95, not over 500"},
		{"no try that began a search", []string{"-judge"}, func(b []askComparisonBlock) {
			atToday(b)
			b[head].TrySearchMs, b[head+1].TrySearchMs = nil, nil
		}, 1, "no try began a search"},
		{"tries that did not begin each step", nil, func(b []askComparisonBlock) { b[head].TryModelMs = nil }, 0, "| the search and its wait for a turn | 200 | 200 | 200 | 200 | 200 |\n| the model | 100 | 3,000 |"},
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
		{block("-model-url", ""), "-model-url is required where questions are tried"},
		{block("-out", ""), "are required"},
		{[]string{"report"}, "give each side as -side"},
		{[]string{"report", "-side", "tail=1", pg}, "want one of head, base, control"},
		{[]string{"report", "-side", "head=1", "-need", "luck", pg}, `"luck" is none of`},
		{[]string{"report", "-side", "head=1", "-margin", "4", pg}, "needs -judge, not 4"},
		{[]string{"report", "-side", "head=1", "-judge", "-margin", "21", pg}, "-margin must be 0 to 20"},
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
