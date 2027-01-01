//go:build testhooks

package asks_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type planHolder struct{ issue, run string }

type planHolderRig struct {
	testserver.TaskWorkflowRig
	plan      model.Artifact
	architect testserver.TourCaller
	teams     http.Handler
}

func newPlanHolderRig(t *testing.T, text string) planHolderRig {
	t.Helper()
	source := testserver.NewTaskWorkflowRig(t)
	testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), "acme/source")
	plan := testserver.UploadIssueDocument(t, source.Handler, source.Issue.Key, "plan.md", text)
	selected := testserver.UploadIssueDocument(t, source.Handler, source.Issue.Key, "workflow.md", ":::plan_task{#work}\nCarry out the work.\n:::\n")
	apitest.WantStatus(t, "select the workflow document by version", source.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), source.Daemon,
		map[string]any{"source": "owner", "artifact_id": selected.ID, "version": 1, "generation": 1,
			"tasks": []map[string]any{apitest.GraphTask("work")}}), http.StatusOK)
	return planHolderRig{TaskWorkflowRig: source, plan: plan, architect: source.Worker(t, "session-architect"), teams: source.Handler}
}

func (rig planHolderRig) callOfTeam(t *testing.T, path string, caller testserver.TourCaller, body any) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	rig.teams.ServeHTTP(response, rig.RequestFor(t, http.MethodPost, path, caller, body))
	return response
}

func (rig planHolderRig) team(t *testing.T, title string) planHolder {
	t.Helper()
	return rig.activate(t, testserver.CreateProjectIssue(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), title, "Team scope"))
}

func (rig planHolderRig) activate(t *testing.T, issue string) planHolder {
	t.Helper()
	return planHolder{issue: issue, run: testserver.ActivateTaskTeam(t, testserver.TaskWorkflowRig{RouteTour: rig.RouteTour, Issue: apitest.TourIssue{Key: issue}, Daemon: rig.Daemon})}
}

func (rig planHolderRig) teamThatATakeLocksFirst(t *testing.T) planHolder {
	t.Helper()
	for _, title := range []string{
		"Weathered copper kettle", "Migrating geese at dusk", "Bicycle pump repair", "Volcanic soil sample", "Orchestra seating chart",
		"Lighthouse paint order", "Frozen dumpling recipe", "Satellite antenna bolts", "Origami crane lesson", "Harbour tide tables",
	} {
		issue := testserver.CreateProjectIssue(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), title, "Team scope")
		var first bool
		if err := rig.Database.Pool.QueryRow(testwait.Context(t), `select hashtext($1) < hashtext($2)`,
			store.IssueOwner(issue).LockKey(), store.IssueOwner(rig.Issue.Key).LockKey()).Scan(&first); err != nil {
			t.Fatalf("read the order in which owner_lock takes %s and %s: %v", issue, rig.Issue.Key, err)
		}
		if first {
			return rig.activate(t, issue)
		}
	}
	t.Fatalf("owner_lock takes %s before each issue that this test made: give it more titles", rig.Issue.Key)
	return planHolder{}
}

func (rig planHolderRig) take(t *testing.T, holder planHolder) string {
	t.Helper()
	workflow := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the source workflow",
		rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if workflow.PlanCustody == nil || workflow.PlanCustody.ReadinessRevision < 1 {
		t.Fatalf("no plan task in the source workflow: %+v", workflow)
	}
	return apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the source plan for "+holder.issue, rig.callOfTeam(t, "/tasks/@plan/take", rig.Daemon,
		apitest.OutsideTaskTakeBody(holder.issue, holder.run, workflow.PlanCustody.ReadinessRevision, "acme/source", "planner")), http.StatusOK)).Attempt
}

func (rig planHolderRig) giveBack(t *testing.T, holder planHolder, attempt string) {
	t.Helper()
	release := apitest.DecodeBody[struct {
		ID string `json:"release_id"`
	}](t, apitest.WantStatus(t, "close the plan attempt of "+holder.issue, rig.callOfTeam(t, "/tasks/@plan/release/close", testserver.TourPerson("alice"),
		map[string]any{"team_run": holder.run, "attempt": attempt}), http.StatusOK))
	apitest.WantStatus(t, "give the plan of "+holder.issue+" back", rig.callOfTeam(t, "/tasks/@plan/release/open", testserver.TourPerson("alice"),
		map[string]any{"team_run": holder.run, "release_id": release.ID, "ended": []any{}, "verified_team_stop": true}), http.StatusOK)
}

func (rig planHolderRig) hold(t *testing.T, issue string) pgx.Tx {
	t.Helper()
	held, err := rig.Database.Pool.BeginInTurn(testwait.Context(t), func(ctx context.Context, tx pgx.Tx) error {
		return store.LockOwner(ctx, tx, store.IssueOwner(issue))
	})
	if err != nil {
		t.Fatalf("hold issue %s: %v", issue, err)
	}
	testcleanup.Add(t, func() { _ = held.Rollback(context.Background()) })
	return held
}

func commitHeld(t *testing.T, held pgx.Tx) {
	t.Helper()
	if err := held.Commit(testwait.Context(t)); err != nil {
		t.Fatalf("let the held issue go: %v", err)
	}
}

func (rig planHolderRig) send(t *testing.T, method, path string, body any) <-chan *httptest.ResponseRecorder {
	t.Helper()
	request := rig.Request(t, core.ApiRouteForTest{RouteRow: core.RouteRowForTest{Method: method, Pattern: path}}, testserver.TourRequest{As: rig.architect, Body: body}, "")
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.Serve(request) }()
	return answered
}

func (rig planHolderRig) upload(t *testing.T, text string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	return rig.send(t, http.MethodPost, "/api/v1/issues/"+rig.Issue.Key+"/artifacts", map[string]any{
		"name": "plan.md", "content": text + "\n", "precondition": apitest.UploadBase(t, rig.Handler, rig.plan.ID),
	})
}

func (rig planHolderRig) awaitInMemory(t *testing.T, what string, answered <-chan *httptest.ResponseRecorder) {
	t.Helper()
	if response, early := storetest.AwaitWriterInMemory(t, rig.Database, what, answered); early {
		t.Fatalf("%s answered while the issue of the plan's holder was busy: %d %s", what, response.Code, response.Body.String())
	}
}

func (rig planHolderRig) requireUploaded(t *testing.T, text string, answered <-chan *httptest.ResponseRecorder) {
	t.Helper()
	apitest.WantStatus(t, "upload the plan as its holder", testwait.Receive(t, "the upload of the plan to answer", answered), http.StatusCreated)
	if stored := apitest.StoredDocumentText(t, rig.Database, rig.plan.ID); !strings.Contains(stored, text) {
		t.Errorf("the stored plan after the upload = %q, want it to hold %q", stored, text)
	}
}

func TestAPlanHoldersWritesWaitForTheHoldersIssueWithNoConnection(t *testing.T) {
	t.Parallel()
	const replaced, rejected, deleted = "The paragraph to replace.", "Words to reject.", "Words to delete."
	rig := newPlanHolderRig(t, strings.Join([]string{"The original plan.", replaced, rejected, deleted}, "\n\n"))
	documents := testserver.RoutedDocuments(t, rig.Served)
	insertion := func(mark, author, words string) map[string]any {
		apitest.WriteBrowserMark(t, rig.Database, documents, rig.plan.ID, docs.MarkSpec{
			Kind: docs.MarkSuggestion, ID: mark, Attrs: apitest.BrowserSuggestionAttrs(mark, author, "insert"),
		}, words)
		return map[string]any{
			"body": "Add these words.", "anchor": map[string]string{"artifact": rig.plan.Slug, "mark_id": mark},
			"suggestion": map[string]string{"replace_with": words},
		}
	}
	comments := "/api/v1/issues/" + rig.Issue.Key + "/comments"
	replacement := apitest.CreateThreadComment(t, rig.Handler, rig.Issue.Key, map[string]any{
		"body": "Use the revised phrase.", "anchor": map[string]string{"artifact": rig.plan.Slug, "quote": replaced},
		"suggestion": map[string]string{"replace_with": "The suggested paragraph."},
	}, "alice").ID
	toReject := apitest.CreateThreadComment(t, rig.Handler, rig.Issue.Key, insertion("reject-insertion", "user:alice", rejected), "alice").ID
	toDelete := apitest.DecodeBody[model.Comment](t, apitest.WantStatus(t, "suggest words as the architect", testwait.Receive(t, "the architect's suggestion",
		rig.send(t, http.MethodPost, comments, insertion("delete-insertion", "session:session-architect", deleted))), http.StatusCreated)).ID
	holder := rig.team(t, "The plan's holder")
	rig.take(t, holder)

	document := "/api/v1/artifacts/" + rig.plan.ID
	for _, test := range []struct {
		name, method, path string
		body               map[string]any
		status             int
		stored, gone       string
	}{
		{"the accept of a suggestion", http.MethodPost, "/api/v1/comments/" + replacement + "/accept", nil, http.StatusOK, "The suggested paragraph.", replaced},
		{"the reject of an insertion", http.MethodPost, "/api/v1/comments/" + toReject + "/reject", nil, http.StatusOK, "", rejected},
		{"the delete of an insertion", http.MethodDelete, "/api/v1/comments/" + toDelete, nil, http.StatusOK, "", deleted},
		{"an edit", http.MethodPost, document + "/edits", map[string]any{
			"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "An edit."}},
		}, http.StatusOK, "An edit.", ""},
		{"a named version", http.MethodPost, document + "/versions", map[string]any{"summary": "A version"}, http.StatusCreated, "", ""},
		{"an upload", http.MethodPost, "/api/v1/issues/" + rig.Issue.Key + "/artifacts", map[string]any{
			"name": "plan.md", "content": "An uploaded plan.\n",
		}, http.StatusCreated, "An uploaded plan.", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			body := test.body
			if test.name == "an upload" {
				body = apitest.WithFields(body, map[string]any{"precondition": apitest.UploadBase(t, rig.Handler, rig.plan.ID)})
			}
			held := rig.hold(t, holder.issue)
			answered := rig.send(t, test.method, test.path, body)
			rig.awaitInMemory(t, test.name, answered)
			testwait.Until(t, "only the transaction that holds the holder's issue to use a connection", func() (int32, bool) {
				used := rig.Database.Pool.Stat().AcquiredConns()
				return used, used == 1
			})
			commitHeld(t, held)
			apitest.WantStatus(t, test.name, testwait.Receive(t, test.name+" to answer once the holder's issue is free", answered), test.status)
			stored := apitest.StoredDocumentText(t, rig.Database, rig.plan.ID)
			if test.stored != "" && strings.Count(stored, test.stored) != 1 {
				t.Errorf("the stored plan after %s = %q, want %q in it once", test.name, stored, test.stored)
			}
			if test.gone != "" && strings.Contains(stored, test.gone) {
				t.Errorf("the stored plan after %s = %q, want it without %q", test.name, stored, test.gone)
			}
		})
	}
}

func TestWritesThatLockAPlanAndItsHolderInCrossedOrderBothEnd(t *testing.T) {
	t.Parallel()
	rig := newPlanHolderRig(t, "The original plan.")
	holder := rig.teamThatATakeLocksFirst(t)
	rig.take(t, holder)
	for _, test := range []struct {
		name  string
		other bool
	}{{"in one process", false}, {"in two processes, where the other write waits with its lock", true}} {
		t.Run(test.name, func(t *testing.T) {
			begin := rig.Database.Pool.BeginInTurn
			if test.other {
				pool := storetest.Reopened(t, rig.Database, func(*pgxpool.Config) {}).Pool
				begin = func(ctx context.Context, locks func(context.Context, pgx.Tx) error) (pgx.Tx, error) {
					tx, err := pool.Begin(ctx)
					if err != nil {
						return nil, err
					}
					if err := locks(ctx, tx); err != nil {
						_ = tx.Rollback(ctx)
						return nil, err
					}
					return tx, nil
				}
			}
			holds, proceed := make(chan struct{}), make(chan struct{})
			reach, let := sync.OnceFunc(func() { close(holds) }), sync.OnceFunc(func() { close(proceed) })
			testcleanup.Add(t, let)
			reverse := make(chan error, 1)
			ctx := testwait.Context(t)
			go func() {
				reverse <- func() error {
					tx, err := begin(ctx, func(ctx context.Context, tx pgx.Tx) error {
						if err := store.LockOwner(ctx, tx, store.IssueOwner(holder.issue)); err != nil {
							return err
						}
						reach()
						<-proceed
						return store.LockOwner(ctx, tx, store.IssueOwner(rig.Issue.Key))
					})
					if err != nil {
						return err
					}
					return tx.Commit(ctx)
				}()
			}()
			testwait.Receive(t, "the reverse write to hold the holder's issue", holds)
			text := "The holder revises the plan " + test.name + "."
			answered := rig.upload(t, text)
			if test.other {
				if response, early, _ := storetest.AwaitOwnerLockWaiter(t, rig.Database, "the upload", answered); early {
					t.Fatalf("the upload answered while the holder's issue was busy: %d %s", response.Code, response.Body.String())
				}
			} else {
				rig.awaitInMemory(t, "the upload", answered)
			}
			let()
			if err := testwait.Receive(t, "the write that locks the holder's issue first to end", reverse); err != nil {
				t.Errorf("the write that locks the holder's issue first and the plan's issue second: %v", err)
			}
			rig.requireUploaded(t, text, answered)
		})
	}
}

func TestAPlanUploadFollowsTheHolderThatItFindsAfterItsWait(t *testing.T) {
	t.Parallel()
	t.Run("to the issue of a new holder", func(t *testing.T) {
		t.Parallel()
		const text = "Written for the new holder."
		rig := newPlanHolderRig(t, "The original plan.")
		rig.teams, _ = testserver.OneConnectionHandler(t, rig.Served.Deps)
		first, next := rig.team(t, "Weathered copper kettle"), rig.team(t, "Migrating geese at dusk")
		attempt := rig.take(t, first)
		heldFirst := rig.hold(t, first.issue)
		answered := rig.upload(t, text)
		rig.awaitInMemory(t, "the upload", answered)
		rig.giveBack(t, first, attempt)
		rig.take(t, next)
		heldNext := rig.hold(t, next.issue)
		commitHeld(t, heldFirst)
		testwait.Eventually(t, "the upload to wait for the issue of the new holder", func() bool {
			return rig.Database.Pool.WritersWaitingForOwnerForTest(store.IssueOwner(next.issue)) == 1
		})
		commitHeld(t, heldNext)
		rig.requireUploaded(t, text, answered)
	})

	for _, change := range []struct {
		name, text, code string
		status           int
		make             func(t *testing.T, rig planHolderRig, holder planHolder, attempt string, held pgx.Tx)
	}{
		{"and is refused where the plan's own issue closed", "Written after the plan's issue closed.", "ISSUE_CLOSED", http.StatusConflict,
			func(t *testing.T, rig planHolderRig, _ planHolder, _ string, _ pgx.Tx) {
				apitest.SeedExec(t, rig.Database, "close the plan's issue", `update issues set status = 'done', closed_at = now() where key = $1`, rig.Issue.Key)
			}},
		{"and is refused where the holder gave the plan back", "Written after the plan went back.", "STATE_STALE", http.StatusConflict,
			func(t *testing.T, rig planHolderRig, holder planHolder, attempt string, _ pgx.Tx) {
				rig.giveBack(t, holder, attempt)
			}},
		{"and is refused where another session became the holder's architect", "Written by an architect who was replaced.", "ROLE_HOLDER_FORBIDDEN", http.StatusForbidden,
			func(t *testing.T, _ planHolderRig, holder planHolder, _ string, held pgx.Tx) {
				if _, err := held.Exec(testwait.Context(t), `update issue_role_session_holders set session = 'session-architect-new'
					where issue_key = $1 and role = 'architect'`, holder.issue); err != nil {
					t.Fatalf("replace the architect of the plan's holder: %v", err)
				}
			}},
	} {
		t.Run(change.name, func(t *testing.T) {
			t.Parallel()
			rig := newPlanHolderRig(t, "The original plan.")
			rig.teams, _ = testserver.OneConnectionHandler(t, rig.Served.Deps)
			holder := rig.team(t, "Weathered copper kettle")
			attempt := rig.take(t, holder)
			before := apitest.UploadedVersionCount(t, rig.Database, rig.plan.ID)
			held := rig.hold(t, holder.issue)
			answered := rig.upload(t, change.text)
			rig.awaitInMemory(t, "the upload", answered)
			change.make(t, rig, holder, attempt, held)
			commitHeld(t, held)
			response := testwait.Receive(t, "the upload to answer once the holder's issue is free", answered)
			if refusal := apitest.DecodeBody[apitest.ApiErrorBody](t, response); response.Code != change.status || refusal.Code != change.code {
				t.Errorf("the upload got %d %+v, want %d %s", response.Code, refusal, change.status, change.code)
			}
			if after := apitest.UploadedVersionCount(t, rig.Database, rig.plan.ID); after != before {
				t.Errorf("the refused upload left %d versions of the plan, want the %d before it", after, before)
			}
			if stored := apitest.StoredDocumentText(t, rig.Database, rig.plan.ID); strings.Contains(stored, change.text) {
				t.Errorf("the stored plan after the refused upload = %q, want it without %q", stored, change.text)
			}
		})
	}
}
