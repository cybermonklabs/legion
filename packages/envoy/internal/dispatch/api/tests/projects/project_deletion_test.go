//go:build testhooks

package projects_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type deletionRig struct {
	testserver.AccessFixture
	rig *testserver.BrokerTokenRig
}

func newDeletionRig(t *testing.T, ruled ...string) deletionRig {
	t.Helper()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Admins: []string{apitest.AccessAdmin}, ParentStatusRuleProjects: ruled})
	f := deletionRig{testserver.AccessFixture{Handler: rig.Handler, Database: rig.Database, Deps: rig.Deps}, rig}
	for email, kind := range map[string]string{apitest.AccessOwner: "full", apitest.AccessAdmin: "full", apitest.AccessFull: "full", apitest.AccessRestricted: "restricted"} {
		testserver.SeedMember(t, f.Database, f.Deps, email, kind, "")
	}
	return f
}

func (f deletionRig) delete(t *testing.T, key, login string) *httptest.ResponseRecorder {
	t.Helper()
	return f.Send(t, http.MethodDelete, "/api/v2/projects/"+key, nil, login)
}

func (f deletionRig) restore(t *testing.T, key, login string) *httptest.ResponseRecorder {
	t.Helper()
	return f.Send(t, http.MethodPost, "/api/v2/projects/"+key+"/restores", nil, login)
}

type deletedProjectsAnswer struct {
	Items []struct {
		Key       string      `json:"key"`
		Name      string      `json:"name"`
		Owner     string      `json:"owner"`
		DeletedAt time.Time   `json:"deleted_at"`
		DeletedBy model.Actor `json:"deleted_by"`
	} `json:"items"`
	Total int `json:"total"`
}

func (f deletionRig) deleted(t *testing.T, login string) deletedProjectsAnswer {
	t.Helper()
	listed := f.Send(t, http.MethodGet, "/api/v2/deleted-projects", nil, login)
	apitest.RequireTaken(t, "list the deleted projects as "+login, listed, http.StatusOK)
	return apitest.DecodeBody[deletedProjectsAnswer](t, listed)
}

// The owner and an administrator delete and restore, as people; another member, a member who cannot see the project and an agent of the
// owner are refused and change nothing.
func TestOnlyTheOwnerOrAnAdminDeletesAndRestoresAProject(t *testing.T) {
	t.Parallel()
	f := newDeletionRig(t)
	f.Project(t, "GONE")
	agent := f.rig.AgentOf(t, apitest.AccessOwner, "GONE")
	refused := func(what string, write func(t *testing.T, key, login string) *httptest.ResponseRecorder, method, path string) {
		t.Helper()
		apitest.WantAccess(t, what+" by another member", write(t, "GONE", apitest.AccessFull), http.StatusForbidden, apicode.ProjectOwnerRequired)
		apitest.WantAccess(t, what+" by a member who cannot see it", write(t, "GONE", apitest.AccessRestricted), http.StatusNotFound, apicode.ProjectNotFound)
		apitest.WantAccess(t, what+" by the owner's agent", agent(method, path, nil), http.StatusForbidden, apicode.Code{})
	}

	refused("the delete", f.delete, http.MethodDelete, "/api/v2/projects/GONE")
	if listed := f.deleted(t, apitest.AccessOwner); listed.Total != 0 {
		t.Fatalf("the refused deletes left %+v", listed)
	}
	before := time.Now().Add(-time.Minute)
	apitest.WantAccess(t, "the delete by the owner", f.delete(t, "GONE", apitest.AccessOwner), http.StatusNoContent, apicode.Code{})
	apitest.WantAccess(t, "a second delete", f.delete(t, "GONE", apitest.AccessOwner), http.StatusConflict, apicode.ProjectDeleted)

	listed := f.deleted(t, apitest.AccessFull)
	if listed.Total != 1 || len(listed.Items) != 1 || listed.Items[0].Key != "GONE" || listed.Items[0].Owner != apitest.AccessOwner ||
		listed.Items[0].DeletedBy.ID != apitest.AccessOwner || listed.Items[0].DeletedAt.Before(before) {
		t.Errorf("the deleted projects are %+v, want GONE, its owner, who deleted it and when", listed)
	}
	apitest.WantAccess(t, "a limited member's list of the deleted projects", f.Send(t, http.MethodGet, "/api/v2/deleted-projects", nil, apitest.AccessRestricted),
		http.StatusForbidden, apicode.RestrictedMember)

	refused("the restore", f.restore, http.MethodPost, "/api/v2/projects/GONE/restores")
	if listed := f.deleted(t, apitest.AccessOwner); listed.Total != 1 {
		t.Fatalf("the refused restores left %+v", listed)
	}
	apitest.WantAccess(t, "the restore by an administrator", f.restore(t, "GONE", apitest.AccessAdmin), http.StatusOK, apicode.Code{})
	apitest.WantAccess(t, "a second restore", f.restore(t, "GONE", apitest.AccessOwner), http.StatusOK, apicode.Code{})
	apitest.WantAccess(t, "a write after the restore", f.Send(t, http.MethodPost, "/api/v2/issues",
		map[string]any{"project": "GONE", "title": "Work again"}, apitest.AccessOwner), http.StatusCreated, apicode.Code{})
	apitest.WantAccess(t, "the delete by an administrator", f.delete(t, "GONE", apitest.AccessAdmin), http.StatusNoContent, apicode.Code{})

	rows, err := f.Database.Pool.Query(t.Context(), `select payload->>'change' || ' by ' || (actor->>'id') from events
		where type = 'project.access_changed' and project_key = 'GONE' and payload->>'change' in ('deleted', 'restored') order by id`)
	if err != nil {
		t.Fatal(err)
	}
	changes, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if want := []string{"deleted by " + apitest.AccessOwner, "restored by " + apitest.AccessAdmin, "deleted by " + apitest.AccessAdmin}; err != nil || !slices.Equal(changes, want) {
		t.Errorf("the log says %q (%v), want %q", changes, err, want)
	}

	f.Project(t, "SECRET")
	apitest.SeedExec(t, f.Database, "make SECRET private", `update projects set visibility = 'private' where key = 'SECRET'`)
	apitest.WantAccess(t, "the delete of a private project", f.delete(t, "SECRET", apitest.AccessOwner), http.StatusNoContent, apicode.Code{})
	for login, total := range map[string]int{apitest.AccessOwner: 2, apitest.AccessFull: 1} {
		if listed := f.deleted(t, login); listed.Total != total || len(listed.Items) != total {
			t.Errorf("%s lists %+v, want %d: SECRET is for its owner alone", login, listed, total)
		}
	}
}

func TestTheDeleteWaitsForAnEmptyLegionAddressAndTheDialogCountsWhatLeaves(t *testing.T) {
	t.Parallel()
	f := newDeletionRig(t)
	issue := f.Project(t, "GONE")
	apitest.RequireTaken(t, "close an issue", f.Send(t, http.MethodPatch, "/api/v2/issues/"+apitest.CreatedIssue(t, "file a second issue",
		f.Send(t, http.MethodPost, "/api/v2/issues", map[string]any{"project": "GONE", "title": "Finished work", "force": true}, apitest.AccessOwner)).Key,
		map[string]any{"status": "done"}, apitest.AccessOwner), http.StatusOK)
	apitest.RequireTaken(t, "ask", f.Send(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Which way?"}, apitest.AccessOwner), http.StatusCreated)
	apitest.RequireTaken(t, "upload an artifact", f.Send(t, http.MethodPost, "/api/v1/projects/GONE/artifacts",
		map[string]any{"name": "notes.md", "content": "# Notes"}, apitest.AccessOwner), http.StatusCreated)
	apitest.SeedExec(t, f.Database, "set the Legion address", `insert into legion_settings (project, state_url, created_by)
		values ('GONE', 'https://legion.example.com/state', jsonb_build_object('kind', 'user', 'id', $1::text))`, apitest.AccessOwner)
	numbers := func() map[string]any {
		t.Helper()
		read := f.Send(t, http.MethodGet, "/api/v2/projects/GONE/deletion", nil, apitest.AccessFull)
		apitest.RequireTaken(t, "read the numbers", read, http.StatusOK)
		return apitest.DecodeBody[map[string]any](t, read)
	}
	want := map[string]any{"project": "GONE", "issues": 2.0, "unfinished_issues": 1.0, "claimed_issues": 0.0, "artifacts": 1.0, "open_asks": 1.0, "legion_address_set": true}
	for name, value := range want {
		if got := numbers(); got[name] != value {
			t.Errorf("%s is %v, want %v: %v", name, got[name], value, got)
		}
	}

	apitest.WantAccess(t, "the delete while Legion works on GONE", f.delete(t, "GONE", apitest.AccessOwner), http.StatusConflict, apicode.ProjectInUse)
	if got := numbers(); got["project_deletion"] != nil {
		t.Errorf("the refused delete left %v", got)
	}
	apitest.RequireTaken(t, "remove the Legion address", f.Send(t, http.MethodDelete, "/api/v2/projects/GONE/legion/daemon", nil, apitest.AccessOwner), http.StatusNoContent)
	apitest.WantAccess(t, "the delete once the address is gone", f.delete(t, "GONE", apitest.AccessOwner), http.StatusNoContent, apicode.Code{})
	if got := numbers(); got["project_deletion"] == nil || got["legion_address_set"] != false {
		t.Errorf("after the delete the numbers are %v, want who deleted GONE and no Legion address", got)
	}
}

func TestADeletedProjectTakesNoIssueAndKeepsItsKey(t *testing.T) {
	t.Parallel()
	f := newDeletionRig(t)
	issue := f.Project(t, "GONE")
	f.Project(t, "LIVE")
	apitest.RequireTaken(t, "delete GONE", f.delete(t, "GONE", apitest.AccessOwner), http.StatusNoContent)
	day := time.Now().UTC().Format("2006")
	says := func(what string, response *httptest.ResponseRecorder, code apicode.Code, words ...string) {
		t.Helper()
		apitest.WantAccess(t, what, response, http.StatusConflict, code)
		for _, word := range append(words, "GONE", day, "Restore it") {
			if !strings.Contains(response.Body.String(), word) {
				t.Errorf("%s does not say %q: %s", what, word, response.Body)
			}
		}
	}

	says("a project of the same key", f.Send(t, http.MethodPost, "/api/v2/projects", map[string]any{"key": "GONE", "name": "Another"}, apitest.AccessFull),
		apicode.ProjectExists, "choose another key")
	create := map[string]any{"project": "GONE", "title": "New work"}
	says("an issue by a person", f.Send(t, http.MethodPost, "/api/v2/issues", create, apitest.AccessFull), apicode.ProjectDeleted, apitest.AccessOwner)
	for name, projects := range map[string][]string{"an agent": {"GONE", "LIVE"}, "an agent of GONE alone": {"GONE"}} {
		agent := f.rig.AgentOf(t, apitest.AccessFull, projects...)
		says("an issue by "+name, agent(http.MethodPost, "/api/v2/issues", create), apicode.ProjectDeleted, apitest.AccessOwner)
		says("a comment by "+name, agent(http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "Anybody here?"}), apicode.ProjectDeleted, apitest.AccessOwner)
	}
}

// An issue of a live project is free of the parts, needs and parents that it has in a deleted project: it closes, drops a need, and
// neither its close nor its reopening changes an issue of the deleted project. Once under the parent status rule and once without it.
func TestAnIssueElsewhereIsFreeOfADeletedProject(t *testing.T) {
	t.Parallel()
	for name, ruled := range map[string][]string{"without the parent status rule": nil, "under the parent status rule": {"LIVE", "GONE"}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newDeletionRig(t, ruled...)
			f.Project(t, "LIVE")
			gone := f.Project(t, "GONE")
			file := func(body map[string]any) string {
				t.Helper()
				body["force"] = true
				return apitest.CreatedIssue(t, "file an issue", f.Send(t, http.MethodPost, "/api/v2/issues", body, apitest.AccessOwner)).Key
			}
			patch := func(key string, body map[string]any) *httptest.ResponseRecorder {
				t.Helper()
				return f.Send(t, http.MethodPatch, "/api/v2/issues/"+key, body, apitest.AccessOwner)
			}
			parent := file(map[string]any{"project": "LIVE", "title": "The parent"})
			part := file(map[string]any{"project": "GONE", "title": "The open part", "parent": parent})
			cancelled := file(map[string]any{"project": "LIVE", "title": "Work to cancel"})
			file(map[string]any{"project": "GONE", "title": "The open part of the work to cancel", "parent": cancelled})
			cancel := func() *httptest.ResponseRecorder {
				t.Helper()
				revision := apitest.DecodeBody[model.Issue](t, f.Send(t, http.MethodGet, "/api/v2/issues/"+cancelled+"?exclude=artifacts", nil, apitest.AccessOwner)).LastSeq
				return f.Send(t, http.MethodPost, "/api/v2/issues/"+cancelled+"/close",
					map[string]any{"request_id": uuid.NewString(), "expected_revision": revision, "reason": "Nobody needs it."}, apitest.AccessOwner)
			}
			alone := map[string]any{"status": "done", "refuse_open_foreign_children": true}
			waiting := file(map[string]any{"project": "LIVE", "title": "Waits for GONE", "blocked_by": []string{gone}})
			below := file(map[string]any{"project": "LIVE", "title": "Below a closed parent", "parent": gone})
			apitest.RequireTaken(t, "close the issue below", patch(below, map[string]any{"status": "done"}), http.StatusOK)
			apitest.RequireTaken(t, "close GONE's issue", patch(gone, map[string]any{"status": "done"}), http.StatusOK)
			apitest.WantAccess(t, "close the parent over an open part", patch(parent, alone), http.StatusConflict, apicode.Code{})
			apitest.WantAccess(t, "cancel the work over an open part", cancel(), http.StatusConflict, apicode.CloseChildOpen)

			rows := func() []string {
				t.Helper()
				read, err := f.Database.Pool.Query(t.Context(), `
					select i.key || ' ' || i.status || ' ' || i.last_seq || ' ' || coalesce((
						select e.type || ' ' || e.payload from events e where e.issue_key = i.key order by e.seq desc limit 1), '')
					from issues i where i.project_key = 'GONE' order by i.key`)
				if err != nil {
					t.Fatal(err)
				}
				listed, err := pgx.CollectRows(read, pgx.RowTo[string])
				if err != nil {
					t.Fatal(err)
				}
				return listed
			}
			kept := rows()
			apitest.RequireTaken(t, "delete GONE", f.delete(t, "GONE", apitest.AccessOwner), http.StatusNoContent)
			apitest.WantAccess(t, "drop the need of GONE's issue", patch(waiting, map[string]any{"blocked_by": []string{}}), http.StatusOK, apicode.Code{})
			apitest.WantAccess(t, "close the parent and its parts", patch(parent, map[string]any{"status": "done", "include_children": true}), http.StatusOK, apicode.Code{})
			apitest.WantAccess(t, "open it again", patch(parent, map[string]any{"status": "in_progress"}), http.StatusOK, apicode.Code{})
			apitest.WantAccess(t, "close the parent alone", patch(parent, alone), http.StatusOK, apicode.Code{})
			apitest.WantAccess(t, "cancel the work", cancel(), http.StatusOK, apicode.Code{})
			apitest.WantAccess(t, "open the issue below GONE's closed one", patch(below, map[string]any{"status": "in_progress"}), http.StatusOK, apicode.Code{})
			if len(ruled) > 0 {
				repairs, err := usecases.ReadParentStatusRepairsForTest(t.Context(), f.Database.Pool, f.Deps.ParentStatusRule)
				if err != nil || len(repairs) != 0 {
					t.Errorf("the repair at boot would reopen %+v (%v): %s is closed over an open part of GONE, and GONE's %s over an open issue", repairs, err, parent, gone)
				}
			}
			if now := rows(); !slices.Equal(now, kept) {
				t.Errorf("the writes elsewhere made GONE's issues %q, want %q (%s is the open part)", now, kept, part)
			}
			file(map[string]any{"project": "LIVE", "title": "New work below GONE's closed issue", "parent": gone})
			if now := rows(); !slices.ContainsFunc(now, func(row string) bool { return strings.HasPrefix(row, gone+" done ") }) {
				t.Errorf("an issue filed below %s opened it: %q", gone, now)
			}
		})
	}
}
