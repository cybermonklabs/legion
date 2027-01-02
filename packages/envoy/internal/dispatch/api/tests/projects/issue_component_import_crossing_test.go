//go:build testhooks

package projects_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type countedDeadlocks struct {
	*apitest.HeldStatement
	ended atomic.Int32
}

func (c *countedDeadlocks) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if store.ReadSQLState(data.Err).Is(pgerrcode.DeadlockDetected) {
		c.ended.Add(1)
	}
	c.HeldStatement.TraceQueryEnd(ctx, conn, data)
}

func TestAnArchitectureImportBesideACreateThatLinksItsComponentBothSucceed(t *testing.T) {
	t.Parallel()
	const deletesComponents, linksComponent = "delete from components where project_key", "insert into issue_component_members"
	for _, order := range []struct {
		name, held     string
		importFirst    bool
		locksComponent bool
	}{
		{"the import has deleted its components", deletesComponents, true, false},
		{"the create has linked the component", linksComponent, false, false},
		{"control: a link that locks its component", deletesComponents, true, true},
	} {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			fake := &apitest.FakeGitHubApp{
				Installations: map[string]string{"legion/arch": "read"},
				Repos:         map[string]*apitest.FakeArchitectureRepo{"legion/arch": {Commit: apitest.ShaOne, Files: apitest.ComponentTreeFiles()}},
			}
			options, tracer := testserver.ArchitectureAppOptions(t, fake), &countedDeadlocks{HeldStatement: apitest.NewHeldStatement(t, order.held)}
			options.Tracer = tracer
			handler, database, _ := testserver.NewTestServer(t, options)
			apitest.CreateTestProject(t, handler, "CORE")
			testserver.PutSource(t, handler, "CORE", "legion/arch", "main")
			testserver.SyncComponentTree(t, handler, "legion/arch")
			link := map[string]any{"mode": "explicit", "ids": []string{"daemon"}}
			alone := apitest.CreateComponentIssue(t, handler, "Linked with nothing beside it", nil, link)
			if order.locksComponent {
				apitest.SeedExec(t, database, "a lock on the component that a link names", `create function lock_linked_component() returns trigger language plpgsql as $$
					begin
						perform 1 from components where project_key = new.project_key and id = new.component_id for key share;
						return new;
					end $$`)
				apitest.SeedExec(t, database, "its trigger", `create trigger lock_linked_component before insert on issue_component_members
					for each row execute function lock_linked_component()`)
			}
			fake.Repos["legion/arch"].Commit = apitest.ShaTwo
			fake.Repos["legion/arch"].Files["daemon.md"] = "---\ntitle: Daemon, imported again\nparent: legion\n---\nThe daemon.\n"

			send := func(method, path string, body any) <-chan *httptest.ResponseRecorder {
				answered := make(chan *httptest.ResponseRecorder, 1)
				go func() { answered <- apitest.DispatchRequest(t, handler, method, path, body, "alice") }()
				return answered
			}
			imports := func() <-chan *httptest.ResponseRecorder {
				return send(http.MethodPost, "/api/v2/projects/CORE/architecture-syncs", map[string]any{"repos": []string{"legion/arch"}})
			}
			creates := func() <-chan *httptest.ResponseRecorder {
				return send(http.MethodPost, "/api/v1/issues", map[string]any{"project": "CORE", "title": "Linked beside an import", "force": true, "components": link})
			}
			first, second := imports, creates
			if !order.importFirst {
				first, second = creates, imports
			}
			tracer.Armed.Store(true)
			holder := first()
			testwait.Until(t, "the first write to be held", func() (string, bool) {
				select {
				case <-tracer.Reached:
					return "held", true
				case response := <-holder:
					t.Fatalf("the first write answered before %q was held: status=%d body=%s", order.held, response.Code, response.Body.String())
				default:
				}
				return "not yet run", false
			})
			beside := second()
			testwait.Until(t, "the second write to answer, or to wait on a lock or for its turn in memory (the waiting writers)", func() (int, bool) {
				waiting, err := storetest.CountLockWaits(context.Background(), database, "%")
				if err != nil {
					t.Fatal(err)
				}
				waiting += database.Pool.WritersInMemoryForTest()
				return waiting, waiting > 0 || len(beside) > 0
			})
			tracer.Let()
			imported, created := apitest.AwaitAnswer(t, holder, "the first write"), apitest.AwaitAnswer(t, beside, "the second write")
			if !order.importFirst {
				imported, created = created, imported
			}
			if order.locksComponent {
				if tracer.ended.Load() == 0 && imported.Code == http.StatusOK {
					t.Errorf("a create that locks the component it links met no deadlock with the import: the import answered %s, the create %d",
						imported.Body.String(), created.Code)
				}
				return
			}
			if ended := tracer.ended.Load(); ended != 0 {
				t.Errorf("PostgreSQL ended %d statements as deadlocks, want none", ended)
			}
			if created.Code != http.StatusCreated {
				t.Fatalf("the create beside an import: status=%d body=%s", created.Code, created.Body.String())
			}
			if imported.Code != http.StatusOK {
				t.Fatalf("the import beside a create: status=%d body=%s", imported.Code, imported.Body.String())
			}
			sources := apitest.DecodeStrict[testserver.ArchitectureSyncWrite](t, imported).Items
			if len(sources) != 1 || sources[0].LastError != nil || sources[0].LastCommit == nil || *sources[0].LastCommit != apitest.ShaTwo {
				t.Errorf("the import beside a create left the sources at %s, want one at %s with no error", apitest.SourceStrings(sources), apitest.ShaTwo)
			}
			if daemon := treeComponent(t, readTree(t, handler), "daemon"); daemon.Title != "Daemon, imported again" || daemon.OwnTotal != 2 {
				t.Errorf("the component is %+v, want its new title and both issues", daemon)
			}
			issue := apitest.DecodeBody[model.Issue](t, created)
			if !slices.Equal(issue.Components.IDs, []string{"daemon"}) || len(issue.Components.Unknown) != 0 {
				t.Errorf("the issue's components are %+v, want the daemon alone", issue.Components)
			}
			want, got := keysOfALink(t, database, alone.Key), keysOfALink(t, database, issue.Key)
			if !slices.Equal(got, want) || len(want) != 3 || slices.ContainsFunc(want, func(row string) bool { return !strings.Contains(row, `"CORE"`) }) {
				t.Errorf("the rows of the link hold the keys\n%s\nand those of a link with nothing beside it\n%s\nwant the same, each with CORE",
					strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		})
	}
}

func keysOfALink(t *testing.T, database *store.Store, issue string) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		with stored(place, held) as (
			select 'issue_components', to_jsonb(t) from issue_components t where issue_key = $1
			union all select 'issue_component_members', to_jsonb(t) from issue_component_members t where issue_key = $1
			union all select 'the node of the issue', to_jsonb(t) from graph_nodes t where kind = 'issue' and id = $1)
		select place || ' ' || (select coalesce(jsonb_object_agg(key, value), '{}') from jsonb_each(held) where key = any($2))::text
		from stored order by 1`, issue, []string{"project_key", "subject_project", "owner", "parties", "subject_parties",
		"target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties"})
	if err != nil {
		t.Fatal(err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return keys
}
