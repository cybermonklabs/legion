//go:build testhooks

package access_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAReopeningNamesTheEventsOfEachIssueItsWriterSees(t *testing.T) {
	t.Parallel()
	for _, hidden := range []bool{false, true} {
		t.Run(fmt.Sprintf("hidden=%t", hidden), func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			apitest.SeedIssueWriteProjects(t, database)
			settles := clocktest.New(time.Now())
			mounted := testserver.NewRLSServer(t, database, true, testserver.TestServerOptions{BrowserPeers: true, DocumentClock: settles, ParentStatusRuleProjects: []string{"PRIV"}})
			create := func(fields map[string]any) model.Issue {
				t.Helper()
				fields["force"] = true
				filed := testserver.IssueWriteRequest(t, mounted, "alice", http.MethodPost, "/api/v1/issues", fields)
				apitest.RequireTaken(t, "file an issue", filed, http.StatusCreated)
				return apitest.DecodeBody[model.Issue](t, filed)
			}
			parent := create(map[string]any{"project": "PRIV", "title": "A parent whose spec waits for approval", "spec": "Context\n"})
			child := create(map[string]any{"project": "PUB", "title": "Its child", "parent": parent.Key})
			documents := api.ServerDepsForTest(mounted.Served).Docs.(testserver.ContentWriteRecorder).Service
			apitest.SettleNow(t, documents, database, parent.PrimaryArtifactID, settles)
			apitest.RequestApproval(t, mounted.Handler, parent.PrimaryArtifactID)
			edited := apitest.ClosedEditFixture{Handler: mounted.Handler, Database: database, Documents: documents, Spec: parent.PrimaryArtifactID,
				Peer: apitest.ConnectBrowserPeer(t, documents, parent.PrimaryArtifactID), Clocks: []*clocktest.Fake{settles}}
			for _, key := range []string{child.Key, parent.Key} {
				apitest.RequireTaken(t, "close "+key, testserver.IssueWriteRequest(t, mounted, "alice", http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "done"}), http.StatusOK)
			}
			apitest.SeedExec(t, database, "keep the parent's document open to the edit", `update issues set closed_at = now() + interval '1 hour' where key = $1`, parent.Key)
			apitest.SettleNow(t, documents, database, parent.PrimaryArtifactID, settles)
			apitest.SettleClosedEdit(t, edited, apitest.ReplaceFirstParagraph("Context", "Context, edited after the close"))
			testserver.AwaitBackgroundWrites(t, mounted.Served)
			if hidden {
				apitest.TakeProjectFromTheReader(t, database, api.ServerDepsForTest(mounted.Served).Events, "PRIV")
			}

			var last int64
			if err := database.Pool.QueryRow(t.Context(), `select max(id) from events`).Scan(&last); err != nil {
				t.Fatal(err)
			}
			reopened := testserver.IssueWriteRequest(t, mounted, "bob", http.MethodPatch, "/api/v2/issues/"+child.Key, map[string]any{"status": "todo"})
			apitest.RequireTaken(t, "reopen the child", reopened, http.StatusOK)
			rows, err := database.Pool.Query(t.Context(), `select id, issue_key, type from events where id > $1 and issue_key in ($2, $3) order by id`, last, parent.Key, child.Key)
			if err != nil {
				t.Fatal(err)
			}
			type written struct {
				ID          int64
				Issue, Type string
			}
			events, err := pgx.CollectRows(rows, pgx.RowToStructByPos[written])
			if err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(events, func(event written) bool { return event.Issue == parent.Key && event.Type == "ask.edited" }) {
				t.Fatalf("the reopening wrote %+v, and no event of the document service on the parent", events)
			}
			named := apitest.DecodeBody[struct {
				Recipients model.WriteRecipients `json:"write_recipients"`
			}](t, reopened).Recipients.EventIDs
			for _, event := range events {
				if want := event.Issue == child.Key || !hidden; slices.Contains(named, event.ID) != want {
					t.Errorf("write_recipients names the %s of %s: %t, want %t", event.Type, event.Issue, !want, want)
				}
			}
			if hidden && len(named) >= len(events) {
				t.Errorf("write_recipients names %v, more than the writer's own of %+v", named, events)
			}
		})
	}
}

func TestARepeatedWriteNamesNoRecipientOfAParentThatBecameHidden(t *testing.T) {
	t.Parallel()
	todo := map[string]any{"status": "todo"}
	for name, write := range map[string]struct {
		method, path string
		body         map[string]any
	}{
		"a v1 patch":         {http.MethodPatch, "/api/v1/issues/PUB-1", todo},
		"a v2 patch":         {http.MethodPatch, "/api/v2/issues/PUB-1", todo},
		"a v1 status change": {http.MethodPost, "/api/v1/issues/PUB-1/status-change", todo},
		"a v2 state":         {http.MethodPut, "/api/v2/issues/PUB-1/state", map[string]any{"state": "todo", "reason": "It starts."}},
		"a v2 status write": {http.MethodPost, "/api/v2/issues/PUB-1/status-writes",
			map[string]any{"status": "todo", "expected_sequence": 0, "write_id": "414bdba8-1111-4111-8111-111111111111"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			apitest.SeedIssueWriteProjects(t, database)
			apitest.SeedIssueWriteRow(t, database, "PRIV-1", "", "in_progress", "A", nil)
			apitest.SeedIssueWriteRow(t, database, "PUB-1", "PRIV-1", "triage", "B", nil)
			mounted := testserver.NewRLSServer(t, database, true, testserver.TestServerOptions{})
			api.ServerDepsForTest(mounted.Served).ResolveWriteDestinations = func(ctx context.Context, envoy func() context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
				rows, err := database.Pool.Query(ctx, `select id, coalesce(issue_key, project_key) from events where id = any($1) order by id`, ids)
				if err != nil {
					return nil, err
				}
				return pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.WriteEventDestinations, error) {
					var event model.Event
					var owner string
					err := row.Scan(&event.ID, &owner)
					return model.WriteEventDestinations{Event: event, Items: []model.WriteRecipient{{Kind: "session", ID: "watcher-of-" + owner, State: "routed"}}}, err
				})
			}
			send := func() (model.WriteRecipients, string) {
				t.Helper()
				request := apitest.WithPerson(apitest.BrokerRequest(t, write.method, write.path, write.body, "", ""), "bob")
				request.Header.Set(contracts.IdempotencyKeyHeader, "before-the-parent-is-hidden")
				response := mounted.Serve(t, request)
				apitest.RequireTaken(t, name, response, http.StatusOK)
				return apitest.DecodeBody[struct {
					Recipients model.WriteRecipients `json:"write_recipients"`
				}](t, response).Recipients, response.Body.String()
			}
			first, body := send()
			if !strings.Contains(body, "watcher-of-PRIV-1") || !strings.Contains(body, "watcher-of-PUB-1") {
				t.Fatalf("the write names %+v, want the watchers of the issue and of its public parent", first)
			}
			apitest.TakeProjectFromTheReader(t, database, api.ServerDepsForTest(mounted.Served).Events, "PRIV")
			again, body := send()
			if strings.Contains(body, "PRIV-1") || !strings.Contains(body, "watcher-of-PUB-1") {
				t.Errorf("the repeat names %+v once the parent is hidden, want the issue's own watcher alone", again)
			}
			if again.Known || len(again.EventIDs) >= len(first.EventIDs) {
				t.Errorf("the repeat answers known %t and events %v, want an incomplete answer that keeps fewer than %v", again.Known, again.EventIDs, first.EventIDs)
			}
		})
	}
}

func TestAWriteWhoseEventsCannotBeCheckedNamesNone(t *testing.T) {
	t.Parallel()
	_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	api.ServerDepsForTest(served).ResolveWriteDestinations = func(context.Context, func() context.Context, []int64) ([]model.WriteEventDestinations, error) {
		return []model.WriteEventDestinations{{Event: model.Event{ID: 1}, Items: []model.WriteRecipient{{Kind: "session", ID: "a watcher", State: "routed"}}}}, nil
	}
	ctx, cancel := context.WithCancel(core.WithHeldViewerForTest(api.ServerRequestContextForTest(served, t.Context()), model.Viewer{Person: "bob", AnyPrivate: true}))
	cancel()
	answer := api.ServerWriteRecipientsForTest(served, ctx, []int64{1, 2})
	if answer.Known || answer.EventIDs == nil || len(answer.EventIDs) != 0 || len(answer.Items) != 0 {
		t.Errorf("a write whose events could not be checked answers %+v, want no event, no recipient and known false", answer)
	}
}
