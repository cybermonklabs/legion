//go:build testhooks

package issuestate_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// heldCaller presents one broker token through any handler, so that a call can run on a backend
// of its own and pause there at the barrier.
type heldCaller struct {
	caller *testserver.BrokerCaller
	token  string
}

func newHeldCaller(t *testing.T, rig *testserver.LegionStatusRig, answer func(jkt string) ciphertoken.Introspection) heldCaller {
	t.Helper()
	caller := testserver.NewBrokerCaller(t)
	token := "token." + caller.Jkt
	rig.Broker.Says(token, answer(caller.Jkt))
	return heldCaller{caller: caller, token: token}
}

func provenSessionAnswer(session string) func(string) ciphertoken.Introspection {
	return func(jkt string) ciphertoken.Introspection {
		answer := apitest.LiveNamedToken(jkt)
		answer.Session = session
		return answer
	}
}

func (c heldCaller) send(t *testing.T, handler http.Handler, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, c.caller.Presenting(t, method, path, c.token, body))
	return response
}

// heldCancellation is one row's tree: the child under the old parent, whose architect cancels it;
// another root with an architect of its own, and an unrelated child under it.
type heldCancellation struct {
	rig                     *testserver.LegionStatusRig
	oldParent, newParent    string
	child, unrelated        string
	oldArchitect, architect heldCaller
	daemon                  heldCaller
}

// disposedBarrier pauses one backend's call between Dispatch's admission of a reasoned
// cancellation and the transaction that commits it. The admission (core.PrepareIssueClose) judges
// the cancellation against the parent the child has then: it reads the close request under its
// request_id (issue_close_requests), and then the caller's authority over the child
// (issue_role_session_holders). The barrier holds the backend at the first transaction it begins
// after that read ends, before the write takes any lock, so a change made there commits before
// the cancellation's own transaction starts.
type disposedBarrier struct {
	mu                 sync.Mutex
	readHeld, disposed bool
	fired              bool
	reached, resumed   chan struct{}
	resume             func()
}

type barrierStatement struct{}

func newDisposedBarrier() *disposedBarrier {
	b := &disposedBarrier{reached: make(chan struct{}), resumed: make(chan struct{})}
	b.resume = sync.OnceFunc(func() { close(b.resumed) })
	return b
}

func (b *disposedBarrier) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	statement := strings.ToLower(strings.TrimSpace(data.SQL))
	b.mu.Lock()
	if strings.Contains(statement, "from issue_close_requests") && strings.Contains(statement, "request_id = $2") {
		b.readHeld = true
	}
	pause := b.disposed && !b.fired && strings.HasPrefix(statement, "begin")
	if pause {
		b.fired = true
	}
	b.mu.Unlock()
	if pause {
		close(b.reached)
		<-b.resumed
	}
	return context.WithValue(ctx, barrierStatement{}, statement)
}

func (b *disposedBarrier) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	statement, _ := ctx.Value(barrierStatement{}).(string)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.readHeld && data.Err == nil && strings.Contains(statement, "issue_role_session_holders") {
		b.disposed = true
	}
}

// cancellationAtTheBarrier starts the call on a backend of its own and returns once that backend
// waits at the barrier: the cancellation has passed its admission and has not begun its commit.
func cancellationAtTheBarrier(t *testing.T, rig *testserver.LegionStatusRig, send func(handler http.Handler) *httptest.ResponseRecorder,
) (*disposedBarrier, <-chan *httptest.ResponseRecorder) {
	t.Helper()
	barrier := newDisposedBarrier()
	t.Cleanup(barrier.resume)
	config := rig.Database.Pool.Config()
	config.ConnConfig.Tracer = barrier
	_, handler, _ := testserver.OneConnectionServerOn(t, rig.Deps, config)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- send(handler) }()
	reached := make(chan bool, 1)
	go func() {
		select {
		case <-barrier.reached:
			reached <- true
		case answer := <-answered:
			answered <- answer
			reached <- false
		}
	}()
	if !testwait.Receive(t, "the cancellation at the barrier between its admission and its commit", reached) {
		answer := <-answered
		t.Fatalf("the cancellation answered %d %s without reaching the barrier between its admission and its commit", answer.Code, answer.Body)
	}
	return barrier, answered
}

func closeEventsOf(t *testing.T, rig *testserver.LegionStatusRig, key string) (closed, records int) {
	t.Helper()
	if err := rig.Database.Pool.QueryRow(t.Context(), `select
		(select count(*) from events where issue_key = $1 and type = 'issue.closed'),
		(select count(*) from issue_close_requests where issue_key = $1)`, key).Scan(&closed, &records); err != nil {
		t.Fatalf("count the closes of %s: %v", key, err)
	}
	return closed, records
}

// TestACancellationHeldBeforeItsCommitIsJudgedByTheChildAsItStandsThen: a parent architect's
// remedy for a failing child is to stop it, and a reasoned cancellation (POST
// /api/v2/issues/{key}/close with a reason) is the stop that carries a request identity. Each row
// pauses the old parent's architect's cancellation after its admission, which judged it against
// the parent the child had then, and before its transaction begins. At that barrier the row
// changes the child's parent, replaces the old parent's architect, or has the daemon publish a
// new architect session on the child (the child's architect started again), and then lets the
// cancellation go on to its commit. In each changed row the cancellation changes nothing: the
// child stays open, with no issue.closed event, and the same request sent again gets the same
// refusal. A replaced architect leaves the child's revision as it was, so only the judgment at
// commit can refuse it. The control row changes nothing at the barrier: the same cancellation
// closes the child once, and its retry answers the first close record without a second close.
// After the move, the old parent's architect can neither park nor cancel the child, nor the
// unrelated child under the new parent, while the new parent's architect parks the moved child.
func TestACancellationHeldBeforeItsCommitIsJudgedByTheChildAsItStandsThen(t *testing.T) {
	t.Parallel()
	rig := testserver.ChildStatusRig(t)
	daemon := newHeldCaller(t, rig, testserver.LiveDaemonToken)
	tree := func(t *testing.T) heldCancellation {
		t.Helper()
		f := heldCancellation{rig: rig, daemon: daemon}
		oldSession, newSession := "ses-old-parent-architect-"+uuid.NewString()[:8], "ses-new-parent-architect-"+uuid.NewString()[:8]
		f.oldParent = rig.Issue(t, []string{"legion"}, "", "in_progress")
		rig.PublishRoles(t, f.oldParent, testserver.ArchitectOf(oldSession))
		f.newParent = rig.Issue(t, []string{"legion"}, "", "in_progress")
		rig.PublishRoles(t, f.newParent, testserver.ArchitectOf(newSession))
		f.child = rig.Issue(t, nil, f.oldParent, "in_progress")
		f.unrelated = rig.Issue(t, nil, f.newParent, "in_progress")
		f.oldArchitect = newHeldCaller(t, rig, provenSessionAnswer(oldSession))
		f.architect = newHeldCaller(t, rig, provenSessionAnswer(newSession))
		return f
	}
	const reason = "The child's architect has failed every launch; cancel the child."
	for _, row := range []struct {
		name   string
		change func(t *testing.T, f heldCancellation) *httptest.ResponseRecorder
		// refusal: the code the cancellation and its retry answer; nil for the control.
		refusal *apicode.Code
		// recorded: Dispatch keeps the refusal under the request, so the retry answers it byte for byte.
		recorded bool
	}{
		{name: "the child moves under another parent", refusal: &apicode.CloseCallerForbidden,
			change: func(t *testing.T, f heldCancellation) *httptest.ResponseRecorder {
				return rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+f.child, map[string]any{"parent": f.newParent})
			}},
		{name: "the old parent's architect is replaced", refusal: &apicode.CloseCallerForbidden,
			change: func(t *testing.T, f heldCancellation) *httptest.ResponseRecorder {
				return f.daemon.send(t, rig.Handler, http.MethodPut, "/api/v2/issues/"+f.oldParent+"/role-holder-set",
					map[string]any{"holders": []any{testserver.ArchitectOf("ses-replacement-architect")}})
			}},
		{name: "the child's architect starts again", refusal: &apicode.CloseRevisionStale, recorded: true,
			change: func(t *testing.T, f heldCancellation) *httptest.ResponseRecorder {
				return f.daemon.send(t, rig.Handler, http.MethodPut, "/api/v2/issues/"+f.child+"/role-holder-set",
					map[string]any{"holders": []any{testserver.ArchitectOf("ses-child-architect-again")}})
			}},
		{name: "control: nothing changes at the barrier"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := tree(t)
			revision := rig.LastSeqOf(t, f.child)
			path := "/api/v2/issues/" + f.child + "/close"
			body := map[string]any{"request_id": uuid.NewString(), "expected_revision": revision, "reason": reason}
			cancel := func(handler http.Handler) *httptest.ResponseRecorder {
				return f.oldArchitect.send(t, handler, http.MethodPost, path, body)
			}

			barrier, held := cancellationAtTheBarrier(t, rig, cancel)
			if row.change != nil {
				apitest.RequireTaken(t, "the change at the barrier", row.change(t, f), http.StatusOK)
			}
			barrier.resume()
			first := testwait.Receive(t, "the old parent's architect's cancellation", held)
			retry := cancel(rig.Handler)
			closed, records := closeEventsOf(t, rig, f.child)

			if row.refusal == nil {
				testserver.WantClosed(t, first, core.CloseOutcomeClosedForTest)
				if !sameCloseRecord(retry, first) {
					t.Fatalf("the retry of the cancellation answered %d %s, want the first close record %s", retry.Code, retry.Body, first.Body)
				}
				if status := rig.IssueStatus(t, f.child); status != "done" || closed != 1 || records != 1 {
					t.Fatalf("after the cancellation and its retry %s is %s with %d issue.closed events and %d close records, want done, closed once, one record",
						f.child, status, closed, records)
				}
				return
			}
			if row.recorded {
				testserver.WantCloseRefused(t, first, *row.refusal)
			} else {
				testserver.WantCloseError(t, first, *row.refusal)
			}
			if !sameCloseRecord(retry, first) {
				t.Fatalf("the retry of the stale cancellation answered %d %s, want its first answer %d %s", retry.Code, retry.Body, first.Code, first.Body)
			}
			wantRecords := 0
			if row.recorded {
				wantRecords = 1
			}
			if status := rig.IssueStatus(t, f.child); status != "in_progress" || closed != 0 || records != wantRecords {
				t.Fatalf("after the stale cancellation and its retry %s is %s with %d issue.closed events and %d close records, want in_progress, never closed, %d records",
					f.child, status, closed, records, wantRecords)
			}
			if moved := rig.LastSeqOf(t, f.child); row.name == "the old parent's architect is replaced" && moved != revision {
				t.Fatalf("the replaced architect moved %s from revision %d to %d, want it unmoved: the row must leave the expected revision current", f.child, revision, moved)
			} else if row.recorded && moved == revision {
				t.Fatalf("the new architect session on %s left its revision at %d, want it moved: the row's own premise", f.child, revision)
			}
			if row.name != "the child moves under another parent" {
				return
			}

			park := map[string]any{"status": "backlog"}
			for _, key := range []string{f.child, f.unrelated} {
				refused := f.oldArchitect.send(t, rig.Handler, http.MethodPatch, "/api/v2/issues/"+key, park)
				if refused.Code != http.StatusForbidden || apitest.DecodeBody[apitest.RefusalAnswer](t, refused).Code != "STATUS_WRITE_NOT_PERMITTED" {
					t.Fatalf("the old parent's architect's park of %s answered %d %s, want 403 STATUS_WRITE_NOT_PERMITTED", key, refused.Code, refused.Body)
				}
			}
			testserver.WantCloseError(t, f.oldArchitect.send(t, rig.Handler, http.MethodPost, "/api/v2/issues/"+f.unrelated+"/close", map[string]any{
				"request_id": uuid.NewString(), "expected_revision": rig.LastSeqOf(t, f.unrelated), "reason": reason,
			}), apicode.CloseCallerForbidden)
			for _, key := range []string{f.child, f.unrelated} {
				if status := rig.IssueStatus(t, key); status != "in_progress" {
					t.Fatalf("after the old parent's architect's refused stops %s is %s, want in_progress", key, status)
				}
			}
			apitest.RequireTaken(t, "the new parent's architect parks the moved child",
				f.architect.send(t, rig.Handler, http.MethodPatch, "/api/v2/issues/"+f.child, park), http.StatusOK)
			if status := rig.IssueStatus(t, f.child); status != "backlog" {
				t.Fatalf("after the new parent's architect's park %s is %s, want backlog", f.child, status)
			}
		})
	}
}
