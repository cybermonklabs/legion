//go:build testhooks

package issues_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type createBoundaryCounts struct {
	Issues, Creates, Checks, NextNumber int
}

func readCreateBoundaryCounts(t *testing.T, database *store.Store) createBoundaryCounts {
	t.Helper()
	var counts createBoundaryCounts
	if err := database.Pool.QueryRow(t.Context(), `select
		(select count(*) from issues),
		(select count(*) from events where type = 'issue.created'),
		(select count(*) from near_copy_checks),
		(select next_number from projects where key = 'PUB')`).Scan(&counts.Issues, &counts.Creates, &counts.Checks, &counts.NextNumber); err != nil {
		t.Fatal(err)
	}
	return counts
}

func requireCreateBoundaryKey(t *testing.T, database *store.Store, key string, status int) {
	t.Helper()
	var attempt, heldStatus int
	var committed bool
	if err := database.Pool.QueryRow(t.Context(), `select attempt, status, committed_at is not null from request_keys where idempotency_key = $1`, key).
		Scan(&attempt, &heldStatus, &committed); err != nil || attempt != 1 || heldStatus != status || status == http.StatusCreated && !committed {
		t.Fatalf("retained key: attempt=%d status=%d committed=%t error=%v; want attempt=1 status=%d", attempt, heldStatus, committed, err, status)
	}
}

func markCreateBoundaryHeaders(t *testing.T, database *store.Store, key string) {
	t.Helper()
	apitest.SeedExec(t, database, "give the retained answer a private header", `update request_keys
		set headers = coalesce(headers, '{}'::jsonb) || '{"X-Create-Replay-Secret":["private-answer"]}'::jsonb
		where idempotency_key = $1`, key)
}

func requireHiddenCreateReplay(t *testing.T, response *httptest.ResponseRecorder, hiddenKey, title string) {
	t.Helper()
	if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusNotFound || code != "NOT_FOUND" {
		t.Fatalf("hidden saved answer: %d %s; want 404 NOT_FOUND", response.Code, response.Body)
	}
	if apitest.Replayed(response) || response.Header().Get("X-Create-Replay-Secret") != "" ||
		strings.Contains(response.Body.String(), hiddenKey) || strings.Contains(response.Body.String(), title) {
		t.Fatalf("hidden saved answer released retained content: headers=%v body=%s", response.Header(), response.Body)
	}
}

func TestIssueCreateReplayReauthorizesTheSavedIssueWithoutRepeatingTheWrite(t *testing.T) {
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			database := storetest.Open(t)
			apitest.SeedIssueWriteProjects(t, database)
			mounted := testserver.NewRLSServer(t, database, true, testserver.NearCopyVerdictOptions(t))
			const key, title = "create-revoke-after-success", "Astrolabe calibration drifts after a reseat"
			path := "/api/" + version + "/issues"
			body := map[string]any{"project": "PUB", "title": title, "force": true}
			send := func(fields map[string]any) *httptest.ResponseRecorder {
				request := apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, path, fields, "", ""), "bob")
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
				return mounted.Serve(t, request)
			}
			first := send(body)
			issue := apitest.RequireCreatedIssue(t, first)
			mounted.AwaitWork(t)
			counts := readCreateBoundaryCounts(t, database)
			if counts.Issues != 1 || counts.Creates != 1 || counts.Checks != 1 || counts.NextNumber != 2 {
				t.Fatalf("initial keyed create effects: %+v", counts)
			}
			markCreateBoundaryHeaders(t, database, key)
			visible := send(body)
			if visible.Code != http.StatusCreated || !apitest.Replayed(visible) || visible.Body.String() != first.Body.String() {
				t.Fatalf("visible create replay changed: %d %s; original %s", visible.Code, visible.Body, first.Body)
			}
			if visible.Header().Get("X-Create-Replay-Secret") != "private-answer" {
				t.Fatalf("visible replay did not retain its saved headers: %v", visible.Header())
			}
			changed := send(map[string]any{"project": "PUB", "title": "A different request", "force": true})
			if code, _ := testserver.RefusalOf(t, changed); changed.Code != http.StatusUnprocessableEntity || code != contracts.IdempotencyKeyReused {
				t.Fatalf("changed keyed body: %d %s", changed.Code, changed.Body)
			}
			apitest.TakeProjectFromTheReader(t, database, api.ServerDepsForTest(mounted.Served).Events, "PUB")
			mounted.AwaitWork(t)
			before := apitest.LastEventID(t, database)
			for range 2 {
				requireHiddenCreateReplay(t, send(body), issue.Key, title)
			}
			fresh := testserver.IssueWriteRequest(t, mounted, "bob", http.MethodPost, path, body)
			missing := testserver.IssueWriteRequest(t, mounted, "bob", http.MethodPost, path, map[string]any{"project": "MISSING", "title": title, "force": true})
			if fresh.Code != http.StatusNotFound || fresh.Code != missing.Code || fresh.Body.String() != missing.Body.String() {
				t.Fatalf("fresh hidden create differs from missing: %d %s versus %d %s", fresh.Code, fresh.Body, missing.Code, missing.Body)
			}
			if got := readCreateBoundaryCounts(t, database); got != counts {
				t.Errorf("saved create ran again: before=%+v after=%+v", counts, got)
			}
			if after := apitest.LastEventID(t, database); after != before {
				t.Errorf("saved create appended events: %d -> %d", before, after)
			}
			requireCreateBoundaryKey(t, database, key, http.StatusCreated)
		})
	}
}

func TestIssueCreateReplayReauthorizesRetainedDuplicateCandidates(t *testing.T) {
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			database := storetest.Open(t)
			apitest.SeedIssueWriteProjects(t, database)
			const candidate, title, key = "PRIV-10", "Astrolabe calibration drifts after a reseat", "create-retained-duplicate"
			apitest.SeedIssueWriteRowIn(t, database, "PUB", candidate, "", "triage", "A", nil)
			apitest.SeedExec(t, database, "title the candidate", `update issues set title = $2 where key = $1`, candidate, title)
			apitest.SeedExec(t, database, "give the candidate the same specification", `with spec as (
				insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
				values ($1, 'PUB', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}') returning id
			) insert into artifact_versions (artifact_id, number, markdown) select id, 1, $2 from spec`, candidate, core.StoredMarkdownForTest(apitest.DuplicateSpecAstrolabe))
			mounted := testserver.NewRLSServer(t, database, true, testserver.NearCopyVerdictOptions(t))
			path := "/api/" + version + "/issues"
			body := map[string]any{"project": "PUB", "title": title, "spec": apitest.DuplicateSpecAstrolabe}
			send := func() *httptest.ResponseRecorder {
				request := apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, path, body, "", ""), "bob")
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
				return mounted.Serve(t, request)
			}
			first := send()
			refusal := apitest.RequireDuplicateRefusal(t, first)
			if len(refusal.Candidates) != 1 || refusal.Candidates[0].Key != candidate {
				t.Fatalf("duplicate fixture: %+v", refusal)
			}
			mounted.AwaitWork(t)
			counts := readCreateBoundaryCounts(t, database)
			if counts != (createBoundaryCounts{Issues: 1, Checks: 1, NextNumber: 1}) {
				t.Fatalf("initial duplicate refusal effects: %+v", counts)
			}
			markCreateBoundaryHeaders(t, database, key)
			requireVisible := func(when string) {
				t.Helper()
				visible := send()
				if visible.Code != http.StatusConflict || !apitest.Replayed(visible) || visible.Body.String() != first.Body.String() {
					t.Fatalf("%s, the duplicate replay changed: %d %s", when, visible.Code, visible.Body)
				}
				if visible.Header().Get("X-Create-Replay-Secret") != "private-answer" {
					t.Fatalf("%s, the duplicate replay did not retain its saved headers: %v", when, visible.Header())
				}
			}
			requireVisible("with both projects public")
			apitest.TakeProjectFromTheReader(t, database, api.ServerDepsForTest(mounted.Served).Events, "PRIV")
			requireVisible("with only the project of the candidate's prefix hidden")
			apitest.TakeProjectFromTheReader(t, database, api.ServerDepsForTest(mounted.Served).Events, "PUB")
			mounted.AwaitWork(t)
			before := apitest.LastEventID(t, database)
			for range 2 {
				repeat := send()
				refusal := apitest.RequireDuplicateRefusal(t, repeat)
				if !apitest.Replayed(repeat) || len(refusal.Candidates) != 0 ||
					strings.Contains(repeat.Body.String(), candidate) || strings.Contains(repeat.Body.String(), title) {
					t.Fatalf("with the candidate hidden the kept refusal answers %d (replayed %t) %s, want it replayed with no candidate, key or title",
						repeat.Code, apitest.Replayed(repeat), repeat.Body)
				}
			}
			if got := readCreateBoundaryCounts(t, database); got != counts {
				t.Errorf("duplicate replay repeated the gate or created an issue: before=%+v after=%+v", counts, got)
			}
			if after := apitest.LastEventID(t, database); after != before {
				t.Errorf("duplicate replay appended events: %d -> %d", before, after)
			}
			requireCreateBoundaryKey(t, database, key, http.StatusConflict)
		})
	}
}

func TestExistingExternalImportKeepsHiddenAncestorInheritanceWithoutCreating(t *testing.T) {
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			database := storetest.Open(t)
			apitest.SeedIssueWriteProjects(t, database)
			apitest.SeedIssueWriteRow(t, database, "PRIV-1", "", "triage", "A", new(1))
			apitest.SeedIssueWriteRow(t, database, "PUB-1", "PRIV-1", "triage", "B", nil)
			apitest.SeedIssueWriteRow(t, database, "PUB-2", "PUB-1", "triage", "C", nil)
			apitest.SeedExec(t, database, "set inherited repositories and import links", `update projects set default_repo = 'example/public' where key = 'PUB'`)
			apitest.SeedExec(t, database, "set repositories on the two ancestors", `update issues set repo = case key when 'PRIV-1' then 'example/private' else 'example/inherited' end where key in ('PRIV-1', 'PUB-1')`)
			apitest.SeedExec(t, database, "link the existing imports", `insert into issue_external_links(issue_key, url, kind)
				values ('PUB-2', 'https://github.com/example/import/issues/1', 'github_issue'),
				       ('PUB-1', 'https://github.com/example/import/issues/2', 'github_issue')`)
			mounted := testserver.NewRLSServer(t, database, true, testserver.TestServerOptions{})
			path := "/api/" + version + "/issues"
			body := map[string]any{"project": "PUB", "external": "example/import#1"}
			authorized := testserver.IssueWriteRequest(t, mounted, "bob", http.MethodPost, path, body)
			apitest.RequireTaken(t, "read an authorized existing import", authorized, http.StatusOK)
			full := apitest.DecodeBody[model.Issue](t, authorized)
			if full.ResolvedPriority == nil || *full.ResolvedPriority != 1 || full.PriorityFrom == nil || *full.PriorityFrom != "PRIV-1" ||
				full.ResolvedRepo == nil || *full.ResolvedRepo != "example/inherited" {
				t.Fatalf("authorized import lost inherited values: %s", authorized.Body)
			}
			apitest.TakeProjectFromTheReader(t, database, api.ServerDepsForTest(mounted.Served).Events, "PRIV")
			mounted.AwaitWork(t)
			before := readCreateBoundaryCounts(t, database)
			const key = "existing-import-current-viewer"
			send := func() *httptest.ResponseRecorder {
				request := apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, path, body, "", ""), "bob")
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
				return mounted.Serve(t, request)
			}
			for attempt := range 2 {
				response := send()
				apitest.RequireTaken(t, "read an existing import below a hidden ancestor", response, http.StatusOK)
				issue := apitest.DecodeBody[model.Issue](t, response)
				if issue.Key != "PUB-2" || issue.ResolvedPriority == nil || *issue.ResolvedPriority != 1 ||
					issue.PriorityFrom != nil || issue.Parent == nil || *issue.Parent != "PUB-1" ||
					issue.ResolvedRepo == nil || *issue.ResolvedRepo != "example/inherited" ||
					strings.Contains(response.Body.String(), "PRIV-1") || strings.Contains(response.Body.String(), "example/private") || apitest.Replayed(response) != (attempt == 1) {
					t.Fatalf("existing import lost values or exposed its ancestor: %s", response.Body)
				}
			}
			direct := testserver.IssueWriteRequest(t, mounted, "bob", http.MethodPost, path,
				map[string]any{"project": "PUB", "external": "example/import#2"})
			apitest.RequireTaken(t, "read an existing import with a hidden parent", direct, http.StatusOK)
			if issue := apitest.DecodeBody[model.Issue](t, direct); issue.Key != "PUB-1" || issue.Parent != nil || issue.PriorityFrom != nil ||
				issue.ResolvedPriority == nil || *issue.ResolvedPriority != 1 || issue.ResolvedRepo == nil || *issue.ResolvedRepo != "example/inherited" ||
				strings.Contains(direct.Body.String(), "PRIV-1") || strings.Contains(direct.Body.String(), "example/private") {
				t.Fatalf("existing import lost hidden-parent inheritance or exposed its source: %s", direct.Body)
			}
			mounted.AwaitWork(t)
			if after := readCreateBoundaryCounts(t, database); after != before {
				t.Errorf("existing import created or checked an issue: before=%+v after=%+v", before, after)
			}
			requireCreateBoundaryKey(t, database, key, http.StatusOK)
			apitest.TakeProjectFromTheReader(t, database, api.ServerDepsForTest(mounted.Served).Events, "PUB")
			response := send()
			requireHiddenCreateReplay(t, response, "PUB-2", "PUB-2")
		})
	}
}

func TestIssueCreateValidationPrecedesMalformedExternalReferences(t *testing.T) {
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			database := storetest.Open(t)
			apitest.SeedIssueWriteProjects(t, database)
			apitest.SeedIssueWriteRow(t, database, "PRIV-1", "", "triage", "A", nil)
			mounted := testserver.NewRLSServer(t, database, true, testserver.TestServerOptions{})
			path := "/api/" + version + "/issues"
			for _, row := range []struct {
				name   string
				fields map[string]any
				code   string
			}{
				{"advances limit", map[string]any{"advances": make([]string, contracts.MaxIssueAdvances+1)}, "ADVANCES_INPUT"},
				{"unassigned and assignee", map[string]any{"unassigned": true, "assignee": "alice"}, "INVALID_ISSUE"},
				{"unassigned and unknown assignee", map[string]any{"unassigned": true, "assignee": "never-signed-in"}, "ASSIGNEE_NOT_ALLOWED"},
			} {
				t.Run(row.name, func(t *testing.T) {
					body := row.fields
					body["project"], body["title"], body["external"] = "PUB", "A proposed issue", "not an external ref"
					response := testserver.IssueWriteRequest(t, mounted, "bob", http.MethodPost, path, body)
					if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != row.code {
						t.Fatalf("validation order: %d %s; want 400 %s", response.Code, response.Body, row.code)
					}
				})
			}
			apitest.TakeProjectFromTheReader(t, database, api.ServerDepsForTest(mounted.Served).Events, "PRIV")
			before := readCreateBoundaryCounts(t, database)
			for _, target := range []string{"parent", "blocked_by"} {
				body := func(key string) map[string]any {
					fields := map[string]any{"project": "PUB", "title": "A proposed issue", "external": "not an external ref", "unassigned": true, "assignee": "alice"}
					if target == "parent" {
						fields[target] = key
					} else {
						fields[target] = []string{key}
					}
					return fields
				}
				hidden := testserver.IssueWriteRequest(t, mounted, "bob", http.MethodPost, path, body("PRIV-1"))
				missing := testserver.IssueWriteRequest(t, mounted, "bob", http.MethodPost, path, body("PRIV-999999"))
				requireEquivalentIssueWrite(t, hidden, missing, "PRIV-1")
				if code, _ := testserver.RefusalOf(t, hidden); hidden.Code != http.StatusBadRequest || code != "INVALID_ISSUE" {
					t.Fatalf("a hidden target preceded the body's own fault: %d %s; want INVALID_ISSUE", hidden.Code, hidden.Body)
				}
			}
			for _, fields := range []map[string]any{
				{"advances": make([]string, contracts.MaxIssueAdvances+1)},
				{"unassigned": true, "assignee": "alice"},
			} {
				fields["external"] = "not an external ref"
				response := testserver.IssueWriteRequest(t, mounted, "bob", http.MethodPost, path, fields)
				want := "INVALID_ISSUE"
				if _, hasAdvances := fields["advances"]; hasAdvances {
					want = "ADVANCES_INPUT"
				}
				if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != want {
					t.Fatalf("validation did not precede the missing external project: %d %s; want %s", response.Code, response.Body, want)
				}
			}
			noProject := testserver.IssueWriteRequest(t, mounted, "bob", http.MethodPost, path, map[string]any{"external": "not an external ref"})
			if code, text := testserver.RefusalOf(t, noProject); noProject.Code != http.StatusBadRequest || code != "INVALID_ISSUE" ||
				text != "project is required when external is set" {
				t.Fatalf("external import without a project: %d %s", noProject.Code, noProject.Body)
			}
			malformed := testserver.IssueWriteRequest(t, mounted, "bob", http.MethodPost, path, map[string]any{"project": "PUB", "title": "A proposed issue", "external": "not an external ref"})
			if code, _ := testserver.RefusalOf(t, malformed); malformed.Code != http.StatusBadRequest || code != "INVALID_ISSUE_REF" {
				t.Fatalf("malformed external reference: %d %s", malformed.Code, malformed.Body)
			}
			if after := readCreateBoundaryCounts(t, database); after != before {
				t.Errorf("invalid creates wrote rows: before=%+v after=%+v", before, after)
			}
		})
	}
}

func TestProjectScopedIssueCreateJudgesItsBodyBeforeItsTargets(t *testing.T) {
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	for _, version := range []string{"v1", "v2"} {
		for _, row := range []struct {
			name   string
			fields map[string]any
			status int
			code   string
		}{
			{"malformed external", map[string]any{"external": "not an external ref"}, http.StatusBadRequest, "INVALID_ISSUE_REF"},
			{"too many advances", map[string]any{"advances": make([]string, contracts.MaxIssueAdvances+1)}, http.StatusBadRequest, "ADVANCES_INPUT"},
			{"unassigned beside an assignee", map[string]any{"unassigned": true, "assignee": apitest.BrokerTestPerson}, http.StatusBadRequest, "INVALID_ISSUE"},
			{"malformed external for a missing project", map[string]any{"external": "not an external ref", "project": "MISSING"}, http.StatusBadRequest, "INVALID_ISSUE_REF"},
			{"missing parent alone", nil, http.StatusBadRequest, "PARENT_INPUT"},
			{"missing project", map[string]any{"project": "MISSING"}, http.StatusNotFound, "NOT_FOUND"},
		} {
			t.Run(version+"/"+row.name, func(t *testing.T) {
				body := map[string]any{"project": apitest.BrokerTestProject, "title": "A proposed issue", "parent": apitest.BrokerTestProject + "-999999"}
				maps.Copy(body, row.fields)
				response := rig.Send(t, apitest.ScopedToken, http.MethodPost, "/api/"+version+"/issues", body)
				if code, _ := testserver.RefusalOf(t, response); response.Code != row.status || code != row.code {
					t.Fatalf("a project-scoped create answers %d %s; want %d %s", response.Code, response.Body, row.status, row.code)
				}
			})
		}
	}
}

type createCollisionRollbackKey struct{}

type createCollisionRollback struct {
	pending       atomic.Pointer[pgx.Conn]
	added         atomic.Bool
	removed       atomic.Bool
	reads         atomic.Int32
	addAfter      int32
	add, remove   func() error
	addErr, rmErr error
}

func (*createCollisionRollback) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, createCollisionRollbackKey{}, data.SQL)
}

func (hook *createCollisionRollback) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	sql, _ := ctx.Value(createCollisionRollbackKey{}).(string)
	if strings.Contains(sql, "i.project_key from issue_external_links l join issues") && hook.reads.Add(1) == hook.addAfter {
		hook.addErr = hook.add()
		hook.added.Store(true)
	}
	if strings.Contains(sql, "insert into issue_external_links") {
		if failure := store.ReadSQLState(data.Err).PgError(); failure != nil && failure.ConstraintName == "issue_external_links_url" {
			hook.pending.Store(conn)
		}
	}
	if sql == "rollback" && hook.remove != nil && hook.pending.CompareAndSwap(conn, nil) {
		hook.rmErr = hook.remove()
		hook.removed.Store(true)
	}
}

func TestExternalImportCollisionKeepsItsRedactedDecision(t *testing.T) {
	for _, version := range []string{"v1", "v2"} {
		for _, collision := range []string{
			"hidden holder", "hidden pull request holder", "hidden holder in other capitals",
			"hidden holder linked before the lock", "hidden holder linked past the lock",
			"unrelated unique violation", "holder deleted after collision",
		} {
			t.Run(version+"/"+collision, func(t *testing.T) {
				database := storetest.Open(t)
				apitest.SeedIssueWriteProjects(t, database)
				apitest.SeedIssueWriteRow(t, database, "PRIV-1", "", "triage", "A", nil)
				link := func(path string) error {
					_, err := database.Pool.Exec(t.Context(), `insert into issue_external_links(issue_key, url, kind)
						values ('PRIV-1', 'https://github.com/' || $1::text, 'url')`, path)
					return err
				}
				hook := &createCollisionRollback{addAfter: 2, add: func() error { return link("example/collision/issues/1") }}
				options := testserver.TestServerOptions{}
				switch collision {
				case "hidden holder":
					if err := link("example/collision/issues/1"); err != nil {
						t.Fatal(err)
					}
				case "hidden pull request holder":
					if err := link("example/collision/pull/1"); err != nil {
						t.Fatal(err)
					}
				case "hidden holder in other capitals":
					if err := link("Example/Collision/pull/1"); err != nil {
						t.Fatal(err)
					}
				case "hidden holder linked before the lock":
					hook.addAfter = 1
					options.Tracer = hook
				case "hidden holder linked past the lock":
					options.Tracer = hook
				case "holder deleted after collision":
					hook.remove = func() error {
						_, err := database.Pool.Exec(t.Context(), `delete from issue_external_links where issue_key = 'PRIV-1'`)
						return err
					}
					options.Tracer = hook
				case "unrelated unique violation":
					apitest.SeedExec(t, database, "install an unrelated uniqueness refusal", `create function refuse_import_link() returns trigger language plpgsql as $$
						begin raise unique_violation using constraint = 'unrelated_unique', table = 'issue_external_links', schema = 'public'; end; $$`)
					apitest.SeedExec(t, database, "refuse the import before its link uniqueness check", `create trigger refuse_import_link before insert on issue_external_links
						for each row execute function refuse_import_link()`)
				}
				mounted := testserver.NewRLSServer(t, database, true, options)
				apitest.TakeProjectFromTheReader(t, database, api.ServerDepsForTest(mounted.Served).Events, "PRIV")
				mounted.AwaitWork(t)
				before := readCreateBoundaryCounts(t, database)
				for _, path := range []string{"/api/" + version + "/issues/PRIV-1", "/api/v1/issues/resolve?ref=example/collision%231"} {
					response := testserver.IssueWriteRequest(t, mounted, "bob", http.MethodGet, path, nil)
					if response.Code != http.StatusNotFound || strings.Contains(response.Body.String(), "PRIV-1") {
						t.Fatalf("ordinary hidden holder read: %d %s", response.Code, response.Body)
					}
				}
				response := testserver.IssueWriteRequest(t, mounted, "bob", http.MethodPost, "/api/"+version+"/issues",
					map[string]any{"project": "PUB", "external": "example/collision#1"})
				code, text := testserver.RefusalOf(t, response)
				if options.Tracer != nil && (!hook.added.Load() || hook.addErr != nil) {
					t.Fatalf("the holder did not appear during the create: added=%t error=%v", hook.added.Load(), hook.addErr)
				}
				switch collision {
				case "hidden holder", "hidden pull request holder", "hidden holder in other capitals",
					"hidden holder linked before the lock", "hidden holder linked past the lock":
					want := "example/collision#1 is already linked to an issue of another project, so it cannot be imported into project PUB"
					if response.Code != http.StatusBadRequest || code != "EXTERNAL_PROJECT_MISMATCH" || text != want || strings.Contains(response.Body.String(), "PRIV") {
						t.Fatalf("hidden holder collision: %d %s; want redacted 400 EXTERNAL_PROJECT_MISMATCH", response.Code, response.Body)
					}
				case "unrelated unique violation":
					if response.Code != http.StatusInternalServerError || code != "INTERNAL" {
						t.Fatalf("unrelated uniqueness became an import mismatch: %d %s", response.Code, response.Body)
					}
				case "holder deleted after collision":
					if !hook.removed.Load() || hook.rmErr != nil || response.Code != http.StatusNotFound || code != "NOT_FOUND" {
						t.Fatalf("deleted holder became an import mismatch (removed=%t error=%v): %d %s", hook.removed.Load(), hook.rmErr, response.Code, response.Body)
					}
				}
				if after := readCreateBoundaryCounts(t, database); after != before {
					t.Fatalf("refused import wrote rows: before=%+v after=%+v", before, after)
				}
				if collision != "hidden pull request holder" {
					return
				}
				named := testserver.IssueWriteRequest(t, mounted, "alice", http.MethodPost, "/api/"+version+"/issues",
					map[string]any{"project": "PUB", "external": "example/collision#1"})
				if code, text := testserver.RefusalOf(t, named); named.Code != http.StatusBadRequest || code != "EXTERNAL_PROJECT_MISMATCH" ||
					!strings.Contains(text, "PRIV-1 of project PRIV") {
					t.Errorf("an authorized caller lost the pull request's holder: %d %s", named.Code, named.Body)
				}
				var projects [2]string
				for index, project := range []string{"PRIV", "MISSING"} {
					refused := testserver.IssueWriteRequest(t, mounted, "bob", http.MethodPost, "/api/"+version+"/issues",
						map[string]any{"project": project, "external": "example/collision#1"})
					projects[index] = fmt.Sprintf("%d %s", refused.Code, strings.ReplaceAll(refused.Body.String(), project, "PROJECT"))
				}
				if projects[0] != projects[1] {
					t.Errorf("the holder's project answers %s, a missing one %s", projects[0], projects[1])
				}
			})
		}
	}
}

func TestExternalImportNamesAVisibleHolderAndOneThatWinsTheRace(t *testing.T) {
	for _, version := range []string{"v1", "v2"} {
		for _, limited := range []bool{false, true} {
			for linked, addAfter := range map[string]int32{"before the import": 0, "before the lock": 1, "past the lock": 2} {
				t.Run(fmt.Sprintf("%s/limited=%t/linked %s", version, limited, linked), func(t *testing.T) {
					database := storetest.Open(t)
					apitest.SeedIssueWriteProjects(t, database)
					apitest.SeedExec(t, database, "seed a second visible project", `insert into projects (key, name, default_assignee) values ('OPEN', 'OPEN', 'alice')`)
					apitest.SeedIssueWriteRow(t, database, "OPEN-1", "", "triage", "A", nil)
					link := func() error {
						_, err := database.Pool.Exec(t.Context(), `insert into issue_external_links(issue_key, url, kind)
							values ('OPEN-1', 'https://github.com/example/collision/issues/1', 'url')`)
						return err
					}
					options, hook := testserver.TestServerOptions{}, &createCollisionRollback{addAfter: addAfter, add: link}
					if addAfter > 0 {
						options.Tracer = hook
					} else if err := link(); err != nil {
						t.Fatal(err)
					}
					mounted := testserver.NewRLSServer(t, database, true, options)
					if limited {
						apitest.TakeProjectFromTheReader(t, database, api.ServerDepsForTest(mounted.Served).Events, "PRIV")
						mounted.AwaitWork(t)
					}
					before := readCreateBoundaryCounts(t, database)
					response := testserver.IssueWriteRequest(t, mounted, "bob", http.MethodPost, "/api/"+version+"/issues",
						map[string]any{"project": "PUB", "external": "example/collision#1"})
					if addAfter > 0 && (!hook.added.Load() || hook.addErr != nil) {
						t.Fatalf("the holder did not appear during the create: added=%t error=%v", hook.added.Load(), hook.addErr)
					}
					if code, text := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != "EXTERNAL_PROJECT_MISMATCH" ||
						text != "example/collision#1 is already linked to OPEN-1 of project OPEN, so it cannot be imported into project PUB" {
						t.Errorf("an import a visible issue holds: %d %s; want 400 naming OPEN-1", response.Code, response.Body)
					}
					if after := readCreateBoundaryCounts(t, database); after != before {
						t.Errorf("the import wrote rows: before=%+v after=%+v", before, after)
					}
				})
			}
		}
	}
}

func TestExternalImportCreatesOnlyUnheldReferences(t *testing.T) {
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			database := storetest.Open(t)
			apitest.SeedIssueWriteProjects(t, database)
			mounted := testserver.NewRLSServer(t, database, true, testserver.TestServerOptions{})
			path := "/api/" + version + "/issues"
			body := map[string]any{"project": "PUB", "external": "example/fresh#1"}
			first := apitest.RequireCreatedIssue(t, testserver.IssueWriteRequest(t, mounted, "bob", http.MethodPost, path, body))
			mounted.AwaitWork(t)
			before := readCreateBoundaryCounts(t, database)
			if before.Issues != 1 || before.Creates != 1 || before.Checks != 0 || before.NextNumber != 2 {
				t.Fatalf("new external import effects: %+v", before)
			}
			repeat := testserver.IssueWriteRequest(t, mounted, "bob", http.MethodPost, path, body)
			apitest.RequireTaken(t, "reuse a same-project external import", repeat, http.StatusOK)
			if issue := apitest.DecodeBody[model.Issue](t, repeat); issue.Key != first.Key {
				t.Fatalf("same-project import changed key: %s", repeat.Body)
			}
			other := testserver.IssueWriteRequest(t, mounted, "bob", http.MethodPost, path,
				map[string]any{"project": "PRIV", "external": "example/fresh#1"})
			if code, text := testserver.RefusalOf(t, other); other.Code != http.StatusBadRequest || code != "EXTERNAL_PROJECT_MISMATCH" ||
				!strings.Contains(text, fmt.Sprintf("%s of project PUB", first.Key)) {
				t.Fatalf("visible holder collision lost its authorized identity: %d %s", other.Code, other.Body)
			}
			mounted.AwaitWork(t)
			if after := readCreateBoundaryCounts(t, database); after != before {
				t.Fatalf("existing import repeated creation: before=%+v after=%+v", before, after)
			}
		})
	}
}

func TestExternalLinkHeldByAHiddenIssueIsRefusedWithoutNamingIt(t *testing.T) {
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			database := storetest.Open(t)
			apitest.SeedIssueWriteProjects(t, database)
			apitest.SeedIssueWriteRow(t, database, "PRIV-1", "", "triage", "A", nil)
			apitest.SeedIssueWriteRow(t, database, "PUB-1", "", "triage", "B", nil)
			const link = "https://github.com/example/collision/pull/600"
			apitest.SeedExec(t, database, "link the hidden issue", `insert into issue_external_links(issue_key, url, kind) values ('PRIV-1', $1, 'url')`, link)
			mounted := testserver.NewRLSServer(t, database, true, testserver.TestServerOptions{})
			apitest.TakeProjectFromTheReader(t, database, api.ServerDepsForTest(mounted.Served).Events, "PRIV")
			before := issueBoundaryRevisionOf(t, database, "PUB-1")
			for _, row := range []struct{ login, holder string }{{"bob", "an issue of another project"}, {"alice", "PRIV-1"}} {
				response := testserver.IssueWriteRequest(t, mounted, row.login, http.MethodPatch, "/api/"+version+"/issues/PUB-1",
					map[string]any{"external_links": []map[string]string{{"url": link}}})
				want := link + " is already linked from " + row.holder
				if code, text := testserver.RefusalOf(t, response); response.Code != http.StatusConflict || code != "EXTERNAL_LINK_TAKEN" || text != want {
					t.Errorf("%s takes a held link: %d %s; want 409 EXTERNAL_LINK_TAKEN %q", row.login, response.Code, response.Body, want)
				}
			}
			if after := issueBoundaryRevisionOf(t, database, "PUB-1"); after != before {
				t.Error("the refused link changed the issue or its events")
			}
			resolved := testserver.IssueWriteRequest(t, mounted, "bob", http.MethodGet, "/api/v1/issues/resolve?ref=example/collision%23600", nil)
			apitest.RequireTaken(t, "the hidden holder stays unresolved", resolved, http.StatusNotFound)
		})
	}
}

func TestALinkInOtherCapitalsIsTakenFromAHiddenAndAVisibleHolder(t *testing.T) {
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			database := storetest.Open(t)
			apitest.SeedIssueWriteProjects(t, database)
			apitest.SeedIssueWriteRow(t, database, "PRIV-1", "", "triage", "A", nil)
			for index, key := range []string{"PUB-1", "PUB-2", "PUB-3"} {
				apitest.SeedIssueWriteRow(t, database, key, "", "triage", string(rune('B'+index)), nil)
			}
			apitest.SeedExec(t, database, "link one hidden and one visible issue", `insert into issue_external_links(issue_key, url, kind) values
				('PRIV-1', 'https://github.com/example/hidden/pull/600', 'url'), ('PUB-1', 'https://github.com/example/visible/pull/600', 'url')`)
			mounted := testserver.NewRLSServer(t, database, true, testserver.TestServerOptions{})
			apitest.TakeProjectFromTheReader(t, database, api.ServerDepsForTest(mounted.Served).Events, "PRIV")
			for _, row := range []struct{ key, repository, holder string }{
				{"PUB-2", "Example/Hidden", "an issue of another project"}, {"PUB-3", "Example/Visible", "PUB-1"},
			} {
				link := "https://github.com/" + row.repository + "/issues/600"
				response := testserver.IssueWriteRequest(t, mounted, "bob", http.MethodPatch, "/api/"+version+"/issues/"+row.key,
					map[string]any{"external_links": []map[string]string{{"url": link}}})
				want := link + " is already linked from " + row.holder
				if code, text := testserver.RefusalOf(t, response); response.Code != http.StatusConflict || code != "EXTERNAL_LINK_TAKEN" || text != want {
					t.Errorf("%s takes a link held in other capitals: %d %s; want 409 EXTERNAL_LINK_TAKEN %q", row.key, response.Code, response.Body, want)
				}
			}
		})
	}
}
