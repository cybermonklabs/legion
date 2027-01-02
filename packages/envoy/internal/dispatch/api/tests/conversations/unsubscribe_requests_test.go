//go:build testhooks

package conversations_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchops/unsubscriberequests"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestUnsubscribeRequestsListsOpenFormsOldestFirstAndExcludesClosed(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{})
	fixture := testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Open unsubscribe requests")
	caller := testserver.NewBrokerCaller(t)
	const token = "unsub-list-session-token"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))

	own := core.IssueOwnerForTest(fixture.Issue)
	user := model.Actor{Kind: "user", ID: "alice"}
	session := model.Actor{Kind: "session", ID: apitest.BrokerTestSession}
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	issueTopic := "notifications.dispatch.issue." + fixture.Issue + ".>"
	docTopic := "notifications.dispatch.document.BRK.notes.>"

	kind3Closed := testserver.SeedUnsubscribeEvent(t, rig.Database, own, "subscription.remove_requested", user, model.SubscriptionRemovedEventPayload{
		SessionID: apitest.BrokerTestSession, By: user, Topics: []string{issueTopic}, Pending: true,
	}, base.Add(1*time.Minute))
	kind2WithRequestID := testserver.SeedUnsubscribeEvent(t, rig.Database, own, "subscription.removed", user, model.SubscriptionRemovedEventPayload{
		SessionID: apitest.BrokerTestSession, By: user, Topics: []string{issueTopic}, RequestEventID: kind3Closed.ID,
	}, base.Add(4*time.Minute))

	kind1Open := testserver.SeedUnsubscribeEvent(t, rig.Database, own, "subscription.remove_requested", user, model.SubscriptionRemovedEventPayload{
		SessionID: apitest.BrokerTestSession, By: user, Topics: []string{docTopic},
	}, base.Add(2*time.Minute))
	kind1PendingFalse := testserver.SeedUnsubscribeEvent(t, rig.Database, own, "subscription.remove_requested", user, model.SubscriptionRemovedEventPayload{
		SessionID: apitest.BrokerTestSession, By: user, Topics: []string{issueTopic},
	}, base.Add(3*time.Minute))
	apitest.SeedExec(t, rig.Database, "a request that says pending is false",
		`update events set payload = payload || '{"pending": false}' where id = $1`, kind1PendingFalse.ID)
	kind1Closed := testserver.SeedUnsubscribeEvent(t, rig.Database, own, "subscription.remove_requested", user, model.SubscriptionRemovedEventPayload{
		SessionID: apitest.BrokerTestSession, By: user, Topics: []string{issueTopic},
	}, base.Add(5*time.Minute))
	_ = testserver.SeedUnsubscribeEvent(t, rig.Database, own, "subscription.removed", session, model.SubscriptionRemovedEventPayload{
		SessionID: apitest.BrokerTestSession, By: session, Topics: []string{issueTopic},
		RequestEventID: kind1Closed.ID, Reported: true,
	}, base.Add(6*time.Minute))
	kind1PlainNamed := testserver.SeedUnsubscribeEvent(t, rig.Database, own, "subscription.remove_requested", user, model.SubscriptionRemovedEventPayload{
		SessionID: apitest.BrokerTestSession, By: user, Topics: []string{issueTopic},
	}, base.Add(7*time.Minute))
	plainNamingKind1 := testserver.SeedUnsubscribeEvent(t, rig.Database, own, "subscription.removed", user, model.SubscriptionRemovedEventPayload{
		SessionID: apitest.BrokerTestSession, By: user, Topics: []string{issueTopic},
		RequestEventID: kind1PlainNamed.ID,
	}, base.Add(8*time.Minute))

	kind2Open := testserver.SeedUnsubscribeEvent(t, rig.Database, own, "subscription.removed", user, model.SubscriptionRemovedEventPayload{
		SessionID: apitest.BrokerTestSession, By: user, Topics: []string{issueTopic},
	}, base.Add(9*time.Minute))
	kind2Closed := testserver.SeedUnsubscribeEvent(t, rig.Database, own, "subscription.removed", user, model.SubscriptionRemovedEventPayload{
		SessionID: apitest.BrokerTestSession, By: user, Topics: []string{issueTopic},
	}, base.Add(10*time.Minute))
	_ = testserver.SeedUnsubscribeEvent(t, rig.Database, own, "subscription.removed", session, model.SubscriptionRemovedEventPayload{
		SessionID: apitest.BrokerTestSession, By: session, Topics: []string{issueTopic},
		RequestEventID: kind2Closed.ID, Reported: true,
	}, base.Add(11*time.Minute))
	kind2PlainNamed := testserver.SeedUnsubscribeEvent(t, rig.Database, own, "subscription.removed", user, model.SubscriptionRemovedEventPayload{
		SessionID: apitest.BrokerTestSession, By: user, Topics: []string{issueTopic},
	}, base.Add(12*time.Minute))
	plainNamingKind2 := testserver.SeedUnsubscribeEvent(t, rig.Database, own, "subscription.removed", user, model.SubscriptionRemovedEventPayload{
		SessionID: apitest.BrokerTestSession, By: user, Topics: []string{issueTopic},
		RequestEventID: kind2PlainNamed.ID,
	}, base.Add(13*time.Minute))

	kind3Open := testserver.SeedUnsubscribeEvent(t, rig.Database, own, "subscription.remove_requested", user, model.SubscriptionRemovedEventPayload{
		SessionID: apitest.BrokerTestSession, By: user, Topics: []string{docTopic}, Pending: true,
	}, base.Add(14*time.Minute))

	_ = testserver.SeedUnsubscribeEvent(t, rig.Database, own, "subscription.removed", user, model.SubscriptionRemovedEventPayload{
		SessionID: "ses_other", By: user, Topics: []string{issueTopic},
	}, base.Add(15*time.Minute))

	contract, listRoute := testserver.NewTourContract(t), testserver.TableRoute(t, "GET /api/v2/agents/{session_id}/unsubscribe-requests")
	reportRoute := testserver.TableRoute(t, "PUT /api/v2/agents/{session_id}/unsubscribe-requests/{event_id}/report")
	response := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/agents/"+apitest.BrokerTestSession+"/unsubscribe-requests", token, nil))
	if response.Code != http.StatusOK {
		t.Fatalf("GET unsubscribe-requests: status=%d body=%s", response.Code, response.Body.String())
	}
	contract.Hold(t, listRoute, response)
	got := apitest.DecodeBody[core.PageForTest[access.UnsubscribeRequestForTest]](t, response)
	wantIDs := []string{
		fmt.Sprintf("dispatch-%d", kind1Open.ID),
		fmt.Sprintf("dispatch-%d", kind1PendingFalse.ID),
		fmt.Sprintf("dispatch-%d", kind2WithRequestID.ID),
		fmt.Sprintf("dispatch-%d", kind1PlainNamed.ID),
		fmt.Sprintf("dispatch-%d", plainNamingKind1.ID),
		fmt.Sprintf("dispatch-%d", kind2Open.ID),
		fmt.Sprintf("dispatch-%d", kind2PlainNamed.ID),
		fmt.Sprintf("dispatch-%d", plainNamingKind2.ID),
		fmt.Sprintf("dispatch-%d", kind3Open.ID),
	}
	if got.Total != len(wantIDs) || len(got.Items) != len(wantIDs) || got.Limit != 50 || got.Offset != 0 {
		t.Fatalf("page = %+v, want %d open requests (%v)", got, len(wantIDs), wantIDs)
	}
	for i, wantID := range wantIDs {
		if got.Items[i].EventID != wantID {
			t.Fatalf("item %d event_id = %q, want %q (all=%+v)", i, got.Items[i].EventID, wantID, got.Items)
		}
	}
	if !got.Items[0].RequestedAt.Equal(kind1Open.CreatedAt) || !reflect.DeepEqual(got.Items[0].Topics, []string{docTopic}) {
		t.Fatalf("first item = %+v, want requested_at %v and document topics", got.Items[0], kind1Open.CreatedAt)
	}

	paged := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/agents/"+apitest.BrokerTestSession+"/unsubscribe-requests?limit=1&offset=1", token, nil))
	if paged.Code != http.StatusOK {
		t.Fatalf("paged GET unsubscribe-requests: status=%d body=%s", paged.Code, paged.Body.String())
	}
	contract.Hold(t, listRoute, paged)
	gotPaged := apitest.DecodeBody[core.PageForTest[access.UnsubscribeRequestForTest]](t, paged)
	if gotPaged.Total != len(wantIDs) || gotPaged.Limit != 1 || gotPaged.Offset != 1 || len(gotPaged.Items) != 1 || gotPaged.Items[0].EventID != wantIDs[1] {
		t.Fatalf("paged = %+v, want total=%d limit=1 offset=1 item=%q", gotPaged, len(wantIDs), wantIDs[1])
	}

	internal := internalUnsubscribeRequests(t, apitest.BrokerTestSession, "?limit=2", func(address string) *httptest.ResponseRecorder {
		return rig.Serve(caller.Presenting(t, http.MethodGet, address, token, nil))
	})
	for index, request := range internal {
		public := got.Items[index]
		if request.EventID != public.EventID || !slices.Equal(request.Topics, public.Topics) || !request.RequestedAt.Equal(public.RequestedAt) {
			t.Errorf("request %d is %+v at the internal address, want %+v", index, request, public)
		}
	}
	if len(internal) != len(wantIDs) {
		t.Errorf("the internal address lists %d requests, want %d", len(internal), len(wantIDs))
	}

	shared := apitest.AgentRequest(t, rig.Handler, http.MethodGet,
		"/api/v2/agents/"+apitest.BrokerTestSession+"/unsubscribe-requests", nil, "agent-token")
	if shared.Code != http.StatusOK {
		t.Fatalf("shared token reading path session: status=%d body=%s", shared.Code, shared.Body.String())
	}
	contract.Hold(t, listRoute, shared)
	if sharedPage := apitest.DecodeBody[core.PageForTest[access.UnsubscribeRequestForTest]](t, shared); sharedPage.Total != len(wantIDs) {
		t.Fatalf("shared token page = %+v, want %d items", sharedPage, len(wantIDs))
	}

	reportKind1 := rig.Serve(caller.Presenting(t, http.MethodPut,
		"/api/v2/agents/"+apitest.BrokerTestSession+"/unsubscribe-requests/"+fmt.Sprintf("dispatch-%d", kind1Open.ID)+"/report",
		token, nil))
	if reportKind1.Code != http.StatusNoContent {
		t.Fatalf("report kind 1 request: status=%d body=%s, want 204", reportKind1.Code, reportKind1.Body.String())
	}
	contract.Hold(t, reportRoute, reportKind1)
	afterKind1 := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/agents/"+apitest.BrokerTestSession+"/unsubscribe-requests", token, nil))
	if afterKind1.Code != http.StatusOK {
		t.Fatalf("GET after reporting kind 1: status=%d body=%s", afterKind1.Code, afterKind1.Body.String())
	}
	contract.Hold(t, listRoute, afterKind1)
	if page := apitest.DecodeBody[core.PageForTest[access.UnsubscribeRequestForTest]](t, afterKind1); page.Total != len(wantIDs)-1 {
		t.Fatalf("after reporting kind 1 = %+v, want %d open requests", page, len(wantIDs)-1)
	}
}

func TestReportUnsubscribeRequestIsIdempotentAndSingleEventUnderConcurrency(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{})
	fixture := testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Report idempotency")
	caller := testserver.NewBrokerCaller(t)
	const token = "unsub-report-session-token"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))
	contract := testserver.NewTourContract(t)
	reportRoute := testserver.TableRoute(t, "PUT /api/v2/agents/{session_id}/unsubscribe-requests/{event_id}/report")

	own := core.IssueOwnerForTest(fixture.Issue)
	user := model.Actor{Kind: "user", ID: "alice"}
	topics := []string{contracts.LegacyDispatchIssueSubject(fixture.Issue, ">")}
	req := testserver.SeedUnsubscribeEvent(t, rig.Database, own, "subscription.removed", user, model.SubscriptionRemovedEventPayload{
		SessionID: apitest.BrokerTestSession, By: user, Topics: topics,
	}, time.Time{})
	eventID := fmt.Sprintf("dispatch-%d", req.ID)
	reportPath := "/api/v2/agents/" + apitest.BrokerTestSession + "/unsubscribe-requests/" + eventID + "/report"

	feed, stopFeed := rig.Deps.Events.Subscribe()
	defer stopFeed()
	registry := metrics.New()
	t.Cleanup(rig.Deps.Events.Count(registry, rig.Database.Pool))

	first := rig.Serve(caller.Presenting(t, http.MethodPut, reportPath, token, nil))
	if first.Code != http.StatusNoContent {
		t.Fatalf("first report: status=%d body=%s, want 204", first.Code, first.Body.String())
	}
	contract.Hold(t, reportRoute, first)

	live := testwait.Receive(t, "the report event on the browser feed", feed)
	if live.Type != "subscription.removed" || live.IssueKey == nil || *live.IssueKey != fixture.Issue {
		t.Fatalf("feed event = %+v, want subscription.removed on %s", live, fixture.Issue)
	}

	countReports := func(requestID int64) int {
		t.Helper()
		var n int
		if err := rig.Database.Pool.QueryRow(context.Background(), `
			select count(*) from events
			where issue_key = $1
			  and type = 'subscription.removed'
			  and payload -> 'reported' = 'true'::jsonb
			  and (payload ->> 'request_event_id')::bigint = $2
		`, fixture.Issue, requestID).Scan(&n); err != nil {
			t.Fatalf("count reports: %v", err)
		}
		return n
	}
	if n := countReports(req.ID); n != 1 {
		t.Fatalf("report count after first PUT = %d, want 1", n)
	}

	var rawPayload []byte
	var publishedAt *time.Time
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		select payload, published_at from event_delivery
		where issue_key = $1
		  and type = 'subscription.removed'
		  and payload -> 'reported' = 'true'::jsonb
		  and (payload ->> 'request_event_id')::bigint = $2
	`, fixture.Issue, req.ID).Scan(&rawPayload, &publishedAt); err != nil {
		t.Fatalf("read stored report: %v", err)
	}
	var stored struct {
		SessionID      string      `json:"session_id"`
		By             model.Actor `json:"by"`
		Topics         []string    `json:"topics"`
		RequestEventID int64       `json:"request_event_id"`
		Reported       bool        `json:"reported"`
	}
	if err := json.Unmarshal(rawPayload, &stored); err != nil {
		t.Fatalf("decode stored report: %v", err)
	}
	if !stored.Reported || stored.SessionID != apitest.BrokerTestSession || stored.By.Kind != "session" || stored.By.ID != apitest.BrokerTestSession ||
		stored.RequestEventID != req.ID || !reflect.DeepEqual(stored.Topics, topics) || publishedAt == nil {
		t.Fatalf("stored report = %+v published_at=%v, want reported=true for %s topics=%v request_event_id=%d published",
			stored, publishedAt, apitest.BrokerTestSession, topics, req.ID)
	}

	repeat := rig.Serve(caller.Presenting(t, http.MethodPut, reportPath, token, nil))
	if repeat.Code != http.StatusNoContent {
		t.Fatalf("repeat report: status=%d body=%s, want 204", repeat.Code, repeat.Body.String())
	}
	contract.Hold(t, reportRoute, repeat)
	if n := countReports(req.ID); n != 1 {
		t.Fatalf("report count after repeat PUT = %d, want 1", n)
	}

	req2 := testserver.SeedUnsubscribeEvent(t, rig.Database, own, "subscription.removed", user, model.SubscriptionRemovedEventPayload{
		SessionID: apitest.BrokerTestSession, By: user, Topics: topics,
	}, time.Time{})
	reportPath2 := "/api/v2/agents/" + apitest.BrokerTestSession + "/unsubscribe-requests/" + fmt.Sprintf("dispatch-%d", req2.ID) + "/report"

	ctx := context.Background()
	holder, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin owner lock holder: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if err := store.LockOwner(ctx, holder, store.IssueOwner(fixture.Issue)); err != nil {
		t.Fatalf("lock issue owner: %v", err)
	}

	bodyBytes, err := json.Marshal(map[string]any{"actor": map[string]any{"kind": "session", "id": apitest.BrokerTestSession}})
	if err != nil {
		t.Fatalf("marshal report body: %v", err)
	}
	responses := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		req := httptest.NewRequest(http.MethodPut, reportPath2, strings.NewReader(string(bodyBytes)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer agent-token")
		go func(r *http.Request) {
			responses <- rig.Serve(r)
		}(req)
	}
	apitest.AwaitMarkTurnPlaces(t, rig.Database, holder, 1, 1, responses)
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("release owner lock: %v", err)
	}
	for i := range 2 {
		resp := testwait.Receive(t, fmt.Sprintf("concurrent report %d", i+1), responses)
		if resp.Code != http.StatusNoContent {
			t.Fatalf("concurrent report %d: status=%d body=%s, want 204", i+1, resp.Code, resp.Body.String())
		}
		contract.Hold(t, reportRoute, resp)
	}
	if n := countReports(req2.ID); n != 1 {
		t.Fatalf("report count after two concurrent PUTs = %d, want 1", n)
	}
	if counts := apitest.CommittedCounts(t, registry); counts["subscription.removed"] != 2 {
		t.Fatalf("counted %v, want subscription.removed 2, one for each request reported", counts)
	}
}

func TestReportUnsubscribeRequestEndsOnlyTheNamedRequest(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{})
	fixture := testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Two open requests")
	caller := testserver.NewBrokerCaller(t)
	const token = "unsub-two-requests-token"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))

	own := core.IssueOwnerForTest(fixture.Issue)
	docOwn := core.DocumentOwnerForTest(fixture.Document)
	user := model.Actor{Kind: "user", ID: "alice"}
	issueTopic := contracts.LegacyDispatchIssueSubject(fixture.Issue, ">")
	docTopic := "notifications.dispatch.document.BRK.doc.>"
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	first := testserver.SeedUnsubscribeEvent(t, rig.Database, own, "subscription.removed", user, model.SubscriptionRemovedEventPayload{
		SessionID: apitest.BrokerTestSession, By: user, Topics: []string{issueTopic},
	}, base)
	second := testserver.SeedUnsubscribeEvent(t, rig.Database, own, "subscription.remove_requested", user, model.SubscriptionRemovedEventPayload{
		SessionID: apitest.BrokerTestSession, By: user, Topics: []string{issueTopic}, Pending: true,
	}, base.Add(time.Minute))
	third := testserver.SeedUnsubscribeEvent(t, rig.Database, docOwn, "subscription.remove_requested", user, model.SubscriptionRemovedEventPayload{
		SessionID: apitest.BrokerTestSession, By: user, Topics: []string{docTopic},
	}, base.Add(2*time.Minute))

	contract, listRoute := testserver.NewTourContract(t), testserver.TableRoute(t, "GET /api/v2/agents/{session_id}/unsubscribe-requests")
	reportRoute := testserver.TableRoute(t, "PUT /api/v2/agents/{session_id}/unsubscribe-requests/{event_id}/report")
	reportOne := func(id int64) {
		t.Helper()
		resp := rig.Serve(caller.Presenting(t, http.MethodPut,
			"/api/v2/agents/"+apitest.BrokerTestSession+"/unsubscribe-requests/"+fmt.Sprintf("dispatch-%d", id)+"/report",
			token, nil))
		if resp.Code != http.StatusNoContent {
			t.Fatalf("report %d: status=%d body=%s, want 204", id, resp.Code, resp.Body.String())
		}
		contract.Hold(t, reportRoute, resp)
	}
	listIDs := func() []string {
		t.Helper()
		list := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/agents/"+apitest.BrokerTestSession+"/unsubscribe-requests", token, nil))
		if list.Code != http.StatusOK {
			t.Fatalf("list: status=%d body=%s", list.Code, list.Body.String())
		}
		contract.Hold(t, listRoute, list)
		got := apitest.DecodeBody[core.PageForTest[access.UnsubscribeRequestForTest]](t, list)
		ids := make([]string, len(got.Items))
		for i, item := range got.Items {
			ids[i] = item.EventID
		}
		return ids
	}

	reportOne(first.ID)
	if got, want := listIDs(), []string{fmt.Sprintf("dispatch-%d", second.ID), fmt.Sprintf("dispatch-%d", third.ID)}; !slices.Equal(got, want) {
		t.Fatalf("after reporting kind 2 = %v, want %v", got, want)
	}
	reportOne(second.ID)
	if got, want := listIDs(), []string{fmt.Sprintf("dispatch-%d", third.ID)}; !slices.Equal(got, want) {
		t.Fatalf("after reporting kind 3 = %v, want %v", got, want)
	}
	reportOne(third.ID)
	if got := listIDs(); len(got) != 0 {
		t.Fatalf("after reporting document kind 1 = %v, want empty", got)
	}
	var docReports int
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select count(*) from events
		where artifact_id = $1 and type = 'subscription.removed'
		  and payload -> 'reported' = 'true'::jsonb
		  and payload ->> 'request_event_id' = $2
	`, fixture.Document, fmt.Sprint(third.ID)).Scan(&docReports); err != nil {
		t.Fatalf("count document reports: %v", err)
	}
	if docReports != 1 {
		t.Fatalf("document report count = %d, want 1", docReports)
	}
}

func TestReportUnsubscribeRequestReturnsNotFoundForInvalidOrOtherEventID(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{})
	fixture := testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Not found report cases")
	caller := testserver.NewBrokerCaller(t)
	const token = "unsub-notfound-token"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))

	own := core.IssueOwnerForTest(fixture.Issue)
	user := model.Actor{Kind: "user", ID: "alice"}
	session := model.Actor{Kind: "session", ID: apitest.BrokerTestSession}
	otherReq := testserver.SeedUnsubscribeEvent(t, rig.Database, own, "subscription.removed", user, model.SubscriptionRemovedEventPayload{
		SessionID: "ses_someone_else", By: user, Topics: []string{contracts.LegacyDispatchIssueSubject(fixture.Issue, ">")},
	}, time.Time{})
	ownReq := testserver.SeedUnsubscribeEvent(t, rig.Database, own, "subscription.removed", user, model.SubscriptionRemovedEventPayload{
		SessionID: apitest.BrokerTestSession, By: user, Topics: []string{contracts.LegacyDispatchIssueSubject(fixture.Issue, ">")},
	}, time.Time{})
	ownReport := testserver.SeedUnsubscribeEvent(t, rig.Database, own, "subscription.removed", session, model.SubscriptionRemovedEventPayload{
		SessionID: apitest.BrokerTestSession, By: session, Topics: []string{contracts.LegacyDispatchIssueSubject(fixture.Issue, ">")},
		RequestEventID: ownReq.ID, Reported: true,
	}, time.Time{})
	ownOther := testserver.SeedUnsubscribeEvent(t, rig.Database, own, "thread.follower_added", session, model.ThreadFollowerEventPayload{
		SessionID: apitest.BrokerTestSession, By: session,
	}, time.Time{})
	var issueCreatedID int64
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		select id from events where issue_key = $1 and type = 'issue.created' limit 1
	`, fixture.Issue).Scan(&issueCreatedID); err != nil {
		t.Fatalf("find issue.created event: %v", err)
	}
	contract, reportRoute := testserver.NewTourContract(t), testserver.TableRoute(t, "PUT /api/v2/agents/{session_id}/unsubscribe-requests/{event_id}/report")
	ctx := context.Background()
	holder, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin owner lock holder: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if err := store.LockOwner(ctx, holder, store.IssueOwner(fixture.Issue)); err != nil {
		t.Fatalf("lock issue owner: %v", err)
	}

	for _, tc := range []struct {
		name    string
		eventID string
	}{
		{name: "unknown id", eventID: "dispatch-999999999"},
		{name: "malformed bare number", eventID: "7"},
		{name: "malformed non-prefixed", eventID: fmt.Sprintf("%d", ownReq.ID)},
		{name: "malformed text", eventID: "not-an-event-id"},
		{name: "malformed zero", eventID: "dispatch-0"},
		{name: "malformed leading zeros", eventID: "dispatch-007"},
		{name: "malformed plus sign", eventID: "dispatch-+7"},
		{name: "another event type", eventID: fmt.Sprintf("dispatch-%d", issueCreatedID)},
		{name: "another event type that names the session", eventID: fmt.Sprintf("dispatch-%d", ownOther.ID)},
		{name: "a report event itself", eventID: fmt.Sprintf("dispatch-%d", ownReport.ID)},
		{name: "another session's request", eventID: fmt.Sprintf("dispatch-%d", otherReq.ID)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := "/api/v2/agents/" + apitest.BrokerTestSession + "/unsubscribe-requests/" + tc.eventID + "/report"
			request := caller.Presenting(t, http.MethodPut, path, token, nil)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- rig.Serve(request) }()
			var resp *httptest.ResponseRecorder
			testwait.Eventually(t, "the refusal, while the test holds the lock of the event's owner", func() bool {
				select {
				case resp = <-answered:
					return true
				default:
				}
				waiting, err := storetest.LockWaiters(ctx, holder)
				if err != nil {
					t.Fatal(err)
				}
				if waiting > 0 {
					t.Fatalf("PUT %s waits for the lock of the event's owner before it is refused", path)
				}
				return false
			})
			contract.HoldStatusOrDefault(t, reportRoute, resp)
			refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, resp)
			if resp.Code != http.StatusNotFound || refusal.Code != "UNSUBSCRIBE_REQUEST_NOT_FOUND" {
				t.Fatalf("PUT %s: status=%d code=%q body=%s, want 404 UNSUBSCRIBE_REQUEST_NOT_FOUND",
					path, resp.Code, refusal.Code, resp.Body.String())
			}
		})
	}
}

func TestUnsubscribeRequestsAndReportRefuseAnotherSessionAndCookie(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{})
	fixture := testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Auth refusals")
	ownerCaller := testserver.NewBrokerCaller(t)
	const ownerToken = "unsub-owner-token"
	rig.Broker.Says(ownerToken, apitest.LiveNamedToken(ownerCaller.Jkt))

	otherCaller := testserver.NewBrokerCaller(t)
	const otherToken = "unsub-other-token"
	otherAnswer := apitest.LiveNamedToken(otherCaller.Jkt)
	otherAnswer.Session = "ses_intruder"
	rig.Broker.Says(otherToken, otherAnswer)

	own := core.IssueOwnerForTest(fixture.Issue)
	user := model.Actor{Kind: "user", ID: "alice"}
	req := testserver.SeedUnsubscribeEvent(t, rig.Database, own, "subscription.removed", user, model.SubscriptionRemovedEventPayload{
		SessionID: apitest.BrokerTestSession, By: user, Topics: []string{contracts.LegacyDispatchIssueSubject(fixture.Issue, ">")},
	}, time.Time{})
	listPath := "/api/v2/agents/" + apitest.BrokerTestSession + "/unsubscribe-requests"
	reportPath := listPath + "/" + fmt.Sprintf("dispatch-%d", req.ID) + "/report"

	contract, listRoute := testserver.NewTourContract(t), testserver.TableRoute(t, "GET /api/v2/agents/{session_id}/unsubscribe-requests")
	reportRoute := testserver.TableRoute(t, "PUT /api/v2/agents/{session_id}/unsubscribe-requests/{event_id}/report")
	for _, tc := range []struct {
		name  string
		route core.ApiRouteForTest
		send  func() *httptest.ResponseRecorder
	}{
		{
			name: "GET by another proven session", route: listRoute,
			send: func() *httptest.ResponseRecorder {
				return rig.Serve(otherCaller.Presenting(t, http.MethodGet, listPath, otherToken, nil))
			},
		},
		{
			name: "GET by shared token naming another session", route: listRoute,
			send: func() *httptest.ResponseRecorder {
				return apitest.AgentRequest(t, rig.Handler, http.MethodGet, listPath+"?session=ses_intruder", nil, "agent-token")
			},
		},
		{
			name: "GET by person cookie", route: listRoute,
			send: func() *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, listPath, nil, "alice")
			},
		},
		{
			name: "PUT by another proven session", route: reportRoute,
			send: func() *httptest.ResponseRecorder {
				return rig.Serve(otherCaller.Presenting(t, http.MethodPut, reportPath, otherToken, nil))
			},
		},
		{
			name: "PUT by shared token naming another session", route: reportRoute,
			send: func() *httptest.ResponseRecorder {
				return apitest.AgentRequest(t, rig.Handler, http.MethodPut, reportPath,
					map[string]any{"actor": map[string]any{"kind": "session", "id": "ses_intruder"}}, "agent-token")
			},
		},
		{
			name: "PUT by person cookie", route: reportRoute,
			send: func() *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, rig.Handler, http.MethodPut, reportPath, nil, "alice")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := tc.send()
			contract.HoldStatusOrDefault(t, tc.route, resp)
			if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, resp); resp.Code != http.StatusForbidden || refusal.Code != apicode.SessionScope.Name() {
				t.Fatalf("%s: status=%d code=%q body=%s, want 403 %s", tc.name, resp.Code, refusal.Code, resp.Body.String(), apicode.SessionScope.Name())
			}
		})
	}

	internalPath := internalUnsubscribePath(apitest.BrokerTestSession)
	asOwner := func(path string) *httptest.ResponseRecorder {
		return rig.Serve(ownerCaller.Presenting(t, http.MethodGet, path, ownerToken, nil))
	}
	for name, refused := range map[string]struct {
		answer *httptest.ResponseRecorder
		status int
		want   string
	}{
		"another proven session":     {rig.Serve(otherCaller.Presenting(t, http.MethodGet, internalPath, otherToken, nil)), http.StatusForbidden, `"code":"ACTOR_SESSION_MISMATCH"`},
		"a person's cookie":          {apitest.DispatchRequest(t, rig.Handler, http.MethodGet, internalPath, nil, "alice"), http.StatusForbidden, `"code":"ACTOR_SESSION_MISMATCH"`},
		"a caller without a token":   {apitest.DispatchRequest(t, rig.Handler, http.MethodGet, internalPath, nil, ""), http.StatusUnauthorized, `"code":"NO_IDENTITY"`},
		"a path that is no session":  {asOwner(internalUnsubscribePath("a%20b")), http.StatusBadRequest, `"code":"INVALID_INPUT"`},
		"a key that the list lacks":  {asOwner(internalPath + "?offset=1"), http.StatusBadRequest, `"code":"QUERY_KEY_UNKNOWN"`},
		"a page above the most rows": {asOwner(internalPath + "?limit=201"), http.StatusBadRequest, `"detail":"query.limit:`},
		"a token of no page":         {asOwner(internalPath + "?page_token=bad"), http.StatusBadRequest, `"code":"PAGE_TOKEN_INVALID"`},
	} {
		if refused.answer.Code != refused.status || !strings.Contains(refused.answer.Body.String(), refused.want) {
			t.Errorf("%s: %d %s, want %d with %s", name, refused.answer.Code, refused.answer.Body, refused.status, refused.want)
		}
	}

	stillOpen := rig.Serve(ownerCaller.Presenting(t, http.MethodGet, listPath, ownerToken, nil))
	if stillOpen.Code != http.StatusOK {
		t.Fatalf("owner GET after refusals: status=%d body=%s", stillOpen.Code, stillOpen.Body.String())
	}
	contract.Hold(t, listRoute, stillOpen)
	if page := apitest.DecodeBody[core.PageForTest[access.UnsubscribeRequestForTest]](t, stillOpen); page.Total != 1 || page.Items[0].EventID != fmt.Sprintf("dispatch-%d", req.ID) {
		t.Fatalf("request did not stay open after refusals: %+v", page)
	}
}

func TestUnsubscribeRequestsAndReportIgnoreProjectScopeAndPrivateVisibility(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{})
	ownFixture := testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Named project")
	otherFixture := testserver.SeedProject(t, rig, "OTHR", "Other public project")
	privateFixture := testserver.SeedProject(t, rig, "PRIV", "Private project")
	apitest.SeedExec(t, rig.Database, "make PRIV private and owned by bob", `
		update projects set owner = 'bob', visibility = 'private' where key = 'PRIV'
	`)

	caller := testserver.NewBrokerCaller(t)
	const token = "unsub-project-scoped-token"
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Projects = []string{apitest.BrokerTestProject}
	rig.Broker.Says(token, answer)

	user := model.Actor{Kind: "user", ID: "alice"}
	base := time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC)
	reqOwn := testserver.SeedUnsubscribeEvent(t, rig.Database, core.IssueOwnerForTest(ownFixture.Issue), "subscription.removed", user, model.SubscriptionRemovedEventPayload{
		SessionID: apitest.BrokerTestSession, By: user, Topics: []string{contracts.LegacyDispatchIssueSubject(ownFixture.Issue, ">")},
	}, base)
	reqOther := testserver.SeedUnsubscribeEvent(t, rig.Database, core.IssueOwnerForTest(otherFixture.Issue), "subscription.removed", user, model.SubscriptionRemovedEventPayload{
		SessionID: apitest.BrokerTestSession, By: user, Topics: []string{contracts.LegacyDispatchIssueSubject(otherFixture.Issue, ">")},
	}, base.Add(time.Minute))
	reqPrivate := testserver.SeedUnsubscribeEvent(t, rig.Database, core.IssueOwnerForTest(privateFixture.Issue), "subscription.removed", user, model.SubscriptionRemovedEventPayload{
		SessionID: apitest.BrokerTestSession, By: user, Topics: []string{contracts.LegacyDispatchIssueSubject(privateFixture.Issue, ">")},
	}, base.Add(2*time.Minute))

	contract, listRoute := testserver.NewTourContract(t), testserver.TableRoute(t, "GET /api/v2/agents/{session_id}/unsubscribe-requests")
	reportRoute := testserver.TableRoute(t, "PUT /api/v2/agents/{session_id}/unsubscribe-requests/{event_id}/report")
	list := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/agents/"+apitest.BrokerTestSession+"/unsubscribe-requests", token, nil))
	if list.Code != http.StatusOK {
		t.Fatalf("GET unsubscribe-requests with project-named token: status=%d body=%s", list.Code, list.Body.String())
	}
	contract.Hold(t, listRoute, list)
	got := apitest.DecodeBody[core.PageForTest[access.UnsubscribeRequestForTest]](t, list)
	wantIDs := []string{
		fmt.Sprintf("dispatch-%d", reqOwn.ID),
		fmt.Sprintf("dispatch-%d", reqOther.ID),
		fmt.Sprintf("dispatch-%d", reqPrivate.ID),
	}
	if got.Total != 3 || len(got.Items) != 3 {
		t.Fatalf("page = %+v, want all 3 requests across named, other, and private projects", got)
	}
	for i, wantID := range wantIDs {
		if got.Items[i].EventID != wantID {
			t.Fatalf("item %d = %q, want %q", i, got.Items[i].EventID, wantID)
		}
	}

	internal := eventIDsOf(internalUnsubscribeRequests(t, apitest.BrokerTestSession, "", func(address string) *httptest.ResponseRecorder {
		return rig.Serve(caller.Presenting(t, http.MethodGet, address, token, nil))
	}))
	if !slices.Equal(internal, wantIDs) {
		t.Errorf("the internal address lists %v, want all 3 requests %v", internal, wantIDs)
	}

	reportPrivate := rig.Serve(caller.Presenting(t, http.MethodPut,
		"/api/v2/agents/"+apitest.BrokerTestSession+"/unsubscribe-requests/"+wantIDs[2]+"/report", token, nil))
	if reportPrivate.Code != http.StatusNoContent {
		t.Fatalf("PUT report on private-project request: status=%d body=%s, want 204", reportPrivate.Code, reportPrivate.Body.String())
	}
	contract.Hold(t, reportRoute, reportPrivate)

	after := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/agents/"+apitest.BrokerTestSession+"/unsubscribe-requests", token, nil))
	if after.Code != http.StatusOK {
		t.Fatalf("GET after reporting private request: status=%d body=%s", after.Code, after.Body.String())
	}
	contract.Hold(t, listRoute, after)
	if page := apitest.DecodeBody[core.PageForTest[access.UnsubscribeRequestForTest]](t, after); page.Total != 2 || len(page.Items) != 2 {
		t.Fatalf("after reporting private request = %+v, want 2 remaining", page)
	}
}

func TestUnsubscribeRequestsPagesByOffsetWithLimitOneOldestFirst(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{})
	fixture := testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Offset pagination")
	caller := testserver.NewBrokerCaller(t)
	const token = "unsub-paging-token"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))

	own := core.IssueOwnerForTest(fixture.Issue)
	user := model.Actor{Kind: "user", ID: "alice"}
	base := time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)
	r1 := testserver.SeedUnsubscribeEvent(t, rig.Database, own, "subscription.removed", user, model.SubscriptionRemovedEventPayload{
		SessionID: apitest.BrokerTestSession, By: user, Topics: []string{contracts.LegacyDispatchIssueSubject(fixture.Issue, ">")},
	}, base)
	r2 := testserver.SeedUnsubscribeEvent(t, rig.Database, own, "subscription.removed", user, model.SubscriptionRemovedEventPayload{
		SessionID: apitest.BrokerTestSession, By: user, Topics: []string{contracts.LegacyDispatchIssueSubject(fixture.Issue, ">")},
	}, base.Add(time.Minute))
	r3 := testserver.SeedUnsubscribeEvent(t, rig.Database, own, "subscription.removed", user, model.SubscriptionRemovedEventPayload{
		SessionID: apitest.BrokerTestSession, By: user, Topics: []string{contracts.LegacyDispatchIssueSubject(fixture.Issue, ">")},
	}, base.Add(time.Minute))

	wantIDs := []string{
		fmt.Sprintf("dispatch-%d", r1.ID),
		fmt.Sprintf("dispatch-%d", r2.ID),
		fmt.Sprintf("dispatch-%d", r3.ID),
	}
	contract, listRoute := testserver.NewTourContract(t), testserver.TableRoute(t, "GET /api/v2/agents/{session_id}/unsubscribe-requests")
	var seen []string
	for offset := 0; offset < len(wantIDs); offset++ {
		path := fmt.Sprintf("/api/v2/agents/%s/unsubscribe-requests?limit=1&offset=%d", apitest.BrokerTestSession, offset)
		resp := rig.Serve(caller.Presenting(t, http.MethodGet, path, token, nil))
		if resp.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", path, resp.Code, resp.Body.String())
		}
		contract.Hold(t, listRoute, resp)
		page := apitest.DecodeBody[core.PageForTest[access.UnsubscribeRequestForTest]](t, resp)
		if page.Total != 3 || page.Limit != 1 || page.Offset != offset || len(page.Items) != 1 {
			t.Fatalf("offset %d page = %+v, want total=3 limit=1 offset=%d len(items)=1", offset, page, offset)
		}
		seen = append(seen, page.Items[0].EventID)
	}
	if !slices.Equal(seen, wantIDs) {
		t.Fatalf("paged ids = %v, want %v (oldest first, then by id)", seen, wantIDs)
	}
	past := rig.Serve(caller.Presenting(t, http.MethodGet,
		"/api/v2/agents/"+apitest.BrokerTestSession+"/unsubscribe-requests?limit=1&offset=3", token, nil))
	if past.Code != http.StatusOK {
		t.Fatalf("past-end GET: status=%d body=%s", past.Code, past.Body.String())
	}
	contract.Hold(t, listRoute, past)
	if page := apitest.DecodeBody[core.PageForTest[access.UnsubscribeRequestForTest]](t, past); page.Total != 3 || len(page.Items) != 0 {
		t.Fatalf("past-end page = %+v, want total=3 and empty items", page)
	}
}

const agentWithNoRecord = "ses_that_nobody_knows"

// TestAnUnsubscribeReportCountsOnceAtBothItsAddresses reports the request of an issue in a project that
// is hidden from the session since.
func TestAnUnsubscribeReportCountsOnceAtBothItsAddresses(t *testing.T) {
	t.Parallel()
	for name, addresses := range map[string][2]string{
		"the public address first":   {"/api/v2", core.InternalPrefix},
		"the internal address first": {core.InternalPrefix, "/api/v2"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{})
			testserver.SeedProject(t, rig, apitest.BrokerTestProject, "The project that the session names")
			fixture := testserver.SeedProject(t, rig, "PRIV", "A project hidden from the session")
			apitest.SeedExec(t, rig.Database, "hide PRIV", `update projects set owner = 'bob', visibility = 'private' where key = 'PRIV'`)
			caller := testserver.NewBrokerCaller(t)
			const token = "the-sessions-own-token"
			says := apitest.LiveNamedToken(caller.Jkt)
			says.Projects = []string{apitest.BrokerTestProject}
			rig.Broker.Says(token, says)
			topic := contracts.LegacyDispatchIssueSubject(fixture.Issue, ">")
			request := seedAgentUnsubscribeRequest(t, rig, apitest.BrokerTestSession, core.IssueOwnerForTest(fixture.Issue), topic)
			key := uuid.NewString()
			report := func(version, request, key string) *httptest.ResponseRecorder {
				sent := caller.Presenting(t, http.MethodPut, version+"/agents/"+apitest.BrokerTestSession+"/unsubscribe-requests/"+request+"/report", token, nil)
				sent.Header.Set(contracts.IdempotencyKeyHeader, key)
				return rig.Serve(sent)
			}
			reports := func() int64 {
				return apitest.CountRows(t, rig.Database, `select count(*) from events where issue_key = $1 and payload -> 'reported' = 'true'::jsonb`, fixture.Issue)
			}
			reported := apitest.WantStatus(t, "the report at "+addresses[0], report(addresses[0], request, key), http.StatusNoContent)
			apitest.RequireAnswerAgain(t, "its repeat at "+addresses[1], reported, report(addresses[1], request, key))
			apitest.WantStatus(t, "a second report at "+addresses[1], report(addresses[1], request, uuid.NewString()), http.StatusNoContent)
			if stored := reports(); stored != 1 {
				t.Errorf("the three reports left %d events, want one", stored)
			}
			public, internal := report("/api/v2", "no-such-request", uuid.NewString()), report(core.InternalPrefix, "no-such-request", uuid.NewString())
			if public.Code != http.StatusNotFound || internal.Code != public.Code || internal.Body.String() != public.Body.String() ||
				internal.Header().Get("Content-Type") != public.Header().Get("Content-Type") {
				t.Errorf("a request that does not exist answered %d %s at the internal address, want the public one's %d %s",
					internal.Code, internal.Body.String(), public.Code, public.Body.String())
			}
		})
	}
}

func seedAgentUnsubscribeRequest(t *testing.T, rig *testserver.BrokerTokenRig, session string, own core.OwnerForTest, topic string) string {
	t.Helper()
	user := model.Actor{Kind: "user", ID: "alice"}
	request := testserver.SeedUnsubscribeEvent(t, rig.Database, own, "subscription.removed", user, model.SubscriptionRemovedEventPayload{
		SessionID: session, By: user, Topics: []string{topic},
	}, time.Time{})
	return fmt.Sprintf("dispatch-%d", request.ID)
}

func placeAgentIn(t *testing.T, rig *testserver.BrokerTokenRig, session, project string) {
	t.Helper()
	apitest.SeedExec(t, rig.Database, "place "+session+" in "+project,
		`insert into session_projects (session_id, project_key) values ($1, $2)`, session, project)
}

func openUnsubscribeRequests(t *testing.T, rig *testserver.BrokerTokenRig, session, token string) []string {
	t.Helper()
	response := apitest.WantStatus(t, "the unsubscribe requests of "+session,
		apitest.AgentRequest(t, rig.Handler, http.MethodGet, "/api/v2/agents/"+session+"/unsubscribe-requests", nil, token), http.StatusOK)
	page := apitest.DecodeBody[core.PageForTest[access.UnsubscribeRequestForTest]](t, response)
	if page.Total != len(page.Items) {
		t.Fatalf("the unsubscribe requests of %s = %+v, want a total of %d", session, page, len(page.Items))
	}
	ids := make([]string, len(page.Items))
	for index, request := range page.Items {
		ids[index] = request.EventID
	}
	internal := eventIDsOf(internalUnsubscribeRequests(t, session, "?limit=1", func(address string) *httptest.ResponseRecorder {
		return apitest.AgentRequest(t, rig.Handler, http.MethodGet, address, nil, token)
	}))
	if !slices.Equal(internal, ids) {
		t.Errorf("the internal address lists %v of %s, want what the public one lists, %v", internal, session, ids)
	}
	return ids
}

func internalUnsubscribePath(session string) string {
	return core.InternalPrefix + "/agents/" + session + "/unsubscribe-requests"
}

func internalUnsubscribeRequests(t *testing.T, session, query string, send func(address string) *httptest.ResponseRecorder) []unsubscriberequests.UnsubscribeRequest {
	t.Helper()
	var read []unsubscriberequests.UnsubscribeRequest
	for address := internalUnsubscribePath(session) + query; ; {
		page := internalUnsubscribePage(t, send(address))
		read = append(read, page.Items...)
		if page.Next == nil {
			if page.Total != len(read) {
				t.Errorf("the last page of %s counts %d requests, want the %d that the pages hold", session, page.Total, len(read))
			}
			return read
		}
		if len(page.Items) == 0 {
			t.Fatalf("a page of %s holds no request and names the next page %s", session, *page.Next)
		}
		address = *page.Next
	}
}

func internalUnsubscribePage(t *testing.T, response *httptest.ResponseRecorder) dispatchwire.List[unsubscriberequests.UnsubscribeRequest] {
	t.Helper()
	page := apitest.DecodeStrict[dispatchwire.List[unsubscriberequests.UnsubscribeRequest]](t, apitest.WantStatus(t, "a page of unsubscribe requests", response, http.StatusOK))
	if page.Items == nil {
		t.Errorf("a page without a request answers no array: %s", response.Body)
	}
	return page
}

func eventIDsOf(requests []unsubscriberequests.UnsubscribeRequest) []string {
	ids := make([]string, len(requests))
	for index, request := range requests {
		ids[index] = request.EventID
	}
	return ids
}

func reportUnsubscribed(t *testing.T, rig *testserver.BrokerTokenRig, session, request, token string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.AgentRequest(t, rig.Handler, http.MethodPut, "/api/v2/agents/"+session+"/unsubscribe-requests/"+request+"/report",
		map[string]any{"actor": map[string]any{"kind": "session", "id": session}}, token)
}

func answerWithout(response *httptest.ResponseRecorder, name string) string {
	return fmt.Sprintf("%d %s", response.Code, strings.ReplaceAll(response.Body.String(), name, "<name>"))
}

func TestTheUnsubscribeRequestsOfAHiddenAgentReadAsThoseOfAnUnknownOne(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{})
	open := testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Open")
	hidden := testserver.SeedProject(t, rig, "HIDDEN", "Hidden")
	for _, login := range []string{"alice", "bob"} {
		testserver.SeedMember(t, rig.Database, rig.Deps, login, "full", "")
	}
	const nobodys, alices = "ses_of_nobody", "ses_of_alice"
	apitest.SeedExec(t, rig.Database, "a session that was bob's and is alice's",
		`insert into session_owners (session_id, login, first_at) values ($1, 'bob', now() - interval '1 hour'), ($1, 'alice', now())`, alices)
	requests := map[string][]string{}
	for _, session := range []string{nobodys, alices} {
		placeAgentIn(t, rig, session, hidden.Key)
		for _, issue := range []string{open.Issue, hidden.Issue} {
			requests[session] = append(requests[session],
				seedAgentUnsubscribeRequest(t, rig, session, core.IssueOwnerForTest(issue), contracts.LegacyDispatchIssueSubject(issue, ">")))
		}
	}
	bobs := apitest.MintPersonalToken(t, rig.Handler, "bob", "bob's agent", []string{model.ScopeIssueCreate}).Token
	narrowed := apitest.MintListingToken(t, rig.Handler, "alice", "alice's agent in the open project", []string{open.Key})

	callers := []struct{ name, session, token string }{
		{"an outsider's token, an agent of nobody", nobodys, bobs},
		{"an outsider's token, an agent of another person", alices, bobs},
		{"the shared token, an agent of nobody", nobodys, "agent-token"},
		{"the shared token, an agent of a person", alices, "agent-token"},
		{"a member's token that lists the open project alone, an agent of nobody", nobodys, narrowed},
	}
	for _, caller := range callers {
		if caller.session == alices && caller.token == bobs {
			for _, root := range []string{"/api/v2", core.InternalPrefix} {
				apitest.RequireSessionOfAnotherPersonRefused(t, "while no project is private, at "+root+", "+caller.name,
					apitest.AgentRequest(t, rig.Handler, http.MethodGet, root+"/agents/"+alices+"/unsubscribe-requests", nil, bobs))
			}
			continue
		}
		if listed := openUnsubscribeRequests(t, rig, caller.session, caller.token); !slices.Equal(listed, requests[caller.session]) {
			t.Fatalf("while no project is private, %s lists %v, want %v", caller.name, listed, requests[caller.session])
		}
	}
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, hidden.Key)
	events := apitest.CountRows(t, rig.Database, `select count(*) from events`)

	for _, caller := range callers {
		t.Run(caller.name, func(t *testing.T) {
			if listed := openUnsubscribeRequests(t, rig, agentWithNoRecord, caller.token); len(listed) != 0 {
				t.Fatalf("an unknown agent lists %v, want nothing", listed)
			}
			for _, root := range []string{"/api/v2", core.InternalPrefix} {
				list := func(session string) *httptest.ResponseRecorder {
					return apitest.AgentRequest(t, rig.Handler, http.MethodGet, root+"/agents/"+session+"/unsubscribe-requests", nil, caller.token)
				}
				if got, want := answerWithout(list(caller.session), caller.session), answerWithout(list(agentWithNoRecord), agentWithNoRecord); got != want {
					t.Errorf("the list at %s answers %s, want what an unknown agent gets, %s", root, got, want)
				}
			}
			for _, request := range requests[caller.session] {
				unknown := reportUnsubscribed(t, rig, agentWithNoRecord, request, caller.token)
				if code, _ := testserver.RefusalOf(t, unknown); unknown.Code != http.StatusNotFound || code != apicode.UnsubscribeRequestNotFound.Name() {
					t.Fatalf("the report of an unknown agent: %d %s, want 404 %s", unknown.Code, unknown.Body.String(), apicode.UnsubscribeRequestNotFound.Name())
				}
				report := reportUnsubscribed(t, rig, caller.session, request, caller.token)
				if got, want := answerWithout(report, caller.session), answerWithout(unknown, agentWithNoRecord); got != want {
					t.Errorf("the report answers %s, want what an unknown agent gets, %s", got, want)
				}
			}
		})
	}
	if after := apitest.CountRows(t, rig.Database, `select count(*) from events`); after != events {
		t.Errorf("the refused reports wrote %d events, want none", after-events)
	}
}

func TestAnAgentKeepsItsUnsubscribeRequestsOnACredentialThatProvesNoSession(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{})
	open := testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Open")
	hidden := testserver.SeedProject(t, rig, "HIDDEN", "Hidden")
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")
	limited := testserver.SeedProject(t, rig, "LIMITED", "Limited")
	testserver.SeedMember(t, rig.Database, rig.Deps, "carol@example.com", "restricted", limited.Key)
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, hidden.Key)
	const unplaced, placed, bobs = "ses_with_no_project", "ses_of_the_open_project", "ses_of_bob"
	placeAgentIn(t, rig, placed, open.Key)
	placeAgentIn(t, rig, bobs, hidden.Key)
	apitest.SeedExec(t, rig.Database, "a session of bob's", `insert into session_owners (session_id, login) values ($1, 'bob')`, bobs)
	token := apitest.MintPersonalToken(t, rig.Handler, "bob", "bob's agent", []string{model.ScopeIssueCreate}).Token
	carols := apitest.MintListingToken(t, rig.Handler, "carol@example.com", "carol's agent", []string{limited.Key})

	for _, agent := range []struct{ name, session, token, issue string }{
		{"an agent with no person and no project, on a personal token", unplaced, token, open.Issue},
		{"an agent with no person and no project, on the shared token", unplaced, "agent-token", open.Issue},
		{"an agent of an open project, on a personal token", placed, token, open.Issue},
		{"an agent of the caller's own person in a project that the person does not see", bobs, token, hidden.Issue},
	} {
		t.Run(agent.name, func(t *testing.T) {
			request := seedAgentUnsubscribeRequest(t, rig, agent.session, core.IssueOwnerForTest(agent.issue), contracts.LegacyDispatchIssueSubject(agent.issue, ">"))
			if listed := openUnsubscribeRequests(t, rig, agent.session, agent.token); !slices.Equal(listed, []string{request}) {
				t.Fatalf("the agent lists %v, want %s", listed, request)
			}
			apitest.WantStatus(t, "the agent's report", reportUnsubscribed(t, rig, agent.session, request, agent.token), http.StatusNoContent)
			if listed := openUnsubscribeRequests(t, rig, agent.session, agent.token); len(listed) != 0 {
				t.Fatalf("after its report the agent lists %v, want nothing", listed)
			}
		})
	}
	t.Run("a limited member's token, for an agent of nobody in an open project that the member does not see", func(t *testing.T) {
		request := seedAgentUnsubscribeRequest(t, rig, placed, core.IssueOwnerForTest(open.Issue), contracts.LegacyDispatchIssueSubject(open.Issue, ">"))
		if listed := openUnsubscribeRequests(t, rig, placed, carols); len(listed) != 0 {
			t.Errorf("the agent lists %v, want nothing", listed)
		}
		apitest.WantStatus(t, "the agent's report", reportUnsubscribed(t, rig, placed, request, carols), http.StatusNotFound)
	})
}

func TestAReadOfTheUnsubscribeRequestsIsAUseOfTheSession(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{})
	open := testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Open")
	hidden := testserver.SeedProject(t, rig, "HIDDEN", "Hidden")
	for _, login := range []string{"alice", "bob"} {
		testserver.SeedMember(t, rig.Database, rig.Deps, login, "full", "")
	}
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, hidden.Key)

	for _, root := range []string{"/api/v2", core.InternalPrefix} {
		name := strings.ReplaceAll(strings.Trim(root, "/"), "/", "_")
		read := func(t *testing.T, session, token string) int {
			t.Helper()
			return apitest.DecodeBody[struct{ Total int }](t, apitest.WantStatus(t, "the unsubscribe requests of "+session+" at "+root,
				apitest.AgentRequest(t, rig.Handler, http.MethodGet, root+"/agents/"+session+"/unsubscribe-requests", nil, token), http.StatusOK)).Total
		}
		t.Run("the first call, on a token that lists a private project, at "+root, func(t *testing.T) {
			session := "ses_first_call_" + name
			seedAgentUnsubscribeRequest(t, rig, session, core.IssueOwnerForTest(open.Issue), contracts.LegacyDispatchIssueSubject(open.Issue, ">"))
			alices := apitest.MintListingToken(t, rig.Handler, "alice", "alice's agent at "+name, []string{hidden.Key})
			bobs := apitest.MintPersonalToken(t, rig.Handler, "bob", "bob's agent at "+name, []string{model.ScopeIssueCreate}).Token
			read(t, session, alices)
			if total := read(t, session, bobs); total != 0 {
				t.Errorf("who does not see the private project reads %d requests of the agent, want none", total)
			}
			testserver.WantSessionUse(t, rig.Database, session, "", "", "alice", hidden.Key)
		})
		t.Run("the shared token, at "+root, func(t *testing.T) {
			session := "ses_shared_" + name
			read(t, session, "agent-token")
			testserver.WantSessionUse(t, rig.Database, session, "", "", "")
		})
	}
}

func TestAnUnsubscribeRequestOfAProjectThatItsCallerDoesNotSeeIsLeftOut(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{})
	open := testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Open")
	hidden := testserver.SeedProject(t, rig, "HIDDEN", "Hidden")
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")
	const nobodys, bobs = "ses_of_the_open_project", "ses_of_bob"
	apitest.SeedExec(t, rig.Database, "a session of bob's", `insert into session_owners (session_id, login) values ($1, 'bob')`, bobs)
	seen, unseen := map[string][]string{}, map[string][]string{}
	for _, session := range []string{nobodys, bobs} {
		placeAgentIn(t, rig, session, open.Key)
		for _, project := range []struct {
			fixture apitest.ProjectFixture
			into    map[string][]string
		}{{open, seen}, {hidden, unseen}} {
			issue := seedAgentUnsubscribeRequest(t, rig, session, core.IssueOwnerForTest(project.fixture.Issue), contracts.LegacyDispatchIssueSubject(project.fixture.Issue, ">"))
			document := seedAgentUnsubscribeRequest(t, rig, session, core.DocumentOwnerForTest(project.fixture.Document), "notifications.dispatch.document."+project.fixture.Key+".notes.>")
			project.into[session] = append(project.into[session], issue, document)
		}
	}
	token := apitest.MintPersonalToken(t, rig.Handler, "bob", "bob's agent", []string{model.ScopeIssueCreate}).Token
	all := slices.Concat(seen[nobodys], unseen[nobodys])
	for name, credential := range map[string]string{"a personal token": token, "the shared token": "agent-token"} {
		if listed := openUnsubscribeRequests(t, rig, nobodys, credential); !slices.Equal(listed, all) {
			t.Fatalf("while no project is private, %s lists %v, want %v", name, listed, all)
		}
	}
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, hidden.Key)

	const missing = "dispatch-999999999"
	for _, caller := range []struct{ name, token string }{{"a personal token", token}, {"the shared token", "agent-token"}} {
		t.Run(caller.name, func(t *testing.T) {
			if listed := openUnsubscribeRequests(t, rig, nobodys, caller.token); !slices.Equal(listed, seen[nobodys]) {
				t.Errorf("the agent lists %v, want the requests of the open project alone, %v", listed, seen[nobodys])
			}
			before := apitest.CountRows(t, rig.Database, `select count(*) from events`)
			want := answerWithout(apitest.WantStatus(t, "the report of a request that does not exist",
				reportUnsubscribed(t, rig, nobodys, missing, caller.token), http.StatusNotFound), missing)
			for _, request := range unseen[nobodys] {
				if got := answerWithout(reportUnsubscribed(t, rig, nobodys, request, caller.token), request); got != want {
					t.Errorf("the report of %s answers %s, want what a missing request gets, %s", request, got, want)
				}
			}
			if after := apitest.CountRows(t, rig.Database, `select count(*) from events`); after != before {
				t.Errorf("the refused reports wrote %d events, want none", after-before)
			}
		})
	}
	t.Run("an agent of the caller's own person", func(t *testing.T) {
		if listed, want := openUnsubscribeRequests(t, rig, bobs, token), slices.Concat(seen[bobs], unseen[bobs]); !slices.Equal(listed, want) {
			t.Errorf("the agent lists %v, want every request, %v", listed, want)
		}
		for _, request := range unseen[bobs] {
			apitest.WantStatus(t, "the report of "+request, reportUnsubscribed(t, rig, bobs, request, token), http.StatusNoContent)
		}
	})
	t.Run("a report of the open project", func(t *testing.T) {
		apitest.WantStatus(t, "the report of the open issue", reportUnsubscribed(t, rig, nobodys, seen[nobodys][0], token), http.StatusNoContent)
	})
}
