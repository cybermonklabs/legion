//go:build testhooks

package conversations_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchops/comments"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// TestAPageOutOfTheKeptCommentsIsTheOneReadByItsIds compares bytes, so that another order of the members is red as well.
func TestAPageOutOfTheKeptCommentsIsTheOneReadByItsIds(t *testing.T) {
	t.Parallel()
	f := newListedComments(t)
	served := f.rig.Served
	compare := func(when, query string) {
		t.Helper()
		address := f.address(query)
		response := apitest.DispatchRequest(t, f.rig.Handler, http.MethodGet, address, nil, "ana")
		if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("%s, GET %s: %d %q %s, want 200 as application/json", when, address, response.Code, response.Header().Get("Content-Type"), response.Body)
		}
		got := bytes.Clone(response.Body.Bytes())
		var page struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
			Total int     `json:"total"`
			Next  *string `json:"next"`
		}
		if err := json.Unmarshal(got, &page); err != nil {
			t.Fatal(err)
		}
		ids := make([]string, len(page.Items))
		for index, item := range page.Items {
			ids[index] = item.ID
		}
		ctx := testserver.WithAdmittedCaller(t, served, apitest.NewDispatchRequest(t, http.MethodGet, address, nil, "ana")).Context()
		posts, err := conversations.Of(served.Server).ReadPosts(ctx, api.ServerDepsForTest(served).Store.Pool, ids,
			conversations.PostParts{Deliveries: strings.Contains(query, "include=deliveries")})
		if err != nil {
			t.Fatal(err)
		}
		list := comments.CommentList{List: dispatchwire.List[displaymodel.CommentItem]{Items: make([]displaymodel.CommentItem, len(posts)), Total: page.Total, Next: page.Next}}
		for index, post := range posts {
			list.Items[index] = post.CommentItem
		}
		var want bytes.Buffer
		if err := json.NewEncoder(&want).Encode(list); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want.Bytes()) {
			t.Errorf("%s, GET %s answers\n\t%s\nwant the page as it is read by its ids\n\t%s", when, address, got, want.Bytes())
		}
	}
	for _, step := range []struct {
		when string
		do   func()
	}{
		{"before any read", func() {}},
		{"once the list was kept", func() {}},
		{"once a comment was written", func() { f.write(t, "a later one", "ben", map[string]any{"body": "It is <dry> & green."}) }},
		{"once a comment was edited", func() {
			apitest.AsOfWrite(t, f.rig.Handler, http.MethodPatch, "/api/v2/comments/"+f.ids["a later one"], map[string]any{"body": "It is dry."}, "ben")
		}},
	} {
		step.do()
		testserver.AwaitBackgroundWrites(t, served)
		for _, query := range []string{"", "&include=deliveries", "&limit=3", "&limit=3&include=deliveries", "&limit=0"} {
			compare(step.when, query)
		}
	}
	if f.keptItems() != 8 {
		t.Errorf("after these reads the server keeps %d items of %s, want its 8 comments", f.keptItems(), f.issue)
	}
}

// keptItems is how many comments of the issue the server keeps as items.
func (f *listedComments) keptItems() int {
	cache := f.rig.Served.CommentLists
	for key := range core.CommentListCacheItemsForTest(cache) {
		if key.Items && key.Owner == f.issue {
			return len(core.CommentListCacheGetForTest(cache, key).Rows)
		}
	}
	return 0
}

func TestASmallPageOfAListDoesNotMakeTheServerKeepIt(t *testing.T) {
	t.Parallel()
	f := newListedComments(t)
	for _, step := range []struct {
		page string
		kept int
	}{{"&limit=1", 0}, {"&limit=2", 7}} {
		if f.page(t, f.address(step.page)); f.keptItems() != step.kept {
			t.Fatalf("after a page of %s of its 7 comments the server keeps %d, want %d", step.page, f.keptItems(), step.kept)
		}
	}
	f.write(t, "a later one", "ben", map[string]any{"body": "It is dry."})
	testserver.AwaitBackgroundWrites(t, f.rig.Served)
	if f.page(t, f.address("&limit=1")); f.keptItems() != 8 {
		t.Errorf("a small page of a kept list left it at %d comments, want the 8 of the issue", f.keptItems())
	}
}
