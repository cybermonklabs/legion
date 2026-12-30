//go:build testhooks

package issues_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type afterGrantsKey struct{}

type afterGrants struct {
	armed, ran atomic.Bool
	run        func() error
	err        error
}

func (*afterGrants) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, afterGrantsKey{}, data.SQL)
}

func (hook *afterGrants) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if sql, _ := ctx.Value(afterGrantsKey{}).(string); apitest.IsViewerResolve(sql) && hook.armed.CompareAndSwap(true, false) {
		hook.err = hook.run()
		hook.ran.Store(true)
	}
}

func TestAProjectMadeAfterTheGrantsKeepsWhatItsIssuesPassDown(t *testing.T) {
	t.Parallel()
	for _, call := range []struct {
		name, method, path string
		body               any
		snapshot           bool
	}{
		{"v1 list", http.MethodGet, "/api/v1/issues?project=PUB", nil, true},
		{"v1 rank list", http.MethodGet, "/api/v1/issues?project=PUB&order=rank&limit=20", nil, true},
		{"v2 list", http.MethodGet, "/api/v2/issues?project=PUB", nil, true},
		{"v1 issue", http.MethodGet, "/api/v1/issues/PUB-1", nil, false},
		{"v2 issue", http.MethodGet, "/api/v2/issues/PUB-1", nil, false},
		{"v2 issue in a snapshot", http.MethodGet, "/api/v2/issues/PUB-1?include=design_gates,reach,legion", nil, true},
		{"v1 write", http.MethodPatch, "/api/v1/issues/PUB-1", map[string]any{"title": "Retitled"}, false},
		{"v2 write", http.MethodPatch, "/api/v2/issues/PUB-1", map[string]any{"title": "Retitled"}, false},
	} {
		for _, state := range []string{"unprepared", "preparing", "cancelled"} {
			if state == "cancelled" && call.method == http.MethodGet {
				continue
			}
			for _, visibility := range []string{"public", "private"} {
				if visibility == "private" && state != "preparing" && !call.snapshot {
					continue
				}
				t.Run(call.name+"/"+state+"/a newer "+visibility+" project", func(t *testing.T) {
					t.Parallel()
					database := storetest.Open(t)
					apitest.SeedIssueWriteProjects(t, database)
					apitest.SeedIssueWriteRow(t, database, "PUB-1", "", "triage", "A", nil)
					if state != "unprepared" {
						apitest.SeedExec(t, database, "begin to make PRIV private", `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at) values ('PRIV', 1, 'preparing', 'alice', now())`)
					}
					if state == "cancelled" {
						apitest.SeedExec(t, database, "cancel the change", `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at) values ('PRIV', 2, 'cancelled', 'alice', now())`)
					}
					hook := &afterGrants{run: func() error { return fileNewerParent(t.Context(), database, visibility) }}
					mounted := testserver.NewRLSServer(t, database, true, testserver.TestServerOptions{Tracer: hook})
					hook.armed.Store(true)
					response := testserver.IssueWriteRequest(t, mounted, "bob", call.method, call.path, call.body)
					if !hook.ran.Load() || hook.err != nil {
						t.Fatalf("the newer project was not made between the grants and the read: ran=%t error=%v", hook.ran.Load(), hook.err)
					}
					apitest.RequireTaken(t, call.name, response, http.StatusOK)
					var parent, from *string
					var priority *int
					switch call.name {
					case "v1 list":
						rows := apitest.DecodeBody[[]displaymodel.IssueSummary](t, response)
						if len(rows) != 1 {
							t.Fatalf("listed %d issues, want PUB-1 alone: %s", len(rows), response.Body)
						}
						parent, from, priority = rows[0].Parent, rows[0].PriorityFrom, rows[0].ResolvedPriority
					case "v1 rank list":
						rows := apitest.DecodeBody[displaymodel.IssueSummaryPage](t, response).Issues
						if len(rows) != 1 {
							t.Fatalf("listed %d issues, want PUB-1 alone: %s", len(rows), response.Body)
						}
						parent, from, priority = rows[0].Parent, rows[0].PriorityFrom, rows[0].ResolvedPriority
					case "v2 list":
						rows := apitest.DecodeBody[core.PageForTest[displaymodel.IssueSummary]](t, response).Items
						if len(rows) != 1 {
							t.Fatalf("listed %d issues, want PUB-1 alone: %s", len(rows), response.Body)
						}
						parent, from, priority = rows[0].Parent, rows[0].PriorityFrom, rows[0].ResolvedPriority
					default:
						issue := apitest.DecodeBody[model.Issue](t, response)
						parent, from, priority = issue.Parent, issue.PriorityFrom, issue.ResolvedPriority
					}
					if visibility == "private" || state == "preparing" && !call.snapshot {
						if parent != nil || from != nil || priority == nil || *priority != 0 || strings.Contains(response.Body.String(), "NEWER") {
							t.Errorf("an answer that names no issue of NEWER holds parent %v, priority source %v and priority %v, want the priority 0 alone: %s", parent, from, priority, response.Body)
						}
					} else {
						requireNewerParent(t, "the answer", parent, from, priority)
					}
					if call.method == http.MethodPatch {
						requireNewerParentStored(t, database)
					}
				})
			}
		}
	}
}

func fileNewerParent(ctx context.Context, database *store.Store, visibility string) error {
	_, err := database.Pool.Exec(ctx, `
		with project as (insert into projects (key, name, default_assignee, visibility) values ('NEWER', 'Newer', 'alice', $1) returning key),
		issue as (
			insert into issues (key, project_key, number, title, status, priority, rank, created_by)
			select 'NEWER-1', key, 1, 'A newer parent', 'triage', 0, 'A', '{"kind":"user","id":"alice"}' from project returning key)
		update issues set parent_key = issue.key from issue where issues.key = 'PUB-1'`, visibility)
	return err
}

func requireNewerParentStored(t *testing.T, database *store.Store) {
	t.Helper()
	var stored model.IssueEventPayload
	if err := database.Pool.QueryRow(t.Context(), `select payload from events where issue_key = 'PUB-1' and type = 'issue.updated' order by id desc limit 1`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	requireNewerParent(t, "the stored event", stored.Parent, stored.PriorityFrom, stored.ResolvedPriority)
	if !slices.Equal(stored.Ancestors, []string{"NEWER-1"}) {
		t.Errorf("the stored event's ancestors = %v, want NEWER-1", stored.Ancestors)
	}
}

func requireNewerParent(t *testing.T, where string, parent, from *string, priority *int) {
	t.Helper()
	if parent == nil || *parent != "NEWER-1" || from == nil || *from != "NEWER-1" || priority == nil || *priority != 0 {
		t.Errorf("%s holds parent %v, priority source %v and priority %v, want NEWER-1, NEWER-1 and 0", where, parent, from, priority)
	}
}

func TestAPersonDispatchDoesNotHoldSeesEveryProjectOnlyWhileNoneIsPrivate(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	apitest.SeedIssueWriteProjects(t, database)
	apitest.SeedIssueWriteRow(t, database, "PUB-1", "", "triage", "A", nil)
	mounted := testserver.NewRLSServer(t, database, true, testserver.TestServerOptions{})
	token := testserver.PersonalTokenOwnedBy(t, database, "carol")
	require := func(when string, status int) {
		t.Helper()
		if response := mounted.Serve(t, apitest.BrokerRequest(t, http.MethodGet, "/api/v2/issues/PUB-1", nil, "Bearer "+token, "")); response.Code != status {
			t.Fatalf("%s, carol reads PUB-1: %d %s, want %d", when, response.Code, response.Body, status)
		}
	}
	require("with no private project", http.StatusOK)
	apitest.TakeProjectFromTheReader(t, database, api.ServerDepsForTest(mounted.Served).Events, "PRIV")
	mounted.AwaitWork(t)
	require("with one private project", http.StatusNotFound)
}

// TestAV1PageNamesNoProjectItsReaderLostAfterTheGrants takes a project from the reader between the grants
// and the read: a page of GET /api/v1/issues starts again with the grants of its snapshot, as the unpaged
// list does, and names no issue of that project.
func TestAV1PageNamesNoProjectItsReaderLostAfterTheGrants(t *testing.T) {
	t.Parallel()
	for _, query := range []string{"project=PUB", "project=PUB&limit=20", "project=PUB&order=rank&limit=20", "advances=lost-goal&limit=20"} {
		t.Run(query, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			apitest.SeedIssueWriteProjects(t, database)
			apitest.SeedIssueWriteRow(t, database, "PRIV-1", "", "triage", "A", new(0))
			apitest.SeedIssueWriteRow(t, database, "PUB-1", "PRIV-1", "triage", "B", nil)
			apitest.SeedExec(t, database, "block the child by its parent", `insert into issue_links (issue_key, kind, target_key) values ('PUB-1', 'blocked_by', 'PRIV-1')`)
			apitest.SeedExec(t, database, "make a goal", `insert into priority_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
				values ('priority', 'lost-goal', 'priority', 'project', 'live', '{"title":"Lost goal","owner":"alice","rank":"M"}', now(), '{"kind":"user","id":"alice"}', 0)`)
			apitest.SeedExec(t, database, "advance it by the parent", `insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
				values ('issue', 'PRIV-1', 'advances', 'priority', 'lost-goal', now(), '{"kind":"user","id":"alice"}', 0, true)`)
			hook := &afterGrants{run: func() error {
				_, err := database.Pool.Exec(t.Context(), `update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'`)
				return err
			}}
			mounted := testserver.NewRLSServer(t, database, true, testserver.TestServerOptions{Tracer: hook})
			read := func(person string) string {
				t.Helper()
				response := testserver.IssueWriteRequest(t, mounted, person, http.MethodGet, "/api/v1/issues?"+query, nil)
				apitest.RequireTaken(t, person+" lists "+query, response, http.StatusOK)
				return response.Body.String()
			}
			if before := read("bob"); !strings.Contains(before, `"parent":"PRIV-1"`) || !strings.Contains(before, `"blocked_by":["PRIV-1"]`) {
				t.Fatalf("bob, who sees PRIV, is not told the parent and the blocker of PUB-1: %s", before)
			}
			hook.armed.Store(true)
			after := read("bob")
			if !hook.ran.Load() || hook.err != nil {
				t.Fatalf("PRIV was not taken from bob between the grants and the read: ran=%t error=%v", hook.ran.Load(), hook.err)
			}
			if strings.Contains(after, "PRIV") || !strings.Contains(after, `"key":"PUB-1"`) || !strings.Contains(after, `"resolved_priority":0`) {
				t.Errorf("bob, who lost PRIV, is not told of PUB-1 with the priority 0 alone: %s", after)
			}
			if !strings.Contains(read("alice"), `"parent":"PRIV-1"`) {
				t.Error("alice, who holds PRIV, is not told the parent of PUB-1")
			}
		})
	}
}
