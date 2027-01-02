//go:build testhooks

package going_test

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestUndoKeepsAnIssueTheRunMadeOnceAnotherPersonWroteInIt(t *testing.T) {
	t.Parallel()
	const title = "Harbour survey"
	for _, tc := range []struct {
		name  string
		write func(t *testing.T, w testserver.CommandWitness, made string)
	}{
		{name: "nobody", write: func(*testing.T, testserver.CommandWitness, string) {}},
		{name: "text_in_its_spec", write: func(t *testing.T, w testserver.CommandWitness, made string) {
			t.Helper()
			apitest.RequireCommandStatus(t, "Bob writes in the spec", apitest.DispatchRequest(t, w.Bob, http.MethodPost,
				"/api/v1/issues/"+made+"/artifacts/spec/edits", map[string]any{
					"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": "Bob sounded the east channel."}}, "summary": "edit",
				}, ""), http.StatusOK)
		}},
		{name: "a_document_of_its_own", write: func(t *testing.T, w testserver.CommandWitness, made string) {
			t.Helper()
			apitest.RequireCommandStatus(t, "Bob writes a document in the issue", apitest.DispatchRequest(t, w.Bob, http.MethodPost,
				"/api/v1/issues/"+made+"/artifacts", map[string]any{"name": "soundings.md", "content": "The east channel is deep."}, ""), http.StatusCreated)
		}},
		{name: "a_sub_issue_made_under_it", write: func(t *testing.T, w testserver.CommandWitness, made string) {
			t.Helper()
			apitest.RequireCommandStatus(t, "Bob files a sub-issue", apitest.DispatchRequest(t, w.Bob, http.MethodPost, "/api/v2/issues",
				map[string]any{"project": apitest.CommandWitnessProject, "title": "Sound the east channel", "parent": made}, ""), http.StatusCreated)
		}},
		{name: "a_sub_issue_moved_under_it", write: func(t *testing.T, w testserver.CommandWitness, made string) {
			t.Helper()
			child := w.FileIssue(t, "Sound the east channel")
			apitest.RequireCommandStatus(t, "Bob moves a sub-issue under the issue", apitest.DispatchRequest(t, w.Bob, http.MethodPatch,
				"/api/v2/issues/"+child, map[string]any{"parent": made}, ""), http.StatusOK)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
			path := w.CarryOutAll(t, "file the harbour survey", apitest.CommandCall(t, http.MethodPost, "/api/v2/issues",
				map[string]any{"project": apitest.CommandWitnessProject, "title": title}))
			var made string
			if err := w.Db.Pool.QueryRow(t.Context(), `select key from issues where title = $1`, title).Scan(&made); err != nil {
				t.Fatalf("find the issue the run made: %v", err)
			}
			tc.write(t, w, made)
			line := undoLineOf(t, w.Undo(t, path, http.StatusOK), 0)
			var status string
			if err := w.Db.Pool.QueryRow(t.Context(), `select status from issues where key = $1`, made).Scan(&status); err != nil {
				t.Fatal(err)
			}
			if tc.name == "nobody" {
				requireMadeIssueClosed(t, line)
				if status != "done" {
					t.Fatalf("control: with nobody writing in it, Undo left the issue the run made %s, want done", status)
				}
				return
			}
			bob := goingplan.UndoWriter{Kind: "user", ID: apitest.CommandWitnessBob}
			requireUndoField(t, line, "status", false, "kept; the field is no longer the run's change")
			if by := line.Fields[0].By; by == nil || *by != bob {
				t.Errorf("Undo names %+v as the later writer, want %+v", by, bob)
			}
			if status == "done" {
				t.Errorf("Undo closed the issue the run made after Bob wrote in it")
			}
		})
	}
}

func TestUndoClosesAnIssueTheRunMadeWithASubIssueTheRunMadeUnderIt(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	child := apitest.CommandCall(t, http.MethodPost, "/api/v2/issues",
		map[string]any{"project": apitest.CommandWitnessProject, "title": "Sound the east channel", "parent": "$0"})
	child.Needs = []int{0}
	path := w.CarryOutAll(t, "file the harbour survey and its soundings", apitest.CommandCall(t, http.MethodPost, "/api/v2/issues",
		map[string]any{"project": apitest.CommandWitnessProject, "title": "Harbour survey"}), child)
	undone := w.Undo(t, path, http.StatusOK)
	requireMadeIssueClosed(t, undoLineOf(t, undone, 1))
	requireMadeIssueClosed(t, undoLineOf(t, undone, 0))
	var open int
	if err := w.Db.Pool.QueryRow(t.Context(), `select count(*) from issues where title in ('Harbour survey', 'Sound the east channel') and status <> 'done'`).Scan(&open); err != nil || open != 0 {
		t.Fatalf("Undo left %d of the two issues the run made open (%v), want both closed", open, err)
	}
}

func TestUndoNamesNoLaterWriterOfASubIssueItsPersonMayNotSee(t *testing.T) {
	t.Parallel()
	bob := goingplan.UndoWriter{Kind: "user", ID: apitest.CommandWitnessBob}
	for _, private := range []bool{false, true} {
		name, want, sees := "public_control", &bob, http.StatusOK
		if private {
			name, want, sees = "private", nil, http.StatusNotFound
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
			testserver.CreateTestIssue(t, w.Bob, "VAULT", "Vault work")
			if private {
				apitest.SeedExec(t, w.Db, "make VAULT bob's private project", `update projects set owner = $1, visibility = 'private' where key = 'VAULT'`, apitest.CommandWitnessBob)
			}
			path := w.CarryOutAll(t, "file the harbour survey", apitest.CommandCall(t, http.MethodPost, "/api/v2/issues",
				map[string]any{"project": apitest.CommandWitnessProject, "title": "Harbour survey"}))
			var made string
			if err := w.Db.Pool.QueryRow(t.Context(), `select key from issues where title = 'Harbour survey'`).Scan(&made); err != nil {
				t.Fatalf("find the issue the run made: %v", err)
			}
			apitest.RequireCommandStatus(t, "Bob files a sub-issue in VAULT", apitest.DispatchRequest(t, w.Bob, http.MethodPost, "/api/v2/issues",
				map[string]any{"project": "VAULT", "title": "Vault soundings", "parent": made}, ""), http.StatusCreated)
			var child string
			if err := w.Db.Pool.QueryRow(t.Context(), `select key from issues where title = 'Vault soundings'`).Scan(&child); err != nil {
				t.Fatalf("find the sub-issue: %v", err)
			}
			apitest.RequireCommandStatus(t, "alice reads the sub-issue", apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v2/issues/"+child, nil, ""), sees)
			kept := func(where string, line goingplan.UndoLine) {
				t.Helper()
				requireUndoField(t, line, "status", false, "kept; the field is no longer the run's change")
				if by := line.Fields[0].By; !reflect.DeepEqual(by, want) {
					t.Errorf("%s names %+v as the later writer, want %+v", where, by, want)
				}
			}
			kept("the Undo", undoLineOf(t, w.UndoKeyed(t, path, "undo-the-survey", http.StatusOK), 0))
			again := httptest.NewRequest(http.MethodPut, path+"/reversal", nil)
			again.Header.Set(contracts.IdempotencyKeyHeader, "undo-the-survey")
			replay := httptest.NewRecorder()
			w.Alice.ServeHTTP(replay, again)
			apitest.RequireCommandStatus(t, "repeat the Undo under its key", replay, http.StatusOK)
			if !apitest.Replayed(replay) {
				t.Fatalf("the repeated Undo was not answered from its key: %s", replay.Body)
			}
			kept("the stored answer of the Undo", undoLineOf(t, apitest.DecodeBody[goingplan.Undo](t, replay), 0))
			kept("the run's reversals", undoLineOf(t, goingplan.Undo{Lines: readCommandRun(t, w, path).Reversals}, 0))
		})
	}
}

func requireMadeIssueClosed(t *testing.T, line goingplan.UndoLine) {
	t.Helper()
	if len(line.Fields) != 2 || line.Fields[0].Field != "status" || !line.Fields[0].OK || line.Fields[0].Message != "reversed" ||
		line.Fields[1].Field != "issue" || line.Fields[1].OK || !goingplan.BesideReceipt(line.Fields, 1) {
		t.Fatalf("change %d undid %+v, want its status reversed and the issue it made named as staying", line.Row+1, line.Fields)
	}
}

func TestEveryEventKindInAnIssueTheRunMadeIsALaterWriteUnlessUndoListsItAsNoWrite(t *testing.T) {
	t.Parallel()
	const run = "6f4fa5fd-1783-4b4c-a62d-3448718864ab"
	w := testserver.NewCommandWitness(t)
	made := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Harbour survey")
	unwritten := apiMoveGoing.GoingUnwrittenKindsForTest()
	if len(unwritten) == 0 {
		t.Fatal("Undo lists no kind as no write, so no control can show the list at work")
	}
	for _, kind := range unwritten {
		if !slices.Contains(contracts.DispatchEventTypes, kind) {
			t.Errorf("Undo lists %q as no write, and Dispatch writes no event of that kind", kind)
		}
	}
	byBob := map[string]any{"kind": "user", "id": apitest.CommandWitnessBob}
	bob := goingplan.UndoWriter{Kind: "user", ID: apitest.CommandWitnessBob}
	later := func(t *testing.T, kind string, actor map[string]any, among []string) (*goingplan.UndoWriter, bool) {
		t.Helper()
		ctx := t.Context()
		tx, err := w.Db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			t.Fatalf("turn the triggers off for an event of every kind: %v", err)
		}
		var after int
		if err := tx.QueryRow(ctx, `select last_seq from issues where key = $1`, made).Scan(&after); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `insert into events (issue_key, seq, type, actor, payload, notify) values ($1, $2, $3, $4, '{}', false)`,
			made, after+1, kind, actor); err != nil {
			t.Fatalf("write a %s in the issue: %v", kind, err)
		}
		writer, newer, err := apiMoveGoing.GoingLaterWriterAmongForTest(ctx, tx, *model.ServerViewer, made, run, "status", after, true, among)
		if err != nil {
			t.Fatalf("read the later writer after a %s: %v", kind, err)
		}
		return writer, newer
	}
	counted := 0
	for _, kind := range contracts.DispatchEventTypes {
		writer, newer := later(t, kind, byBob, unwritten)
		switch {
		case slices.Contains(unwritten, kind):
			if newer {
				t.Errorf("Bob's %s counts as a later write, and Undo lists it as no write", kind)
			}
		case !newer:
			t.Errorf("Bob's %s in the issue the run made does not count as a later write", kind)
		case writer == nil || *writer != bob:
			t.Errorf("Bob's %s names %+v as the later writer, want %+v", kind, writer, bob)
		default:
			counted++
		}
	}
	if counted == 0 {
		t.Fatalf("the walk of %d event kinds counted none as a later write", len(contracts.DispatchEventTypes))
	}
	dropped := unwritten[0]
	rest := slices.DeleteFunc(slices.Clone(unwritten), func(kind string) bool { return kind == dropped })
	if writer, newer := later(t, dropped, byBob, rest); !newer || writer == nil || *writer != bob {
		t.Errorf("control: with %s taken off the list, Bob's %s gives the later writer %+v, %t; want Bob", dropped, dropped, writer, newer)
	}
	byTheRun := map[string]any{"kind": "user", "id": apitest.CommandWitnessAlice, "act": map[string]any{"run": run}}
	if _, newer := later(t, "artifact.version", byTheRun, unwritten); newer {
		t.Error("the run's own artifact.version counts as a later write")
	}
	settlement := goingplan.UndoWriter{Kind: "system", ID: "document-settlement"}
	bySettlement := map[string]any{"kind": settlement.Kind, "id": settlement.ID}
	if writer, newer := later(t, "artifact.version", bySettlement, unwritten); !newer || writer == nil || *writer != settlement {
		t.Errorf("a version of several people's typing that Dispatch credits to itself gives the later writer %+v, %t; want %+v", writer, newer, settlement)
	}
}
