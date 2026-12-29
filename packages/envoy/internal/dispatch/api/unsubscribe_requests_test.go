package api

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

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

type unsubscribeRequestRow struct {
	EventID     string    `json:"event_id"`
	Topics      []string  `json:"topics"`
	RequestedAt time.Time `json:"requested_at"`
}

type unsubscribeRequestPage struct {
	Items  []unsubscribeRequestRow `json:"items"`
	Total  int                     `json:"total"`
	Limit  int                     `json:"limit"`
	Offset int                     `json:"offset"`
}

func seedUnsubscribeEvent(t *testing.T, database *store.Store, own owner, eventType string, actor model.Actor, payload map[string]any, createdAt time.Time) model.Event {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin seed event: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	written, err := events.NewBroker().Append(ctx, tx, own.event(eventType, actor, payload))
	if err != nil {
		t.Fatalf("append %s: %v", eventType, err)
	}
	if !createdAt.IsZero() {
		if _, err := tx.Exec(ctx, `update events set created_at = $2 where id = $1`, written.ID, createdAt.UTC()); err != nil {
			t.Fatalf("set created_at on event %d: %v", written.ID, err)
		}
		written.CreatedAt = createdAt.UTC()
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit %s: %v", eventType, err)
	}
	return written
}

func TestUnsubscribeRequestsListsOpenFormsOldestFirstAndExcludesClosed(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{})
	fixture := seedProject(t, rig, brokerTestProject, "Open unsubscribe requests")
	caller := newBrokerCaller(t)
	const token = "unsub-list-session-token"
	rig.broker.Says(token, liveNamedToken(caller.jkt))

	own := issueOwner(fixture.issue)
	user := model.Actor{Kind: "user", ID: "alice"}
	session := model.Actor{Kind: "session", ID: brokerTestSession}
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	issueTopic := "notifications.dispatch.issue." + fixture.issue + ".>"
	docTopic := "notifications.dispatch.document.BRK.notes.>"

	kind3Closed := seedUnsubscribeEvent(t, rig.database, own, "subscription.remove_requested", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{issueTopic}, "pending": true,
	}, base.Add(1*time.Minute))
	kind2WithRequestID := seedUnsubscribeEvent(t, rig.database, own, "subscription.removed", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{issueTopic}, "request_event_id": kind3Closed.ID,
	}, base.Add(4*time.Minute))

	kind1Open := seedUnsubscribeEvent(t, rig.database, own, "subscription.remove_requested", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{docTopic},
	}, base.Add(2*time.Minute))
	kind1PendingFalse := seedUnsubscribeEvent(t, rig.database, own, "subscription.remove_requested", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{issueTopic}, "pending": false,
	}, base.Add(3*time.Minute))
	kind1Closed := seedUnsubscribeEvent(t, rig.database, own, "subscription.remove_requested", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{issueTopic},
	}, base.Add(5*time.Minute))
	_ = seedUnsubscribeEvent(t, rig.database, own, "subscription.removed", session, map[string]any{
		"session_id": brokerTestSession, "by": session, "topics": []string{issueTopic},
		"request_event_id": kind1Closed.ID, "reported": true,
	}, base.Add(6*time.Minute))
	kind1PlainNamed := seedUnsubscribeEvent(t, rig.database, own, "subscription.remove_requested", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{issueTopic},
	}, base.Add(7*time.Minute))
	plainNamingKind1 := seedUnsubscribeEvent(t, rig.database, own, "subscription.removed", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{issueTopic},
		"request_event_id": kind1PlainNamed.ID,
	}, base.Add(8*time.Minute))

	kind2Open := seedUnsubscribeEvent(t, rig.database, own, "subscription.removed", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{issueTopic},
	}, base.Add(9*time.Minute))
	kind2Closed := seedUnsubscribeEvent(t, rig.database, own, "subscription.removed", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{issueTopic},
	}, base.Add(10*time.Minute))
	_ = seedUnsubscribeEvent(t, rig.database, own, "subscription.removed", session, map[string]any{
		"session_id": brokerTestSession, "by": session, "topics": []string{issueTopic},
		"request_event_id": kind2Closed.ID, "reported": true,
	}, base.Add(11*time.Minute))
	kind2PlainNamed := seedUnsubscribeEvent(t, rig.database, own, "subscription.removed", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{issueTopic},
	}, base.Add(12*time.Minute))
	plainNamingKind2 := seedUnsubscribeEvent(t, rig.database, own, "subscription.removed", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{issueTopic},
		"request_event_id": kind2PlainNamed.ID,
	}, base.Add(13*time.Minute))

	kind3Open := seedUnsubscribeEvent(t, rig.database, own, "subscription.remove_requested", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{docTopic}, "pending": true,
	}, base.Add(14*time.Minute))

	_ = seedUnsubscribeEvent(t, rig.database, own, "subscription.removed", user, map[string]any{
		"session_id": "ses_other", "by": user, "topics": []string{issueTopic},
	}, base.Add(15*time.Minute))

	response := rig.serve(caller.presenting(t, http.MethodGet, "/api/v2/agents/"+brokerTestSession+"/unsubscribe-requests", token, nil))
	if response.Code != http.StatusOK {
		t.Fatalf("GET unsubscribe-requests: status=%d body=%s", response.Code, response.Body.String())
	}
	got := decodeBody[unsubscribeRequestPage](t, response)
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

	paged := rig.serve(caller.presenting(t, http.MethodGet, "/api/v2/agents/"+brokerTestSession+"/unsubscribe-requests?limit=1&offset=1", token, nil))
	if paged.Code != http.StatusOK {
		t.Fatalf("paged GET unsubscribe-requests: status=%d body=%s", paged.Code, paged.Body.String())
	}
	gotPaged := decodeBody[unsubscribeRequestPage](t, paged)
	if gotPaged.Total != len(wantIDs) || gotPaged.Limit != 1 || gotPaged.Offset != 1 || len(gotPaged.Items) != 1 || gotPaged.Items[0].EventID != wantIDs[1] {
		t.Fatalf("paged = %+v, want total=%d limit=1 offset=1 item=%q", gotPaged, len(wantIDs), wantIDs[1])
	}

	shared := agentRequest(t, rig.handler, http.MethodGet,
		"/api/v2/agents/"+brokerTestSession+"/unsubscribe-requests", nil, "agent-token")
	if shared.Code != http.StatusOK {
		t.Fatalf("shared token reading path session: status=%d body=%s", shared.Code, shared.Body.String())
	}
	if sharedPage := decodeBody[unsubscribeRequestPage](t, shared); sharedPage.Total != len(wantIDs) {
		t.Fatalf("shared token page = %+v, want %d items", sharedPage, len(wantIDs))
	}

	reportKind1 := rig.serve(caller.presenting(t, http.MethodPut,
		"/api/v2/agents/"+brokerTestSession+"/unsubscribe-requests/"+fmt.Sprintf("dispatch-%d", kind1Open.ID)+"/report",
		token, nil))
	if reportKind1.Code != http.StatusNoContent {
		t.Fatalf("report kind 1 request: status=%d body=%s, want 204", reportKind1.Code, reportKind1.Body.String())
	}
	afterKind1 := rig.serve(caller.presenting(t, http.MethodGet, "/api/v2/agents/"+brokerTestSession+"/unsubscribe-requests", token, nil))
	if afterKind1.Code != http.StatusOK {
		t.Fatalf("GET after reporting kind 1: status=%d body=%s", afterKind1.Code, afterKind1.Body.String())
	}
	if page := decodeBody[unsubscribeRequestPage](t, afterKind1); page.Total != len(wantIDs)-1 {
		t.Fatalf("after reporting kind 1 = %+v, want %d open requests", page, len(wantIDs)-1)
	}
}

func TestReportUnsubscribeRequestIsIdempotentAndSingleEventUnderConcurrency(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{})
	fixture := seedProject(t, rig, brokerTestProject, "Report idempotency")
	caller := newBrokerCaller(t)
	const token = "unsub-report-session-token"
	rig.broker.Says(token, liveNamedToken(caller.jkt))

	own := issueOwner(fixture.issue)
	user := model.Actor{Kind: "user", ID: "alice"}
	topics := []string{issueSubscriberBase(fixture.issue) + ".>"}
	req := seedUnsubscribeEvent(t, rig.database, own, "subscription.removed", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": topics,
	}, time.Time{})
	eventID := fmt.Sprintf("dispatch-%d", req.ID)
	reportPath := "/api/v2/agents/" + brokerTestSession + "/unsubscribe-requests/" + eventID + "/report"

	feed, stopFeed := rig.deps.Events.Subscribe()
	defer stopFeed()
	registry := metrics.New()
	rig.deps.Events.Count(registry)

	first := rig.serve(caller.presenting(t, http.MethodPut, reportPath, token, nil))
	if first.Code != http.StatusNoContent {
		t.Fatalf("first report: status=%d body=%s, want 204", first.Code, first.Body.String())
	}

	live := testwait.Receive(t, "the report event on the browser feed", feed)
	if live.Type != "subscription.removed" || live.IssueKey == nil || *live.IssueKey != fixture.issue {
		t.Fatalf("feed event = %+v, want subscription.removed on %s", live, fixture.issue)
	}

	countReports := func(requestID int64) int {
		t.Helper()
		var n int
		if err := rig.database.Pool.QueryRow(context.Background(), `
			select count(*) from events
			where issue_key = $1
			  and type = 'subscription.removed'
			  and payload -> 'reported' = 'true'::jsonb
			  and (payload ->> 'request_event_id')::bigint = $2
		`, fixture.issue, requestID).Scan(&n); err != nil {
			t.Fatalf("count reports: %v", err)
		}
		return n
	}
	if n := countReports(req.ID); n != 1 {
		t.Fatalf("report count after first PUT = %d, want 1", n)
	}

	var rawPayload []byte
	var publishedAt *time.Time
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select payload, published_at from events
		where issue_key = $1
		  and type = 'subscription.removed'
		  and payload -> 'reported' = 'true'::jsonb
		  and (payload ->> 'request_event_id')::bigint = $2
	`, fixture.issue, req.ID).Scan(&rawPayload, &publishedAt); err != nil {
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
	if !stored.Reported || stored.SessionID != brokerTestSession || stored.By.Kind != "session" || stored.By.ID != brokerTestSession ||
		stored.RequestEventID != req.ID || !reflect.DeepEqual(stored.Topics, topics) || publishedAt == nil {
		t.Fatalf("stored report = %+v published_at=%v, want reported=true for %s topics=%v request_event_id=%d published",
			stored, publishedAt, brokerTestSession, topics, req.ID)
	}

	repeat := rig.serve(caller.presenting(t, http.MethodPut, reportPath, token, nil))
	if repeat.Code != http.StatusNoContent {
		t.Fatalf("repeat report: status=%d body=%s, want 204", repeat.Code, repeat.Body.String())
	}
	if n := countReports(req.ID); n != 1 {
		t.Fatalf("report count after repeat PUT = %d, want 1", n)
	}

	req2 := seedUnsubscribeEvent(t, rig.database, own, "subscription.removed", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": topics,
	}, time.Time{})
	reportPath2 := "/api/v2/agents/" + brokerTestSession + "/unsubscribe-requests/" + fmt.Sprintf("dispatch-%d", req2.ID) + "/report"

	ctx := context.Background()
	holder, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin owner lock holder: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if err := store.LockOwner(ctx, holder, store.IssueOwner(fixture.issue)); err != nil {
		t.Fatalf("lock issue owner: %v", err)
	}

	bodyBytes, err := json.Marshal(map[string]any{"actor": map[string]any{"kind": "session", "id": brokerTestSession}})
	if err != nil {
		t.Fatalf("marshal report body: %v", err)
	}
	responses := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		req := httptest.NewRequest(http.MethodPut, reportPath2, strings.NewReader(string(bodyBytes)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer agent-token")
		go func(r *http.Request) {
			responses <- rig.serve(r)
		}(req)
	}
	storetest.WaitForLockWaiters(t, holder, 2)
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("release owner lock: %v", err)
	}
	for i := range 2 {
		resp := testwait.Receive(t, fmt.Sprintf("concurrent report %d", i+1), responses)
		if resp.Code != http.StatusNoContent {
			t.Fatalf("concurrent report %d: status=%d body=%s, want 204", i+1, resp.Code, resp.Body.String())
		}
	}
	if n := countReports(req2.ID); n != 1 {
		t.Fatalf("report count after two concurrent PUTs = %d, want 1", n)
	}
	if counts := committedCounts(t, registry); counts["subscription.removed"] != 2 {
		t.Fatalf("counted %v, want subscription.removed 2, one for each request reported", counts)
	}
}

func TestReportUnsubscribeRequestEndsOnlyTheNamedRequest(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{})
	fixture := seedProject(t, rig, brokerTestProject, "Two open requests")
	caller := newBrokerCaller(t)
	const token = "unsub-two-requests-token"
	rig.broker.Says(token, liveNamedToken(caller.jkt))

	own := issueOwner(fixture.issue)
	docOwn := documentOwner(fixture.document)
	user := model.Actor{Kind: "user", ID: "alice"}
	issueTopic := issueSubscriberBase(fixture.issue) + ".>"
	docTopic := "notifications.dispatch.document.BRK.doc.>"
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	first := seedUnsubscribeEvent(t, rig.database, own, "subscription.removed", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{issueTopic},
	}, base)
	second := seedUnsubscribeEvent(t, rig.database, own, "subscription.remove_requested", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{issueTopic}, "pending": true,
	}, base.Add(time.Minute))
	third := seedUnsubscribeEvent(t, rig.database, docOwn, "subscription.remove_requested", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{docTopic},
	}, base.Add(2*time.Minute))

	reportOne := func(id int64) {
		t.Helper()
		resp := rig.serve(caller.presenting(t, http.MethodPut,
			"/api/v2/agents/"+brokerTestSession+"/unsubscribe-requests/"+fmt.Sprintf("dispatch-%d", id)+"/report",
			token, nil))
		if resp.Code != http.StatusNoContent {
			t.Fatalf("report %d: status=%d body=%s, want 204", id, resp.Code, resp.Body.String())
		}
	}
	listIDs := func() []string {
		t.Helper()
		list := rig.serve(caller.presenting(t, http.MethodGet, "/api/v2/agents/"+brokerTestSession+"/unsubscribe-requests", token, nil))
		if list.Code != http.StatusOK {
			t.Fatalf("list: status=%d body=%s", list.Code, list.Body.String())
		}
		got := decodeBody[unsubscribeRequestPage](t, list)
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
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select count(*) from events
		where artifact_id = $1 and type = 'subscription.removed'
		  and payload -> 'reported' = 'true'::jsonb
		  and payload ->> 'request_event_id' = $2
	`, fixture.document, fmt.Sprint(third.ID)).Scan(&docReports); err != nil {
		t.Fatalf("count document reports: %v", err)
	}
	if docReports != 1 {
		t.Fatalf("document report count = %d, want 1", docReports)
	}
}

func TestReportUnsubscribeRequestReturnsNotFoundForInvalidOrOtherEventID(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{})
	fixture := seedProject(t, rig, brokerTestProject, "Not found report cases")
	caller := newBrokerCaller(t)
	const token = "unsub-notfound-token"
	rig.broker.Says(token, liveNamedToken(caller.jkt))

	own := issueOwner(fixture.issue)
	user := model.Actor{Kind: "user", ID: "alice"}
	session := model.Actor{Kind: "session", ID: brokerTestSession}
	otherReq := seedUnsubscribeEvent(t, rig.database, own, "subscription.removed", user, map[string]any{
		"session_id": "ses_someone_else", "by": user, "topics": []string{issueSubscriberBase(fixture.issue) + ".>"},
	}, time.Time{})
	ownReq := seedUnsubscribeEvent(t, rig.database, own, "subscription.removed", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{issueSubscriberBase(fixture.issue) + ".>"},
	}, time.Time{})
	ownReport := seedUnsubscribeEvent(t, rig.database, own, "subscription.removed", session, map[string]any{
		"session_id": brokerTestSession, "by": session, "topics": []string{issueSubscriberBase(fixture.issue) + ".>"},
		"request_event_id": ownReq.ID, "reported": true,
	}, time.Time{})
	ownOther := seedUnsubscribeEvent(t, rig.database, own, "thread.follower_added", session, map[string]any{
		"session_id": brokerTestSession, "by": session,
	}, time.Time{})
	var issueCreatedID int64
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select id from events where issue_key = $1 and type = 'issue.created' limit 1
	`, fixture.issue).Scan(&issueCreatedID); err != nil {
		t.Fatalf("find issue.created event: %v", err)
	}
	ctx := context.Background()
	holder, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin owner lock holder: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if err := store.LockOwner(ctx, holder, store.IssueOwner(fixture.issue)); err != nil {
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
			path := "/api/v2/agents/" + brokerTestSession + "/unsubscribe-requests/" + tc.eventID + "/report"
			request := caller.presenting(t, http.MethodPut, path, token, nil)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- rig.serve(request) }()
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
			code, _ := refusalOf(t, resp)
			if resp.Code != http.StatusNotFound || code != "UNSUBSCRIBE_REQUEST_NOT_FOUND" {
				t.Fatalf("PUT %s: status=%d code=%q body=%s, want 404 UNSUBSCRIBE_REQUEST_NOT_FOUND",
					path, resp.Code, code, resp.Body.String())
			}
		})
	}
}

func TestUnsubscribeRequestsAndReportRefuseAnotherSessionAndCookie(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{})
	fixture := seedProject(t, rig, brokerTestProject, "Auth refusals")
	ownerCaller := newBrokerCaller(t)
	const ownerToken = "unsub-owner-token"
	rig.broker.Says(ownerToken, liveNamedToken(ownerCaller.jkt))

	otherCaller := newBrokerCaller(t)
	const otherToken = "unsub-other-token"
	otherAnswer := liveNamedToken(otherCaller.jkt)
	otherAnswer.Session = "ses_intruder"
	rig.broker.Says(otherToken, otherAnswer)

	own := issueOwner(fixture.issue)
	user := model.Actor{Kind: "user", ID: "alice"}
	req := seedUnsubscribeEvent(t, rig.database, own, "subscription.removed", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{issueSubscriberBase(fixture.issue) + ".>"},
	}, time.Time{})
	listPath := "/api/v2/agents/" + brokerTestSession + "/unsubscribe-requests"
	reportPath := listPath + "/" + fmt.Sprintf("dispatch-%d", req.ID) + "/report"

	for _, tc := range []struct {
		name string
		send func() *httptest.ResponseRecorder
	}{
		{
			name: "GET by another proven session",
			send: func() *httptest.ResponseRecorder {
				return rig.serve(otherCaller.presenting(t, http.MethodGet, listPath, otherToken, nil))
			},
		},
		{
			name: "GET by shared token naming another session",
			send: func() *httptest.ResponseRecorder {
				return agentRequest(t, rig.handler, http.MethodGet, listPath+"?session=ses_intruder", nil, "agent-token")
			},
		},
		{
			name: "GET by person cookie",
			send: func() *httptest.ResponseRecorder {
				return dispatchRequest(t, rig.handler, http.MethodGet, listPath, nil, "alice")
			},
		},
		{
			name: "PUT by another proven session",
			send: func() *httptest.ResponseRecorder {
				return rig.serve(otherCaller.presenting(t, http.MethodPut, reportPath, otherToken, nil))
			},
		},
		{
			name: "PUT by shared token naming another session",
			send: func() *httptest.ResponseRecorder {
				return agentRequest(t, rig.handler, http.MethodPut, reportPath,
					map[string]any{"actor": map[string]any{"kind": "session", "id": "ses_intruder"}}, "agent-token")
			},
		},
		{
			name: "PUT by person cookie",
			send: func() *httptest.ResponseRecorder {
				return dispatchRequest(t, rig.handler, http.MethodPut, reportPath, nil, "alice")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := tc.send()
			if code, _ := refusalOf(t, resp); resp.Code != http.StatusForbidden || code != apicode.SessionScope.Name() {
				t.Fatalf("%s: status=%d code=%q body=%s, want 403 %s", tc.name, resp.Code, code, resp.Body.String(), apicode.SessionScope.Name())
			}
		})
	}

	stillOpen := rig.serve(ownerCaller.presenting(t, http.MethodGet, listPath, ownerToken, nil))
	if stillOpen.Code != http.StatusOK {
		t.Fatalf("owner GET after refusals: status=%d body=%s", stillOpen.Code, stillOpen.Body.String())
	}
	if page := decodeBody[unsubscribeRequestPage](t, stillOpen); page.Total != 1 || page.Items[0].EventID != fmt.Sprintf("dispatch-%d", req.ID) {
		t.Fatalf("request did not stay open after refusals: %+v", page)
	}
}

func TestUnsubscribeRequestsAndReportIgnoreProjectScopeAndPrivateVisibility(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{})
	ownFixture := seedProject(t, rig, brokerTestProject, "Named project")
	otherFixture := seedProject(t, rig, "OTHR", "Other public project")
	privateFixture := seedProject(t, rig, "PRIV", "Private project")
	seedExec(t, rig.database, "make PRIV private and owned by bob", `
		update projects set owner = 'bob', visibility = 'private' where key = 'PRIV'
	`)

	caller := newBrokerCaller(t)
	const token = "unsub-project-scoped-token"
	answer := liveNamedToken(caller.jkt)
	answer.Projects = []string{brokerTestProject}
	rig.broker.Says(token, answer)

	user := model.Actor{Kind: "user", ID: "alice"}
	base := time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC)
	reqOwn := seedUnsubscribeEvent(t, rig.database, issueOwner(ownFixture.issue), "subscription.removed", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{issueSubscriberBase(ownFixture.issue) + ".>"},
	}, base)
	reqOther := seedUnsubscribeEvent(t, rig.database, issueOwner(otherFixture.issue), "subscription.removed", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{issueSubscriberBase(otherFixture.issue) + ".>"},
	}, base.Add(time.Minute))
	reqPrivate := seedUnsubscribeEvent(t, rig.database, issueOwner(privateFixture.issue), "subscription.removed", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{issueSubscriberBase(privateFixture.issue) + ".>"},
	}, base.Add(2*time.Minute))

	list := rig.serve(caller.presenting(t, http.MethodGet, "/api/v2/agents/"+brokerTestSession+"/unsubscribe-requests", token, nil))
	if list.Code != http.StatusOK {
		t.Fatalf("GET unsubscribe-requests with project-named token: status=%d body=%s", list.Code, list.Body.String())
	}
	got := decodeBody[unsubscribeRequestPage](t, list)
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

	reportPrivate := rig.serve(caller.presenting(t, http.MethodPut,
		"/api/v2/agents/"+brokerTestSession+"/unsubscribe-requests/"+wantIDs[2]+"/report", token, nil))
	if reportPrivate.Code != http.StatusNoContent {
		t.Fatalf("PUT report on private-project request: status=%d body=%s, want 204", reportPrivate.Code, reportPrivate.Body.String())
	}
	var eventSeq, lastSeq int
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select e.seq, i.last_seq from events e join issues i on i.key = e.issue_key
		where e.issue_key = $1 and e.payload -> 'reported' = 'true'::jsonb
	`, privateFixture.issue).Scan(&eventSeq, &lastSeq); err != nil {
		t.Fatalf("read the report's event on the private issue: %v", err)
	}
	if eventSeq <= reqPrivate.Seq || lastSeq != eventSeq {
		t.Fatalf("the report on the private issue is event %d and the issue's last_seq is %d, want both to follow the request's %d", eventSeq, lastSeq, reqPrivate.Seq)
	}

	after := rig.serve(caller.presenting(t, http.MethodGet, "/api/v2/agents/"+brokerTestSession+"/unsubscribe-requests", token, nil))
	if after.Code != http.StatusOK {
		t.Fatalf("GET after reporting private request: status=%d body=%s", after.Code, after.Body.String())
	}
	if page := decodeBody[unsubscribeRequestPage](t, after); page.Total != 2 || len(page.Items) != 2 {
		t.Fatalf("after reporting private request = %+v, want 2 remaining", page)
	}
}

func TestUnsubscribeRequestsPagesByOffsetWithLimitOneOldestFirst(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{})
	fixture := seedProject(t, rig, brokerTestProject, "Offset pagination")
	caller := newBrokerCaller(t)
	const token = "unsub-paging-token"
	rig.broker.Says(token, liveNamedToken(caller.jkt))

	own := issueOwner(fixture.issue)
	user := model.Actor{Kind: "user", ID: "alice"}
	base := time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)
	r1 := seedUnsubscribeEvent(t, rig.database, own, "subscription.removed", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{issueSubscriberBase(fixture.issue) + ".>"},
	}, base)
	r2 := seedUnsubscribeEvent(t, rig.database, own, "subscription.removed", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{issueSubscriberBase(fixture.issue) + ".>"},
	}, base.Add(time.Minute))
	r3 := seedUnsubscribeEvent(t, rig.database, own, "subscription.removed", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{issueSubscriberBase(fixture.issue) + ".>"},
	}, base.Add(time.Minute))

	wantIDs := []string{
		fmt.Sprintf("dispatch-%d", r1.ID),
		fmt.Sprintf("dispatch-%d", r2.ID),
		fmt.Sprintf("dispatch-%d", r3.ID),
	}
	var seen []string
	for offset := 0; offset < len(wantIDs); offset++ {
		path := fmt.Sprintf("/api/v2/agents/%s/unsubscribe-requests?limit=1&offset=%d", brokerTestSession, offset)
		resp := rig.serve(caller.presenting(t, http.MethodGet, path, token, nil))
		if resp.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", path, resp.Code, resp.Body.String())
		}
		page := decodeBody[unsubscribeRequestPage](t, resp)
		if page.Total != 3 || page.Limit != 1 || page.Offset != offset || len(page.Items) != 1 {
			t.Fatalf("offset %d page = %+v, want total=3 limit=1 offset=%d len(items)=1", offset, page, offset)
		}
		seen = append(seen, page.Items[0].EventID)
	}
	if !slices.Equal(seen, wantIDs) {
		t.Fatalf("paged ids = %v, want %v (oldest first, then by id)", seen, wantIDs)
	}
	past := rig.serve(caller.presenting(t, http.MethodGet,
		"/api/v2/agents/"+brokerTestSession+"/unsubscribe-requests?limit=1&offset=3", token, nil))
	if past.Code != http.StatusOK {
		t.Fatalf("past-end GET: status=%d body=%s", past.Code, past.Body.String())
	}
	if page := decodeBody[unsubscribeRequestPage](t, past); page.Total != 3 || len(page.Items) != 0 {
		t.Fatalf("past-end page = %+v, want total=3 and empty items", page)
	}
}
