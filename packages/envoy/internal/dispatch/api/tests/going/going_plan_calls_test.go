//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func startCommandCall(t *testing.T, words string) testserver.CommandCallRun {
	t.Helper()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable")
	change := agentwire.PlanChange{Tool: agentwire.ToolDispatch, Arguments: apitest.CommandJSON(t, map[string]any{
		"method": http.MethodPost, "path": "/api/v2/issues/" + issue + "/comments", "body": map[string]any{"body": words},
	})}
	path, client := w.Propose(t, "Comment on the issue", change)
	plan := w.ReadPlan(t, path)
	if row := plan.Rows[0]; row.Class != "call" || !row.Undoable || strings.Join(row.Editable, ",") != "body" {
		t.Fatalf("the call row shows class %q, undoable %t, editable %v; want its route's declaration", row.Class, row.Undoable, row.Editable)
	}
	if row := plan.Rows[0]; row.Says != "Comment on: issue "+issue+"; comment "+words || len(row.Values) != 2 ||
		row.Values[0].In != "path" || row.Values[0].Editable || row.Values[1].Type != "string" || !row.Values[1].Editable {
		t.Fatalf("the call row says %q with values %+v; want its route's words, the issue fixed and the comment editable", row.Says, row.Values)
	}
	apitest.RequireCommandStatus(t, "approve the call row", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	id := strings.TrimPrefix(path, apitest.CommandBarRuns+"/")
	run, step := apitest.ClaimCommandRows(t, client, id, []int{0})
	return testserver.CommandCallRun{W: w, Issue: issue, Id: id, Path: path, Client: client, Run: run, Step: step}
}

func harbourSessions(count int) string {
	rows := make([]string, count)
	for n := range count {
		rows[n] = fmt.Sprintf(`{"session_id":"ses-%03d","title":"Harbour crew %d","last_seen":%d}`, n, n, 10000-n)
	}
	return "[" + strings.Join(rows, ",") + "]"
}

func TestAMessageRowNamesASessionBeyondTheFirstTwoHundredThatItsPersonSees(t *testing.T) {
	t.Parallel()
	listener, _ := apitest.SessionsListener(t, harbourSessions(250))
	w := testserver.NewCookieCommandWitnessOn(t, testserver.TestServerOptions{Store: storetest.Open(t), EnvoyURL: listener})
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable")
	message := func(session string) agentwire.PlanChange {
		return agentwire.PlanChange{Tool: agentwire.ToolDispatch, Arguments: apitest.CommandJSON(t, map[string]any{
			"method": http.MethodPost, "path": "/api/v2/issues/" + issue + "/messages",
			"body": map[string]any{"body": "Please check the timetable again.", "delivery": "steer", "target": "session:" + session},
		})}
	}
	path, _ := w.Propose(t, "Tell the crew to check the timetable again", message("ses-005"), message("ses-240"))
	rows := w.ReadPlan(t, path).Rows
	if len(rows) != 2 {
		t.Fatalf("the plan holds %d rows, want the two messages", len(rows))
	}
	for at, title := range []string{"Harbour crew 5", "Harbour crew 240"} {
		if says := rows[at].Says; !strings.HasPrefix(says, "Message to “"+title+"” on "+issue+" · as a steer") {
			t.Errorf("message row %d says %q; want it to name the session %s by its title", at, says, title)
		}
	}
}

func TestTheNewWordsOfACommentAreNoAddressOfTheRowsReadsNorInTheLog(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	w := testserver.NewCookieCommandWitness(t, storetest.Open(t), false, func(options *testserver.TestServerOptions) { options.Logger = logger })
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable")
	made := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v2/issues/"+issue+"/comments", map[string]any{"body": "The ferry leaves at nine."}, "")
	if made.Code != http.StatusCreated {
		t.Fatalf("comment on %s: %d %s", issue, made.Code, made.Body)
	}
	comment := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, made).ID
	const marker = "Marker sentence: the ferry now leaves at ten past nine."
	change := agentwire.PlanChange{Tool: agentwire.ToolDispatch, Arguments: apitest.CommandJSON(t, map[string]any{
		"method": http.MethodPut, "path": "/api/v2/comments/" + comment + "/body", "body": map[string]any{"body": marker},
	})}
	path, _ := w.Propose(t, "Rewrite the comment", change)
	w.ReadPlan(t, path)
	inProcess, err := url.Parse(api.ServerDepsForTest(w.Server).Origins.Canonical())
	if err != nil {
		t.Fatal(err)
	}
	inner := 0
	for _, line := range apitest.AccessLines(t, logged) {
		if strings.Contains(line, "Marker") {
			t.Errorf("the log holds the new words of the comment: %s", line)
		}
		if accesslogtest.Field(line, "host") == inProcess.Host {
			inner++
			t.Logf("a read of the plan in the log: %s %s", accesslogtest.Field(line, "route"), accesslogtest.Field(line, "path"))
		}
	}
	if inner == 0 {
		t.Fatal("no read of the plan reached the log, so this test could not see one")
	}
}

func TestADispatchCallRowLandsOnceUnderItsRequestKey(t *testing.T) {
	t.Parallel()
	const words = "The ferry leaves at nine."
	c := startCommandCall(t, words)
	first := c.CarryOut(t, c.Step)
	if first.Status != http.StatusCreated || c.Comments(t, words) != 1 {
		t.Fatalf("the approved call answered %d %s and made %d comments, want one comment", first.Status, first.Body, c.Comments(t, words))
	}
	landings, err := goingplan.Landings(t.Context(), c.W.Db.Pool, c.Id)
	if err != nil || len(landings) != 1 || landings[0].Effect == nil {
		t.Fatalf("the call kept %+v (%v), want one landing with its effect", landings, err)
	}
	effect := landings[0].Effect
	if effect.Kind != "made" || effect.Undo == nil || effect.Undo.Method != http.MethodDelete ||
		effect.Undo.Path != "/api/v2/comments/"+effect.Item {
		t.Fatalf("the landing records %+v, want the made comment and the call that deletes it", *effect)
	}
	c.LoseLanding(t, "approved")
	again := c.CarryOut(t, c.Step+1)
	if again.Status != http.StatusCreated {
		t.Fatalf("the call sent again after its landing was lost answered %d %s", again.Status, again.Body)
	}
	if made := c.Comments(t, words); made != 1 {
		t.Fatalf("the call sent again under its request key made %d comments, want the first one replayed", made)
	}
}

func TestALostCallRowIsReportedPossiblyDoneAndNotSentAgain(t *testing.T) {
	t.Parallel()
	const words = "The ferry is late."
	c := startCommandCall(t, words)
	if answer := c.CarryOut(t, c.Step); answer.Status != http.StatusCreated {
		t.Fatalf("the approved call answered %d %s", answer.Status, answer.Body)
	}
	c.LoseLanding(t, "unknown")
	answer := c.CarryOut(t, c.Step+1)
	var told struct{ Code, Message string }
	if err := json.Unmarshal(answer.Body, &told); err != nil || answer.Status != http.StatusAccepted || told.Code != apicode.AgentCallUnknown.FrameName() {
		t.Fatalf("a row whose outcome was lost answered %d %s, want it reported as possibly done", answer.Status, answer.Body)
	}
	if made := c.Comments(t, words); made != 1 {
		t.Fatalf("a row whose outcome was lost was sent again: %d comments", made)
	}
	plan := c.W.ReadPlan(t, c.Path)
	if row := plan.Rows[0]; row.State != "unknown" || row.Reason != apiMoveGoing.GoingRowUnknownWordsForTest || plan.State != "done" {
		t.Fatalf("the plan reads %s with row %s (%q), want the row possibly done and the plan finished", plan.State, row.State, row.Reason)
	}
}

// A call row keeps no landing in its route's write, so a call whose answer the route lost after
// its commit is done, and its row says that Dispatch cannot name what it made or undo it.
func TestACallRowWhoseAnswerWasLostAfterItsCommitSaysItCannotNameOrUndoIt(t *testing.T) {
	t.Parallel()
	const words = "The ferry is full."
	c := startCommandCall(t, words)
	routes, losing := testserver.GoingWritesOf(c.W.Server).Handler(), http.NewServeMux()
	losing.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
		routes.ServeHTTP(httptest.NewRecorder(), r)
		core.WriteErrorForTest(out, r, apicode.KeyCommitted, "the write landed, but Dispatch lost its answer")
	})
	testserver.GoingWritesOf(c.W.Server).Put(losing)
	c.CarryOut(t, c.Step)
	if made := c.Comments(t, words); made != 1 {
		t.Fatalf("the call whose answer was lost made %d comments, want 1", made)
	}
	if row := c.W.ReadPlan(t, c.Path).Rows[0]; row.State != "done" || row.Reason != apiMoveGoing.GoingAnswerLostWordsForTest {
		t.Fatalf("the call row is %s %q, want done %q", row.State, row.Reason, apiMoveGoing.GoingAnswerLostWordsForTest)
	}
}

// An act outside the database whose route answers KEY_COMMITTED was made, as the key's commit
// proves: its row is done, in the words of an answer lost, and does not read possibly made.
func TestAnOutsideActWhoseAnswerWasLostAfterItsCommitIsDone(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	stream.SetInterrupt(apitest.InterruptTestSession, agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`))
	w := testserver.NewCookieCommandWitness(t, storetest.Open(t), false, func(options *testserver.TestServerOptions) {
		options.AgentStream = stream
	})
	path, client := w.Propose(t, "Stop the agent", apitest.CommandCall(t, http.MethodPost, "/api/v2"+apitest.InterruptTestPath, map[string]any{"turn_id": "turn"}))
	apitest.RequireCommandStatus(t, "approve the interrupt", w.Review(t, path, w.ReadPlan(t, path), apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	run, step := apitest.ClaimCommandRows(t, client, apitest.RunIDOf(path), []int{0})
	routes, losing := testserver.GoingWritesOf(w.Server).Handler(), http.NewServeMux()
	losing.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
		routes.ServeHTTP(httptest.NewRecorder(), r)
		core.WriteErrorForTest(out, r, apicode.KeyCommitted, "the write landed, but Dispatch lost its answer")
	})
	testserver.GoingWritesOf(w.Server).Put(losing)
	row := run.Rows[0]
	answer, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
		Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
	t.Logf("the interrupt whose answer was lost answered %d %s, error %v", answer.Status, answer.Body, err)
	if sent, kept := len(stream.Interrupts(apitest.InterruptTestSession)), w.ReadPlan(t, path).Rows[0]; sent != 1 || kept.State != "done" || kept.Reason != apiMoveGoing.GoingAnswerLostWordsForTest {
		t.Fatalf("the interrupt whose answer was lost after its commit sent the agent %d stops and reads its row %s (%q), want one stop and the row done %q",
			sent, kept.State, kept.Reason, apiMoveGoing.GoingAnswerLostWordsForTest)
	}
}

// A keyed call row whose last try did not make it is kept failed only once its request keys show
// that no send of it committed. A send that committed and lost its answer leaves the row done, in
// the words of an answer lost: the last send, or an earlier one whose later tries met a sign-in
// that Dispatch could not confirm.
func TestAKeyedCallRowWhoseSendCommittedAndLostItsAnswerIsDoneAfterItsLastTry(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		commits int32
	}{
		{"the_third_send_commits", agentwire.RowTries},
		{"the_first_send_commits_and_the_sign_in_is_unavailable_after_it", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const words = "The ferry sails at noon."
			w := testserver.NewCommandWitness(t)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable")
			path, _ := w.Propose(t, "Comment on the issue", apitest.CommandCall(t, http.MethodPost, "/api/v2/issues/"+issue+"/comments", map[string]any{"body": words}))
			apitest.RequireCommandStatus(t, "approve the comment", w.Review(t, path, w.ReadPlan(t, path), apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
			routes, sends, losing := testserver.GoingWritesOf(w.Server).Handler(), new(atomic.Int32), http.NewServeMux()
			losing.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
				switch send := sends.Add(1); {
				case send == tc.commits:
					routes.ServeHTTP(httptest.NewRecorder(), r)
					core.WriteErrorForTest(out, r, apicode.InternalError, "internal server error")
				case send < tc.commits:
					core.WriteErrorForTest(out, r, apicode.InternalError, "internal server error")
				default:
					core.WriteErrorForTest(out, r, apicode.SigninUnavailable, "Dispatch could not confirm the sign-in")
				}
			})
			testserver.GoingWritesOf(w.Server).Put(losing)
			w.PlannerCarriesOut(t, lastTryAtOnce)
			made := testserver.CommandCallRun{W: w, Issue: issue}.Comments(t, words)
			if row := w.ReadPlan(t, path).Rows[0]; made != 1 || sends.Load() != agentwire.RowTries || row.State != "done" || row.Reason != apiMoveGoing.GoingAnswerLostWordsForTest {
				t.Fatalf("after %d sends, of which send %d committed and lost its answer, %d comments are made and the row is %s %q; want one comment and the row done %q",
					sends.Load(), tc.commits, made, row.State, row.Reason, apiMoveGoing.GoingAnswerLostWordsForTest)
			}
		})
	}
}

// A send under a call row's key whose first answer is not kept is answered ANSWER_NOT_KEPT at that
// answer's status. A first answer of 2xx made the change, so the row is done, in the words of an
// answer lost; a first answer of any other status refused it, so the row fails in the server's words.
func TestACallRowWhoseFirstAnswerWasNotKeptIsWhatThatAnswersStatusSays(t *testing.T) {
	t.Parallel()
	const refused = "Dispatch answered 422 to this request, but that answer is not kept: the request wrote nothing, so it may be sent again under a new key"
	for _, tc := range []struct {
		name, state, told string
		status            int
	}{
		{"a_first_answer_of_201", "done", apiMoveGoing.GoingAnswerLostWordsForTest, http.StatusCreated},
		{"a_first_answer_of_422", "failed", refused, http.StatusUnprocessableEntity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := startCommandCall(t, "The ferry is full again.")
			routes, notKept := testserver.GoingWritesOf(c.W.Server).Handler(), http.NewServeMux()
			notKept.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
				if tc.status < http.StatusMultipleChoices {
					routes.ServeHTTP(httptest.NewRecorder(), r)
				}
				apirefusal.WriteAt(out, r, core.RequestRefusalForm(r), apicode.AnswerNotKept, tc.status, refused)
			})
			testserver.GoingWritesOf(c.W.Server).Put(notKept)
			row := c.Run.Rows[0]
			answer, err := c.Client.Call(t.Context(), agentwire.CallRequest{Run: c.Run.ID, LeaseToken: c.Run.LeaseToken,
				Step: c.Step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
			t.Logf("the call whose first answer was not kept answered %d %s, error %v", answer.Status, answer.Body, err)
			if got := c.W.ReadPlan(t, c.Path).Rows[0]; got.State != tc.state || got.Reason != tc.told {
				t.Fatalf("a call answered ANSWER_NOT_KEPT at %d reads its row %s %q, want %s %q", tc.status, got.State, got.Reason, tc.state, tc.told)
			}
		})
	}
}

// The Undo of a call row whose reversal is answered ANSWER_NOT_KEPT is what the status of the first
// answer under the reversal's key says: at 2xx the reversal put the change back, and at any other
// status it did not, so the row's field stays as the run made it.
func TestAnUndoWhoseFirstAnswerWasNotKeptIsWhatThatAnswersStatusSays(t *testing.T) {
	t.Parallel()
	const words, refused = "The ferry keeps its winter timetable.", "Dispatch answered 422 to this request, but that answer is not kept"
	for _, tc := range []struct {
		name     string
		status   int
		reversed bool
	}{
		{"a_first_answer_of_200", http.StatusOK, true},
		{"a_first_answer_of_422", http.StatusUnprocessableEntity, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := startCommandCall(t, words)
			if answer := c.CarryOut(t, c.Step); answer.Status != http.StatusCreated {
				t.Fatalf("the approved comment answered %d %s", answer.Status, answer.Body)
			}
			routes, notKept := testserver.GoingWritesOf(c.W.Server).Handler(), http.NewServeMux()
			notKept.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
				if tc.reversed {
					routes.ServeHTTP(httptest.NewRecorder(), r)
				}
				ctx, forget := apitest.UnrecordedRoutePolicyViolations(r.Context())
				defer forget()
				apirefusal.WriteAt(out, r.WithContext(ctx), core.RequestRefusalForm(r), apicode.AnswerNotKept, tc.status, refused)
			})
			testserver.GoingWritesOf(c.W.Server).Put(notKept)
			field, left := c.Undo(t).Fields[0], c.Comments(t, words)
			if field.OK != tc.reversed || (left == 0) != tc.reversed {
				t.Fatalf("the Undo answered ANSWER_NOT_KEPT at %d reads the field reversed %t (%q) and leaves %d comments; want reversed %t",
					tc.status, field.OK, field.Message, left, tc.reversed)
			}
		})
	}
}

// Two Undo requests of one run at once keep one reversal of its call row: the second, sent while the
// first puts the comment back, does not keep the comment's words, which the first put back, as a
// later edit it must not write over, and both answer the comment's field put back.
func TestTwoUndoRequestsOfOneCallRowAtOnceKeepTheReversalTheFirstMade(t *testing.T) {
	t.Parallel()
	c, comment := startCommentEdit(t)
	if answer := c.CarryOut(t, c.Step); answer.Status != http.StatusOK {
		t.Fatalf("the approved comment edit answered %d %s", answer.Status, answer.Body)
	}
	if err := c.Client.End(t.Context(), agentwire.EndRequest{Run: c.Run.ID, LeaseToken: c.Run.LeaseToken, State: agentwire.StateDone}); err != nil {
		t.Fatal(err)
	}
	routes, sends, during := testserver.GoingWritesOf(c.W.Server).Handler(), new(atomic.Int32), http.NewServeMux()
	second := make(chan *httptest.ResponseRecorder, 1)
	during.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
		routes.ServeHTTP(out, r)
		if sends.Add(1) != 1 {
			return
		}
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- apitest.ReverseCommand(c.W.Alice, c.Path) }()
		for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); {
			select {
			case res := <-answered:
				second <- res
				return
			case <-time.After(20 * time.Millisecond):
			}
			var waits bool
			if err := c.W.Db.Pool.QueryRow(r.Context(), `select exists (select 1 from pg_locks
				where locktype = 'advisory' and not granted and database = (select oid from pg_database where datname = current_database()))`).Scan(&waits); err != nil {
				t.Errorf("read the locks the second Undo waits for: %v", err)
				return
			}
			if waits {
				go func() { second <- <-answered }()
				return
			}
		}
		t.Errorf("the second Undo neither answered nor waited within 30 seconds")
	})
	testserver.GoingWritesOf(c.W.Server).Put(during)
	first := apitest.ReverseCommand(c.W.Alice, c.Path)
	var then *httptest.ResponseRecorder
	select {
	case then = <-second:
	case <-time.After(30 * time.Second):
		t.Fatalf("the second Undo did not answer within 30 seconds of the first, which answered %d %s", first.Code, first.Body)
	}
	landings, err := goingplan.Landings(t.Context(), c.W.Db.Pool, c.Id)
	if err != nil || len(landings) != 1 {
		t.Fatalf("the run kept %+v (%v), want the landing of its edit", landings, err)
	}
	kept, body := landings[0].Reversal, c.CommentBody(t, comment)
	if body != "Old words." || kept == nil || len(kept.Fields) == 0 || !kept.Fields[0].OK {
		t.Fatalf("two Undo requests at once left the comment holding %q and the run keeping the reversal %+v; the first answered %d %s and the second %d %s; want the words from before the run, kept as put back",
			body, kept, first.Code, first.Body, then.Code, then.Body)
	}
	for _, res := range []*httptest.ResponseRecorder{first, then} {
		apitest.RequireCommandStatus(t, "Undo the run", res, http.StatusOK)
		if lines := apitest.DecodeBody[goingplan.Undo](t, res).Lines; len(lines) != 1 || len(lines[0].Fields) == 0 || !lines[0].Fields[0].OK {
			t.Fatalf("an Undo answered %s, want the comment's field put back", res.Body)
		}
	}
}

// An Undo whose reversal committed and lost its answer puts the change back when the person asks
// again: the second Undo sends the reversal again under its key, which answers what the first send
// wrote, so the comment is put back once and its field is not kept as a later edit.
func TestAnUndoWhoseReversalCommittedAndLostItsAnswerPutsTheChangeBackOnceWhenAskedAgain(t *testing.T) {
	t.Parallel()
	c, comment := startCommentEdit(t)
	if answer := c.CarryOut(t, c.Step); answer.Status != http.StatusOK {
		t.Fatalf("the approved comment edit answered %d %s", answer.Status, answer.Body)
	}
	if err := c.Client.End(t.Context(), agentwire.EndRequest{Run: c.Run.ID, LeaseToken: c.Run.LeaseToken, State: agentwire.StateDone}); err != nil {
		t.Fatal(err)
	}
	routes, sends, replayed, losing := testserver.GoingWritesOf(c.W.Server).Handler(), new(atomic.Int32), new(atomic.Bool), http.NewServeMux()
	losing.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
		if sends.Add(1) == 1 {
			routes.ServeHTTP(httptest.NewRecorder(), r)
			core.WriteErrorForTest(out, r, apicode.InternalError, "internal server error")
			return
		}
		routes.ServeHTTP(out, r)
		replayed.Store(out.Header().Get(contracts.IdempotencyReplayedHeader) != "")
	})
	testserver.GoingWritesOf(c.W.Server).Put(losing)
	if lost := apitest.ReverseCommand(c.W.Alice, c.Path); lost.Code == http.StatusOK {
		t.Fatalf("the Undo whose reversal lost its answer answered %s, want it to fail", lost.Body)
	}
	if body := c.CommentBody(t, comment); body != "Old words." {
		t.Fatalf("the reversal whose answer was lost left the comment holding %q, want the words from before the run", body)
	}
	res := apitest.ReverseCommand(c.W.Alice, c.Path)
	landings, err := goingplan.Landings(t.Context(), c.W.Db.Pool, c.Id)
	if err != nil || len(landings) != 1 {
		t.Fatalf("the run kept %+v (%v), want the landing of its edit", landings, err)
	}
	apitest.RequireCommandStatus(t, "Undo the run again", res, http.StatusOK)
	lines, kept := apitest.DecodeBody[goingplan.Undo](t, res).Lines, landings[0].Reversal
	if len(lines) != 1 || len(lines[0].Fields) == 0 || !lines[0].Fields[0].OK || kept == nil || len(kept.Fields) == 0 || !kept.Fields[0].OK {
		t.Fatalf("the Undo asked again after its reversal committed and lost its answer answered %s, and the run keeps the reversal %+v; want the comment's field put back", res.Body, kept)
	}
	if body := c.CommentBody(t, comment); sends.Load() != 2 || !replayed.Load() || body != "Old words." {
		t.Fatalf("after %d sends the comment holds %q, and the second send was answered from its key: %t; want the reversal written once", sends.Load(), body, replayed.Load())
	}
}

// Two Undo requests of one run sent at the same moment put its call row back once: the second, sent
// while the first's reversal is still being written, answers the reversal the first made or a
// refusal, never 500, and keeps no field as a later edit.
func TestAnUndoSentWhileTheReversalOfItsRunIsBeingWrittenAnswersNo500AndKeepsNothing(t *testing.T) {
	t.Parallel()
	c, comment := startCommentEdit(t)
	if answer := c.CarryOut(t, c.Step); answer.Status != http.StatusOK {
		t.Fatalf("the approved comment edit answered %d %s", answer.Status, answer.Body)
	}
	if err := c.Client.End(t.Context(), agentwire.EndRequest{Run: c.Run.ID, LeaseToken: c.Run.LeaseToken, State: agentwire.StateDone}); err != nil {
		t.Fatal(err)
	}
	waiting := func(n int) bool {
		var waits int
		if err := c.W.Db.Pool.QueryRow(t.Context(), `select count(*) from pg_stat_activity
			where datname = current_database() and wait_event_type = 'Lock'`).Scan(&waits); err != nil {
			t.Errorf("read the sessions that wait for a lock: %v", err)
			return true
		}
		return waits >= n
	}
	routes, sends, during := testserver.GoingWritesOf(c.W.Server).Handler(), new(atomic.Int32), http.NewServeMux()
	second := make(chan *httptest.ResponseRecorder, 1)
	during.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
		if sends.Add(1) != 1 {
			routes.ServeHTTP(out, r)
			return
		}
		hold, err := c.W.Db.Pool.Begin(t.Context())
		if err != nil {
			t.Errorf("begin the hold on the comment: %v", err)
			routes.ServeHTTP(out, r)
			return
		}
		if _, err := hold.Exec(t.Context(), `select 1 from comments where id = $1::uuid for update`, comment); err != nil {
			t.Errorf("hold the comment: %v", err)
		}
		go func() {
			defer hold.Rollback(t.Context())
			for deadline := time.Now().Add(30 * time.Second); !waiting(1); time.Sleep(20 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Errorf("the first Undo's reversal did not wait for the held comment within 30 seconds")
					break
				}
			}
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- apitest.ReverseCommand(c.W.Alice, c.Path) }()
			for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); {
				select {
				case res := <-answered:
					second <- res
					return
				case <-time.After(20 * time.Millisecond):
				}
				if waiting(2) {
					go func() { second <- <-answered }()
					return
				}
			}
			t.Errorf("the second Undo neither answered nor waited within 30 seconds")
			go func() { second <- <-answered }()
		}()
		routes.ServeHTTP(out, r)
	})
	testserver.GoingWritesOf(c.W.Server).Put(during)
	first := apitest.ReverseCommand(c.W.Alice, c.Path)
	var then *httptest.ResponseRecorder
	select {
	case then = <-second:
	case <-time.After(30 * time.Second):
		t.Fatalf("the second Undo did not answer within 30 seconds of the first, which answered %d %s", first.Code, first.Body)
	}
	landings, err := goingplan.Landings(t.Context(), c.W.Db.Pool, c.Id)
	if err != nil || len(landings) != 1 {
		t.Fatalf("the run kept %+v (%v), want the landing of its edit", landings, err)
	}
	putBack := func(res *httptest.ResponseRecorder) bool {
		lines := apitest.DecodeBody[goingplan.Undo](t, res).Lines
		return len(lines) == 1 && len(lines[0].Fields) > 0 && lines[0].Fields[0].OK
	}
	kept, body := landings[0].Reversal, c.CommentBody(t, comment)
	if then.Code >= http.StatusInternalServerError || then.Code == http.StatusOK && !putBack(then) ||
		body != "Old words." || kept == nil || len(kept.Fields) == 0 || !kept.Fields[0].OK {
		t.Fatalf("an Undo sent while the first wrote its reversal answered %d %s; the first answered %d %s, the comment holds %q and the run keeps the reversal %+v; want the words from before the run, kept as put back, and the second answering that or a refusal",
			then.Code, then.Body, first.Code, first.Body, body, kept)
	}
	apitest.RequireCommandStatus(t, "Undo the run", first, http.StatusOK)
	if !putBack(first) {
		t.Fatalf("the first Undo answered %s, want the comment's field put back", first.Body)
	}
}

func TestARowThatLandsAfterALostRowLeavesTheLostRowToBeReportedPossiblyDone(t *testing.T) {
	t.Parallel()
	const lost, later = "The ferry is late.", "The ferry is back."
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable")
	comment := func(words string) agentwire.PlanChange {
		return agentwire.PlanChange{Tool: agentwire.ToolDispatch, Arguments: apitest.CommandJSON(t, map[string]any{
			"method": http.MethodPost, "path": "/api/v2/issues/" + issue + "/comments", "body": map[string]any{"body": words},
		})}
	}
	path, client := w.Propose(t, "Comment twice on the issue", comment(lost), comment(later))
	plan := w.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "approve both rows", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}, apitest.CommandTick{Row: 1, Tick: true}), http.StatusOK)
	run, step := apitest.ClaimCommandRows(t, client, plan.Run, []int{0, 1})
	tx, err := w.Db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := goingplan.MarkSent(t.Context(), tx, run.ID, run.Rows[0].Plan, 0); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	carryOut := func(index, key int) (agentwire.CallAnswer, error) {
		row := run.Rows[index]
		return client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: key,
			Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
	}
	if answer, err := carryOut(1, 2); err != nil || answer.Status != http.StatusCreated {
		t.Fatalf("the later row answered %d %s (%v), want its comment made", answer.Status, answer.Body, err)
	}
	answer, err := carryOut(0, 1)
	var told struct{ Code, Message string }
	if err != nil || json.Unmarshal(answer.Body, &told) != nil || answer.Status != http.StatusAccepted || told.Code != apicode.AgentCallUnknown.FrameName() {
		t.Fatalf("the lost row, carried out again after the later row landed, answered %d %s (%v), want it reported as possibly done", answer.Status, answer.Body, err)
	}
	if made := (testserver.CommandCallRun{W: w, Issue: issue}).Comments(t, lost); made != 0 {
		t.Fatalf("the lost row was sent again: %d comments", made)
	}
	read := w.ReadPlan(t, path)
	if read.Rows[0].State != "unknown" || read.Rows[0].Reason != apiMoveGoing.GoingRowUnknownWordsForTest || read.Rows[1].State != "done" || read.State != "done" {
		t.Fatalf("the plan reads %s with rows %s (%q) and %s, want the lost row possibly done, the later row done and the plan finished",
			read.State, read.Rows[0].State, read.Rows[0].Reason, read.Rows[1].State)
	}
}

func TestADispatchCallRowIsUndoneByTheCallItsRouteDeclares(t *testing.T) {
	t.Parallel()
	c := startCommandCall(t, "The ferry is cancelled.")
	if answer := c.CarryOut(t, c.Step); answer.Status != http.StatusCreated {
		t.Fatalf("the approved call answered %d %s", answer.Status, answer.Body)
	}
	landings, err := goingplan.Landings(t.Context(), c.W.Db.Pool, c.Id)
	if err != nil || len(landings) != 1 || landings[0].Effect == nil {
		t.Fatalf("the call kept %+v (%v), want one landing with its effect", landings, err)
	}
	if err := c.Client.End(t.Context(), agentwire.EndRequest{Run: c.Run.ID, LeaseToken: c.Run.LeaseToken, State: agentwire.StateDone}); err != nil {
		t.Fatal(err)
	}
	c.W.RequireRunOffersUndo(t, c.Path)
	res := apitest.ReverseCommand(c.W.Alice, c.Path)
	apitest.RequireCommandStatus(t, "Undo the run", res, http.StatusOK)
	outcome := apitest.DecodeBody[goingplan.Undo](t, res)
	if len(outcome.Lines) != 1 {
		t.Fatalf("the Undo answered %s, want the comment's one line", res.Body)
	}
	if fields := outcome.Lines[0].Fields; len(fields) != 2 || !fields[0].OK || fields[1].Field != "comment" || fields[1].OK {
		t.Fatalf("the Undo answered %s, want the comment's line reversed and the deleted comment it leaves named", res.Body)
	}
	var deleted bool
	if err := c.W.Db.Pool.QueryRow(t.Context(), `select deleted_at is not null from comments where id = $1::uuid`,
		landings[0].Effect.Item).Scan(&deleted); err != nil || !deleted {
		t.Fatalf("the Undo left the comment the run made in place (deleted %t, %v)", deleted, err)
	}
}

func startCommentEdit(t *testing.T) (testserver.CommandCallRun, string) {
	t.Helper()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable")
	posted := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v2/issues/"+issue+"/comments", map[string]any{"body": "Old words."}, "")
	apitest.RequireCommandStatus(t, "post the comment the run edits", posted, http.StatusCreated)
	comment := apitest.DecodeBody[struct{ ID string }](t, posted).ID
	change := agentwire.PlanChange{Tool: agentwire.ToolDispatch, Arguments: apitest.CommandJSON(t, map[string]any{
		"method": http.MethodPut, "path": "/api/v2/comments/" + comment + "/body", "body": map[string]any{"body": "New words."},
	})}
	path, client := w.Propose(t, "Edit the comment", change)
	plan := w.ReadPlan(t, path)
	if row := plan.Rows[0]; row.Class != "call" || !row.Undoable || !strings.Contains(row.Says, "New words.") {
		t.Fatalf("the comment edit row shows class %q, undoable %t, says %q; want its route's declaration", row.Class, row.Undoable, row.Says)
	}
	apitest.RequireCommandStatus(t, "approve the comment edit", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	id := strings.TrimPrefix(path, apitest.CommandBarRuns+"/")
	run, step := apitest.ClaimCommandRows(t, client, id, []int{0})
	return testserver.CommandCallRun{W: w, Issue: issue, Id: id, Path: path, Client: client, Run: run, Step: step}, comment
}

func TestACommentEditRowWritesOverTheBodyItCheckedAndItsUndoPutsTheBodyBack(t *testing.T) {
	t.Parallel()
	c, comment := startCommentEdit(t)
	if answer := c.CarryOut(t, c.Step); answer.Status != http.StatusOK {
		t.Fatalf("the approved comment edit answered %d %s", answer.Status, answer.Body)
	}
	if body := c.CommentBody(t, comment); body != "New words." {
		t.Fatalf("the comment holds %q after the approved edit, want the row's words", body)
	}
	if line := c.Undo(t); !line.Fields[0].OK {
		t.Fatalf("the Undo kept the edit: %+v", line)
	}
	if body := c.CommentBody(t, comment); body != "Old words." {
		t.Fatalf("the comment holds %q after the Undo, want its words from before the run", body)
	}
}

func TestAnEditMadeBetweenTheCheckAndTheWriteIsNotWrittenOver(t *testing.T) {
	t.Parallel()
	c, comment := startCommentEdit(t)
	edits := c.EditBeforeTheWrite(t, comment, "Alice's later words.")
	row := c.Run.Rows[0]
	_, err := c.Client.Call(t.Context(), agentwire.CallRequest{Run: c.Run.ID, LeaseToken: c.Run.LeaseToken,
		Step: c.Step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
	apitest.RequireAgentCode(t, err, apicode.AgentRowWaits.FrameName())
	if body := c.CommentBody(t, comment); edits.Load() != 1 || body != "Alice's later words." {
		t.Fatalf("after %d edits the comment holds %q, want the words written after the check kept", edits.Load(), body)
	}
	fresh := c.W.ReadPlan(t, c.Path)
	var now struct{ Body string }
	if row := fresh.Rows[0]; fresh.State != "waiting" || row.State != "waiting" || json.Unmarshal(row.Before, &now) != nil || now.Body != "Alice's later words." {
		t.Fatalf("the plan is %s with its row %s showing %s, want it waiting again and showing the comment's words now", fresh.State, row.State, row.Before)
	}
	apitest.RequireCommandStatus(t, "approve the edit over the words now", c.W.Review(t, c.Path, fresh, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	again := c
	again.Run, again.Step = apitest.ClaimCommandRows(t, c.Client, c.Id, []int{0})
	if answer := again.CarryOut(t, again.Step); answer.Status != http.StatusOK {
		t.Fatalf("the edit approved again answered %d %s, want it written past the refusal its first send kept", answer.Status, answer.Body)
	}
	landings, err := goingplan.Landings(t.Context(), c.W.Db.Pool, c.Id)
	if body := c.CommentBody(t, comment); err != nil || len(landings) != 1 || body != "New words." {
		t.Fatalf("the comment holds %q with %d landings (%v), want the row's words written once", body, len(landings), err)
	}

	undone, comment := startCommentEdit(t)
	if answer := undone.CarryOut(t, undone.Step); answer.Status != http.StatusOK {
		t.Fatalf("the approved comment edit answered %d %s", answer.Status, answer.Body)
	}
	edits = undone.EditBeforeTheWrite(t, comment, "Bob's words, which Alice copied in.")
	if line := undone.Undo(t); line.Fields[0].OK || line.Fields[0].Message != apiMoveGoing.KeptGoingFieldForTest("", nil).Message {
		t.Fatalf("an Undo whose comment changed after its check answered %+v, want the field kept", line)
	}
	if body := undone.CommentBody(t, comment); edits.Load() != 1 || body != "Bob's words, which Alice copied in." {
		t.Fatalf("after %d edits the Undo left the comment holding %q, want the later words kept", edits.Load(), body)
	}
}

func TestEveryListThatAPlanChoosesFromAnswersThePagesThatItIsReadIn(t *testing.T) {
	t.Parallel()
	listener, _ := testserver.NewFakeListener(t, nil, nil)
	w := testserver.NewCookieCommandWitnessOn(t, testserver.TestServerOptions{Store: storetest.Open(t), EnvoyURL: listener,
		ProjectsTestOptions: testserver.ProjectsTestOptions{Admins: []string{apitest.CommandWitnessAlice}}})
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable")
	document := testserver.CreateProjectDocument(t, w.Alice, apitest.CommandWitnessProject, "Timetable", "# Timetable")
	catalogue, err := api.BuildGoingAPI()
	if err != nil {
		t.Fatalf("build the catalogue of the served /api/v2 table: %v", err)
	}
	lists := 0
	for _, list := range catalogue.Operations() {
		if list.Method != http.MethodGet || list.Of == "" {
			continue
		}
		key := issue
		if strings.HasPrefix(list.Pattern, "/api/v2/projects/") {
			key = apitest.CommandWitnessProject
		}
		path, err := goingapi.Path(list.Pattern, map[string]string{"key": key, "id": document.ID})
		if err != nil {
			t.Fatalf("fill the path of %s: %v", list.Name, err)
		}
		lists++
		read := func(_ context.Context, target string, into any) (bool, error) {
			res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, target, nil, "")
			if res.Code != http.StatusOK {
				t.Errorf("%s answers %s with %d, want 200: %.300s", list.Name, target, res.Code, res.Body.String())
				return false, nil
			}
			return true, json.Unmarshal(res.Body.Bytes(), into)
		}
		if _, _, err := question.ReadList(t.Context(), read, question.ListOf(list, path, nil)); err != nil {
			t.Errorf("read %s: %v", list.Name, err)
		}
	}
	if lists == 0 {
		t.Fatal("the catalogue holds no list that a plan chooses from: the test read nothing")
	}
}

// A keyed call row whose first send committed and lost its answer is done when the agent sends it
// again: the send goes under the row's request key, which answers what the first send made, and the
// row's own write is no change since its person approved it. A first send that did not commit is
// made by the second, and a field row keeps its landing in its own write.
func TestAChangeWhoseFirstSendCommittedAndLostItsAnswerIsDoneWhenTheAgentSendsItAgain(t *testing.T) {
	t.Parallel()
	const words = "New words."
	holds := func(t *testing.T, w testserver.CommandWitness, query, id string) bool {
		var held bool
		if err := w.Db.Pool.QueryRow(t.Context(), query, id).Scan(&held); err != nil {
			t.Fatalf("read the record the row changed: %v", err)
		}
		return held
	}
	comment := func(t *testing.T, w testserver.CommandWitness, issue string) string {
		posted := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v2/issues/"+issue+"/comments", map[string]any{"body": "Old words."}, "")
		apitest.RequireCommandStatus(t, "post the comment the run changes", posted, http.StatusCreated)
		return apitest.DecodeBody[struct{ ID string }](t, posted).ID
	}
	edit := func(t *testing.T, w testserver.CommandWitness, issue string) (agentwire.PlanChange, string) {
		id := comment(t, w, issue)
		return apitest.CommandCall(t, http.MethodPut, "/api/v2/comments/"+id+"/body", map[string]any{"body": words}), id
	}
	edited := func(t *testing.T, w testserver.CommandWitness, id string) bool {
		return testserver.CommandCallRun{W: w}.CommentBody(t, id) == words
	}
	remove := func(t *testing.T, w testserver.CommandWitness, issue string) (agentwire.PlanChange, string) {
		id := comment(t, w, issue)
		return apitest.CommandCall(t, http.MethodDelete, "/api/v2/comments/"+id, map[string]any{}), id
	}
	removed := func(t *testing.T, w testserver.CommandWitness, id string) bool {
		return holds(t, w, `select deleted_at is not null from comments where id = $1::uuid`, id)
	}
	started := func(t *testing.T, w testserver.CommandWitness, issue string) bool {
		return holds(t, w, `select status = 'in_progress' from issues where key = $1`, issue)
	}
	for _, tc := range []struct {
		name    string
		commits bool
		change  func(t *testing.T, w testserver.CommandWitness, issue string) (agentwire.PlanChange, string)
		made    func(t *testing.T, w testserver.CommandWitness, id string) bool
	}{
		{"a_comment", true, func(t *testing.T, w testserver.CommandWitness, issue string) (agentwire.PlanChange, string) {
			return apitest.CommandCall(t, http.MethodPost, "/api/v2/issues/"+issue+"/comments", map[string]any{"body": words}), issue
		}, func(t *testing.T, w testserver.CommandWitness, issue string) bool {
			return testserver.CommandCallRun{W: w, Issue: issue}.Comments(t, words) == 1
		}},
		{"a_comment_edit", true, edit, edited},
		{"a_comment_edit_whose_first_send_did_not_commit", false, edit, edited},
		{"a_comment_delete", true, remove, removed},
		{"a_comment_delete_whose_first_send_did_not_commit", false, remove, removed},
		{"a_project_change", true, func(t *testing.T, w testserver.CommandWitness, issue string) (agentwire.PlanChange, string) {
			return apitest.CommandCall(t, http.MethodPatch, "/api/v2/projects/"+apitest.CommandWitnessProject, map[string]any{"default_repository": "harbour/ferry"}), apitest.CommandWitnessProject
		}, func(t *testing.T, w testserver.CommandWitness, project string) bool {
			return holds(t, w, `select default_repo = 'harbour/ferry' from projects where key = $1`, project)
		}},
		{"a_state_call", true, func(t *testing.T, w testserver.CommandWitness, issue string) (agentwire.PlanChange, string) {
			return startState(t, issue), issue
		}, started},
		{"a_kept_status", true, func(t *testing.T, w testserver.CommandWitness, issue string) (agentwire.PlanChange, string) {
			return startStatus(t, issue), issue
		}, started},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable")
			change, id := tc.change(t, w, issue)
			path, _ := w.Propose(t, "Change the record once", change)
			apitest.RequireCommandStatus(t, "approve the change", w.Review(t, path, w.ReadPlan(t, path), apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
			routes, sends, losing := testserver.GoingWritesOf(w.Server).Handler(), new(atomic.Int32), http.NewServeMux()
			losing.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
				if sends.Add(1) > 1 {
					routes.ServeHTTP(out, r)
					return
				}
				if tc.commits {
					routes.ServeHTTP(httptest.NewRecorder(), r)
				}
				core.WriteErrorForTest(out, r, apicode.InternalError, "internal server error")
			})
			testserver.GoingWritesOf(w.Server).Put(losing)
			w.PlannerCarriesOut(t, lastTryAtOnce)
			plan := w.ReadPlan(t, path)
			if row := plan.Rows[0]; row.State != "done" || !tc.made(t, w, id) {
				t.Fatalf("after %d sends, the first of which committed (%t) and lost its answer, the plan is %s with its row %s %q showing %s before it, and the change is made: %t; want the row done and its change made",
					sends.Load(), tc.commits, plan.State, row.State, row.Reason, row.Before, tc.made(t, w, id))
			}
		})
	}
}

// An edit whose first send committed and lost its answer is done by its request key when the agent
// sends it again, and its Undo puts back the words from before the run. An edit another made after
// that send is not written over, by the send again or by the Undo.
func TestACommentEditWhoseAnswerWasLostIsDoneByItsKeyAndLeavesALaterEditInPlace(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, later, now, undone string
		undoes                   bool
	}{
		{"nothing_changes_before_the_agent_sends_it_again", "", "New words.", "Old words.", true},
		{"alice_edits_the_comment_before_the_agent_sends_it_again", "Alice's later words.", "Alice's later words.", "Alice's later words.", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, comment := startCommentEdit(t)
			routes, sends, losing := testserver.GoingWritesOf(c.W.Server).Handler(), new(atomic.Int32), http.NewServeMux()
			losing.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
				if sends.Add(1) > 1 {
					routes.ServeHTTP(out, r)
					return
				}
				routes.ServeHTTP(httptest.NewRecorder(), r)
				core.WriteErrorForTest(out, r, apicode.InternalError, "internal server error")
			})
			testserver.GoingWritesOf(c.W.Server).Put(losing)
			row := c.Run.Rows[0]
			send := agentwire.CallRequest{Run: c.Run.ID, LeaseToken: c.Run.LeaseToken,
				Step: c.Step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments}
			_, err := c.Client.Call(t.Context(), send)
			apitest.RequireAgentCode(t, err, apicode.AgentCallFailed.FrameName())
			if tc.later != "" {
				apitest.RequireCommandStatus(t, "Alice edits the comment after the run's write", apitest.DispatchRequest(t, c.W.Alice, http.MethodPatch,
					"/api/v2/comments/"+comment, map[string]any{"body": tc.later}, ""), http.StatusOK)
			}
			again, err := c.Client.Call(t.Context(), send)
			if err != nil || again.Status != http.StatusOK {
				t.Fatalf("the edit the agent sent again after its answer was lost answered %d %s (%v), want the answer its request key kept", again.Status, again.Body, err)
			}
			if got, body := c.W.ReadPlan(t, c.Path).Rows[0], c.CommentBody(t, comment); got.State != "done" || sends.Load() != 2 || body != tc.now {
				t.Fatalf("after %d sends the row is %s %q and the comment holds %q, want the row done and the comment holding %q", sends.Load(), got.State, got.Reason, body, tc.now)
			}
			if line := c.Undo(t); line.Fields[0].OK != tc.undoes {
				t.Fatalf("the Undo answered %+v, want the field undone: %t", line, tc.undoes)
			}
			if body := c.CommentBody(t, comment); body != tc.undone {
				t.Fatalf("the Undo left the comment holding %q, want %q", body, tc.undone)
			}
		})
	}
}

// A run whose approved edit committed and lost its answer does not wait for its person again once
// the agent sends the edit again, so a decline cannot leave the edit made under a declined plan.
func TestAPersonCannotDeclineAnEditThatCommittedAndLostItsAnswer(t *testing.T) {
	t.Parallel()
	c, comment := startCommentEdit(t)
	routes, sends, losing := testserver.GoingWritesOf(c.W.Server).Handler(), new(atomic.Int32), http.NewServeMux()
	losing.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
		if sends.Add(1) > 1 {
			routes.ServeHTTP(out, r)
			return
		}
		routes.ServeHTTP(httptest.NewRecorder(), r)
		core.WriteErrorForTest(out, r, apicode.InternalError, "internal server error")
	})
	testserver.GoingWritesOf(c.W.Server).Put(losing)
	row := c.Run.Rows[0]
	send := agentwire.CallRequest{Run: c.Run.ID, LeaseToken: c.Run.LeaseToken,
		Step: c.Step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments}
	_, err := c.Client.Call(t.Context(), send)
	apitest.RequireAgentCode(t, err, apicode.AgentCallFailed.FrameName())
	again, err := c.Client.Call(t.Context(), send)
	t.Logf("the edit sent again answered %d %s, error %v", again.Status, again.Body, err)
	seen := c.W.ReadPlan(t, c.Path)
	declined := apitest.DispatchRequest(t, c.W.Alice, http.MethodPut, c.Path+"/plan-review", apiMoveGoing.GoingReviewInputForTest{
		Decision: "reject", Plan: seen.Number, Version: seen.Version}, "")
	if declined.Code == http.StatusOK {
		t.Fatalf("Alice declined the run after the edit was sent again: the plan was %s with its row %s showing %s before the edit, the decline answered %d, and the comment holds %q",
			seen.State, seen.Rows[0].State, seen.Rows[0].Before, declined.Code, c.CommentBody(t, comment))
	}
	if got, body := c.W.ReadPlan(t, c.Path).Rows[0], c.CommentBody(t, comment); got.State != "done" || body != "New words." {
		t.Fatalf("after the refused decline the row is %s and the comment holds %q, want the row done and the comment holding the row's words", got.State, body)
	}
}

// A change whose send committed and lost its answer is not answered again to a person who no longer
// sees its record, and its row does not say that it was not made: the row is done in the words of an
// answer lost, the agent's send again gets no part of the record, and the run keeps no change it
// could undo.
func TestAChangeWhoseAnswerWasLostIsNotAnsweredAgainToAPersonWhoNoLongerSeesItsRecord(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	private := w.VaultIssue(t)
	path, client := w.Propose(t, "Start the vault work", startState(t, private))
	apitest.RequireCommandStatus(t, "approve the state call", w.Review(t, path, w.ReadPlan(t, path), apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	run, step := apitest.ClaimCommandRows(t, client, apitest.RunIDOf(path), []int{0})
	routes, sends, losing := testserver.GoingWritesOf(w.Server).Handler(), new(atomic.Int32), http.NewServeMux()
	losing.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
		if sends.Add(1) > 1 {
			routes.ServeHTTP(out, r)
			return
		}
		routes.ServeHTTP(httptest.NewRecorder(), r)
		core.WriteErrorForTest(out, r, apicode.InternalError, "internal server error")
	})
	testserver.GoingWritesOf(w.Server).Put(losing)
	row := run.Rows[0]
	send := agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
		Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments}
	_, err := client.Call(t.Context(), send)
	apitest.RequireAgentCode(t, err, apicode.AgentCallFailed.FrameName())
	w.LeaveVault(t, private)
	again, err := client.Call(t.Context(), send)
	t.Logf("the state call sent again answered %d %s, error %v", again.Status, again.Body, err)
	landings, read := goingplan.Landings(t.Context(), w.Db.Pool, apitest.RunIDOf(path))
	if read != nil {
		t.Fatal(read)
	}
	for _, landing := range landings {
		if landing.Effect != nil {
			t.Fatalf("after %d sends the run keeps the change %+v of an issue its person no longer sees", sends.Load(), *landing.Effect)
		}
	}
	if strings.Contains(string(again.Body), private) || strings.Contains(string(again.Body), "in_progress") {
		t.Fatalf("the state call sent again for a person who no longer sees its issue answered %d %s, want no part of the issue", again.Status, again.Body)
	}
	var state string
	if err := w.Db.Pool.QueryRow(t.Context(), `select state from going_plan_rows where run_id = $1::uuid and row = 0`, apitest.RunIDOf(path)).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "done" || len(landings) != 1 || !strings.Contains(string(landings[0].Answer.Body), apiMoveGoing.GoingAnswerLostWordsForTest) {
		t.Fatalf("after %d sends, the first of which made the change, the row is %s with the landings %+v; want it done in the words of an answer lost, not left to say it was not made",
			sends.Load(), state, landings)
	}
}
