//go:build testhooks

package routes_test

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var postWriteEventTypes = []string{
	"comment.created", "comment.edited", "comment.deleted", "comment.answered",
	"message.created", "message.edited", "message.deleted", "message.answered", "message.accepted",
	"message.withdrawn",
}

func appendFeedEvents(t *testing.T, database *store.Store, owner model.Event, types ...string) []model.Event {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the seed transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	broker := events.NewBroker()
	appended := make([]model.Event, 0, len(types))
	for index, kind := range types {
		event := owner
		event.Type = kind
		event.Actor = model.Actor{Kind: "session", ID: "seed-session-0123456789"}
		stored, err := model.DecodeEventPayload(kind, []byte(`{}`))
		if err != nil {
			t.Fatalf("decode %s event %d: %v", kind, index, err)
		}
		event.Payload = model.DecodedEventPayload(model.Event{Payload: stored})
		written, err := broker.Append(ctx, tx, event)
		if err != nil {
			t.Fatalf("append %s event %d: %v", kind, index, err)
		}
		appended = append(appended, written)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the seed transaction: %v", err)
	}
	return appended
}

func pagedEventsOf(appended ...model.Event) []apitest.PagedEvent {
	page := make([]apitest.PagedEvent, len(appended))
	for index, event := range appended {
		page[index] = apitest.PagedEvent{ID: event.ID, Seq: event.Seq, Type: event.Type}
	}
	return page
}

func TestTheEventFeedLeavesOutEachExcludedTypeAndKeepsTheRestInOrder(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "EXCL", "Excluded types", "A spec")
	var seeded []string
	for _, kind := range postWriteEventTypes {
		seeded = append(seeded, kind, "test.seeded")
	}
	appendFeedEvents(t, database, model.Event{IssueKey: new(issue.Key)}, seeded...)
	feed := "/api/v1/issues/" + issue.Key + "/events"

	whole := apitest.ReadFeed(t, handler, feed)
	for _, kind := range postWriteEventTypes {
		if !slices.ContainsFunc(whole, func(event apitest.PagedEvent) bool { return event.Type == kind }) {
			t.Fatalf("the whole feed holds no %s event; this case needs one of each: %+v", kind, whole)
		}
	}

	excludedSets := make([][]string, 0, len(postWriteEventTypes)+2)
	for _, kind := range postWriteEventTypes {
		excludedSets = append(excludedSets, []string{kind})
	}
	excludedSets = append(excludedSets, []string{"message.created", "comment.created"}, postWriteEventTypes)
	for _, excluded := range excludedSets {
		target := feed + "?exclude_types=" + strings.Join(excluded, ",")
		got := apitest.ReadFeed(t, handler, target)
		if want := apitest.WithoutTypes(whole, excluded...); !slices.Equal(got, want) {
			t.Errorf("GET %s answers\n\t%+v\nwant the whole feed less %v:\n\t%+v", target, got, excluded, want)
		}
	}

	unfiltered := apitest.DispatchRequest(t, handler, http.MethodGet, feed, nil, "alice")
	if unfiltered.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s, want 200", feed, unfiltered.Code, unfiltered.Body.String())
	}
	for _, blank := range []string{"?exclude_types=", "?exclude_types=%20"} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, feed+blank, nil, "alice")
		if response.Code != http.StatusOK || !bytes.Equal(response.Body.Bytes(), unfiltered.Body.Bytes()) {
			t.Errorf("GET %s%s: status=%d body=%s, want 200 and the whole feed's body %s",
				feed, blank, response.Code, response.Body.String(), unfiltered.Body.String())
		}
	}
}

func TestTheEventFeedExcludesTypesBeforeItCountsThePage(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	key := testserver.CreatePlainIssue(t, handler, "EXCLP")
	feed := "/api/v1/issues/" + key + "/events"
	opened := apitest.ReadFeed(t, handler, feed)
	if len(opened) != 1 || opened[0].Type != "issue.created" {
		t.Fatalf("a new issue's feed is %+v; this case needs its issue.created alone", opened)
	}

	seeded := appendFeedEvents(t, database, model.Event{IssueKey: new(key)},
		"test.seeded", "comment.created", "test.seeded", "comment.created", "test.seeded",
		"comment.created", "comment.created", "comment.created", "comment.created", "comment.created",
		"comment.created", "comment.created", "comment.created", "comment.created", "comment.created")
	first, second, third := seeded[0], seeded[2], seeded[4]
	newest := seeded[len(seeded)-1]

	for _, event := range apitest.ReadFeed(t, handler, feed+"?order=desc&limit=5") {
		if event.Type != "comment.created" {
			t.Fatalf("the newest five events hold %+v; this case needs five comments above the kept events", event)
		}
	}

	const both = "&exclude_types=comment.created,issue.created"
	for _, row := range []struct {
		query string
		want  []model.Event
	}{
		{"?order=desc&limit=5" + both, []model.Event{third, second, first}},
		{"?order=desc&limit=2" + both, []model.Event{third, second}},
		{fmt.Sprintf("?before=%d&limit=2", newest.Seq+1) + both, []model.Event{third, second}},
		{fmt.Sprintf("?before=%d&limit=1", third.Seq) + both, []model.Event{second}},
		{fmt.Sprintf("?before=%d&limit=2", second.Seq) + both, []model.Event{first}},
		{"?order=asc&limit=2" + both, []model.Event{first, second}},
		{fmt.Sprintf("?after=%d&limit=1", first.Seq) + both, []model.Event{second}},
		{fmt.Sprintf("?after=%d", second.Seq) + both, []model.Event{third}},
		{fmt.Sprintf("?after=%d", third.Seq) + both, []model.Event{}},
		{fmt.Sprintf("?ids=%d,%d,%d,%d", newest.ID, third.ID, seeded[1].ID, first.ID) + both, []model.Event{first, third}},
		{"?limit=4&exclude_types=comment.created", []model.Event{{ID: opened[0].ID, Seq: opened[0].Seq, Type: opened[0].Type}, first, second, third}},
	} {
		target := feed + row.query
		if got, want := apitest.ReadFeed(t, handler, target), pagedEventsOf(row.want...); !slices.Equal(got, want) {
			t.Errorf("GET %s answers\n\t%+v\nwant\n\t%+v", target, got, want)
		}
	}
}

func TestADocumentsEventFeedLeavesOutTheExcludedTypes(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateAdviceProject(t, handler, "EXCLA")
	document := apitest.UploadDocument(t, handler, "/api/v1/projects/EXCLA", "notes.md", "# Notes\n\nOne.\n")
	appendFeedEvents(t, database, model.Event{ArtifactID: new(document.Artifact.ID)},
		"comment.created", "test.seeded", "comment.edited", "comment.created", "test.seeded",
		"comment.created", "comment.created", "comment.created")
	feed := "/api/v1/artifacts/" + document.Artifact.ID + "/events"

	whole := apitest.ReadFeed(t, handler, feed)
	kept := apitest.WithoutTypes(whole, "comment.created")
	if len(kept) == len(whole) || len(kept) < 3 {
		t.Fatalf("the document's feed is %+v; this case needs comments and at least three other events", whole)
	}
	target := feed + "?exclude_types=comment.created"
	if got := apitest.ReadFeed(t, handler, target); !slices.Equal(got, kept) {
		t.Errorf("GET %s answers\n\t%+v\nwant the whole feed less its comments:\n\t%+v", target, got, kept)
	}
	newestKept := slices.Clone(kept)
	slices.Reverse(newestKept)
	target = feed + "?order=desc&limit=2&exclude_types=comment.created"
	if got, want := apitest.ReadFeed(t, handler, target), newestKept[:2]; !slices.Equal(got, want) {
		t.Errorf("GET %s answers\n\t%+v\nwant the two newest events that are no comment:\n\t%+v", target, got, want)
	}
}

func TestBothEventFeedsRefuseABadExcludeTypes(t *testing.T) {
	t.Parallel()
	if !slices.IsSorted(contracts.DispatchEventTypes) {
		t.Fatalf("contracts.DispatchEventTypes is not sorted: %v", contracts.DispatchEventTypes)
	}
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "EXCLB", "Bad excluded types", "A spec")
	apitest.CreateAdviceProject(t, handler, "EXCLC")
	document := apitest.UploadDocument(t, handler, "/api/v1/projects/EXCLC", "notes.md", "# Notes\n\nOne.\n")
	repeated := func(count int) string {
		return strings.TrimSuffix(strings.Repeat("comment.created,", count), ",")
	}
	for _, feed := range []string{
		"/api/v1/issues/" + issue.Key + "/events",
		"/api/v1/artifacts/" + document.Artifact.ID + "/events",
	} {
		for _, value := range []string{
			"not.a.kind",
			"comment.created,not.a.kind",
			"COMMENT.CREATED",
			"comment.created,,comment.edited",
			",comment.created",
			"comment.created,",
			"comment.created,%20",
			repeated(51),
		} {
			target := feed + "?exclude_types=" + value
			response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
			if response.Code != http.StatusBadRequest || apitest.ResponseCode(t, response) != "INVALID_QUERY" {
				t.Errorf("GET %s: status=%d body=%s, want 400 INVALID_QUERY", target, response.Code, response.Body.String())
			}
		}
		target := feed + "?exclude_types=" + repeated(50)
		if response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"); response.Code != http.StatusOK {
			t.Errorf("GET %s: status=%d body=%s, want 200", target, response.Code, response.Body.String())
		}
	}
}

func TestBothEventFeedsExcludeAnAccessGroupChange(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "EXCLG", "Excluded group changes", "A spec")
	apitest.CreateAdviceProject(t, handler, "EXCLH")
	document := apitest.UploadDocument(t, handler, "/api/v1/projects/EXCLH", "notes.md", "# Notes\n\nOne.\n")
	for _, feed := range []string{
		"/api/v1/issues/" + issue.Key + "/events",
		"/api/v1/artifacts/" + document.Artifact.ID + "/events",
	} {
		target := feed + "?exclude_types=access_group.changed"
		response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Errorf("GET %s: status=%d body=%s, want 200", target, response.Code, response.Body.String())
			continue
		}
		if got, whole := apitest.DecodeBody[[]apitest.PagedEvent](t, response), apitest.ReadFeed(t, handler, feed); !slices.Equal(got, whole) {
			t.Errorf("GET %s answers\n\t%+v\nwant the whole feed:\n\t%+v", target, got, whole)
		}
	}
}

func TestTheEventFeedsETagCoversItsExcludedTypes(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	_, _, feed := apitest.ListTargets(t, handler, "EXCLE", 3)
	etagOf := func(query string) string {
		t.Helper()
		return apitest.ListETagOf(t, testserver.ListRead(t, handler, feed+query, apitest.ListReadOptions{Trees: true}), "GET "+feed+query)
	}

	distinct := map[string]string{}
	for _, query := range []string{
		"",
		"?exclude_types=comment.created",
		"?exclude_types=issue.created",
		"?exclude_types=comment.created,issue.created",
	} {
		etag := etagOf(query)
		for earlier, held := range distinct {
			if held == etag {
				t.Errorf("GET %s%s answers the ETag of GET %s%s (%s): exclude_types is not in the validator",
					feed, query, feed, earlier, etag)
			}
		}
		distinct[query] = etag
	}

	set := distinct["?exclude_types=comment.created,issue.created"]
	for _, query := range []string{
		"?exclude_types=issue.created,comment.created",
		"?exclude_types=comment.created,comment.created,issue.created",
		"?exclude_types=%20issue.created%20,comment.created",
	} {
		if etag := etagOf(query); etag != set {
			t.Errorf("GET %s%s answers the ETag %s, want %s, the ETag of the same set spelled comment.created,issue.created",
				feed, query, etag, set)
		}
		target := feed + query
		apitest.RequireNotModified(t, testserver.ListRead(t, handler, target, apitest.ListReadOptions{Trees: true, Etag: set}), set,
			"GET "+target+" holding the ETag of the same set")
	}
	if etag := etagOf("?exclude_types="); etag != distinct[""] {
		t.Errorf("GET %s?exclude_types= answers the ETag %s, want the whole feed's %s", feed, etag, distinct[""])
	}

	target := feed + "?exclude_types=comment.created"
	crossed := testserver.ListRead(t, handler, target, apitest.ListReadOptions{Trees: true, Etag: distinct[""]})
	if crossed.Code != http.StatusOK {
		t.Fatalf("GET %s holding the whole feed's ETag: status=%d, want 200", target, crossed.Code)
	}
	for _, event := range apitest.DecodeBody[[]apitest.PagedEvent](t, crossed) {
		if event.Type == "comment.created" {
			t.Errorf("GET %s holding the whole feed's ETag answers a comment.created event: %+v", target, event)
		}
	}
}

func TestIssueHistoryCanReadAndExcludeAStoredTargetReconciliation(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "EXCLR", "Target reconciliation", "A spec")
	var reconciliation model.Event
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		var err error
		reconciliation, err = deps.Events.Append(t.Context(), tx, model.Event{
			IssueKey: &issue.Key, Type: "workflow.task.dependency_changed",
			Actor: model.Actor{Kind: "system", ID: "dispatch-outbox"}, Payload: model.WorkflowTaskDependencyChangedEventPayload{Pending: true},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	feed := "/api/v1/issues/" + issue.Key + "/events"
	response := apitest.DispatchRequest(t, handler, http.MethodGet, feed, nil, "alice")
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"type":"workflow.task.dependency_changed"`) || !strings.Contains(response.Body.String(), `"pending":true`) {
		t.Fatalf("history did not read stored target event %d: %d %s", reconciliation.ID, response.Code, response.Body.String())
	}
	response = apitest.DispatchRequest(t, handler, http.MethodGet, feed+"?exclude_types=workflow.task.dependency_changed", nil, "alice")
	if response.Code != http.StatusOK || strings.Contains(response.Body.String(), `"type":"workflow.task.dependency_changed"`) {
		t.Fatalf("history could not exclude its stored reconciliation: %d %s", response.Code, response.Body.String())
	}
}
