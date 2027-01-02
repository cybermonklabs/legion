//go:build testhooks

package issues_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (plan storedPlan) readableAgain(t *testing.T) func() {
	t.Helper()
	var text string
	if err := plan.database.Pool.QueryRow(t.Context(), `
		select markdown from artifact_versions where artifact_id = $1::uuid and number = 1`, plan.id).Scan(&text); err != nil {
		t.Fatalf("read the text of the stored plan: %v", err)
	}
	return func() {
		t.Helper()
		plan.setText(t, text)
		plan.setSchema(t, pmdoc.SchemaVersion())
		plan.selectVersion(t, 1)
	}
}

func (plan storedPlan) standing(t *testing.T, issue string) string {
	t.Helper()
	var status string
	if err := plan.database.Pool.QueryRow(t.Context(), `select status from issues where key = $1`, issue).Scan(&status); err != nil {
		t.Fatalf("read the status of %s: %v", issue, err)
	}
	return fmt.Sprintf("%s at %d", status, apitest.IssueLastSeq(t, plan.database, issue))
}

func requireReplayed(t *testing.T, repeat, first *httptest.ResponseRecorder) {
	t.Helper()
	if repeat.Code != first.Code || repeat.Body.String() != first.Body.String() || !apitest.Replayed(repeat) {
		t.Errorf("the repeat answers %d %s, replayed %t, want the kept %d %s", repeat.Code, repeat.Body.String(), apitest.Replayed(repeat),
			first.Code, first.Body.String())
	}
}

func requireRanAfresh(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	apitest.WantStatus(t, what, response, http.StatusOK)
	if apitest.Replayed(response) {
		t.Errorf("%s: the answer is marked as replayed", what)
	}
}

// TestAChangeToDoneAnswersForAStoredPlanThatItCannotReadAsTheIssueReadDoes: the change writes nothing and leaves its
// key free, but a change of the status step by step keeps its refusal under its key.
func TestAChangeToDoneAnswersForAStoredPlanThatItCannotReadAsTheIssueReadDoes(t *testing.T) {
	t.Parallel()
	for _, write := range []struct {
		name            string
		body            map[string]any
		byRequest, kept bool
	}{
		{name: "the status", body: map[string]any{"status": "done"}},
		{name: "the state", body: map[string]any{"state": "done"}},
		{name: "the state with the children", body: map[string]any{"state": "done", "include_children": true}},
		{name: "a verified close", body: map[string]any{"state": "done"}, byRequest: true},
		{name: "the status step by step", body: map[string]any{"status": "done", "include_children": true}, kept: true},
	} {
		t.Run(write.name, func(t *testing.T) {
			t.Parallel()
			stored := newStoredPlanRig(t, apitest.SightHidden, "pass")
			apitest.WriteKnownMergeOnBase(t, stored.database, "acme/widgets", 31, apitest.HeadCommit, stored.issue, "main", apitest.MergeCommit)
			apitest.WantStatus(t, "close the plan's issue",
				stored.send(t, http.MethodPatch, "/api/v1/issues/"+stored.recorder, "alice", map[string]any{"status": "done"}), http.StatusOK)
			repair, before, path := stored.readableAgain(t), stored.standing(t, stored.issue), "/api/v2/issues/"+stored.issue
			revision := apitest.IssueLastSeq(t, stored.database, stored.issue)
			send := func(login, key string) *httptest.ResponseRecorder {
				if !write.byRequest {
					return apitest.KeyedRequest(t, stored.Rig.Handler, http.MethodPatch, path, write.body, login, key)
				}
				body := maps.Clone(write.body)
				body["request_id"], body["expected_revision"] = key, revision
				return stored.send(t, http.MethodPatch, path, login, body)
			}
			readers := []struct {
				login, key string
				words      func(version int) string
				also       []string
			}{
				{apitest.SightOutsider, uuid.NewString(), func(int) string { return storedPlanWithoutWords },
					[]string{stored.recorder, "planted77title", "version 1", "version 9"}},
				{apitest.SightControl, uuid.NewString(), func(version int) string { return storedPlanWords(stored.recorder, version) }, []string{"planted77title"}},
			}
			var kept *httptest.ResponseRecorder
			for _, fault := range []struct {
				name, code, begins string
				set                func(*testing.T)
				status, version    int
			}{
				{"no valid document", "DOC_SCHEMA", storedPlanNoDocument,
					func(t *testing.T) { stored.setText(t, storedPlanPointerFault) }, http.StatusConflict, 1},
				{"a newer schema", "DOC_NEWER_CONTENT", "A document that the checks of this issue rest on cannot be read yet. ",
					stored.setNewerSchema, http.StatusConflict, 1},
				{"a version that is not there", "VERSION_NOT_FOUND", "A plan that the checks of this issue rest on has no text at its selected version. ",
					stored.selectAbsentVersion, http.StatusNotFound, 9},
			} {
				fault.set(t)
				for n := range readers {
					reader := &readers[n]
					if write.kept {
						reader.key = uuid.NewString()
					}
					response := send(reader.login, reader.key)
					if refusal, want := apitest.RequireRefused(t, response, fault.status, fault.code), fault.begins+reader.words(fault.version); refusal.Error != want {
						t.Errorf("%s, %s: the refusal is %q, want %q", fault.name, reader.login, refusal.Error, want)
					}
					stored.requireCauseUntold(t, response, reader.also...)
					if write.kept {
						kept = response
						requireReplayed(t, send(reader.login, reader.key), kept)
					}
				}
				if after := stored.standing(t, stored.issue); after != before {
					t.Errorf("%s: the refused change left the issue %s, want %s", fault.name, after, before)
				}
			}
			repair()
			key := readers[1].key
			if write.kept {
				requireReplayed(t, send(apitest.SightControl, key), kept)
				key = uuid.NewString()
			}
			requireRanAfresh(t, "close the issue once its plan can be read", send(apitest.SightControl, key))
			if after := stored.standing(t, stored.issue); after[:len("done")] != "done" {
				t.Errorf("the issue stands %s, want done", after)
			}
		})
	}
}

// TestAStoredPlanThatCannotBeReadStopsAChangeOfAnIssueWithItsChildren: a change of the state is one transaction, and
// a change of the status keeps the steps before the one that was refused.
func TestAStoredPlanThatCannotBeReadStopsAChangeOfAnIssueWithItsChildren(t *testing.T) {
	t.Parallel()
	for _, write := range []struct {
		member string
		steps  bool
	}{{"state", false}, {"status", true}} {
		t.Run(write.member, func(t *testing.T) {
			t.Parallel()
			stored := newStoredPlanRig(t, apitest.SightSeen, "pass")
			apitest.WriteKnownMergeOnBase(t, stored.database, "acme/widgets", 31, apitest.HeadCommit, stored.issue, "main", apitest.MergeCommit)
			repair, issue, child := stored.readableAgain(t), stored.standing(t, stored.issue), stored.standing(t, stored.recorder)
			stored.setText(t, storedPlanPointerFault)
			send := func(key string) *httptest.ResponseRecorder {
				return apitest.KeyedRequest(t, stored.Rig.Handler, http.MethodPatch, "/api/v2/issues/"+stored.issue,
					map[string]any{write.member: "done", "include_children": true}, apitest.SightControl, key)
			}
			key := uuid.NewString()
			first := send(key)
			apitest.RequireRefused(t, first, http.StatusConflict, "DOC_SCHEMA")
			var changed, want []string
			for _, entry := range apitest.DecodeBody[struct {
				Changed []struct {
					Key string `json:"key"`
				} `json:"changed"`
			}](t, first).Changed {
				changed = append(changed, entry.Key)
			}
			if write.steps {
				want = []string{stored.recorder}
			}
			if !slices.Equal(changed, want) {
				t.Errorf("the refusal lists the changes %q, want %q", changed, want)
			}
			if after := stored.standing(t, stored.issue); after != issue {
				t.Errorf("the refused change left the issue %s, want %s", after, issue)
			}
			if after := stored.standing(t, stored.recorder); (after != child) != write.steps {
				t.Errorf("the refused change left the child %s, from %s; the steps before it stand: %t", after, child, write.steps)
			}
			repair()
			if write.steps {
				requireReplayed(t, send(key), first)
				key = uuid.NewString()
			}
			requireRanAfresh(t, "close the issue once its plan can be read", send(key))
			for _, moved := range []string{stored.issue, stored.recorder} {
				if after := stored.standing(t, moved); after[:len("done")] != "done" {
					t.Errorf("%s stands %s, want done", moved, after)
				}
			}
		})
	}
}

func TestAChangeToDoneAnswersForTheIssuesOwnDocumentThatItCannotReadAsTheIssueReadDoes(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	for _, row := range []struct {
		project, code string
		fault         func(context.Context, *store.Store, string) error
	}{
		{"OWNSCH", "DOC_SCHEMA", docs.AppendTaskWithNoRoleForTest},
		{"OWNNEW", "DOC_NEWER_CONTENT", docs.AppendUnknownElementForTest},
	} {
		t.Run(row.code, func(t *testing.T) {
			issue := issueWithSpec(t, handler, row.project)
			document := uploadPartDocument(t, handler, "close", issue)
			breakDocument(t, database, deps.Docs, document, row.fault)
			for _, member := range []string{"status", "state"} {
				apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/issues/"+issue, map[string]any{member: "done"}, "alice"),
					http.StatusConflict, row.code)
			}
		})
	}
}
