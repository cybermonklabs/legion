//go:build testhooks

package issues_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A first page with continuation=true saves the list and the projects of the reader that its own
// transaction resolves: the reader loses PRIV between the gates' read of what it sees and the begin
// of that transaction, on both list routes, with and without include=steps. GET /api/v2/issues saves
// the list of the reader without PRIV, and PRIV's own list is refused as that of a project that does
// not exist, with nothing saved. The owner's same read saves PRIV and its issues: the control that
// the reader could have been given them.
func TestAContinuedListIsSavedUnderTheGrantsOfItsOwnSnapshot(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/api/v2/issues", "/api/v2/projects/" + apitest.PrivateTestProject + "/issues"} {
		for _, include := range []string{"", "&include=steps"} {
			target := path + "?continuation=true&limit=1" + include
			t.Run(target, func(t *testing.T) {
				t.Parallel()
				hook := &testserver.AfterTheViewerRead{}
				rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: hook})
				apitest.SeedSnapshotReader(t, rig.Database)
				keys := map[string][]string{}
				for _, project := range []string{apitest.BrokerTestProject, apitest.PrivateTestProject} {
					for _, title := range []string{"first", "second"} {
						keys[project] = append(keys[project], rig.Issue(t, project, title+" of "+project, nil))
					}
				}
				saved := func() (count int) {
					t.Helper()
					if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*)::int from issue_continuations`).Scan(&count); err != nil {
						t.Fatalf("count the saved lists: %v", err)
					}
					return count
				}
				hook.Act = func() { apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject) }
				hook.Armed.Store(true)
				response := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, target, nil, "", ""), apitest.SnapshotReader))
				if !hook.Ran.Load() {
					t.Fatalf("%s as %s read nothing of what its caller sees, so nothing was taken from it: %d %s",
						target, apitest.SnapshotReader, response.Code, response.Body.String())
				}
				for _, lost := range keys[apitest.PrivateTestProject] {
					if strings.Contains(response.Body.String(), lost) {
						t.Errorf("%s as %s, who lost %s before the list's snapshot, names %s: %s", target, apitest.SnapshotReader, apitest.PrivateTestProject, lost, response.Body.String())
					}
				}
				if strings.Contains(path, apitest.PrivateTestProject) {
					requireListRefusal(t, target+" of the lost project", response, http.StatusNotFound, apicode.ProjectNotFound)
					if count := saved(); count != 0 {
						t.Errorf("a refused list saved %d continuations, want none", count)
					}
				} else {
					if response.Code != http.StatusOK {
						t.Fatalf("%s as %s: %d %s, want 200", target, apitest.SnapshotReader, response.Code, response.Body.String())
					}
					_, token := apitest.NextTargetOf(t, response)
					list := apitest.ReadStoredContinuation(t, rig.Database, token.ID)
					viewer, err := api.ServerRequestViewerForTest(rig.Served, core.WithRequestViewerForTest(api.ServerRequestContextForTest(rig.Served, t.Context()), model.BrowserActor(apitest.SnapshotReader)))
					if err != nil {
						t.Fatalf("resolve %s after the loss: %v", apitest.SnapshotReader, err)
					}
					if slices.Contains(viewer.Sees, apitest.PrivateTestProject) || !slices.Equal(list.Projects, viewer.Sees) {
						t.Errorf("the list was saved for the projects %v, want what its snapshot's reader sees, %v, without %s", list.Projects, viewer.Sees, apitest.PrivateTestProject)
					}
					if got := slices.Sorted(slices.Values(list.KeptKeys())); !slices.Equal(got, keys[apitest.BrokerTestProject]) {
						t.Errorf("the list keeps %v, want the issues of %s alone, %v", got, apitest.BrokerTestProject, keys[apitest.BrokerTestProject])
					}
					if count := saved(); count != 1 {
						t.Errorf("one first page saved %d continuations, want 1: a read that starts again saves nothing before", count)
					}
				}

				owner := rig.AsPerson(t, http.MethodGet, target, nil)
				if owner.Code != http.StatusOK {
					t.Fatalf("control: %s as %s: %d %s", target, apitest.BrokerTestPerson, owner.Code, owner.Body.String())
				}
				_, token := apitest.NextTargetOf(t, owner)
				list := apitest.ReadStoredContinuation(t, rig.Database, token.ID)
				if !slices.Contains(list.Projects, apitest.PrivateTestProject) || !slices.Contains(list.KeptKeys(), keys[apitest.PrivateTestProject][0]) {
					t.Fatalf("control: %s, who reads %s, saved the projects %v and the keys %v", apitest.BrokerTestPerson, apitest.PrivateTestProject, list.Projects, list.KeptKeys())
				}
				testserver.RequireTwoViewerReads(t, rig.Served, hook, target+" as "+apitest.BrokerTestPerson, func() int {
					return rig.AsPerson(t, http.MethodGet, target, nil).Code
				})
			})
		}
	}
}

// The transaction that reads and saves a continued list writes, and runs as the request role under
// the settings of the reader it resolved itself, so row security holds what it reads.
func TestAContinuedListsTransactionWritesAsTheRequestRole(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	apitest.SeedSnapshotReader(t, rig.Database)
	visible := rig.Issue(t, apitest.BrokerTestProject, "still public", nil)
	revoked := rig.Issue(t, apitest.PrivateTestProject, "revoked", nil)
	ctx := core.WithRequestViewerForTest(api.ServerRequestContextForTest(rig.Served, t.Context()), model.BrowserActor(apitest.SnapshotReader))
	gate, err := api.ServerRequestViewerForTest(rig.Served, ctx)
	if err != nil || !slices.Contains(gate.Sees, apitest.PrivateTestProject) {
		t.Fatalf("the gate's read of %s = %+v, %v, want one that sees %s", apitest.SnapshotReader, gate, err, apitest.PrivateTestProject)
	}
	apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject)
	if err := api.ServerInContinuationSnapshotForTest(rig.Served, ctx, func(tx pgx.Tx) error {
		apitest.AssertSnapshotSettings(t, ctx, tx, apitest.BrokerTestProject, apitest.SnapshotReader, "", "", true)
		if got := apitest.SnapshotIssueKeys(t, ctx, tx, visible, revoked); !slices.Equal(got, []string{visible}) {
			t.Errorf("an unfiltered read of the list's transaction answers %v, want %s alone", got, visible)
		}
		var isolation, readOnly string
		if err := tx.QueryRow(ctx, `select current_setting('transaction_isolation'), current_setting('transaction_read_only')`).Scan(&isolation, &readOnly); err != nil {
			return err
		}
		if isolation != "repeatable read" || readOnly != "off" {
			t.Errorf("the list's transaction is %q with read_only %q, want a repeatable read that writes", isolation, readOnly)
		}
		return nil
	}); err != nil {
		t.Fatalf("the list's transaction: %v", err)
	}
}

// Each write of an issue that a request makes keeps the issue's row of issue_list_times, whose
// trigger runs with the writer's rights: a create, an update, a close and a reopen. With the right to
// write that table taken from the request role, the same update fails: the control that the trigger
// writes as that role and not as the tables' owner.
func TestAnIssueWriteOfARequestKeepsItsListTimes(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	key := rig.Issue(t, apitest.BrokerTestProject, "timed", nil)
	type times struct {
		updated time.Time
		closed  *time.Time
	}
	read := func(table string) (row times) {
		t.Helper()
		if err := rig.Database.Pool.QueryRow(context.Background(), `select updated_at, closed_at from `+table+` where key = $1`, key).Scan(&row.updated, &row.closed); err != nil {
			t.Fatalf("read the times of %s in %s: %v", key, table, err)
		}
		return row
	}
	before := time.Time{}
	kept := func(step string, closed bool) {
		t.Helper()
		issue, listed := read("issues"), read("issue_list_times")
		same := issue.closed == nil && listed.closed == nil || issue.closed != nil && listed.closed != nil && issue.closed.Equal(*listed.closed)
		if !listed.updated.Equal(issue.updated) || !same {
			t.Errorf("after %s issue_list_times holds %v and %v, want the issue's %v and %v", step, listed.updated, listed.closed, issue.updated, issue.closed)
		}
		if !listed.updated.After(before) || (listed.closed != nil) != closed {
			t.Errorf("after %s the row is at %v, closed %t, want one after %v, closed %t", step, listed.updated, listed.closed != nil, before, closed)
		}
		before = listed.updated
	}
	patch := func(fields map[string]any) int {
		t.Helper()
		return rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+key, fields).Code
	}
	kept("the create", false)
	for _, step := range []struct {
		name   string
		fields map[string]any
		closed bool
	}{
		{"an update", map[string]any{"title": "timed again"}, false},
		{"a close", map[string]any{"status": "done"}, true},
		{"a reopen", map[string]any{"status": "todo"}, false},
	} {
		if code := patch(step.fields); code != http.StatusOK {
			t.Fatalf("%s of %s: status %d", step.name, key, code)
		}
		kept(step.name, step.closed)
	}
	apitest.SeedExec(t, rig.Database, "take the writes of issue_list_times from the request role", `revoke insert, update on issue_list_times from dispatch_app`)
	if code := patch(map[string]any{"title": "timed a third time"}); code != http.StatusInternalServerError {
		t.Fatalf("control: an update whose trigger may not write issue_list_times: status %d, want 500", code)
	}
}
