//go:build testhooks

package issues_test

import (
	"context"
	"net/http"
<<<<<<< 4ed2100ed8ec8c0fc1821a65c70630d6beea8f14
=======
	"net/http/httptest"
>>>>>>> 7d74987e09d8
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestANewIssueThatAHeadAlreadyNamesKeepsItsNumber(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	ctx := t.Context()
	first := testserver.CreateTestIssue(t, handler, "NAMED", "The first issue")
	if first != "NAMED-1" {
		t.Fatalf("the first issue is %s, want NAMED-1", first)
	}
	type written struct{ Next, Issues, Documents, Events int }
	stored := func() (rows written) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `select next_number, (select count(*) from issues where project_key = 'NAMED'),
				(select count(*) from artifacts where issue_key like 'NAMED-%'), (select count(*) from events where issue_key like 'NAMED-%')
			from projects where key = 'NAMED'`).Scan(&rows.Next, &rows.Issues, &rows.Documents, &rows.Events); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	open, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer open.Rollback(ctx)
	if err := delivery.LockPullRequestHead(ctx, open, "acme/widgets", 98); err != nil {
		t.Fatal(err)
	}
	if _, err := open.Exec(ctx, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, attribution_source)
		values ('acme/widgets', 98, 'head-98', 'work', 'main', 'open', 'NAMED-2: the work', 'none')`); err != nil {
		t.Fatal(err)
	}
	const key = "named-create"
	body := map[string]any{"project": "NAMED", "title": "The named issue", "force": true}
	before, began := stored(), time.Now()
	refused := apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v2/issues", body, "alice", key)
	took := time.Since(began)
	if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusServiceUnavailable || code != "TRANSACTION_TIMEOUT" {
		t.Fatalf("the create beside the open head write answers %d %s, want 503 TRANSACTION_TIMEOUT", refused.Code, refused.Body.String())
	}
	if took < store.SaveLockWait || took > store.SaveLockWait+2*time.Second {
		t.Errorf("the create waited %s, want %s and the request's own work", took, store.SaveLockWait)
	}
	if after := stored(); after != before {
		t.Errorf("the refused create left %+v, want %+v as before it", after, before)
	}
	if err := open.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if again := apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v2/issues", body, "alice", key); again.Code != http.StatusCreated {
		t.Fatalf("the create sent again under its key answers %d %s, want 201", again.Code, again.Body.String())
	}
	if issue := apitest.ReadIssue(t, handler, "NAMED-2", "alice"); issue.Title != "The named issue" {
		t.Errorf("NAMED-2 is %q, want the issue that was refused once", issue.Title)
	}
	testwait.Until(t, "the head to claim the issue that it named first", func() (bool, bool) {
		if err := database.SettleItemClaimMarks(ctx, ""); err != nil {
			t.Fatal(err)
		}
		var claimed bool
		if err := database.Pool.QueryRow(ctx, `select coalesce(bool_or('NAMED-2' = any(item_claim_issue_keys)), false) from pull_request_items where number = 98`).Scan(&claimed); err != nil {
			t.Fatal(err)
		}
		return claimed, claimed
	})
}

<<<<<<< 4ed2100ed8ec8c0fc1821a65c70630d6beea8f14
=======
// A new issue and a new document store a graph node before their own row, and the node's stamp takes the lock on the row's
// name too. So each takes that lock before the node: while an open write holds it, the write can store that node itself.
func TestANewRowWaitsForItsNameBeforeItStoresItsNode(t *testing.T) {
	t.Parallel()
	create := func(t testing.TB, handler http.Handler) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "NAMED", "title": "The second issue", "force": true}, "alice")
	}
	for _, save := range []struct {
		name, parent, kind, value string
		send                      func(t testing.TB, handler http.Handler) *httptest.ResponseRecorder
	}{
		{"an issue", "issues", "issue", "NAMED-2", create},
		{"the spec of an issue", "artifacts", "artifact", "NAMED-2/spec", create},
		{"a document", "artifacts", "artifact", "NAMED-1/notes-md", func(t testing.TB, handler http.Handler) *httptest.ResponseRecorder {
			return apitest.IssueDocumentUpload(t, handler, "NAMED-1", "notes.md", "The notes")
		}},
	} {
		t.Run(save.name, func(t *testing.T) {
			t.Parallel()
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
			ctx := testwait.Context(t)
			testserver.CreateTestIssue(t, handler, "NAMED", "The first issue")
			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(context.Background()) }()
			var backend int
			if err := holder.QueryRow(ctx, `select pg_backend_pid() from (select pg_advisory_xact_lock_shared($1, `+store.ValueLockKey(save.parent, "$2::text")+`)) held`,
				store.ValueLockNamespace, save.value).Scan(&backend); err != nil {
				t.Fatal(err)
			}
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- save.send(t, handler) }()
			testwait.Until(t, "the save to wait for the open write", func() (int, bool) {
				var waiting int
				if err := database.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity where datname = current_database() and $1 = any(pg_blocking_pids(pid))`, backend).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				return waiting, waiting > 0
			})
			if _, err := holder.Exec(ctx, `set local lock_timeout = '300ms'`); err != nil {
				t.Fatal(err)
			}
			if _, err := holder.Exec(ctx, `insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
				values ($1, $2, $1, 'project', 'live', '{}'::jsonb, now(), '{"kind":"system","id":"open-write"}', 0, 'NAMED')`, save.kind, save.value); err != nil {
				t.Errorf("the save waits for the name %s after it stored the node: %v", save.value, err)
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if saved := testwait.Receive(t, "the save to answer once the open write ended", answered); saved.Code != http.StatusCreated {
				t.Errorf("the save answers %d %s, want 201", saved.Code, saved.Body.String())
			}
		})
	}
}

>>>>>>> 7d74987e09d8
// Each statement of the server that stores a link stops at its own limit, as the one that stores an issue does.
func TestALinkThatAPullRequestIsReadingIsRefusedUntilItEnds(t *testing.T) {
	t.Parallel()
	const address = "https://github.com/acme/widgets/issues/500"
	for _, save := range []struct {
		name, method string
		body         map[string]any
		saved        int
	}{
		{"with a new issue", http.MethodPost, map[string]any{"project": "LINKED", "external": "acme/widgets#500"}, http.StatusCreated},
		{"on a stored issue", http.MethodPatch, map[string]any{"external_links": []model.ExternalLink{{URL: address, Kind: "url"}}}, http.StatusOK},
	} {
		t.Run(save.name, func(t *testing.T) {
			t.Parallel()
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
			ctx := testwait.Context(t)
			route := "/api/v1/issues"
			if key := testserver.CreateTestIssue(t, handler, "LINKED", "Linked work"); save.method == http.MethodPatch {
				route += "/" + key
			}
			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(context.Background()) }()
			if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock_shared($1, `+store.ValueLockKey("issue_external_links", store.GitHubItemNamed("$2::text"))+`)`,
				store.ValueLockNamespace, address); err != nil {
				t.Fatal(err)
			}
			const stored = `select (select count(*) from issues) + (select count(*) from issue_external_links) + (select count(*) from events)`
			before, began := apitest.CountRows(t, database, stored), time.Now()
			refused := apitest.DispatchRequest(t, handler, save.method, route, save.body, "alice")
			took := time.Since(began)
			if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusServiceUnavailable || code != "TRANSACTION_TIMEOUT" {
				t.Fatalf("the save beside the open write answers %d %s, want 503 TRANSACTION_TIMEOUT", refused.Code, refused.Body.String())
			}
			if took < store.SaveLockWait || took > store.SaveLockWait+2*time.Second {
				t.Errorf("the save waited %s, want %s and the request's own work", took, store.SaveLockWait)
			}
			if after := apitest.CountRows(t, database, stored); after != before {
				t.Errorf("the refused save left %d rows, want %d as before it", after, before)
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if again := apitest.DispatchRequest(t, handler, save.method, route, save.body, "alice"); again.Code != save.saved {
				t.Errorf("the save sent again answers %d %s, want %d", again.Code, again.Body.String(), save.saved)
			}
		})
	}
}
