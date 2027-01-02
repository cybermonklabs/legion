package mergewindow_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	conflictEvery          = 50
	conflictRequestsAtOnce = 4
	windowPassGap          = 2*time.Second + 2*time.Second/10

	passStatementLimit = 40
	inputsOfAPush      = 3
)

type pacedWorker struct {
	mu        sync.Mutex
	numbers   map[string]int
	pushed    string
	peers     map[string]struct{}
	coldPairs map[[2]int]struct{}

	clock         *clocktest.Fake
	pace          time.Duration
	needed, asked int
	held, longest int
	answer        chan struct{}
}

func newPacedWorker(t *testing.T, open int, cold bool) (*pacedWorker, *conflicts.Client) {
	t.Helper()
	w := &pacedWorker{numbers: map[string]int{}}
	if cold {
		w.coldPairs = make(map[[2]int]struct{}, open*(open-1)/2)
	}
	server := httptest.NewServer(http.HandlerFunc(w.serve))
	t.Cleanup(server.Close)
	return w, conflicts.NewClient(server.URL, server.Client())
}

func (w *pacedWorker) head(head string, number int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.numbers[head] = number
}

func (w *pacedWorker) push(head string, number int, pace time.Duration, needed int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.numbers[head] = number
	w.pushed, w.peers = head, make(map[string]struct{})
	w.pace, w.needed, w.answer = pace, needed, make(chan struct{})
}

func (w *pacedWorker) hold(questions int) <-chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.asked, w.held, w.longest = w.asked+questions, w.held+1, max(w.longest, questions)
	answer := w.answer
	if w.held == conflictRequestsAtOnce || w.asked >= w.needed {
		w.clock.Advance(w.pace * time.Duration(w.longest))
		close(answer)
		w.held, w.longest, w.answer = 0, 0, make(chan struct{})
	}
	return answer
}

func (w *pacedWorker) reading() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return fmt.Sprintf("the worker was asked %d of the push's %d questions and holds %d requests, of the %d it answers at once",
		w.asked, w.needed, w.held, conflictRequestsAtOnce)
}

func (w *pacedWorker) coldComparisons() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.coldPairs)
}

func (w *pacedWorker) answeredPeers(heads []string, beforePush string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	count := 0
	for _, head := range heads {
		if _, answered := w.peers[head]; head != beforePush && answered {
			count++
		}
	}
	return count
}

func verdictTimeAnswer(q conflicts.Question, head, protected int) conflicts.Answer {
	a := conflicts.Answer{Question: q, Verdict: conflicts.VerdictClean, Files: []string{}, Method: conflicts.MethodVersion}
	if head != 0 && protected != 0 && head%conflictEvery == protected%conflictEvery {
		a.Verdict, a.Files = conflicts.VerdictConflict, []string{"s.txt"}
	}
	return a
}

func (w *pacedWorker) serve(rw http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/v1/forward-merges" {
		var req conflicts.ForwardMergeRequest
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			rw.WriteHeader(http.StatusBadRequest)
			return
		}
		out := conflicts.ForwardMergeResponse{Answers: make([]conflicts.ForwardMergeAnswer, len(req.Pairs))}
		for i, pair := range req.Pairs {
			out.Answers[i] = conflicts.ForwardMergeAnswer{Pair: pair, ConflictMerges: []string{}}
		}
		_ = json.NewEncoder(rw).Encode(out)
		return
	}
	var req conflicts.Request
	if r.URL.Path != "/v1/conflicts" || json.NewDecoder(r.Body).Decode(&req) != nil {
		rw.WriteHeader(http.StatusBadRequest)
		return
	}
	w.mu.Lock()
	pace, pushed := w.pace, w.pushed
	out := conflicts.Response{Answers: make([]conflicts.Answer, len(req.Questions))}
	for i, q := range req.Questions {
		head, protected := w.numbers[q.Head], w.numbers[q.Protected]
		out.Answers[i] = verdictTimeAnswer(q, head, protected)
		if pushed == "" && w.coldPairs != nil && q.Below == "" && head != 0 && protected != 0 && head != protected {
			w.coldPairs[[2]int{min(head, protected), max(head, protected)}] = struct{}{}
		}
	}
	w.mu.Unlock()
	if pace > 0 {
		select {
		case <-w.hold(len(req.Questions)):
		case <-r.Context().Done():
			return
		}
	}
	if pushed != "" {
		w.mu.Lock()
		for _, q := range req.Questions {
			switch pushed {
			case q.Head:
				w.peers[q.Protected] = struct{}{}
			case q.Protected:
				w.peers[q.Head] = struct{}{}
			}
		}
		w.mu.Unlock()
	}
	_ = json.NewEncoder(rw).Encode(out)
}

const (
	decisionStatement = "with next_decision as"
	fillStatement     = "update merge_window_events e set decided_at"
)

type windowRun struct{}

type judgedPass struct {
	statements []explaintest.Statement
	decided    []int64
}

type windowStatements struct {
	mu     sync.Mutex
	pass   []explaintest.Statement
	judged []judgedPass
}

func (s *windowStatements) send(ctx context.Context, sql string, args []any) {
	if ctx.Value(windowRun{}) == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pass = append(s.pass, explaintest.Statement{SQL: sql, Args: slices.Clone(args)})
	switch text := strings.TrimSpace(sql); {
	case strings.HasPrefix(text, decisionStatement):
		s.judged = append(s.judged, judgedPass{statements: slices.Clone(s.pass), decided: slices.Clone(args[len(args)-1].([]int64))})
	case strings.HasPrefix(text, fillStatement) && len(s.judged) > 0:
		last := &s.judged[len(s.judged)-1]
		last.decided = append(last.decided, args[1].([]int64)...)
	}
}

func (s *windowStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.send(ctx, data.SQL, data.Args)
	return ctx
}

func (s *windowStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (s *windowStatements) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, q := range data.Batch.QueuedQueries {
		s.send(ctx, q.SQL, q.Arguments)
	}
	return ctx
}

func (s *windowStatements) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (s *windowStatements) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (s *windowStatements) startPass() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pass = nil
}

func (s *windowStatements) startEvent() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.judged = nil
}

func (s *windowStatements) deciding(event int64) (statements []explaintest.Statement, passes int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, pass := range s.judged {
		if slices.Contains(pass.decided, event) {
			statements, passes = pass.statements, i+1
		}
	}
	return statements, passes
}

type windowLeases struct {
	duty.Leases
	statements *windowStatements
	held       *clocktest.Fake
}

func (l windowLeases) Acquire(ctx context.Context) (*pgxpool.Conn, error) {
	l.statements.startPass()
	if l.held != nil {
		l.held.Advance(windowPassGap)
	}
	return l.Leases.Acquire(ctx)
}

type eventWork struct{ passes, blocks, rows float64 }

func requireDecidingWork(t *testing.T, r *verdictRig, statements *windowStatements, what string, event int64, most eventWork) {
	t.Helper()
	sent, passes := statements.deciding(event)
	if passes == 0 {
		t.Fatalf("%s: no judged pass decided its journal row %d, so none of its work was counted", what, event)
	}
	reads, work := 0, eventWork{passes: float64(passes)}
	var plans []string
	for _, statement := range sent[:len(sent)-1] {
		words := strings.Fields(statement.SQL)
		sql := strings.Join(words, " ")
		switch strings.ToLower(words[0]) {
		case "select", "with":
		case "begin", "commit", "rollback", "insert", "update", "delete":
			continue
		default:
			t.Fatalf("%s: the deciding pass sent a statement that is no known read or write: %s", what, sql)
		}
		plan := json.RawMessage(explaintest.ExplainBuffered(t, t.Context(), r.h.Store.Pool, statement, "force_custom_plan", "json"))
		nodes := explaintest.Nodes(t, plan)
		handled := explaintest.RowsHandled(nodes)
		touched := nodes[0].SharedHitBlocks + nodes[0].SharedReadBlocks
		reads, work.blocks, work.rows = reads+1, work.blocks+touched, work.rows+handled
		plans = append(plans, fmt.Sprintf("%.0f blocks, %.0f rows: %s\n%s", touched, handled, sql, explaintest.Outline(t, plan)))
	}
	t.Logf("%s: the deciding pass, judged pass %.0f since it, sent %d statements up to its decision; their %d reads touch %.0f blocks and handle %.0f rows",
		what, work.passes, len(sent), reads, work.blocks, work.rows)
	if work.passes > most.passes {
		t.Errorf("%s: the window judged %.0f passes up to its decision, want at most %.0f", what, work.passes, most.passes)
	}
	if len(sent) > passStatementLimit || work.blocks > most.blocks || work.rows > most.rows {
		t.Errorf("%s: the deciding pass sent %d statements whose reads touch %.0f blocks and handle %.0f rows, want at most %d, %.0f and %.0f:\n%s",
			what, len(sent), work.blocks, work.rows, passStatementLimit, most.blocks, most.rows, strings.Join(plans, "\n"))
	}
}

const verdictTimePRCount = 700

func verdictTimeNumbers() []int {
	numbers := make([]int, verdictTimePRCount)
	for i := range numbers {
		numbers[i] = i + 1
	}
	return numbers
}
func verdictTimeIntakeNumbers(numbers []int) []int {
	return append(slices.Clone(numbers[:51]), 100, 150, 200, 250, 300, 350)
}

func TestMergeWindowVerdictForEveryPullRequestDecidesWithin30Seconds(t *testing.T) {
	t.Parallel()
	const (
		steadyBound = 30 * time.Second
		steadyPace  = 50 * time.Millisecond
	)
	numbers := verdictTimeNumbers()
	t.Run("cold_without_statistics", func(t *testing.T) {
		runVerdictTime(t, verdictTimeIntakeNumbers(numbers), true, steadyBound, steadyPace, eventWork{passes: 2, blocks: 12_000, rows: 25_000})
	})
	t.Run("warm_700", func(t *testing.T) {
		runVerdictTime(t, numbers, false, steadyBound, steadyPace, eventWork{passes: 2, blocks: 90_000, rows: 70_000})
	})
}

func runVerdictTime(t *testing.T, numbers []int, cold bool, bound, pushDelay time.Duration, most eventWork) {
	const wantHolders = "50,100,150,200,250,300"
	open := len(numbers)
	beforePush := fmt.Sprintf("%040x", 350)
	requireDatabaseInCI(t)
	statements := &windowStatements{}
	database := storetest.Open(t)
	var waitTrace *storetest.SentStatements
	var waitObserver *pgx.ConnConfig
	if cold && open == verdictTimePRCount {
		waitTrace = storetest.TimedSentStatements()
		waitObserver = database.Pool.Config().ConnConfig.Copy()
		waitObserver.Tracer = nil
		database = storetest.SentStore(t, database, waitTrace, func(config *pgxpool.Config) {
			config.ConnConfig.Tracer = statements
			verdictUnixSocket(config.ConnConfig)
			config.ConnConfig.RuntimeParams["log_min_duration_statement"] = "0"
			config.ConnConfig.RuntimeParams["log_parameter_max_length"] = "0"
			config.ConnConfig.RuntimeParams["log_parameter_max_length_on_error"] = "0"
		})
	} else {
		database = storetest.TracedStore(t, database, statements)
	}
	r := newVerdictRigOn(t, database)
	view := r.h.Evaluator.Bot.(mergebot.View)
	view.Takes = new(mergebot.TakeCache)
	r.h.Evaluator.Bot = view
	worker, client := newPacedWorker(t, open, cold)
	r.h.Evaluator.Worker, r.h.Evaluator.Clock = client, nil
	var answers mergewindow.Answers
	if cold {
		r.h.Exec(`alter table pull_request_heads set (autovacuum_enabled = false);
			alter table pull_request_window_facts set (autovacuum_enabled = false)`)
	} else {
		answers = make(mergewindow.Answers, open*(open-1)/2)
	}
	r.h.Exec(`insert into projects (key, name, default_assignee) values ('ACME', 'ACME', 'alice') on conflict do nothing`)
	r.h.Exec(`insert into issues (key, project_key, number, title, status, priority, created_by, rank)
		select 'ACME-' || n, 'ACME', n, 'ACME-' || n, 'todo', 2, '{"kind":"system","id":"merge-window-test"}', lpad(n::text, 4, '0')
		from unnest($1::int[]) n`, numbers)
	r.h.Exec(`insert into design_gate_publications (issue, published_at, open, open_present)
		select 'ACME-' || n, now(), true, true from unnest($1::int[]) n`, numbers)
	began := time.Now()
	var seed *verdictSeed
	if open == verdictTimePRCount {
		seed = newVerdictSeed(t, r.h, verdictTimeIntakeNumbers(numbers))
	}
	heads := make([]string, 0, open)
	for _, n := range numbers {
		head := fmt.Sprintf("%040x", n)
		if answers != nil {
			for i, previous := range heads {
				q := conflicts.Question{Head: head, Protected: previous}
				answers[mergewindow.ConflictKey{Base: r.base, Head: q.Head, Protected: q.Protected}] = verdictTimeAnswer(q, n, numbers[i])
			}
		}
		heads = append(heads, head)
		worker.head(head, n)
		if seed != nil && !seed.intake[n] {
			r.h.OpenOnGitHub(n, fmt.Sprintf("ACME-%d", n), head, fmt.Sprintf("b%d", n), "main", mergewindowtest.Repo)
			r.h.CI.Failed(head)
			seed.bulk = append(seed.bulk, n)
			continue
		}
		r.h.OpenLinked(n, fmt.Sprintf("ACME-%d", n), head, fmt.Sprintf("b%d", n), "main")
		r.h.Settle(n, head)
		submittedAt := time.Now().UTC()
		setVerdictApproval(r.h, n, head, submittedAt)
		if seed != nil && n == seed.reference {
			seed.approvedAt = submittedAt
		}
	}
	if seed != nil {
		seed.fill(t, numbers)
		seed.requireEqual(t, numbers)
	}
	if waitTrace == nil {
		r.h.Reconcile()
	} else {
		measureVerdictReconcileWaits(t, r.h, waitTrace, waitObserver)
	}
	if seed != nil {
		seed.requireReconciled(t, numbers)
	}
	if !cold {
		r.h.Exec("analyze")
		mergewindow.SeedConflictAnswers(r.h.Evaluator, mergewindowtest.Repo, r.base, answers)
	}
	t.Logf("opened, settled and read %d pull requests in %s", open, time.Since(began))

	r.h.Exec(`create function verdict_time_notify_decided() returns trigger language plpgsql as $$
		begin
			if exists (select 1 from newly_decided n join previously_decided p using (id)
				where p.decided_at is null and n.decided_at is not null) then
				perform pg_notify('verdict_time_decided', '');
			end if;
			return null;
		end;
		$$;
		create trigger verdict_time_notify_decided after update on merge_window_events
		referencing old table as previously_decided new table as newly_decided
		for each statement execute function verdict_time_notify_decided()`)

	evaluated := make(chan struct{})
	signalFirstDecision := sync.OnceFunc(func() { close(evaluated) })
	r.h.Evaluator.OnEvaluation = func(context.Context, string, mergewindow.Snapshot, mergewindow.Evaluation) {
		signalFirstDecision()
	}
	windowClock, leases := clock.Real(), windowLeases{Leases: r.h.Store.Pool, statements: statements}
	if pushDelay > 0 {
		held := clocktest.New(time.Now())
		windowClock, worker.clock, r.h.Evaluator.Clock, leases.held = held, held, held, held
	}
	ctx, cancel := context.WithCancel(context.Background())
	hub := &pglisten.Hub{Owner: "verdict-time-test", Dial: r.h.Store.Pool.Listener}
	wake := hub.Wake(mergewindow.MergeWindowChannel)
	journalChanged := hub.Wake("verdict_time_decided")
	connected := make(chan struct{})
	hub.OnConnected(sync.OnceFunc(func() { close(connected) }))
	hubDone, runDone := make(chan struct{}), make(chan struct{})
	go func() { defer close(hubDone); hub.Run(ctx) }()
	testcleanup.Add(t, func() { cancel(); <-hubDone })
	testwait.Receive(t, "the window's listener to connect", connected)
	began = time.Now()
	go func() {
		defer close(runDone)
		mergewindow.Run(context.WithValue(ctx, windowRun{}, true), r.h.Evaluator, leases, wake)
	}()
	testcleanup.Add(t, func() { cancel(); <-runDone })
	testwait.Receive(t, "the window's first evaluation", evaluated)
	var decided int
	if err := r.h.Store.Pool.QueryRow(t.Context(), `select count(*) from merge_window_decisions where repo = $1`, mergewindowtest.Repo).Scan(&decided); err != nil {
		t.Fatal(err)
	}
	if decided != open {
		t.Fatalf("the first pass recorded %d pull request decisions, want %d", decided, open)
	}
	if cold {
		got, want := worker.coldComparisons(), open*(open-1)/2
		if got != want {
			t.Fatalf("the cold worker compared %d distinct pairs of open heads, want %d", got, want)
		}
		t.Logf("the cold worker compared %d distinct pairs of open heads", got)
	}
	if head, verdict, holders := decisionOf(t, r, 350); head != beforePush || verdict != "held" || holders != wantHolders {
		t.Fatalf("first decision for #350 is %s at %s held by %s; want held at %s by %s", verdict, head, holders, beforePush, wantHolders)
	}
	t.Logf("the first decision of %d pull requests took %s", open, time.Since(began))
	requireVerdictTimeStats(t, r, !cold)

	since := journalLastID(t, r)
	pushed := fmt.Sprintf("%040x", 1_000_000+350)
	worker.push(pushed, 350, pushDelay, open-1)
	t.Logf("push worker delay: %v per conflict question", pushDelay)
	statements.startEvent()
	pushedAt := windowClock.Now().UTC()
	r.h.Push(350, pushed)
	r.h.Exec(`insert into merge_window_events (repo, number, head, kind, source, source_id, event_at, recorded_at)
		values ($1, 350, $2, 'push', 'github', $2, $3, clock_timestamp())`, mergewindowtest.Repo, pushed, pushedAt)
	event, eventAt := requireDecidedWithin(t, r, worker, windowClock, pushedAt, journalChanged, "the push of #350", "push", pushed, since, bound)
	requireEventAt(t, "the push of #350", eventAt, pushedAt)
	mostForPush := most
	mostForPush.passes = max(most.passes, inputsOfAPush)
	requireDecidingWork(t, r, statements, "the push of #350", event, mostForPush)
	if head, verdict, holders := decisionOf(t, r, 350); head != pushed || verdict != "held" || holders != wantHolders {
		t.Fatalf("after the push, #350's decision is %s at %s held by %s; want held at %s by %s", verdict, head, holders, pushed, wantHolders)
	}
	peers := worker.answeredPeers(heads, beforePush)
	if peers != open-1 {
		t.Fatalf("the worker answered for the pushed head of #350 against %d other pull requests, want %d", peers, open-1)
	}
	t.Logf("the worker answered for the pushed head of #350 against %d other pull requests", peers)

	if _, verdict, holders := decisionOf(t, r, 51); verdict != "held" || holders != "1" {
		t.Fatalf("before #1's results failed, #51's decision is %s by %s; want held by #1", verdict, holders)
	}
	since = journalLastID(t, r)
	statements.startEvent()
	r.results.fail("ACME-1")
	resultAt := windowClock.Now()
	resultEvent := appendIssueEvent(t, r, "ACME-1", "result.recorded")
	var resultRecorded time.Time
	if err := r.h.Store.Pool.QueryRow(t.Context(), `select created_at from events where id = $1`, resultEvent).Scan(&resultRecorded); err != nil {
		t.Fatalf("read when #1's failed result was recorded: %v", err)
	}
	event, eventAt = requireDecidedWithin(t, r, worker, windowClock, resultAt, journalChanged, "the failed result of #1's issue", "result", strconv.FormatInt(resultEvent, 10), since, bound)
	requireEventAt(t, "the failed result of #1's issue", eventAt, resultRecorded)
	requireDecidingWork(t, r, statements, "the failed result of #1's issue", event, most)
	if _, verdict, holders := decisionOf(t, r, 51); verdict != "free" {
		t.Fatalf("after #1's results failed, #51's decision is %s by %s; want free", verdict, holders)
	}
	if cold {
		requireVerdictTimeStats(t, r, false)
	}
}

func requireVerdictTimeStats(t *testing.T, r *verdictRig, fresh bool) {
	t.Helper()
	var analyzed []string
	if err := r.h.Store.Pool.QueryRow(t.Context(), `select coalesce(array_agg(distinct tablename::text order by tablename::text), '{}')
		from pg_catalog.pg_stats where schemaname = current_schema()
			and tablename in ('pull_request_heads', 'pull_request_window_facts')`).Scan(&analyzed); err != nil {
		t.Fatalf("read PostgreSQL's merge-window column statistics: %v", err)
	}
	want := 0
	if fresh {
		want = 2
	}
	if len(analyzed) != want {
		t.Fatalf("found PostgreSQL column statistics for %v; want %d of pull_request_heads and pull_request_window_facts", analyzed, want)
	}
	t.Logf("PostgreSQL has column statistics for %d of the 2 merge-window snapshot tables", len(analyzed))
}

func journalLastID(t *testing.T, r *verdictRig) int64 {
	t.Helper()
	var id int64
	if err := r.h.Store.Pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from merge_window_events`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func requireDecidedWithin(t *testing.T, r *verdictRig, worker *pacedWorker, windowClock clock.Clock, at time.Time, journalChanged <-chan struct{}, what, kind, sourceID string, since int64, bound time.Duration) (event int64, eventAt time.Time) {
	t.Helper()
	type row struct {
		id             int64
		number         int
		kind, sourceID string
		eventAt        time.Time
		decision       *time.Time
	}
	readJournal := func() ([]row, bool) {
		rows, err := r.h.Store.Pool.Query(t.Context(), `select id, number, kind, source_id, event_at, decided_at from merge_window_events
			where repo = $1 and id > $2 order by id`, mergewindowtest.Repo, since)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var read []row
		for rows.Next() {
			var x row
			if err := rows.Scan(&x.id, &x.number, &x.kind, &x.sourceID, &x.eventAt, &x.decision); err != nil {
				t.Fatal(err)
			}
			read = append(read, x)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		found := false
		for _, x := range read {
			if x.decision == nil {
				return read, false
			}
			found = found || x.kind == kind && x.sourceID == sourceID
		}
		return read, found
	}
	timer := windowClock.NewTimer(bound)
	defer timer.Stop()
	giveUp := testwait.Context(t)
	var journal []row
	expired := false
	for {
		var decided bool
		journal, decided = readJournal()
		if decided {
			break
		}
		if expired {
			for _, x := range journal {
				if x.kind == kind && x.sourceID == sourceID && x.decision == nil {
					t.Fatalf("%s: journal row %d (#%d %s) was still undecided after %s", what, x.id, x.number, x.kind, bound)
				}
			}
			t.Fatalf("%s: want a decided journal row for %s/%s within %s; read %d rows", what, kind, sourceID, bound, len(journal))
		}
		select {
		case <-journalChanged:
		case <-timer.C():
			expired = true
		case <-giveUp.Done():
			t.Fatalf("%s: no decided journal row when the test gave up, %s after the event on the window's clock; %s", what, windowClock.Now().Sub(at), worker.reading())
		}
	}
	for _, x := range journal {
		if x.kind == kind && x.sourceID == sourceID {
			event, eventAt = x.id, x.eventAt
		}
		took := x.decision.Sub(at)
		t.Logf("%s: row %d (#%d %s) decided %s after its event", what, x.id, x.number, x.kind, took)
		if took > bound {
			t.Errorf("%s: row %d (#%d %s) was decided %s after its event at %s; want within %s", what, x.id, x.number, x.kind, took, at.Format(time.RFC3339Nano), bound)
		}
	}
	return event, eventAt
}

func requireEventAt(t *testing.T, what string, got, want time.Time) {
	t.Helper()
	if !got.Equal(want.Truncate(time.Microsecond)) {
		t.Errorf("%s: the journal says that it happened at %s, want %s", what, got.Format(time.RFC3339Nano), want.Format(time.RFC3339Nano))
	}
}

func decisionOf(t *testing.T, r *verdictRig, number int) (head, verdict, holders string) {
	t.Helper()
	var held []mergewindow.HeadRef
	if err := r.h.Store.Pool.QueryRow(t.Context(), `select head, verdict, holders from merge_window_decisions where repo = $1 and number = $2`,
		mergewindowtest.Repo, number).Scan(&head, &verdict, &held); err != nil {
		t.Fatalf("read #%d's decision: %v", number, err)
	}
	numbers := make([]int, len(held))
	for i, h := range held {
		numbers[i] = h.Number
	}
	slices.Sort(numbers)
	words := make([]string, len(numbers))
	for i, n := range numbers {
		words[i] = strconv.Itoa(n)
	}
	return head, verdict, strings.Join(words, ",")
}

type reconcileBackendWait struct {
	PID          uint32  `json:"pid"`
	Backend      string  `json:"backend"`
	State        string  `json:"state"`
	Type         string  `json:"type"`
	Event        string  `json:"event"`
	BlockingPIDs []int32 `json:"blocking_pids,omitempty"`
}

type reconcileWaitSample struct {
	StartNS  int64                  `json:"start_ns"`
	EndNS    int64                  `json:"end_ns"`
	Backends []reconcileBackendWait `json:"backends"`
}

type reconcileWaitSamples struct {
	Samples []reconcileWaitSample `json:"samples"`
	Error   string                `json:"error,omitempty"`
}

func sampleReconcileWaits(ctx context.Context, conn *pgx.Conn, ready chan<- struct{}, done chan<- reconcileWaitSamples) {
	result := reconcileWaitSamples{}
	defer func() { done <- result }()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		started := time.Now()
		rows, err := conn.Query(ctx, `
			select pid, backend_type, coalesce(state, ''), coalesce(wait_event_type, ''), coalesce(wait_event, ''),
				case when wait_event_type = 'Lock' then pg_blocking_pids(pid) else '{}'::integer[] end
			from pg_stat_activity where pid <> pg_backend_pid() and
				(datname = current_database() or backend_type in ('checkpointer', 'background writer', 'walwriter'))
			order by pid`)
		var backends []reconcileBackendWait
		if err == nil {
			for rows.Next() {
				var backend reconcileBackendWait
				if err = rows.Scan(&backend.PID, &backend.Backend, &backend.State, &backend.Type, &backend.Event, &backend.BlockingPIDs); err != nil {
					rows.Close()
					break
				}
				backends = append(backends, backend)
			}
			if err == nil {
				err = rows.Err()
			}
		}
		if err != nil {
			if ctx.Err() == nil {
				result.Error = err.Error()
			}
			return
		}
		result.Samples = append(result.Samples, reconcileWaitSample{started.UnixNano(), time.Now().UnixNano(), backends})
		if len(result.Samples) == 1 {
			close(ready)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

type reconcileWireExchange struct {
	PID        uint32                     `json:"pid"`
	Connection int                        `json:"connection"`
	Kind       string                     `json:"kind"`
	StartNS    int64                      `json:"start_ns"`
	EndNS      int64                      `json:"end_ns"`
	ClientNS   int64                      `json:"client_ns"`
	Phases     []storetest.RoundTripPhase `json:"phases,omitempty"`
	Prepared   []string                   `json:"prepared,omitempty"`
	Statements []string                   `json:"statements,omitempty"`
	Failed     []string                   `json:"failed,omitempty"`
	Refusals   int                        `json:"refusals,omitempty"`
}

func reconcileExchanges(sent *storetest.SentStatements, from, count int) []reconcileWireExchange {
	trips := sent.RoundTripsSince(from)
	out := make([]reconcileWireExchange, 0, count)
	for _, trip := range trips[:count] {
		if trip.Kind == storetest.RoundTripStartup {
			continue
		}
		x := reconcileWireExchange{PID: trip.BackendPID, Connection: trip.Connection, Kind: string(trip.Kind),
			StartNS: trip.StartedNS, EndNS: trip.FinishedNS, ClientNS: trip.ElapsedNS, Phases: trip.ServerPhases,
			Prepared: trip.Prepared, Refusals: len(trip.Refused)}
		for _, statement := range trip.Statements {
			x.Statements = append(x.Statements, statement.SQL)
			if statement.Failed {
				x.Failed = append(x.Failed, statement.SQL)
			}
		}
		out = append(out, x)
	}
	return out
}

func saveReconcileBlockProfile(t *testing.T, dir, name string) {
	t.Helper()
	file, err := os.Create(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	writeErr := pprof.Lookup("block").WriteTo(file, 0)
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		t.Fatalf("write %s: write %v, close %v", name, writeErr, closeErr)
	}
}

func measureVerdictReconcileWaits(t *testing.T, h *mergewindowtest.Harness, sent *storetest.SentStatements, config *pgx.ConnConfig) {
	t.Helper()
	dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if dir == "" {
		t.Fatal("reconcile wait diagnostic needs TEST_UNDECLARED_OUTPUTS_DIR")
	}
	measureVerdictSockets(t, dir, config)
	var unix bool
	if err := h.Store.Pool.QueryRow(t.Context(), `select inet_client_addr() is null`).Scan(&unix); err != nil || !unix {
		t.Fatalf("the cold reconciliation connection must use the PostgreSQL Unix socket: unix=%t, %v", unix, err)
	}
	var logDuration string
	if err := h.Store.Pool.QueryRow(t.Context(), `show log_min_duration_statement`).Scan(&logDuration); err != nil || (logDuration != "0" && logDuration != "0ms") {
		t.Fatalf("the measured connection log_min_duration_statement is %q, want 0: %v", logDuration, err)
	}
	observer, err := pgx.ConnectConfig(t.Context(), config)
	if err != nil {
		t.Fatalf("open reconciliation wait observer: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan reconcileWaitSamples, 1)
	var joined bool
	defer func() {
		cancel()
		if !joined {
			<-done
		}
		_ = observer.Close(context.Background())
	}()
	ready := make(chan struct{})
	go sampleReconcileWaits(ctx, observer, ready, done)
	select {
	case <-ready:
	case early := <-done:
		joined = true
		t.Fatalf("reconciliation wait observer stopped before its first sample: %s", early.Error)
	}

	controlStart := sent.RoundTripCount()
	h.Exec(`select pg_sleep(0.12) /* verdict_reconcile_wait_control */`)
	controlTrips := sent.RoundTripCount() - controlStart
	saveReconcileBlockProfile(t, dir, "verdict-reconcile-before-block.pprof")

	reconcileStart := sent.RoundTripCount()
	began := time.Now()
	func() {
		runtime.SetBlockProfileRate(int(25 * time.Microsecond))
		defer runtime.SetBlockProfileRate(0)
		h.Reconcile()
	}()
	finished := time.Now()
	reconcileTrips := sent.RoundTripCount() - reconcileStart
	cancel()
	waits := <-done
	joined = true
	saveReconcileBlockProfile(t, dir, "verdict-reconcile-after-block.pprof")

	out, err := os.Create(filepath.Join(dir, "verdict-reconcile-waits.json"))
	if err != nil {
		t.Fatal(err)
	}
	data := struct {
		StartNS       int64                   `json:"start_ns"`
		EndNS         int64                   `json:"end_ns"`
		WallNS        int64                   `json:"wall_ns"`
		Control       []reconcileWireExchange `json:"control"`
		Exchanges     []reconcileWireExchange `json:"exchanges"`
		Waits         reconcileWaitSamples    `json:"waits"`
		RecorderBlind []string                `json:"recorder_blind"`
	}{began.UnixNano(), finished.UnixNano(), finished.Sub(began).Nanoseconds(),
		reconcileExchanges(sent, controlStart, controlTrips), reconcileExchanges(sent, reconcileStart, reconcileTrips), waits, sent.Blind()}
	encodeErr := json.NewEncoder(out).Encode(data)
	closeErr := out.Close()
	if encodeErr != nil || closeErr != nil {
		t.Fatalf("save reconciliation wait evidence: encode %v, close %v", encodeErr, closeErr)
	}
	t.Logf("wrote the reconciliation wait diagnostic: exchanges=%d samples=%d wall_ns=%d",
		len(data.Exchanges), len(waits.Samples), data.WallNS)
}

func verdictUnixSocket(config *pgx.ConnConfig) {
	config.Host = "/tmp"
	config.Fallbacks = nil
}

type verdictSocketPeer struct {
	PID      int32     `json:"pid"`
	Unix     bool      `json:"unix"`
	Database string    `json:"database"`
	Started  time.Time `json:"server_started"`
}

type verdictSocketPair struct {
	UnixFirst bool  `json:"unix_first"`
	TCPNS     int64 `json:"tcp_ns"`
	UnixNS    int64 `json:"unix_ns"`
}

func measureVerdictSockets(t *testing.T, dir string, config *pgx.ConnConfig) {
	t.Helper()
	connect := func(config *pgx.ConnConfig, unix bool) (*pgx.Conn, verdictSocketPeer) {
		t.Helper()
		conn, err := pgx.ConnectConfig(t.Context(), config)
		if err != nil {
			t.Fatalf("open PostgreSQL transport control (unix=%t): %v", unix, err)
		}
		t.Cleanup(func() { _ = conn.Close(context.Background()) })
		var peer verdictSocketPeer
		if err := conn.QueryRow(t.Context(), `select pg_backend_pid(), inet_client_addr() is null,
			current_database(), pg_postmaster_start_time()`).Scan(&peer.PID, &peer.Unix, &peer.Database, &peer.Started); err != nil || peer.PID <= 0 || peer.Unix != unix {
			t.Fatalf("PostgreSQL transport control (unix=%t) found %+v: %v", unix, peer, err)
		}
		return conn, peer
	}
	tcp, tcpPeer := connect(config.Copy(), false)
	unixConfig := config.Copy()
	verdictUnixSocket(unixConfig)
	unix, unixPeer := connect(unixConfig, true)
	if tcpPeer.PID == unixPeer.PID || tcpPeer.Database != unixPeer.Database || !tcpPeer.Started.Equal(unixPeer.Started) {
		t.Fatalf("transport controls did not use distinct sessions on the same PostgreSQL database: TCP=%+v Unix=%+v", tcpPeer, unixPeer)
	}
	run := func(conn *pgx.Conn) int64 {
		t.Helper()
		began := time.Now()
		for _, sql := range [...]string{"begin", "select 1", "commit"} {
			if _, err := conn.Exec(t.Context(), sql); err != nil {
				t.Fatalf("PostgreSQL transport control %s: %v", sql, err)
			}
		}
		return time.Since(began).Nanoseconds()
	}
	run(tcp)
	run(unix)
	const count = 128
	pairs := make([]verdictSocketPair, 0, count)
	for i := range count {
		var s verdictSocketPair
		s.UnixFirst = i%2 == 1
		if s.UnixFirst {
			s.UnixNS, s.TCPNS = run(unix), run(tcp)
		} else {
			s.TCPNS, s.UnixNS = run(tcp), run(unix)
		}
		pairs = append(pairs, s)
	}
	if err := tcp.Close(t.Context()); err != nil {
		t.Fatalf("close the TCP control: %v", err)
	}
	if err := unix.Close(t.Context()); err != nil {
		t.Fatalf("close the Unix control: %v", err)
	}
	out, err := os.Create(filepath.Join(dir, "verdict-reconcile-sockets.json"))
	if err != nil {
		t.Fatal(err)
	}
	data := struct {
		TCP   verdictSocketPeer   `json:"tcp"`
		Unix  verdictSocketPeer   `json:"unix"`
		Pairs []verdictSocketPair `json:"pairs"`
	}{tcpPeer, unixPeer, pairs}
	encodeErr := json.NewEncoder(out).Encode(data)
	closeErr := out.Close()
	if encodeErr != nil || closeErr != nil {
		t.Fatalf("save PostgreSQL transport comparison: encode %v, close %v", encodeErr, closeErr)
	}
	t.Logf("wrote the PostgreSQL socket comparison: pairs=%d", len(pairs))
}
