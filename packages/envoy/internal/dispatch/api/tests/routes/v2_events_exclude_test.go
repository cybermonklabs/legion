//go:build testhooks

package routes_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type pagedEventsV2 = core.PageForTest[apitest.PagedEvent]

func feedPageV2Of(t *testing.T, target string, response *httptest.ResponseRecorder) pagedEventsV2 {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s, want 200", target, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[pagedEventsV2](t, response)
}

func readFeedV2(t *testing.T, handler http.Handler, target string) pagedEventsV2 {
	t.Helper()
	return feedPageV2Of(t, target, apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"))
}

func TestTheV2EventFeedExcludesTypesBeforeItCountsThePageAndTheTotal(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	key := testserver.CreatePlainIssue(t, handler, "EXCLV")
	feed := "/api/v2/issues/" + key + "/events"
	opened := readFeedV2(t, handler, feed)
	if len(opened.Items) != 1 || opened.Items[0].Type != "issue.created" {
		t.Fatalf("a new issue's feed is %+v; this case needs its issue.created alone", opened)
	}
	created := model.Event{ID: opened.Items[0].ID, Seq: opened.Items[0].Seq, Type: opened.Items[0].Type}

	seeded := appendFeedEvents(t, database, model.Event{IssueKey: new(key)},
		"test.seeded", "comment.created", "test.seeded", "comment.created", "test.seeded",
		"comment.created", "comment.created", "comment.created", "comment.created", "comment.created")
	first, second, third := seeded[0], seeded[2], seeded[4]
	newest := seeded[len(seeded)-1]

	const both = "&exclude_types=comment.created,issue.created"
	for _, row := range []struct {
		query string
		want  []model.Event
		total int
	}{
		{"?sort=-seq&limit=5" + both, []model.Event{third, second, first}, 3},
		{"?sort=-seq&limit=2" + both, []model.Event{third, second}, 3},
		{"?sort=-seq&limit=2&offset=2" + both, []model.Event{first}, 3},
		{fmt.Sprintf("?before=%d&limit=2", newest.Seq+1) + both, []model.Event{third, second}, 3},
		{fmt.Sprintf("?before=%d&limit=1", third.Seq) + both, []model.Event{second}, 2},
		{"?sort=seq&limit=2" + both, []model.Event{first, second}, 3},
		{fmt.Sprintf("?after=%d&limit=1", first.Seq) + both, []model.Event{second}, 2},
		{fmt.Sprintf("?after=%d", third.Seq) + both, []model.Event{}, 0},
		{fmt.Sprintf("?ids=%d,%d,%d,%d", newest.ID, third.ID, seeded[1].ID, first.ID) + both, []model.Event{first, third}, 2},
		{"?limit=4&exclude_types=comment.created", []model.Event{created, first, second, third}, 4},
		{"?limit=4&exclude_types=comment.created&exclude_types=%20issue.created%20", []model.Event{first, second, third}, 3},
		{"?limit=2&exclude_types=", []model.Event{created, first}, 11},
		{"?limit=2&exclude_types=%20", []model.Event{created, first}, 11},
	} {
		target := feed + row.query
		got, want := readFeedV2(t, handler, target), pagedEventsOf(row.want...)
		if !slices.Equal(got.Items, want) || got.Total != row.total {
			t.Errorf("GET %s answers\n\t%+v\nwant the total %d and\n\t%+v", target, got, row.total, want)
		}
	}
}

func TestADocumentsV2EventFeedLeavesOutTheExcludedTypes(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateAdviceProject(t, handler, "EXCLW")
	document := apitest.UploadDocument(t, handler, "/api/v1/projects/EXCLW", "notes.md", "# Notes\n\nOne.\n")
	appendFeedEvents(t, database, model.Event{ArtifactID: new(document.Artifact.ID)},
		"comment.created", "test.seeded", "comment.edited", "comment.created", "test.seeded",
		"comment.created", "comment.created", "comment.created")
	feed := "/api/v2/artifacts/" + document.Artifact.ID + "/events"

	whole := readFeedV2(t, handler, feed)
	kept := apitest.WithoutTypes(whole.Items, "comment.created")
	if len(kept) == len(whole.Items) || len(kept) < 3 {
		t.Fatalf("the document's feed is %+v; this case needs comments and at least three other events", whole)
	}
	target := feed + "?exclude_types=comment.created"
	if got := readFeedV2(t, handler, target); !slices.Equal(got.Items, kept) || got.Total != len(kept) {
		t.Errorf("GET %s answers\n\t%+v\nwant the whole feed less its comments:\n\t%+v", target, got, kept)
	}
	newestKept := slices.Clone(kept)
	slices.Reverse(newestKept)
	target = feed + "?sort=-seq&limit=2&exclude_types=comment.created"
	if got, want := readFeedV2(t, handler, target), newestKept[:2]; !slices.Equal(got.Items, want) || got.Total != len(kept) {
		t.Errorf("GET %s answers\n\t%+v\nwant the two newest events that are no comment:\n\t%+v", target, got, want)
	}
}

func TestBothV2EventFeedsRefuseABadExcludeTypes(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "EXCLX", "Bad excluded types", "A spec")
	apitest.CreateAdviceProject(t, handler, "EXCLY")
	document := apitest.UploadDocument(t, handler, "/api/v1/projects/EXCLY", "notes.md", "# Notes\n\nOne.\n")
	repeated := func(count int) string {
		return strings.TrimSuffix(strings.Repeat("comment.created,", count), ",")
	}
	for _, feed := range []string{
		"/api/v2/issues/" + issue.Key + "/events",
		"/api/v2/artifacts/" + document.Artifact.ID + "/events",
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
			repeated(50) + "&exclude_types=comment.created",
		} {
			target := feed + "?exclude_types=" + value
			response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
			if response.Code != http.StatusBadRequest || apitest.ResponseCode(t, response) != "INVALID_QUERY" {
				t.Errorf("GET %s: status=%d body=%s, want 400 INVALID_QUERY", target, response.Code, response.Body.String())
			}
		}
		readFeedV2(t, handler, feed+"?exclude_types="+repeated(50))
	}
}

func TestTheV2EventFeedsETagCoversItsExcludedTypes(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	key, _, _ := apitest.ListTargets(t, handler, "EXCLZ", 3)
	feed := "/api/v2/issues/" + key + "/events"
	read := func(query, etag string) *httptest.ResponseRecorder {
		t.Helper()
		return testserver.ListRead(t, handler, feed+query, apitest.ListReadOptions{Trees: true, Etag: etag})
	}
	etagOf := func(query string) string {
		t.Helper()
		return apitest.ListETagOf(t, read(query, ""), "GET "+feed+query)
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
				t.Errorf("GET %s%s answers the ETag of GET %s%s (%s): exclude_types is not in the validator", feed, query, feed, earlier, etag)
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
		apitest.RequireNotModified(t, read(query, set), set, "GET "+feed+query+" holding the ETag of the same set")
	}
	if etag := etagOf("?exclude_types="); etag != distinct[""] {
		t.Errorf("GET %s?exclude_types= answers the ETag %s, want the whole feed's %s", feed, etag, distinct[""])
	}

	target := feed + "?exclude_types=comment.created"
	crossed := feedPageV2Of(t, target, read("?exclude_types=comment.created", distinct[""]))
	if kept := apitest.WithoutTypes(crossed.Items, "comment.created"); len(kept) != len(crossed.Items) || crossed.Total != len(kept) {
		t.Errorf("GET %s holding the whole feed's ETag answers %+v, want no comment.created event", target, crossed)
	}
}

func TestTheV2EventFeedWithExcludedTypesHidesAPrivateChildsEvents(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Lifetime: t.Context()})
	parent := rig.Issue(t, apitest.BrokerTestProject, "A parent every reader sees", nil)
	child := rig.Issue(t, apitest.PrivateTestProject, "A child in a private project", nil)
	for _, change := range []map[string]any{{"parent": parent}, {"status": "in_progress"}} {
		apitest.RequireTaken(t, "link the private child, then change its status",
			rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+child, change), http.StatusOK)
	}
	rig.MakePrivate(t)

	target := "/api/v2/issues/" + parent + "/events?exclude_types=issue.created"
	childEvents := func(page pagedEventsV2) int {
		return len(page.Items) - len(apitest.WithoutTypes(page.Items, contracts.DispatchChildEventTypes()...))
	}
	inside := feedPageV2Of(t, target, rig.AsPerson(t, http.MethodGet, target, nil))
	hidden := childEvents(inside)
	if hidden < 2 || inside.Total != len(inside.Items) {
		t.Fatalf("GET %s as a reader of the private project: %+v, want the child's added and status events, all in the total", target, inside)
	}
	response := rig.Send(t, apitest.ScopedToken, http.MethodGet, target, nil)
	outside := feedPageV2Of(t, target, response)
	if childEvents(outside) != 0 || outside.Total != inside.Total-hidden || strings.Contains(response.Body.String(), child) {
		t.Errorf("GET %s as a reader without the private project: %s, want the total %d and nothing of %s",
			target, response.Body.String(), inside.Total-hidden, child)
	}
}
