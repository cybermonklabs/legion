package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// A run report write (mutateRunReportPrepared) makes its GitHub reads with no transaction of its
// own open and with the issue's owner lock free: the launch's default-branch read (its
// prepare, prepareTaskLaunchHead) before the first transaction begins, and the identity read
// (readRunReportPull) between the first transaction's rollback and the retry. The retry
// (commitRunReport's second attempt) commits the placement on the head the prepare read,
// although GitHub's head moved after that read, and it reads the head no second time.
//
// How the test sees the request's transaction state: the tour's database pool runs a query
// tracer (newRouteTourTracing), so the tracer sees every statement the server sends on its own
// pool. The test marks the one request it watches through that request's context. After each
// statement of the marked request, the tracer reads the connection's transaction status from
// Postgres's ReadyForQuery answer (pgconn's TxStatus, idle 'I' or not). A connection outside
// idle stays on the trace's open list until a statement returns it to idle. The GitHub
// stand-in is reached on the request's own call chain, which waits for the stand-in's answer.
// So when the stand-in appends its call to the same list, the open list is the request's state
// at the moment of that call. The stand-in also tries the issue's owner lock from another
// connection, as TestTaskLaunchPinsDefaultBranchHead does, so a call made while the request
// holds the lock shows on its own too. The request path makes no other outbound call: its
// events go to the in-process event broker (s.publish) after commitRunReport returns.
func TestARunReportCommitsAgainstThePreparedHeadWithNoOutsideCallInsideTheTransaction(t *testing.T) {
	t.Parallel()
	const (
		preparedHead = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
		movedHead    = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
	)
	repositoryRoute := "GET /repos/" + settlementRepo
	branchRoute := repositoryRoute + "/git/ref/heads/main"
	pullRoute := fmt.Sprintf("%s/pulls/%d", repositoryRoute, settlementPull)

	trace := &preparedHeadTrace{open: map[*pgx.Conn]bool{}}
	tour := newRouteTourTracing(t, trace)
	issue := tour.issue(t)
	rig := taskWorkflowRig{routeTour: tour, issue: issue, daemon: outageByItsDaemon(t, tour, legionProjectOf(issue.Key), nil).As}
	rig.serveTaskPullIdentity(settlementRepo, settlementPull)
	var branchReads atomic.Int32
	rig.github.answer(http.MethodGet, "/repos/"+settlementRepo+"/git/ref/heads/main", func(w http.ResponseWriter, _ *http.Request) {
		// GitHub's head moves as soon as the prepare has read it.
		head := movedHead
		if branchReads.Add(1) == 1 {
			head = preparedHead
		}
		_, _ = fmt.Fprintf(w, `{"ref":"refs/heads/main","object":{"type":"commit","sha":%q}}`, head)
	})
	trace.watch(rig.github, rig.database.Pool, store.IssueOwner(issue.Key))
	setDefaultRepository(t, rig.handler, legionProjectOf(issue.Key), settlementRepo)
	rig.setPlan(t, map[string]any{"id": "build", "role": "implementer", "workspace": "worktree"})
	team := uuid.NewString()
	attempt := rig.take(t, "build", team)
	worker := rig.worker(t, "session-prepared-head")
	repositoryID, pullID := testPullIDs(settlementRepo, settlementPull)
	want := report.Placement{Workspace: "worktree", PlaceKey: issue.Key + "/default/build", Repository: settlementRepo,
		Revision: preparedHead, RepositoryID: repositoryID}
	storedPlacement := func(when string) {
		t.Helper()
		stored, err := workflowstore.ReadRunLaunch(t.Context(), rig.database.Pool, issue.Key, attempt, 1)
		if err != nil {
			t.Fatalf("read the stored launch %s: %v", when, err)
		}
		if stored.Placement == nil || *stored.Placement != want {
			t.Errorf("(b) %s the stored placement is %+v, want %+v on the head the prepare read", when, stored.Placement, want)
		}
	}

	// The launch: its body names a team run and no revision or pull request, so the prepare
	// reads the default branch's head. The task produces work, so the first transaction asks
	// for the repository's identity (anchorTaskPlacement) and the write retries once.
	launch := report.Binding{BindingID: uuid.NewString(), TeamRun: team, Session: worker.Token,
		ReadinessRevision: rig.launchRevision(t, attempt)}
	answer, launched := trace.serve(rig, rig.requestFor(t, http.MethodPut, "/runs/"+attempt+"/launches/1", rig.daemon, launch))
	confirmation := decodeBody[report.Confirmation](t, wantStatus(t, "confirm the launch on the default branch's head", answer, http.StatusOK))
	requireCallsOutsideTransactions(t, "the launch", launched)
	if confirmation.Placement == nil || *confirmation.Placement != want {
		t.Errorf("(b) the launch confirmed placement %+v, want %+v on the head the prepare read", confirmation.Placement, want)
	}
	storedPlacement("after the launch")
	// (c) One head read before the first transaction; the first transaction rolls back for
	// the identity read; the retry commits with no second head read.
	requireTraceShape(t, "the launch", launched, []string{repositoryRoute, branchRoute, pullRoute}, []string{
		"open begin isolation level repeatable read read only", "close commit",
		"github " + repositoryRoute, "github " + branchRoute,
		"open begin", "close rollback",
		"github " + repositoryRoute,
		"open begin", "close commit",
	})
	if reads := branchReads.Load(); reads != 1 {
		t.Errorf("(c) the launch read the default branch's head %d times, want once, before its first transaction", reads)
	}

	// The run report: it names a pull request whose identity Dispatch has not stored, so its
	// first transaction rolls back for the identity read and the write retries once.
	facts := report.Facts{Summary: "Built on the prepared head", Commit: taskWorkflowHead, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: settlementRepo, Number: settlementPull, RepositoryID: repositoryID, PullID: pullID}}
	answer, reported := trace.serve(rig, rig.requestFor(t, http.MethodPut, "/runs/"+attempt+"/report", worker,
		report.Submission{Launch: 1, BindingID: launch.BindingID, Facts: facts}))
	receipt := decodeBody[report.Receipt](t, wantStatus(t, "accept the run report", answer, http.StatusOK))
	requireCallsOutsideTransactions(t, "the run report", reported)
	requireTraceShape(t, "the run report", reported, []string{repositoryRoute, branchRoute, pullRoute}, []string{
		"open begin", "close rollback",
		"github " + pullRoute,
		"open begin", "close commit",
	})
	var savedRepositoryID, savedPullID int64
	if err := rig.database.Pool.QueryRow(t.Context(), `select coalesce(pull_repository_id, 0), coalesce(pull_request_id, 0)
		from workflow_run_reports where id = $1 and issue_key = $2 and run_id = $3 and launch = 1`,
		receipt.ID, issue.Key, attempt).Scan(&savedRepositoryID, &savedPullID); err != nil {
		t.Fatalf("read the stored run report %s: %v", receipt.ID, err)
	}
	if receipt.Status != report.Accepted || savedRepositoryID != repositoryID || savedPullID != pullID {
		t.Errorf("the run report %s is %q with pull identity (%d,%d), want accepted with the identity the retry read (%d,%d)",
			receipt.ID, receipt.Status, savedRepositoryID, savedPullID, repositoryID, pullID)
	}
	storedPlacement("after the run report")
	if reads := branchReads.Load(); reads != 1 {
		t.Errorf("(c) the default branch's head was read %d times by the end, want the launch's one read", reads)
	}
}

type preparedHeadMark struct{}

type preparedHeadStatement struct{}

type preparedHeadEvent struct {
	kind     string // "open" or "close" for a transaction of the marked request, "github" for a call
	text     string // the statement that opened or closed the transaction, or the call's route
	held     int    // for a call: the marked request's transactions open at that moment
	lockFree bool   // for a call: whether a try-lock from another connection took the issue's owner lock
}

func (event preparedHeadEvent) String() string {
	if event.kind == "github" {
		return fmt.Sprintf("github %s (held %d, lock free %t)", event.text, event.held, event.lockFree)
	}
	return event.kind + " " + event.text
}

// preparedHeadTrace keeps, on one list in the order they happen, the transactions of the
// request the test marks and the GitHub calls the stand-in answers.
type preparedHeadTrace struct {
	mu     sync.Mutex
	open   map[*pgx.Conn]bool
	events []preparedHeadEvent
}

func (trace *preparedHeadTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, preparedHeadStatement{}, data.SQL)
}

func (trace *preparedHeadTrace) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, _ pgx.TraceQueryEndData) {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	was := trace.open[conn]
	if !was && ctx.Value(preparedHeadMark{}) != trace {
		return
	}
	now := conn.PgConn().TxStatus() != 'I'
	if now == was {
		return
	}
	statement, _ := ctx.Value(preparedHeadStatement{}).(string)
	kind := "close"
	if now {
		kind = "open"
		trace.open[conn] = true
	} else {
		delete(trace.open, conn)
	}
	trace.events = append(trace.events, preparedHeadEvent{kind: kind, text: statement})
}

// watch records each route the GitHub stand-in answers when it is called.
func (trace *preparedHeadTrace) watch(github *tourGitHub, pool *store.Pool, owner store.Owner) {
	github.mu.Lock()
	defer github.mu.Unlock()
	for route, answer := range github.answers {
		github.answers[route] = func(w http.ResponseWriter, r *http.Request) {
			taken, err := store.TryLockOwners(r.Context(), pool, owner)
			free := err == nil && slices.Equal(taken, []store.Owner{owner})
			trace.mu.Lock()
			trace.events = append(trace.events, preparedHeadEvent{kind: "github", text: route, held: len(trace.open), lockFree: free})
			trace.mu.Unlock()
			answer(w, r)
		}
	}
}

// serve sends the request marked, and answers its response and what the trace saw meanwhile.
func (trace *preparedHeadTrace) serve(rig taskWorkflowRig, request *http.Request) (*httptest.ResponseRecorder, []preparedHeadEvent) {
	trace.mu.Lock()
	from := len(trace.events)
	trace.mu.Unlock()
	response := rig.serve(request.WithContext(context.WithValue(request.Context(), preparedHeadMark{}, trace)))
	trace.mu.Lock()
	defer trace.mu.Unlock()
	if len(trace.open) != 0 {
		trace.events = append(trace.events, preparedHeadEvent{kind: "open", text: fmt.Sprintf("%d transaction(s) left open", len(trace.open))})
	}
	return response, slices.Clone(trace.events[from:])
}

func requireCallsOutsideTransactions(t *testing.T, what string, events []preparedHeadEvent) {
	t.Helper()
	t.Logf("the trace of %s: %v", what, events)
	var opened, calls int
	for _, event := range events {
		switch event.kind {
		case "open":
			opened++
		case "github":
			calls++
			if event.held != 0 || !event.lockFree {
				t.Errorf("(a) %s called GitHub %s while it held %d transaction(s), issue lock free %t; want every call outside the transaction",
					what, event.text, event.held, event.lockFree)
			}
		}
	}
	if opened == 0 || calls == 0 {
		t.Errorf("(a) UNKNOWN: the trace of %s holds %d transaction(s) and %d GitHub call(s), so it cannot place the calls: %v",
			what, opened, calls, events)
	}
}

// requireTraceShape compares the request's transactions and its calls to the routes named with
// the order wanted. Installation token calls are left out: the client may reuse its token.
func requireTraceShape(t *testing.T, what string, events []preparedHeadEvent, routes []string, want []string) {
	t.Helper()
	var got []string
	for _, event := range events {
		if event.kind != "github" {
			got = append(got, event.kind+" "+event.text)
		} else if slices.Contains(routes, event.text) {
			got = append(got, "github "+event.text)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("(c) %s ran\n\t%s\nwant\n\t%s\nwhole trace: %v", what, strings.Join(got, "\n\t"), strings.Join(want, "\n\t"), events)
	}
}
