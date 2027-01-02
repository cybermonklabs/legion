//go:build testhooks

package issues_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// PostgreSQL looks for a deadlock once in each wait. So the gate holds the request at the second address until the other
// save waits for the first one, and the request closes the cycle at the third.
func TestASaveOfAddressesRunsAgainAfterADeadlock(t *testing.T) {
	t.Parallel()
	const first, second, third = "https://example.com/deadlock/1", "https://example.com/deadlock/2", "https://example.com/deadlock/3"
	for _, other := range []struct {
		name    string
		commits bool
		status  int
		code    string
	}{
		{name: "the other save keeps the address", commits: true, status: http.StatusConflict, code: "EXTERNAL_LINK_TAKEN"},
		{name: "the other save ends with nothing", status: http.StatusOK},
	} {
		t.Run(other.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "The request's issue", "spec").Key
			var holderIssue string
			if err := database.Pool.QueryRow(ctx, `
				insert into issues (key, project_key, number, title, rank, created_by)
				values ('TEST-900', 'TEST', 900, 'The other save''s issue', '00000000000000000900', '{"kind":"user","id":"alice"}') returning key`).Scan(&holderIssue); err != nil {
				t.Fatal(err)
			}

			ended := make(chan error, core.MaxWriteAttempts)
			config := deps.Store.Pool.Config()
			if config.ConnConfig.RuntimeParams == nil {
				config.ConnConfig.RuntimeParams = map[string]string{}
			}
			config.ConnConfig.RuntimeParams["deadlock_timeout"] = "100ms"
			served, call, pid := testserver.OneConnectionServerOn(t, deps, config)
			*api.ServerWriteConflictedForTest(served) = func(_ string, err error) { ended <- err }

			take := func(tx pgx.Tx, url string) error {
				_, err := tx.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, holderIssue, url)
				return err
			}
			begin := func() pgx.Tx {
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
				if _, err := tx.Exec(ctx, `set local deadlock_timeout = '1h'`); err != nil {
					t.Fatal(err)
				}
				return tx
			}
			gate, holder := begin(), begin()
			if err := take(gate, second); err != nil {
				t.Fatal(err)
			}
			if err := take(holder, third); err != nil {
				t.Fatal(err)
			}

			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				answer := httptest.NewRecorder()
				call.ServeHTTP(answer, apitest.NewDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{
					"external_links": []map[string]string{{"url": first}, {"url": second}, {"url": third}},
				}, "alice").WithContext(ctx))
				answered <- answer
			}()
			if early, done := storetest.WaitForQueuedBehind(t, gate, pid, answered); done {
				t.Fatalf("the request answered before it met the gate: %d %s", early.Code, early.Body.String())
			}
			var holderPID uint32
			if err := holder.QueryRow(ctx, `select pg_backend_pid()`).Scan(&holderPID); err != nil {
				t.Fatal(err)
			}
			taken := make(chan error, 1)
			go func() { taken <- take(holder, first) }()
			if early, done := storetest.WaitForQueuedBehindBackend(t, database, pid, holderPID, taken); done {
				t.Fatalf("the other save did not wait for the request's first address: %v", early)
			}
			if err := gate.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "PostgreSQL to end the request's first run", ended); !store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) {
				t.Fatalf("the request's first run ended with %v, want a deadlock", err)
			}
			if err := testwait.Receive(t, "the other save to take the first address", taken); err != nil {
				t.Fatal(err)
			}
			end := holder.Rollback
			if other.commits {
				end = holder.Commit
			}
			if err := end(ctx); err != nil {
				t.Fatal(err)
			}

			answer := testwait.Receive(t, "the request after its deadlock", answered)
			if answer.Code != other.status {
				t.Fatalf("the request answered %d %s, want %d", answer.Code, answer.Body.String(), other.status)
			}
			if other.code != "" {
				if code, _ := testserver.RefusalOf(t, answer); code != other.code {
					t.Errorf("the request was refused with %s, want %s", code, other.code)
				}
			}
			if len(ended) != 0 {
				t.Errorf("the request met %d more conflicts, want its second run to end it", len(ended))
			}
			want := []string{first, second, third}
			if other.commits {
				want = nil
			}
			rows, err := database.Pool.Query(ctx, `select url from issue_external_links where issue_key = $1 order by url`, issue)
			if err != nil {
				t.Fatal(err)
			}
			if stored, err := pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || !slices.Equal(stored, want) {
				t.Errorf("the request's issue has the addresses %q (%v), want %q", stored, err, want)
			}
		})
	}
}
