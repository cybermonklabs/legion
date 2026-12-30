//go:build testhooks

package access_test

import (
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
)

func TestARowSecurityRefusalAnswersAsAMissingRow(t *testing.T) {
	t.Parallel()
	logs := &logtest.Recorder{}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Logger: slog.New(logs)})
	apitest.SeedExec(t, database, "the visible and hidden projects", `
		insert into projects (key, name, default_assignee, visibility) values
			('PUB', 'Public', 'alice', 'public'), ('PRIV', 'Private', 'alice', 'private')`)
	apitest.SeedExec(t, database, "the visible issue", `
		insert into issues (key, project_key, number, title, status, rank, created_by)
		values ('PUB-1', 'PUB', 1, 'Visible', 'todo', 'U', '{"kind":"user","id":"alice"}')`)
	apitest.SeedExec(t, database, "the table with no request write privilege", `
		create table grant_privilege_probe (body text not null);
		revoke all privileges on grant_privilege_probe from dispatch_app;
		revoke all privileges on grant_privilege_probe from public`)

	const detail = "hidden-request-detail-canary"
	type target struct {
		path string
		body map[string]any
	}
	routes := api.ServerRoutesForTest(served)
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, write := range []struct {
			method, pattern string
			held, missing   target
			code            apicode.Code
			message         string
		}{
			{http.MethodPatch, "/issues/{key}", target{"/issues/PUB-1", map[string]any{"title": "Changed"}},
				target{"/issues/NONE-1", map[string]any{"title": "Changed"}}, apicode.IssueNotFound, "issue not found"},
			{http.MethodPost, "/issues", target{"/issues", map[string]any{"project": "PUB", "title": "Changed"}},
				target{"/issues", map[string]any{"project": "NONE", "title": "Changed"}}, apicode.NotFound, "not found"},
		} {
			t.Run(write.method+" "+version+write.pattern, func(t *testing.T) {
				missing := apitest.DispatchRequest(t, handler, write.method, version+write.missing.path, write.missing.body, "bob")
				missingCode, message := testserver.RefusalOf(t, missing)
				if missing.Code != http.StatusNotFound || missingCode != write.code.Name() || message != write.message {
					t.Fatalf("what is really missing answers %d %s, want 404 %s %q", missing.Code, missing.Body.String(), write.code.Name(), write.message)
				}
				at := slices.IndexFunc(routes, func(route core.ApiRouteForTest) bool {
					return route.Method == write.method && route.Pattern == version+write.pattern
				})
				if at < 0 {
					t.Fatalf("no %s %s%s route", write.method, version, write.pattern)
				}
				for _, operation := range []struct {
					name, statement, table string
					policy                 bool
				}{
					{"row policy", `insert into issues (key, project_key, number, title, status, rank, created_by)
						values ('PRIV-99', 'PRIV', 99, $1, 'todo', 'U', '{"kind":"user","id":"bob"}')`, "issues", true},
					{"table privilege", `insert into grant_privilege_probe (body) values ($1)`, "grant_privilege_probe", false},
				} {
					t.Run(operation.name, func(t *testing.T) {
						route := routes[at]
						var sqlErr error
						reached := false
						route.Handler = func(w http.ResponseWriter, r *http.Request) {
							reached = true
							_, sqlErr = api.ServerDepsForTest(served).Store.Pool.Exec(r.Context(), operation.statement, detail)
							if sqlErr == nil {
								w.WriteHeader(http.StatusNoContent)
								return
							}
							api.ServerWriteHandlerErrorForTest(served, w, r, fmt.Errorf("write %s: %w", detail, sqlErr))
						}
						chain := http.NewServeMux()
						chain.HandleFunc(route.Method+" "+route.Pattern, api.ServerRouteHandlerForTest(served, route))
						before := len(logs.Records())
						response := apitest.DispatchRequest(t, chain, write.method, version+write.held.path, write.held.body, "bob")
						if !reached || !store.ReadSQLState(sqlErr).Is(pgerrcode.InsufficientPrivilege) {
							t.Fatalf("the real write reached its handler: %t, SQL error: %v; want PostgreSQL 42501", reached, sqlErr)
						}
						wantStatus, wantCode := missing.Code, missingCode
						if !operation.policy {
							wantStatus, wantCode = http.StatusInternalServerError, apicode.InternalError.Name()
							if version == "/api/v1" {
								wantCode = apicode.InternalError.V1Name()
							}
						}
						if code, _ := testserver.RefusalOf(t, response); response.Code != wantStatus || code != wantCode {
							t.Errorf("%s answers %d %s, want %d %s", operation.name, response.Code, response.Body.String(), wantStatus, wantCode)
						}
						if operation.policy && response.Body.String() != missing.Body.String() {
							t.Errorf("a write that row security refuses answers %q, want what a missing target answers, %q", response.Body.String(), missing.Body.String())
						}
						denied := store.ReadSQLState(sqlErr).PgError()
						for _, hidden := range []string{detail, "PRIV", operation.table, denied.Message} {
							if strings.Contains(response.Body.String(), hidden) {
								t.Errorf("the response exposes %q: %s", hidden, response.Body.String())
							}
						}
						faults := 0
						for _, record := range logs.Records()[before:] {
							if strings.Contains(record.Message, detail) || strings.Contains(record.Message, denied.Message) {
								t.Errorf("a log message exposes the failure detail: %q", record.Message)
							}
							attributes := map[string]slog.Value{}
							record.Attrs(func(attribute slog.Attr) bool {
								attributes[attribute.Key] = attribute.Value
								text := attribute.Value.String()
								if strings.Contains(text, detail) || strings.Contains(text, denied.Message) {
									t.Errorf("a log attribute exposes the failure detail: %s=%s", attribute.Key, text)
								}
								return true
							})
							if record.Level < slog.LevelError {
								continue
							}
							faults++
							if record.Message != "dispatch: the request role lacks a privilege" || len(attributes) != 1 ||
								attributes["table"].String() != operation.table {
								t.Errorf("privilege error log is %q %+v, want its table alone", record.Message, attributes)
							}
						}
						wantFaults := 1
						if operation.policy {
							wantFaults = 0
						}
						if faults != wantFaults {
							t.Errorf("%s logs %d errors, want %d", operation.name, faults, wantFaults)
						}
					})
				}
			})
		}
	}
}
