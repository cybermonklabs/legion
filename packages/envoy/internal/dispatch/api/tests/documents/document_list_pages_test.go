//go:build testhooks

package documents_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type pagedDocumentList struct {
	target, narrower string
	offset           bool
}

type documentPage struct {
	Items []struct {
		Slug     string
		Number   int
		Markdown *string
	}
	Total  *int
	Limit  *int
	Offset *int
	Next   *string
}

func (page documentPage) names() []string {
	names := make([]string, 0, len(page.Items))
	for _, item := range page.Items {
		if item.Slug == "" {
			item.Slug = strconv.Itoa(item.Number)
		}
		names = append(names, item.Slug)
	}
	return names
}

func (world artifactsWorld) page(t *testing.T, target string) documentPage {
	t.Helper()
	answer := apitest.DispatchRequest(t, world.handler, http.MethodGet, target, nil, "alice")
	apitest.RequireTaken(t, "the page "+target, answer, http.StatusOK)
	return apitest.DecodeBody[documentPage](t, answer)
}

func (world artifactsWorld) follow(t *testing.T, target string) []string {
	t.Helper()
	var names []string
	for pages := 0; pages < 20; pages++ {
		page := world.page(t, target)
		names = append(names, page.names()...)
		if page.Next == nil {
			return names
		}
		target = *page.Next
	}
	t.Fatalf("the list names a next page after 20 pages: %q", names)
	return nil
}

func seedVersions(t *testing.T, database *store.Store, artifact string, first, last int) {
	t.Helper()
	apitest.SeedExec(t, database, "more versions", `
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
		select $1, n, 'x', 'text/plain', 1, 'sha-' || n, '[{"kind":"user","id":"alice"}]'::jsonb from generate_series($2::int, $3::int) n`,
		artifact, first, last)
}

func newPagedDocuments(t *testing.T) (artifactsWorld, []pagedDocumentList) {
	t.Helper()
	world := newArtifactsWorld(t)
	for _, name := range []string{"trace.txt", "core.txt"} {
		apitest.RequireTaken(t, name, apitest.MultipartRequest(t, world.handler, "/api/v2/agents/"+artifactsSession+"/artifacts",
			map[string]string{"name": name}, name, "text/plain", []byte(name), "alice"), http.StatusCreated)
	}
	seedVersions(t, world.database, world.photo, 2, 4)
	named := strings.Join([]string{world.photo, world.plan, world.guide, world.spec}, ",")
	return world, []pagedDocumentList{
		{target: "/api/v2/artifacts?issue=" + world.issue, narrower: "slug=plan-md"},
		{target: "/api/v2/artifacts?project=TEST", narrower: "issue_specs=false"},
		{target: "/api/v2/artifacts?agent=" + artifactsSession, narrower: "slug=log-txt"},
		{target: "/api/v2/artifacts?ids=" + named, narrower: "include_deleted=true"},
		{target: "/api/v2/issues/" + world.issue + "/artifacts", narrower: "include=text", offset: true},
		{target: "/api/v2/projects/TEST/artifacts", narrower: "issue=none", offset: true},
		{target: "/api/v2/agents/" + artifactsSession + "/artifacts", narrower: "sort=-created_at", offset: true},
		{target: "/api/v2/artifacts/" + world.photo + "/versions", narrower: "sort=-number", offset: true},
	}
}

func requireRefusal(t *testing.T, world artifactsWorld, target, code string) {
	t.Helper()
	answer := apitest.DispatchRequest(t, world.handler, http.MethodGet, target, nil, "alice")
	if got, text := testserver.RefusalOf(t, answer); answer.Code != http.StatusBadRequest || got != code {
		t.Errorf("GET %s: answered %d %s %q, want 400 %s", target, answer.Code, got, text, code)
	}
}

// Each list of documents names its next page by an address that a reader sends as it stands. Its token fits
// the list and the filters that made it, and takes another limit.
func TestTheNextPageOfAListOfDocumentsFitsTheQueryThatNamedIt(t *testing.T) {
	t.Parallel()
	world, lists := newPagedDocuments(t)
	tokenOf := func(next string) string {
		address, err := url.Parse(next)
		if err != nil {
			t.Fatal(err)
		}
		return address.Query().Get("page_token")
	}
	other := tokenOf(*world.page(t, "/api/v2/issues?limit=1").Next)
	for _, list := range lists {
		whole := world.page(t, list.target)
		if whole.Next != nil || len(whole.Items) < 3 || *whole.Total != len(whole.Items) {
			t.Fatalf("GET %s: answered %q of %d and the next page %v, want at least three rows and no next page", list.target, whole.names(), *whole.Total, whole.Next)
		}
		if read := world.follow(t, apitest.WithQuery(list.target, "limit=1")); !slices.Equal(read, whole.names()) {
			t.Errorf("GET %s: its pages of one row hold %q, want %q", list.target, read, whole.names())
		}
		first := world.page(t, apitest.WithQuery(list.target, "limit=1"))
		if first.Next == nil || !strings.HasPrefix(*first.Next, strings.SplitN(list.target, "?", 2)[0]+"?") || *first.Total != len(whole.Items) {
			t.Errorf("GET %s: its first page counts %d and names %v, want %d and an address of the same path", list.target, *first.Total, first.Next, len(whole.Items))
			continue
		}
		next := *first.Next
		if rest := world.page(t, strings.Replace(next, "limit=1", "limit=150", 1)); rest.Next != nil || !slices.Equal(rest.names(), whole.names()[1:]) {
			t.Errorf("GET %s: its next page with limit=150 holds %q, want %q and no next page", list.target, rest.names(), whole.names()[1:])
		}
		requireRefusal(t, world, apitest.WithQuery(next, list.narrower), "PAGE_TOKEN_FILTERS")
		requireRefusal(t, world, apitest.WithQuery(list.target, "page_token="+other), "PAGE_TOKEN_INVALID")
		requireRefusal(t, world, apitest.WithQuery(list.target, "page_token=no-token"), "PAGE_TOKEN_INVALID")
		if list.offset {
			requireRefusal(t, world, apitest.WithQuery(next, "offset=0"), "PAGE_TOKEN_OFFSET")
		} else {
			requireRefusal(t, world, apitest.WithQuery(next, "offset=0"), "QUERY_KEY_UNKNOWN")
			requireRefusal(t, world, apitest.WithQuery(list.target, "offset=0"), "QUERY_KEY_UNKNOWN")
		}
	}
}

// A token made by one owner's list is not a token of another owner's at the one address.
func TestTheNextPageOfOneOwnersDocumentsIsNoPageOfAnothers(t *testing.T) {
	t.Parallel()
	world, _ := newPagedDocuments(t)
	next, err := url.Parse(*world.page(t, "/api/v2/artifacts?project=TEST&limit=1").Next)
	if err != nil {
		t.Fatal(err)
	}
	token := "page_token=" + next.Query().Get("page_token")
	for _, owner := range []string{"issue=" + world.issue, "agent=" + artifactsSession, "ids=" + world.guide, "project=TEST&issue=none"} {
		requireRefusal(t, world, "/api/v2/artifacts?"+owner+"&"+token, "PAGE_TOKEN_FILTERS")
	}
}

func TestAListOfDocumentsCountsWithoutARow(t *testing.T) {
	t.Parallel()
	world, lists := newPagedDocuments(t)
	for _, list := range lists {
		whole := world.page(t, list.target)
		next := *world.page(t, apitest.WithQuery(list.target, "limit=1")).Next
		for _, target := range []string{apitest.WithQuery(list.target, "limit=0"), strings.Replace(next, "limit=1", "limit=0", 1)} {
			answer := apitest.DispatchRequest(t, world.handler, http.MethodGet, target, nil, "alice")
			apitest.RequireTaken(t, "the count of "+target, answer, http.StatusOK)
			if counted := apitest.DecodeBody[documentPage](t, answer); *counted.Total != len(whole.Items) ||
				!strings.Contains(answer.Body.String(), `"items":[]`) || !strings.Contains(answer.Body.String(), `"next":null`) {
				t.Errorf("GET %s: answered %s, want no item, no next page and the total %d", target, answer.Body.String(), len(whole.Items))
			}
		}
	}
}

// A reader that still counts by offset goes on as before, and may leave off at any page: its next names
// the page by its place and carries no offset.
func TestADocumentListReadByOffsetNamesItsNextPageByPlace(t *testing.T) {
	t.Parallel()
	world, lists := newPagedDocuments(t)
	for _, list := range lists {
		if !list.offset {
			continue
		}
		whole := world.page(t, list.target).names()
		second := world.page(t, apitest.WithQuery(list.target, "limit=1&offset=1"))
		if !slices.Equal(second.names(), whole[1:2]) || *second.Limit != 1 || *second.Offset != 1 || second.Next == nil || strings.Contains(*second.Next, "offset") {
			t.Errorf("GET %s by offset: answered %q, limit %d, offset %d and the next page %v, want %q, 1, 1 and a next page without offset",
				list.target, second.names(), *second.Limit, *second.Offset, second.Next, whole[1:2])
			continue
		}
		if rest := world.follow(t, *second.Next); !slices.Equal(rest, whole[2:]) {
			t.Errorf("GET %s: behind the page at offset 1 stand %q, want %q", list.target, rest, whole[2:])
		}
	}
}

func TestTheNewestVersionIsReadBySortAndLimitOne(t *testing.T) {
	t.Parallel()
	world, _ := newPagedDocuments(t)
	versions := "/api/v2/artifacts/" + world.photo + "/versions"
	newest := world.page(t, versions+"?sort=-number&limit=1")
	if !slices.Equal(newest.names(), []string{"4"}) || *newest.Total != 4 || *newest.Limit != 1 || *newest.Offset != 0 {
		t.Errorf("the newest version: answered %+v, want number 4 of 4", newest)
	}
	if down := world.follow(t, versions+"?sort=-number&limit=1"); !slices.Equal(down, []string{"4", "3", "2", "1"}) {
		t.Errorf("the versions from the newest down: %q, want 4, 3, 2, 1", down)
	}
}

func TestNamedArtifactsBeyondTheLimitAreReadPageByPage(t *testing.T) {
	t.Parallel()
	world, _ := newPagedDocuments(t)
	named := "/api/v2/artifacts?ids=" + strings.Join([]string{world.photo, world.plan, world.guide, world.spec}, ",")
	page := world.page(t, named+"&limit=3")
	if !slices.Equal(page.names(), []string{"spec", "plan-md", "guide-md"}) || *page.Total != 4 || page.Next == nil {
		t.Fatalf("four ids with limit=3: answered %q of %d and the next page %v, want three rows of 4 and a next page", page.names(), *page.Total, page.Next)
	}
	if rest := world.page(t, *page.Next); !slices.Equal(rest.names(), []string{"photo-png"}) || rest.Next != nil {
		t.Errorf("the page behind it: answered %q and the next page %v, want photo-png alone", rest.names(), rest.Next)
	}
	ids := make([]string, 256)
	for at := range ids {
		ids[at] = uuid.NewString()
	}
	for _, query := range []string{"", "&include=text", "&limit=1"} {
		if none := world.page(t, "/api/v2/artifacts?ids="+strings.Join(ids, ",")+query); *none.Total != 0 || none.Next != nil {
			t.Errorf("256 ids of nothing%s: answered %+v, want an empty list", query, none)
		}
	}
	requireRefusal(t, world, "/api/v2/artifacts?ids="+strings.Join(append(ids, world.guide), ","), "CAP_EXCEEDED")
}

// Each page of a list with include=text holds the texts of its own rows.
func TestEachPageOfAListOfTextsHoldsItsTexts(t *testing.T) {
	t.Parallel()
	world, _ := newPagedDocuments(t)
	target := "/api/v2/artifacts?project=TEST&reference=guide.md&include=text&limit=1"
	if page := world.page(t, target); page.Next != nil || len(page.Items) != 1 || page.Items[0].Markdown == nil {
		t.Errorf("GET %s: answered %+v, want the guide with its text and no next page", target, page)
	}
	target = "/api/v2/artifacts?issue=" + world.issue + "&include=text&limit=1"
	var texts []string
	for range 3 {
		page := world.page(t, target)
		if len(page.Items) != 1 {
			t.Fatalf("GET %s: answered %d rows, want one", target, len(page.Items))
		}
		if text := page.Items[0].Markdown; text != nil {
			texts = append(texts, *text)
		}
		if page.Next != nil {
			target = *page.Next
		}
	}
	if want := []string{"# Spec\n\nWhat it does.\n", "# Plan\n"}; !slices.Equal(texts, want) {
		t.Errorf("the pages hold the texts %q, want %q", texts, want)
	}
}

// Each page of a list at a past time shows its rows as they were then.
func TestThePagesOfAListOfDocumentsAtAPastTimeStandThere(t *testing.T) {
	t.Parallel()
	world, lists := newPagedDocuments(t)
	wanted := map[string][]string{}
	for _, list := range lists {
		if !strings.Contains(list.target, artifactsSession) {
			wanted[list.target] = world.page(t, list.target).names()
		}
	}
	cut := databaseTime(t, world.database)
	apitest.UploadDocument(t, world.handler, "/api/v1/projects/TEST", "later.md", "# Later\n")
	apitest.UploadDocument(t, world.handler, "/api/v1/issues/"+world.issue, "later.md", "# Later\n")
	testserver.AwaitSettledDocuments(t, world.database)
	apitest.MarkDeleted(t, world.database, world.plan, 1)
	seedVersions(t, world.database, world.photo, 5, 6)
	for target, names := range wanted {
		if now := world.follow(t, apitest.WithQuery(target, "limit=1")); slices.Equal(now, names) {
			t.Errorf("GET %s: the list is the same after the changes: %q", target, now)
		}
		if then := world.follow(t, apitest.WithQuery(target, "limit=1&as_of="+url.QueryEscape(cut))); !slices.Equal(then, names) {
			t.Errorf("GET %s at the cut: its pages hold %q, want %q", target, then, names)
		}
	}
}

// The rows of a page and its total are read at one moment: an artifact or a version that is stored between
// the two is in neither.
func TestAPageOfDocumentsAndItsTotalAreOfOneMoment(t *testing.T) {
	t.Parallel()
	for _, list := range []struct{ name, count string }{
		{"/api/v2/artifacts?issue=", "select count(*) from artifacts where"},
		{"/api/v2/artifacts/{id}/versions", "artifact_version_counts kept"},
	} {
		t.Run(list.name, func(t *testing.T) {
			t.Parallel()
			world, _ := newPagedDocuments(t)
			commits := storetest.NewCommitBetweenReads(list.count)
			reader, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: storetest.TracedStore(t, world.database, commits)})
			target := "/api/v2/artifacts?issue=" + world.issue
			if strings.HasSuffix(list.name, "/versions") {
				target = "/api/v2/artifacts/" + world.photo + "/versions"
			}
			commits.Arm(func() {
				seedVersions(t, world.database, world.photo, 5, 5)
				apitest.SeedExec(t, world.database, "a file", `
					insert into artifacts (project_key, issue_key, slug, name, kind, created_by)
					values ('TEST', $1, 'during-txt', 'during.txt', 'file', '{"kind":"user","id":"alice"}')`, world.issue)
			})
			read := func() (documentPage, *httptest.ResponseRecorder) {
				answer := apitest.DispatchRequest(t, reader, http.MethodGet, target, nil, "alice")
				apitest.RequireTaken(t, "the list", answer, http.StatusOK)
				return apitest.DecodeBody[documentPage](t, answer), answer
			}
			during, answer := read()
			if !commits.Fired() {
				t.Fatalf("GET %s ran no statement that holds %q", target, list.count)
			}
			if *during.Total != len(during.Items) {
				t.Errorf("GET %s while a row joins: answered %d rows and the total %d: %s", target, len(during.Items), *during.Total, answer.Body.String())
			}
			if after, _ := read(); *after.Total != *during.Total+1 || len(after.Items) != len(during.Items)+1 {
				t.Errorf("GET %s afterwards: answered %d rows of %d, want one more than %d", target, len(after.Items), *after.Total, *during.Total)
			}
		})
	}
}
