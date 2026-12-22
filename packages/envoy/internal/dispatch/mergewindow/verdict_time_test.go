package mergewindow_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// conflictEvery makes the paced worker's conflicts: two pull requests conflict where their numbers
// are equal modulo it.
const conflictEvery = 50

// pacedWorker is the conflict worker's stand-in of the verdict-time test. It answers the changes of
// two pull requests it knows the heads of conflicting where their numbers are equal modulo
// conflictEvery, and clean otherwise; once paced, it answers a request pace after it took it for
// each question the request carries, as a worker that answers its questions one at a time. Every
// push is of new work: no pair it is asked to forward-merge only merges the base, so no approval
// carries to a pushed head.
type pacedWorker struct {
	mu      sync.Mutex
	numbers map[string]int
	pace    time.Duration
}

func newPacedWorker(t *testing.T) (*pacedWorker, *conflicts.Client) {
	t.Helper()
	w := &pacedWorker{numbers: map[string]int{}}
	server := httptest.NewServer(http.HandlerFunc(w.serve))
	t.Cleanup(server.Close)
	return w, conflicts.NewClient(server.URL, server.Client())
}

// head makes head pull request number's.
func (w *pacedWorker) head(head string, number int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.numbers[head] = number
}

// paced makes each later answer of a question take pace.
func (w *pacedWorker) paced(pace time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.pace = pace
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
	pace := w.pace
	out := conflicts.Response{Answers: make([]conflicts.Answer, 0, len(req.Questions))}
	for _, q := range req.Questions {
		verdict, files := conflicts.VerdictClean, []string{}
		head, knownHead := w.numbers[q.Head]
		protected, knownProtected := w.numbers[q.Protected]
		if knownHead && knownProtected && head%conflictEvery == protected%conflictEvery {
			verdict, files = conflicts.VerdictConflict, []string{"s.txt"}
		}
		out.Answers = append(out.Answers, conflicts.Answer{Question: q, Verdict: verdict, Files: files, Method: conflicts.MethodVersion})
	}
	w.mu.Unlock()
	timer := time.NewTimer(pace * time.Duration(len(req.Questions)))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-r.Context().Done():
		return
	}
	_ = json.NewEncoder(rw).Encode(out)
}

// TestMergeWindowVerdictForEveryPullRequestDecidesWithin30Seconds: a repository whose bot mode is
// not off holds 700 open pull requests (legion held 662 on 2026-12-17), each ready, and the window
// runs as Dispatch runs it (mergewindow.Run, woken by each insert of its journal on
// MergeWindowChannel) on the real clock, with the conflict worker's stand-in answering each question
// 50 ms after the one before it. A push to one pull request, and then a change of another's issue
// results, are each decided within 30 seconds: each journal row either writes has its decided_at
// within 30 seconds of its event_at, and the decisions the pass records are of the changed facts.
// It fails where a change does not wake the window, where the window asks the worker again what it
// answered already, and where the rows are filled from the decisions before the change.
func TestMergeWindowVerdictForEveryPullRequestDecidesWithin30Seconds(t *testing.T) {
	t.Parallel()
	const (
		open        = 700
		bound       = 30 * time.Second
		perQuestion = 50 * time.Millisecond
	)
	r := newVerdictRig(t)
	worker, client := newPacedWorker(t)
	r.h.Evaluator.Worker, r.h.Evaluator.Clock, r.h.Evaluator.OnEvaluation = client, nil, nil
	r.h.Exec(`insert into projects (key, name, default_assignee) values ('ACME', 'ACME', 'alice') on conflict do nothing`)
	r.h.Exec(`insert into issues (key, project_key, number, title, status, priority, created_by, rank)
		select 'ACME-' || n, 'ACME', n, 'ACME-' || n, 'todo', 2, '{"kind":"system","id":"merge-window-test"}', lpad(n::text, 4, '0')
		from generate_series(1, $1::int) n`, open)
	r.h.Exec(`insert into design_gate_publications (issue, published_at, open, open_present)
		select 'ACME-' || n, now(), true, true from generate_series(1, $1::int) n`, open)
	began := time.Now()
	for n := 1; n <= open; n++ {
		head := fmt.Sprintf("%040x", n)
		worker.head(head, n)
		r.h.OpenLinked(n, fmt.Sprintf("ACME-%d", n), head, fmt.Sprintf("b%d", n), "main")
		r.h.Settle(n, head)
		r.h.GitHub.Edit(n, func(p *mergewindowtest.Pull) {
			p.Mergeable = mergewindow.MergeableYes
			p.Approvals = []mergewindowtest.Review{{Reviewer: "alice", Commit: head, WriteAccess: true, ID: int64(n), SubmittedAt: time.Now().UTC()}}
		})
	}
	r.h.Reconcile()
	t.Logf("opened, settled and read %d pull requests in %s", open, time.Since(began))

	ctx, cancel := context.WithCancel(context.Background())
	hub := &pglisten.Hub{Owner: "verdict-time-test", Dial: storetest.Listener(t, r.h.Store.Pool)}
	wake := hub.Wake(mergewindow.MergeWindowChannel)
	connected := make(chan struct{})
	hub.OnConnected(sync.OnceFunc(func() { close(connected) }))
	hubDone, runDone := make(chan struct{}), make(chan struct{})
	go func() { defer close(hubDone); hub.Run(ctx) }()
	testcleanup.Add(t, func() { cancel(); <-runDone; <-hubDone })
	testwait.Receive(t, "the window's listener to connect", connected)
	began = time.Now()
	go func() { defer close(runDone); mergewindow.Run(ctx, r.h.Evaluator, r.h.Store.Pool, wake) }()
	testwait.Until(t, "the window's first decision of every open pull request", func() (int, bool) {
		var decided int
		if err := r.h.Store.Pool.QueryRow(t.Context(), `select count(*) from merge_window_decisions where repo = $1`, mergewindowtest.Repo).Scan(&decided); err != nil {
			t.Fatal(err)
		}
		return decided, decided == open
	})
	t.Logf("the first decision of %d pull requests took %s", open, time.Since(began))
	worker.paced(perQuestion)

	since := journalLastID(t, r)
	pushed := fmt.Sprintf("%040x", 1_000_000+350)
	worker.head(pushed, 350)
	pushedAt := time.Now().UTC()
	r.h.Push(350, pushed)
	if err := delivery.RecordWindowEvents(t.Context(), r.h.Store.Pool, nil, r.h.CI, []string{mergewindowtest.Repo}, map[string]string{
		"kind": "pr", "action": "synchronize", "repo": mergewindowtest.Repo, "number": "350", "head_sha": pushed,
		"updated_at": pushedAt.Format(time.RFC3339Nano),
	}, nil, ""); err != nil {
		t.Fatalf("journal the push of #350: %v", err)
	}
	requireDecidedWithin(t, r, "the push of #350", since, bound)
	if head, verdict, holders := decisionOf(t, r, 350); head != pushed || verdict != "held" || holders != "50,100,150,200,250,300" {
		t.Fatalf("after the push, #350's decision is %s at %s held by %s; want it held at %s by #50 to #300", verdict, head, holders, pushed)
	}

	if _, verdict, holders := decisionOf(t, r, 51); verdict != "held" || holders != "1" {
		t.Fatalf("before #1's results failed, #51's decision is %s by %s; want held by #1", verdict, holders)
	}
	since = journalLastID(t, r)
	r.results.fail("ACME-1")
	appendIssueEvent(t, r, "ACME-1", "result.recorded")
	requireDecidedWithin(t, r, "the failed result of #1's issue", since, bound)
	if _, verdict, holders := decisionOf(t, r, 51); verdict != "free" {
		t.Fatalf("after #1's results failed, #51's decision is %s by %s; want free", verdict, holders)
	}
}

// journalLastID is the greatest id of the decision journal.
func journalLastID(t *testing.T, r *verdictRig) int64 {
	t.Helper()
	var id int64
	if err := r.h.Store.Pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from merge_window_events`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// requireDecidedWithin waits until the journal holds a row of the repository after since and a
// pass decided every such row, then fails the test unless each was decided within bound of its
// event_at.
func requireDecidedWithin(t *testing.T, r *verdictRig, what string, since int64, bound time.Duration) {
	t.Helper()
	type row struct {
		id              int64
		number          int
		kind            string
		event, decision *time.Time
	}
	read := func() []row {
		rows, err := r.h.Store.Pool.Query(t.Context(), `select id, number, kind, event_at, decided_at from merge_window_events
			where repo = $1 and id > $2 order by id`, mergewindowtest.Repo, since)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var read []row
		for rows.Next() {
			var x row
			if err := rows.Scan(&x.id, &x.number, &x.kind, &x.event, &x.decision); err != nil {
				t.Fatal(err)
			}
			read = append(read, x)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return read
	}
	journal := testwait.Until(t, "a pass to decide each journal row of "+what, func() ([]row, bool) {
		journal := read()
		for _, x := range journal {
			if x.decision == nil {
				return journal, false
			}
		}
		return journal, len(journal) > 0
	})
	for _, x := range journal {
		took := x.decision.Sub(*x.event)
		t.Logf("%s: row %d (#%d %s) decided %s after its event", what, x.id, x.number, x.kind, took)
		if took > bound {
			t.Errorf("%s: row %d (#%d %s) was decided %s after its event at %s; want within %s", what, x.id, x.number, x.kind, took, x.event.Format(time.RFC3339Nano), bound)
		}
	}
}

// decisionOf is pull request number's decision as the last pass recorded it: its head, its verdict
// and its holders' numbers, in order, comma-separated.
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
