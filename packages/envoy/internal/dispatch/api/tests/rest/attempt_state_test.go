//go:build testhooks

package rest_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func refuseOneCommit(t *testing.T, served *api.ServerForTest, target string, between func()) func() []core.WriteAttemptTraceForTest {
	t.Helper()
	attempts := testserver.RefuseCommits(served, target, 1)
	api.SetServerWriteAttemptWaitForTest(served, func() time.Duration {
		api.SetServerWriteAttemptWaitForTest(served, nil)
		attempts()
		between()
		return 0
	})
	return func() []core.WriteAttemptTraceForTest {
		ran := attempts()
		refused := slices.IndexFunc(ran, func(attempt core.WriteAttemptTraceForTest) bool { return attempt.CaseID != "" })
		if refused < 0 {
			t.Fatalf("no commit of %s was refused, so no attempt followed one: %+v", target, ran)
		}
		request := ran[refused].RequestID
		return slices.DeleteFunc(ran, func(attempt core.WriteAttemptTraceForTest) bool { return attempt.RequestID != request })
	}
}

func TestAWriteThatRunsAgainIntoAFullQueueIsToldToTryAgain(t *testing.T) {
	t.Parallel()
	process := newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)
	(*api.ServerConflictHookForTest(process.served)) = &core.WriteConflictHookForTest{}
	limits := process.store.Pool.TurnLimits()
	limits.Requests = 1
	process.store.Pool.SetTurnLimitsForTest(limits)
	turnProject(t, process.handler, "TEST")
	busy := turnIssue(t, process.handler, "TEST", "Busy", "alpha\n").Key
	write := turnComment(busy, "the comment that runs again")
	write.key = "runs-again-into-a-full-queue"
	refused, next := make(chan struct{}), make(chan struct{})
	runAgain := sync.OnceFunc(func() { close(next) })
	attempts := refuseOneCommit(t, process.served, http.MethodPost+" "+write.target, func() {
		close(refused)
		<-next
	})
	again := process.send(t, write)
	testcleanup.Add(t, runAgain)
	testwait.Receive(t, "Postgres to refuse the commit of the first run", refused)

	holder := process.sendHeld(t, turnComment(busy, "the comment that holds the issue"))
	behind := process.sendAll(t, turnRequests(2, func(i int) turnRequest { return turnComment(busy, fmt.Sprintf("comment %d", i)) }))
	testwait.Until(t, "one comment to fill the queue and the other to be refused (where each stood)", func() (turnCount, bool) {
		count := process.count(t, behind)
		return count, count.Answered == 1 && count.InMemory == 1
	})
	waiting := slices.DeleteFunc(behind, (*turnCall).answered)
	runAgain()
	testwait.Receive(t, "the second run to be refused", again.done)
	body := again.response.Body
	if code := apitest.RefusalCode(body.Bytes()); again.response.Code != http.StatusTooManyRequests || code != "EDIT_QUEUE_FULL" || !strings.Contains(body.String(), "issue "+busy) {
		t.Errorf("%s answered %s, want 429 EDIT_QUEUE_FULL with a text that names issue %s", again.name, again.answer(), busy)
	}
	if ran := attempts(); len(ran) != 2 || ran[1].Status != http.StatusTooManyRequests {
		t.Errorf("%s ran as %+v, want two runs, the second refused with 429", again.name, ran)
	}
	if stored := apitest.CommentsNamed(t, process.seen, busy, again.name); stored != 0 {
		t.Errorf("the refused comment is stored %d times", stored)
	}
	holder.holds.release()
	requireTurnsSucceed(t, append(waiting, holder)...)
	requireTurnsSucceed(t, process.send(t, write))
	if stored := apitest.CommentsNamed(t, process.seen, busy, again.name); stored != 1 {
		t.Errorf("the comment sent again is stored %d times, want once", stored)
	}
}

func TestAReasonedCloseWhoseCommitIsRefusedAnswersOnlyWhatItStored(t *testing.T) {
	t.Parallel()
	for _, refused := range []struct {
		name    string
		attempt int
		ran     int
		stored  int64
	}{
		{"once", 1, 2, 1},
		{"at each attempt", 0, 3, 0},
	} {
		t.Run(refused.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.ChildStatusRig(t)
			parent := rig.Issue(t, []string{"legion"}, "", "in_progress")
			rig.PublishRoles(t, parent, testserver.ArchitectOf(apitest.ChildStatusArchitect))
			managing := rig.ProvenSession(t, apitest.ChildStatusArchitect)
			child := rig.Issue(t, nil, parent, "todo")
			path := "/api/v2/issues/" + child + "/close"
			(*api.ServerConflictHookForTest(rig.Served)) = &core.WriteConflictHookForTest{}
			attempts := testserver.RefuseCommits(rig.Served, http.MethodPost+" "+path, refused.attempt)
			request := uuid.NewString()

			response := managing.Send(t, http.MethodPost, path, map[string]any{
				"request_id": request, "expected_revision": apitest.IssueLastSeq(t, rig.Database, child), "reason": "The child will not deliver its work.",
			})

			if ran := attempts(); len(ran) != refused.ran {
				t.Errorf("the close ran %d times, want %d: %+v", len(ran), refused.ran, ran)
			}
			if refused.stored == 0 {
				testserver.RequireWriteConflict(t, response, "")
			} else if record := testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest); record.RequestID != request {
				t.Errorf("the close answered the record of request %s, want %s", record.RequestID, request)
			}
			for what, count := range map[string]int64{
				"closed issues": apitest.CountRows(t, rig.Database, `select count(*) from issues where key = $1 and status = 'done'`, child),
				"close records": apitest.CountRows(t, rig.Database, `select count(*) from issue_close_requests
					where issue_key = $1 and request_id::text = $2 and outcome = 'closed'`, child, request),
				"cancelling close events": apitest.CountRows(t, rig.Database, `select count(*) from events
					where issue_key = $1 and type = 'issue.closed' and payload->'close'->>'disposition' = 'cancelled'`, child),
			} {
				if count != refused.stored {
					t.Errorf("the close left %d %s, want %d", count, what, refused.stored)
				}
			}
		})
	}
}

func TestACloseRunsAgainOnlyWhenItsGitHubLookupEnded(t *testing.T) {
	t.Parallel()
	for _, lookup := range []struct {
		name            string
		ended           bool
		status, records int
		ran             int
	}{
		{"a lookup that still runs", false, http.StatusInternalServerError, 0, 1},
		{"a lookup that ended", true, http.StatusConflict, 1, 2},
	} {
		t.Run(lookup.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewCloseRig(t, "VCLU")
			rig.ApproveVerification(t, apitest.CiCheckBlock("k1", apitest.CiCheckKept))
			rig.ProtectedMerge(t, 70)
			looked, release := make(chan struct{}, 8), make(chan struct{})
			end := sync.OnceFunc(func() { close(release) })
			defer end()
			options := testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseRepo: true}, nil, "main",
				func(string, string) (int, string) { return http.StatusOK, "diverged" },
				apitest.GitHubRoute{Pattern: "GET /repos/" + apitest.CloseRepo + "/installation", Handler: func(w http.ResponseWriter, _ *http.Request) {
					looked <- struct{}{}
					<-release
					fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read"}}`)
				}})
			client, err := githubapp.New(options.App, options.GithubAPIBase)
			if err != nil {
				t.Fatal(err)
			}
			api.ServerDepsForTest(rig.Served).GitHub, api.ServerDepsForTest(rig.Served).StagedCI = client, true
			(*api.ServerConflictHookForTest(rig.Served)) = &core.WriteConflictHookForTest{}
			bounds := testserver.HoldCIReadBounds(t, rig.Served)
			attempts := testserver.RefuseCommits(rig.Served, http.MethodPost+" /api/v2/issues/"+rig.Issue+"/close", 1)
			revision, answered := rig.Revision(t), make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- rig.Close(t, testserver.TourPerson("alice"), uuid.NewString(), revision) }()
			testwait.Receive(t, "the close's installation lookup", looked)
			if lookup.ended {
				end()
			} else {
				bounds.Expire(t)
			}

			response := testwait.Receive(t, "the close to answer", answered)
			if ran := attempts(); len(ran) != lookup.ran || response.Code != lookup.status || rig.CloseRecords(t) != lookup.records {
				t.Errorf("the close ran %d times, left %d records and answered %d %s, want %d runs, %d records and %d: %+v",
					len(ran), rig.CloseRecords(t), response.Code, response.Body, lookup.ran, lookup.records, lookup.status, ran)
			}
		})
	}
}

type lingeringEmbedder struct {
	apitest.FakeEmbedder
	lingers atomic.Bool
	release chan struct{}
}

func (e *lingeringEmbedder) Embed(ctx context.Context, texts []string, kind embed.InputType) ([][]float32, error) {
	if kind == embed.InputQuery && e.lingers.CompareAndSwap(true, false) {
		<-ctx.Done()
		<-e.release
		return nil, ctx.Err()
	}
	return e.FakeEmbedder.Embed(ctx, texts, kind)
}

func TestACreateRunsAgainWhileTheEmbeddingItEndedStillReturns(t *testing.T) {
	t.Parallel()
	embedder := &lingeringEmbedder{release: make(chan struct{})}
	defer close(embedder.release)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{TestHooks: true, Embedder: embedder})
	testserver.CreateTestIssue(t, handler, "EMBA", "Survey the northern dock")
	attempts := testserver.RefuseCommits(served, http.MethodPost+" /api/v1/issues", 1)
	embedder.lingers.Store(true)
	const title = "Spring timetable of the ferry"
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "EMBA", "title": title, "spec": "The ferry sails at eight.", "force": true}, "alice")
	if ran := attempts(); len(ran) != 2 || response.Code != http.StatusCreated {
		t.Errorf("the create ran %d times and answered %d %s, want 2 and 201: %+v", len(ran), response.Code, response.Body, ran)
	}
	if stored := apitest.CountRows(t, database, `select count(*) from issues where title = $1`, title); stored != 1 {
		t.Errorf("%d issues are stored, want 1", stored)
	}
}

func TestACommandRowRefusedAfterAConflictKeepsNoEffect(t *testing.T) {
	t.Parallel()
	w := testserver.NewHookedCommandWitness(t)
	parent := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
	const title = "Spring timetable of the northern dock"
	path, client := w.Propose(t, "Create the dock's timetable", apitest.CommandCall(t, http.MethodPost, "/api/v2/issues",
		map[string]any{"project": apitest.CommandWitnessProject, "title": title}))
	plan := w.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "approve the create", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	run, step := apitest.ClaimCommandRows(t, client, plan.Run, []int{0})

	attempts := refuseOneCommit(t, w.Server, http.MethodPost+" /api/v2/issues", func() {})
	row := run.Rows[0]
	call := func() (agentwire.CallAnswer, error) {
		return client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
			Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
	}
	_, err := call()
	apitest.RequireAgentCode(t, err, apicode.AgentCallFailed.FrameName())
	if ran := attempts(); len(ran) != 1 {
		t.Fatalf("the first try of the create ran %d times, want once: %+v", len(ran), ran)
	}
	other := w.NewChild(t, title, parent)
	result, err := call()
	if err != nil || result.Status != http.StatusConflict {
		t.Fatalf("the create, whose title another person took after its first try, answered %d %s, %v, want 409", result.Status, result.Body, err)
	}
	landings, err := goingplan.Landings(t.Context(), w.Db.Pool, plan.Run)
	if err != nil || len(landings) != 1 {
		t.Fatalf("the run landed %+v, %v, want its one failed row", landings, err)
	}
	if effect := landings[0].Effect; effect != nil {
		t.Errorf("the failed row keeps the effect %+v of an attempt that was rolled back", effect)
	}
	if err := client.End(t.Context(), agentwire.EndRequest{Run: run.ID, LeaseToken: run.LeaseToken, State: agentwire.StateDone}); err != nil {
		t.Fatal(err)
	}

	before := apitest.IssueLastSeq(t, w.Db, other)
	res := apitest.ReverseCommand(w.Alice, path)
	apitest.RequireCommandStatus(t, "undo the run", res, http.StatusOK)
	if undo := apitest.DecodeBody[goingplan.Undo](t, res); len(undo.Lines) != 0 {
		t.Errorf("the undo of a run that changed nothing names the rows %+v", undo.Lines)
	}
	if after := apitest.IssueLastSeq(t, w.Db, other); after != before {
		t.Errorf("the undo changed %s, which another person created: its sequence went from %v to %v", other, before, after)
	}
}

func TestAnUndoNamesWhatItsLastAttemptDidToASuggestion(t *testing.T) {
	t.Parallel()
	f := testserver.SeedCommandDocument(t, testserver.NewHookedCommandWitness(t))
	plan := f.ApproveDocument(t, testserver.CommandDocumentWords, f.SuggestChange(t), 0)
	id := f.RequireOpenRevision(t)
	path := "/api/v2/comments/" + id + "/state"
	set := func(state string) {
		t.Helper()
		apitest.RequireCommandStatus(t, "set the suggestion "+state, apitest.DispatchRequest(t, f.Bob, http.MethodPut, path, map[string]string{"state": state}, ""), http.StatusOK)
	}
	set("resolved")
	attempts := refuseOneCommit(t, f.Server, http.MethodPut+" "+path, func() { set("open") })

	res := apitest.ReverseCommand(f.Alice, apitest.CommandBarRuns+"/"+plan.Run)

	apitest.RequireCommandStatus(t, "undo the run", res, http.StatusOK)
	if ran := attempts(); len(ran) != 1 {
		t.Fatalf("the refused try of the rejection ran %d times, want once, as the Undo sends it again itself: %+v", len(ran), ran)
	}
	if suggestion := f.ReadSuggestion(t, id).Suggestion; suggestion == nil || suggestion.Accepted == nil || *suggestion.Accepted {
		t.Fatalf("the undo left the reopened suggestion %+v, want it rejected", suggestion)
	}
	want := []goingplan.UndoField{apigoing.UndoneGoingFieldForTest("anchor"), apigoing.UndoneGoingFieldForTest("body"), apigoing.UndoneGoingFieldForTest("suggestion"),
		{Field: "comment", Beside: true, Message: "rejected; the suggestion stays in the conversation as rejected"}}
	if undo := apitest.DecodeBody[goingplan.Undo](t, res); len(undo.Lines) != 1 || !slices.Equal(undo.Lines[0].Fields, want) {
		t.Errorf("the undo names %+v, want the fields of the suggestion reversed and the comment kept as rejected: %s", undo.Lines, res.Body)
	}
}

func TestAReversalWhoseCallerLeftStopsAtItsConflict(t *testing.T) {
	t.Parallel()
	w := testserver.NewHookedCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Unpublished chart")
	path, client := w.Propose(t, "Publish the title", apitest.E4Rename(t, issue, "Published chart"))
	plan := w.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "approve the rename", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	attempts := refuseOneCommit(t, w.Server, http.MethodPatch+" /api/v2/issues/"+issue, leave)
	sending := httptest.NewRequest(http.MethodPut, path+"/reversal", nil).WithContext(ctx)
	sending.AddCookie(w.AliceCookie)
	sending.Header.Set(contracts.IdempotencyKeyHeader, "left-during-the-reversal")

	w.Handler.ServeHTTP(httptest.NewRecorder(), sending)

	if ran := attempts(); len(ran) != 1 {
		t.Errorf("the row's write ran %d times after its caller left, want once: %+v", len(ran), ran)
	}
	apitest.E4IssueTitle(t, w.Alice, issue, "", "Published chart")
}

func TestAWriteWhoseSignInEndsBetweenItsAttemptsStoresNothing(t *testing.T) {
	t.Parallel()
	for _, signsOut := range []bool{true, false} {
		t.Run(fmt.Sprintf("signs out: %t", signsOut), func(t *testing.T) {
			t.Parallel()
			pair := testserver.NewCheckPair(t, 0)
			pair.CreateSpec(t)
			(*api.ServerConflictHookForTest(pair.B.Served)) = &core.WriteConflictHookForTest{}
			claimed := apitest.CountRows(t, pair.Database, keysClaimed)
			attempts := refuseOneCommit(t, pair.B.Served, lockedTitle.method+" "+lockedTitle.path, func() {
				if signsOut {
					pair.A.SignOut(t)
				}
				pair.B.Clock.Advance(apitest.RevokedWithin)
			})

			answered := apitest.ServedBy(pair.B.Handler, lockedTitle.request(pair.Cookie))

			ran := attempts()
			if len(ran) != 2 {
				t.Fatalf("the write ran %d times, want 2: %+v", len(ran), ran)
			}
			stored := apitest.CountRows(t, pair.Database, lockedTitle.stored)
			if !signsOut {
				if answered.Code != lockedTitle.status || stored != 1 {
					t.Errorf("the live sign-in's write was answered %d %s with %d stored, want %d and one", answered.Code, answered.Body, stored, lockedTitle.status)
				}
				return
			}
			if ran[1].WritingTransactions != 0 {
				t.Errorf("the second attempt opened %d writing transactions, want none after the sign-in ended", ran[1].WritingTransactions)
			}
			if stored != 0 {
				t.Errorf("the ended sign-in's write is stored %d times, want none", stored)
			}
			if after := apitest.CountRows(t, pair.Database, keysClaimed); after != claimed {
				t.Errorf("the refused write left %d keys claimed, want none", after-claimed)
			}
			requireAnsweredAsANewRequest(t, answered, apitest.ServedBy(pair.B.Handler, lockedTitle.request(pair.Cookie)), http.StatusUnauthorized, "NO_IDENTITY")
		})
	}
}

//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestAnAnswerThatWasRolledBackCountsNoDismissal(t *testing.T) {
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{TestHooks: true})
	issue := testserver.CreateTestIssue(t, handler, "DSM", "An ask that one person answers twice at once")
	ask := apitest.CreateAnswerListAsk(t, handler, issue, "Which day?")
	path := "/api/v2/asks/" + ask.ID + "/state"
	answer := func() *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodPut, path, map[string]any{"state": "answered", "text": "Friday.", "expected_edited_at": ask.EditedAt}, "alice")
	}
	logged := apitest.CaptureLog(t)
	attempts := refuseOneCommit(t, served, http.MethodPut+" "+path, func() {
		apitest.WantStatus(t, "the same answer from another tab", answer(), http.StatusOK)
	})

	apitest.WantStatus(t, "the answer whose first commit was refused", answer(), http.StatusOK)

	if ran := attempts(); len(ran) != 2 {
		t.Fatalf("the answer ran %d times, want 2: %+v", len(ran), ran)
	}
	lines := apitest.RouteLines(t, logged, http.MethodPut, "/api/v2/asks/{id}/state")
	if len(lines) != 2 || len(apitest.MembersNamed(lines[0], "inbox_dismissed")) != 1 {
		t.Fatalf("the access log says %q, want the committed answer's count and then the other's line", lines)
	}
	if counted := apitest.MembersNamed(lines[1], "inbox_dismissed"); len(counted) != 0 {
		t.Errorf("the request that stored nothing counts %v dismissals of its rolled-back attempt: %s", counted, lines[1])
	}
}

type cutWriter struct{ http.ResponseWriter }

func (cutWriter) Write([]byte) (int, error) {
	return 0, errors.New("the caller's connection is closed")
}

//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestAnAnswerThatCannotBeSentIsLoggedOnce(t *testing.T) {
	logged := apitest.CaptureLog(t)
	rig := testserver.NewKeyedRig(t, func(_ int32, w http.ResponseWriter, _ *http.Request) {
		routing.WriteJSON(w, http.StatusOK, map[string]string{"answer": "stored"})
	})
	request := httptest.NewRequest(http.MethodPost, "/test/a/writes", nil)
	request.Header.Set("X-Dispatch-User", "alice")

	rig.Handler.ServeHTTP(cutWriter{httptest.NewRecorder()}, request)

	if lines := strings.Count(logged.String(), "dispatch: write json failed"); lines != 1 {
		t.Errorf("an answer that could not be sent was logged %d times, want once: %s", lines, logged.String())
	}
}
