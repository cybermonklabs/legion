//go:build testhooks

package going_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	lastTryAtOnce = time.Nanosecond
)

type pauseDoing struct {
	clock.Clock
	do func()
}

func (c pauseDoing) Sleep(ctx context.Context, d time.Duration) error {
	c.do()
	return c.Clock.Sleep(ctx, d)
}

func TestCommandBarClosesAnIssueOnceTheNewerElementOfItsDocumentIsGone(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
	created := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]string{"name": "newer.md", "content": apitest.AskSpec}, "")
	apitest.RequireCommandStatus(t, "attach a document", created, http.StatusCreated)
	document := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created).Artifact.ID
	service := api.ServerDepsForTest(w.Server).Docs.(testserver.ContentWriteRecorder).Service
	apitest.SettleNow(t, service, w.Db, document)
	apitest.RequireBlockAsk(t, w.Alice, issue, document, "a1")
	if err := service.InjectUnknownElementForTest(t.Context(), document); err != nil {
		t.Fatalf("write an element a newer build knows: %v", err)
	}
	path := w.ApproveClose(t, issue)
	answers := w.RecordWrites()
	agent, run := w.PlannerClaims(t, lastTryAtOnce)
	agent.Clock = pauseDoing{Clock: agent.Clock, do: func() {
		if err := service.Evict(t.Context(), document); err != nil {
			t.Error(err)
		}
		if err := docs.AppendStoredChangeForTest(t.Context(), w.Db, document, func(tx *crdt.Transaction, fragment *crdt.YXmlFragment) error {
			fragment.Delete(tx, fragment.Len()-1, 1)
			return nil
		}); err != nil {
			t.Errorf("remove the newer element: %v", err)
		}
	}}
	agent.Work(t.Context(), run)
	w.RequireClosedOnce(t, path, issue)
	if told := answers(); len(told) != 2 || !strings.HasSuffix(told[0], " "+apicode.DocNewerContent.Name()) {
		t.Fatalf("the route answered %q, want %s and then the close", told, apicode.DocNewerContent.Name())
	}
}

func TestCommandBarClosesAnIssueOnceItsParentHoldsStill(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), testserver.NewCommandWitness(t)
	keys := []string{testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work"), w.FileIssue(t, "Harbour work"),
		w.FileIssue(t, "Pier work"), w.FileIssue(t, "Hull work")}
	rows, err := w.Db.Pool.Query(ctx, `select key from unnest($1::text[]) as key order by hashtext('issue:' || key)`, keys)
	if err != nil {
		t.Fatal(err)
	}
	ordered, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	first, second, third, child := ordered[0], ordered[1], ordered[2], ordered[3]
	apitest.SeedExec(t, w.Db, "give the child a parent", `update issues set parent_key = $1 where key = $2`, first, child)
	path := w.ApproveClose(t, child)

	childGate, err := w.Db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer childGate.Rollback(ctx)
	if err := store.LockOwner(ctx, childGate, store.IssueOwner(child)); err != nil {
		t.Fatal(err)
	}
	done := w.PlannerCarriesOutAside(t, time.Hour)
	apitest.WaitForDatabaseLocks(t, childGate, 1)
	parentGate, err := w.Db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer parentGate.Rollback(ctx)
	if err := store.LockOwner(ctx, parentGate, store.IssueOwner(second)); err != nil {
		t.Fatal(err)
	}
	if _, err := childGate.Exec(ctx, `update issues set parent_key = $1 where key = $2`, second, child); err != nil {
		t.Fatal(err)
	}
	if err := childGate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	apitest.WaitForDatabaseLocks(t, parentGate, 1)
	if _, err := parentGate.Exec(ctx, `update issues set parent_key = $1 where key = $2`, third, child); err != nil {
		t.Fatal(err)
	}
	if err := parentGate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the planner to carry out the close", done)
	w.RequireClosedOnce(t, path, child)
}

var approverStarts = []struct {
	name    string
	approve func(w testserver.CommandWitness, t *testing.T, issue string) string
}{
	{"a run started with a personal token", testserver.CommandWitness.ApproveTokenClose},
	{"a run started in the browser", testserver.CommandWitness.ApproveClose},
}

func TestCommandBarWritesAnApprovedChangeOnceTheApproversMembershipIsConfirmedAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range approverStarts {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
			path := tc.approve(w, t, issue)
			w.LapseMembershipInWrites(t, 1)
			answers := w.RecordWrites()
			w.PlannerCarriesOut(t, time.Hour)
			w.RequireClosedOnce(t, path, issue)
			if told := answers(); len(told) != 2 || told[0] != "503 "+apicode.SigninUnavailable.Name() || told[1] != "200 " {
				t.Fatalf("the route answered %q, want 503 %s and then 200", told, apicode.SigninUnavailable.Name())
			}
		})
	}
}

func TestCommandBarFailsAChangeWhenTheApproversMembershipCannotBeConfirmedInsideItsLastTry(t *testing.T) {
	t.Parallel()
	for _, tc := range approverStarts {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
			path := tc.approve(w, t, issue)
			before := w.Issues(t)
			w.LapseMembershipInWrites(t, agentwire.RowTries)
			answers := w.RecordWrites()
			w.PlannerCarriesOut(t, lastTryAtOnce)
			refused := "503 " + apicode.SigninUnavailable.Name()
			w.RequireSignInFailed(t, path, before, refused)
			if told := answers(); len(told) != agentwire.RowTries || slices.ContainsFunc(told, func(answer string) bool { return answer != refused }) {
				t.Fatalf("the route answered %q, want %s on each of the three tries", told, refused)
			}
		})
	}
}

func TestCommandBarWritesNothingForAnApproverWhoseSignInEnded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		inside  bool
		browser bool
	}{
		{"before the write", false, false},
		{"inside the write's transaction", true, false},
		{"before the write of a run started in the browser", false, true},
		{"inside the write's transaction of a run started in the browser", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, w := t.Context(), testserver.NewCommandWitness(t)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
			path := ""
			if tc.browser {
				path = w.ApproveClose(t, issue)
			} else {
				path = w.ApproveTokenClose(t, issue)
			}
			before := w.Issues(t)
			answers := w.RecordWrites()
			end := func() {
				t.Helper()
				if err := api.ServerDepsForTest(w.Server).Identity.(identity.CookieIdentity).Sessions.RevokeSessions(ctx, apitest.CommandWitnessAlice); err != nil {
					t.Fatalf("sign the approver out: %v", err)
				}
			}
			if tc.inside {
				gate, err := w.Db.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer gate.Rollback(ctx)
				if err := store.LockOwner(ctx, gate, store.IssueOwner(issue)); err != nil {
					t.Fatal(err)
				}
				done := w.PlannerCarriesOutAside(t, time.Hour)
				apitest.WaitForDatabaseLocks(t, gate, 1)
				end()
				if err := gate.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				testwait.Receive(t, "the planner to stop", done)
			} else {
				agent, run := w.PlannerClaims(t, time.Hour)
				end()
				agent.Work(ctx, run)
			}
			w.Unchanged(t, before)
			var state, reason, row string
			var landings int
			if err := w.Db.Pool.QueryRow(ctx, `select r.state, coalesce(r.stop_reason, ''),
				(select state from going_plan_rows where run_id = r.id and plan = 1 and row = 0),
				(select count(*) from going_plan_landings where run_id = r.id)
				from going_runs r where r.id = $1::uuid`, strings.TrimPrefix(path, apitest.CommandBarRuns+"/")).Scan(&state, &reason, &row, &landings); err != nil {
				t.Fatal(err)
			}
			ended, _ := going.GoingEndReasonForTest(going.GoingGrantSessionEndedForTest, "")
			if state != "stopped" || reason != ended || row != "approved" || landings != 0 {
				t.Fatalf("the run is %s %q, its change %s with %d landings; want it stopped %q, since the approval moved the run "+
					"to the sign-in that ended, and the change unwritten", state, reason, row, landings, ended)
			}
			if told := answers(); slices.Contains(told, "503 "+apicode.SigninUnavailable.Name()) {
				t.Fatalf("the route answered %q; an ended sign-in is no sign-in that could not be confirmed", told)
			}
		})
	}
}

func TestARowCheckTellsAnApprovalTheIssuerCannotConfirmFromAnEndedSignIn(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
	run := strings.TrimPrefix(w.ApproveClose(t, issue), apitest.CommandBarRuns+"/")
	check := func() *apirefusal.AgentRefusal {
		if err := going.ServerConfirmGoingApprovalForTest(w.Server.Server, ctx, w.Db.Pool, run, 1, apitest.CommandWitnessAlice); err != nil {
			return going.ServerGoingRowCheckRefusalForTest(w.Server.Server, run, "the reviewer's sign-in is no longer current", err)
		}
		return nil
	}
	if refusal := check(); refusal != nil {
		t.Fatalf("a standing approval answers %v", refusal)
	}
	apitest.SeedExec(t, w.Db, "lapse the approver's membership", `update people set confirmed_at = now() - interval '2 hours' where email = $1`, apitest.CommandWitnessAlice)
	if refusal := check(); refusal == nil || refusal.Code != apicode.AgentSignInUnavailable.FrameName() {
		t.Fatalf("an approval the issuer cannot confirm now answers %v, want %s", refusal, apicode.AgentSignInUnavailable.FrameName())
	}
	if err := api.ServerDepsForTest(w.Server).Identity.(identity.CookieIdentity).Sessions.RevokeSessions(ctx, apitest.CommandWitnessAlice); err != nil {
		t.Fatal(err)
	}
	if refusal := check(); refusal == nil || refusal.Code != apicode.AgentWriteNotApproved.FrameName() {
		t.Fatalf("an approval whose sign-in ended answers %v, want %s", refusal, apicode.AgentWriteNotApproved.FrameName())
	}
}

func TestCommandBarKeepsOnlyARefusalThatAnotherTryCannotChange(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", 2*agentwire.CallBodyLimit)
	for _, tc := range []struct {
		name, words string
		code        apicode.Code
		state, told string
		retry       bool
	}{
		{"DOC_NEWER_CONTENT", "a newer build wrote an element of the document", apicode.DocNewerContent, "done", "", false},
		{"DOC_NEWER_CONTENT with a cut body", long, apicode.DocNewerContent, "done", "", false},
		{"PARENT_CONTENDED", "the parent moved at each attempt", apicode.ParentContended, "done", "", false},
		{"PARENT_CONTENDED with a cut body", long, apicode.ParentContended, "done", "", false},
		{"RANK_CONTENDED", "the neighbours moved", apicode.RankContended, "done", "", false},
		{"CLAIM_CONTENDED", "the claim moved twice", apicode.ClaimContended, "done", "", false},
		{"ROUTE_CHANGED", "the delivery route moved", apicode.RouteChanged, "done", "", false},
		{"EDIT_QUEUE_FULL", "the document's queue of edits is full", apicode.EditQueueFull, "done", "", false},
		{"ISSUE_CHANGED with a cut body", long, apicode.IssueChanged, "waiting", "", false},
		{"ISSUE_CLOSED", "the issue is closed", apicode.IssueClosed, "failed", "the issue is closed", false},
		{"ISSUE_CLAIMED", "session s-1 (the sealed rewrite) claimed this issue", apicode.IssueClaimed, "failed", "the issue's claim is held by someone else", false},
		{"PARENT_STATUS_CONFLICT with a cut body", long, apicode.ParentStatusConflict, "failed", going.GoingRowRefusedWordsForTest, false},
		{"STATE_STALE", "the issue's state moved", apicode.StateStale, "failed", "the issue's state moved", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
			path := w.ApproveClose(t, issue)
			before := w.Issues(t)
			writes := w.AnswerFirstWrites(1, tc.code, tc.words)
			w.PlannerCarriesOut(t, lastTryAtOnce)
			row, want := w.ReadPlan(t, path).Rows[0], int32(1)
			if tc.state == "done" {
				want = 2
			}
			if row.State != tc.state || row.Reason != tc.told || writes.Load() != want {
				t.Fatalf("after %s the change is %s %q after %d writes, want %s %q after %d, since a refusal that may pass "+
					"is tried again and only one that another try cannot change is kept", tc.code.Name(), row.State, row.Reason, writes.Load(), tc.state, tc.told, want)
			}
			if row.Retry != tc.retry {
				t.Fatalf("after %s the %s change says that asking again may pass: %t, want %t", tc.code.Name(), row.State, row.Retry, tc.retry)
			}
			if tc.state == "done" {
				w.RequireClosedOnce(t, path, issue)
				return
			}
			w.Unchanged(t, before)
		})
	}
}

func TestCommandBarFailsAChangeWhoseRefusalNeverPassesAndGoesOn(t *testing.T) {
	t.Parallel()
	for _, refusal := range []struct {
		name, words string
		code        apicode.Code
		reason      string
	}{
		{"a refusal that passes by itself", "a newer build wrote an element of the document", apicode.DocNewerContent, "a newer build wrote an element of the document"},
		{"a busy issue", "the issue is busy", apicode.EditQueueFull, "the issue is busy"},
		{"a fault of the server", "internal server error", apicode.InternalError, going.GoingRowUnwrittenWordsForTest},
		{"a holder that could not be asked", "whether session s-1 (the sealed rewrite) is still working", apicode.EnvoyUnavailable, going.GoingRowRefusedWordsForTest},
	} {
		for _, behind := range []struct {
			name, state, reason string
			needs               []int
			closed              int
		}{
			{"before an unrelated change", "done", "", nil, 1},
			{"before a change that needs it", "skipped", "Change 1 was not made, and this one needs it.", []int{0}, 0},
		} {
			t.Run(refusal.name+" "+behind.name, func(t *testing.T) {
				t.Parallel()
				w := testserver.NewCommandWitness(t)
				first, second := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work"), w.FileIssue(t, "Harbour work")
				later := apitest.GoingClose(t, second)
				later.Needs = behind.needs
				path, _ := w.Propose(t, "close both", apitest.GoingClose(t, first), later)
				apitest.RequireCommandStatus(t, "approve both closes", w.Review(t, path, w.ReadPlan(t, path),
					apitest.CommandTick{Row: 0, Tick: true}, apitest.CommandTick{Row: 1, Tick: true}), http.StatusOK)
				w.AnswerWritesTo(first, refusal.code, refusal.words)
				w.PlannerCarriesOut(t, lastTryAtOnce)
				rows := w.Reaches(t, path, "done").Plan.Rows
				if rows[0].State != "failed" || rows[0].Reason != refusal.reason || rows[1].State != behind.state || rows[1].Reason != behind.reason {
					t.Fatalf("after the last try the changes are %s %q and %s %q, want failed %q and %s %q",
						rows[0].State, rows[0].Reason, rows[1].State, rows[1].Reason, refusal.reason, behind.state, behind.reason)
				}
				if !rows[0].Retry || rows[1].Retry {
					t.Fatalf("after the last try the failed change says that asking again may pass: %t, and the %s one: %t; want true and false",
						rows[0].Retry, rows[1].State, rows[1].Retry)
				}
				var closedFirst, closedSecond int
				if err := w.Db.Pool.QueryRow(t.Context(), `select
					count(*) filter (where issue_key = $2), count(*) filter (where issue_key = $3)
					from events where type = 'issue.closed' and actor->'act'->>'run' = $1`,
					strings.TrimPrefix(path, apitest.CommandBarRuns+"/"), first, second).Scan(&closedFirst, &closedSecond); err != nil {
					t.Fatal(err)
				}
				if closedFirst != 0 || closedSecond != behind.closed {
					t.Fatalf("the run closed %s %d times and %s %d times, want 0 and %d", first, closedFirst, second, closedSecond, behind.closed)
				}
			})
		}
	}
}

func TestCommandBarFailsAChangeWhileTheApproversSignInCannotBeConfirmed(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
	path := w.ApproveClose(t, issue)
	before := w.Issues(t)
	w.AnswerWritesTo(issue, apicode.SigninUnavailable, "the sign-in could not be confirmed")
	w.PlannerCarriesOut(t, lastTryAtOnce)
	w.RequireSignInFailed(t, path, before, apicode.SigninUnavailable.Name())
}

func TestCommandBarKeepsAChangeItWroteThoughTheAnswerOfItsLastTryWasLost(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
	path := w.ApproveClose(t, issue)
	routes, losing, writes := testserver.GoingWritesOf(w.Server).Handler(), http.NewServeMux(), new(atomic.Int32)
	losing.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
		if writes.Add(1) == agentwire.RowTries {
			routes.ServeHTTP(httptest.NewRecorder(), r)
		}
		core.WriteErrorForTest(out, r, apicode.InternalError, "internal server error")
	})
	testserver.GoingWritesOf(w.Server).Put(losing)
	w.PlannerCarriesOut(t, lastTryAtOnce)
	w.RequireClosedOnce(t, path, issue)
	if writes.Load() != agentwire.RowTries {
		t.Fatalf("the planner sent %d writes, want two refused ones and the last", writes.Load())
	}
}

// A keyed create keeps what it made in the transaction of its own write, so a create whose
// answer the route lost still names the issue it filed, and its Undo closes that issue.
func TestCommandBarNamesAndUndoesACreateWhoseAnswerWasLost(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Summer ferry service")
	path, _ := w.Propose(t, "file the ferry work", apitest.CommandCall(t, http.MethodPost, "/api/v2/issues",
		map[string]any{"project": apitest.CommandWitnessProject, "title": "Ferry work"}))
	apitest.RequireCommandStatus(t, "approve the create", w.Review(t, path, w.ReadPlan(t, path), apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	routes, losing := testserver.GoingWritesOf(w.Server).Handler(), http.NewServeMux()
	losing.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
		routes.ServeHTTP(httptest.NewRecorder(), r)
		core.WriteErrorForTest(out, r, apicode.KeyCommitted, "the write landed, but Dispatch lost its answer")
	})
	testserver.GoingWritesOf(w.Server).Put(losing)
	w.PlannerCarriesOut(t, lastTryAtOnce)
	row := w.Reaches(t, path, "done").Plan.Rows[0]
	made := w.Filed(t, "Ferry work")
	if row.State != "done" || row.Reason != "" || row.Created != made.Key {
		t.Fatalf("the create is %s %q and names %q, want done naming %s", row.State, row.Reason, row.Created, made.Key)
	}
	testserver.GoingWritesOf(w.Server).Put(routes)
	w.RequireRunOffersUndo(t, path)
	w.Undo(t, path, http.StatusOK)
	if undone := w.Filed(t, "Ferry work"); undone.Status != "done" {
		t.Fatalf("after the Undo %s is %s, want done", undone.Key, undone.Status)
	}
}

// A change that names the issue an earlier change creates is skipped with the plan's own words
// where that change is done and made none.
func TestCommandBarSkipsAChangeWhoseEarlierCreateMadeNoIssue(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	parent := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Summer ferry service")
	child := w.NewChild(t, "Put the fare chart at the gangway", parent)
	path, _ := w.Propose(t, "Create a beacon test, then move the fare chart under it",
		apitest.CommandCall(t, http.MethodPost, "/api/v2/issues", map[string]any{
			"project": apitest.CommandWitnessProject, "parent": parent, "title": "Test the navigation beacon"}),
		agentwire.PlanChange{Tool: agentwire.ToolDispatch, Needs: []int{0}, Arguments: apitest.CommandJSON(t, map[string]any{
			"method": http.MethodPatch, "path": "/api/v2/issues/" + child, "body": map[string]any{"parent": "$0"}})})
	apitest.RequireCommandStatus(t, "approve both changes", w.Review(t, path, w.ReadPlan(t, path),
		apitest.CommandTick{Row: 0, Tick: true}, apitest.CommandTick{Row: 1, Tick: true}), http.StatusOK)
	before := w.Issues(t)
	apitest.SeedExec(t, w.Db, "end the create with no issue", `update going_plan_rows set state = 'done' where run_id = $1::uuid and row = 0`,
		strings.TrimPrefix(path, apitest.CommandBarRuns+"/"))
	w.PlannerCarriesOut(t, 0)
	const want = "required change 0 made no record"
	if row := w.Reaches(t, path, "done").Plan.Rows[1]; row.State != "skipped" || row.Reason != want {
		t.Errorf("the change that needs the issue is %s %q, want it skipped with %q", row.State, row.Reason, want)
	}
	w.Unchanged(t, before)
}
