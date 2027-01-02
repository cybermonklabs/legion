//go:build testhooks

package conversations_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// listRefusals is what the list answers to each query that it refuses.
var listRefusals = map[string]struct {
	status int
	code   string
	names  string
}{
	"no issue":                        {http.StatusBadRequest, "INVALID_INPUT", "issue"},
	"an empty issue":                  {http.StatusBadRequest, "INVALID_INPUT", "issue"},
	"two issues":                      {http.StatusBadRequest, "INVALID_INPUT", "issue"},
	"an issue that does not exist":    {http.StatusNotFound, "ISSUE_NOT_FOUND", "RLST-999"},
	"what is no key of an issue":      {http.StatusNotFound, "ISSUE_NOT_FOUND", "the-quay"},
	"a limit past its bound":          {http.StatusBadRequest, "INVALID_INPUT", "limit"},
	"a limit below its bound":         {http.StatusBadRequest, "INVALID_INPUT", "limit"},
	"a limit that is no number":       {http.StatusBadRequest, "INVALID_INPUT", "limit"},
	"a page token that no page gave":  {http.StatusBadRequest, "PAGE_TOKEN_INVALID", "page_token"},
	"the page token of another issue": {http.StatusBadRequest, "PAGE_TOKEN_FILTERS", "page_token"},
	"an offset":                       {http.StatusBadRequest, "QUERY_KEY_UNKNOWN", "offset"},
	"a past time that is none":        {http.StatusBadRequest, "INVALID_AS_OF", "as_of"},
	"an author":                       {http.StatusBadRequest, "QUERY_KEY_UNKNOWN", "author"},
	"a part that no row has":          {http.StatusBadRequest, "INVALID_INPUT", "include"},
	"a document":                      {http.StatusBadRequest, "QUERY_KEY_UNKNOWN", "artifact"},
}

const listedCommentWhole = `{
	"id": "the edited one", "issue_key": "ISSUE", "artifact_id": null,
	"author": {"kind": "user", "id": "ana", "proven": true}, "body": "Which colour?", "question_document": "DOCUMENT", "anchor": null,
	"reply_to": null, "answers": null, "ask_id": null, "turn": null, "state": "resolved",
	"resolved_by": {"kind": "user", "id": "ben", "proven": true}, "resolved_at": "a time", "created_at": "a time", "edited_at": "a time",
	"deleted_at": null, "deleted_by": null, "words_revision": "a revision", "suggestion": null, "reply_block": null, "mentions": []
}`

type listedComments struct {
	rig             *testserver.AsOfRig
	issue, document string
	names           map[string]string
	ids             map[string]string
}

type listedPage struct {
	Items []map[string]any `json:"items"`
	Total int              `json:"total"`
	Next  *string          `json:"next"`
}

// newListedComments writes, in this order, a comment on the text of an issue's document, one of an agent and another agent's reply
// to it, one under a question, a reply to the first, one that is edited and resolved, and one that is deleted.
func newListedComments(t *testing.T) *listedComments {
	t.Helper()
	f := &listedComments{rig: testserver.NewAsOfRig(t), names: map[string]string{}, ids: map[string]string{}}
	handler := f.rig.Handler
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "RLST", "name": "Comments in a list"}, "ana")
	issue := apitest.AsOfIssue(t, handler, map[string]any{"project": "RLST", "title": "Comments are listed", "spec": "# Spec\n\nPaint the quay green.\n"})
	f.issue, f.document = issue.Key, issue.PrimaryArtifactID
	ask := testserver.CreatedID(t, apitest.AsOfSessionWrite(t, handler, http.MethodPost, "/api/v1/issues/"+f.issue+"/asks", map[string]any{"question": "Which green?"}))
	f.write(t, "on the text", "ana", map[string]any{"body": "Why green?", "anchor": map[string]any{"artifact": f.document, "quote": "green"}})
	f.say(t, "an agent's", apitest.AsOfListenerSession, map[string]any{"body": "The paint is ordered."})
	f.say(t, "an agent's reply", "session-of-the-shop", map[string]any{"body": "It is here.", "reply_to": f.ids["an agent's"]})
	f.write(t, "under the question", "ana", map[string]any{"body": "The dark one.", "ask_id": ask})
	f.write(t, "the reply", "ben", map[string]any{"body": "It was on sale.", "reply_to": f.ids["on the text"]})
	edited := "/api/v2/comments/" + f.write(t, "the edited one", "ana", map[string]any{"body": "Which color?"})
	apitest.AsOfWrite(t, handler, http.MethodPatch, edited, map[string]any{"body": "Which colour?"}, "ana")
	apitest.AsOfWrite(t, handler, http.MethodPut, edited+"/state", map[string]any{"state": "resolved"}, "ben")
	deleted := "/api/v2/comments/" + f.write(t, "the deleted one", "ben", map[string]any{"body": "Never mind."})
	apitest.AsOfWrite(t, handler, http.MethodDelete, deleted, nil, "ben")
	testserver.AwaitBackgroundWrites(t, f.rig.Served)
	return f
}

func (f *listedComments) write(t *testing.T, name, login string, body map[string]any) string {
	t.Helper()
	return f.hold(name, testserver.CreatedID(t, apitest.AsOfWrite(t, f.rig.Handler, http.MethodPost, "/api/v2/issues/"+f.issue+"/comments", body, login)))
}

func (f *listedComments) say(t *testing.T, name, session string, body map[string]any) {
	t.Helper()
	body["actor"] = map[string]any{"kind": "session", "id": session}
	f.hold(name, testserver.CreatedID(t, apitest.BearerRequest(t, f.rig.Handler, http.MethodPost, "/api/v2/issues/"+f.issue+"/comments", body)))
}

func (f *listedComments) hold(name, id string) string {
	f.names[id], f.ids[name] = name, id
	return id
}

func (f *listedComments) page(t *testing.T, address string) listedPage {
	t.Helper()
	response := apitest.DispatchRequest(t, f.rig.Handler, http.MethodGet, address, nil, "ana")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: %d %s, want 200", address, response.Code, response.Body)
	}
	return apitest.DecodeBody[listedPage](t, response)
}

func (f *listedComments) named(items []map[string]any) []string {
	names := make([]string, len(items))
	for index, item := range items {
		names[index] = f.names[fmt.Sprint(item["id"])]
	}
	return names
}

func (f *listedComments) address(query string) string {
	return "/api/v2/comments?issue=" + f.issue + query
}

// TestTheCommentListGivesTheCommentsOfAnIssueInTheOrderOfWriting reads the list whole, holds one row to its exact members, and
// compares each row with the one that GET /api/v1/issues/{key}/comments gives, the deleted comment among them.
func TestTheCommentListGivesTheCommentsOfAnIssueInTheOrderOfWriting(t *testing.T) {
	t.Parallel()
	f := newListedComments(t)
	page := f.page(t, f.address(""))
	want := []string{"on the text", "an agent's", "an agent's reply", "under the question", "the reply", "the edited one", "the deleted one"}
	if got := f.named(page.Items); !slices.Equal(got, want) || page.Total != len(want) || page.Next != nil {
		t.Fatalf("lists %q, %d in all, next %v, want %q and no next", got, page.Total, page.Next, want)
	}

	old := map[string]map[string]any{}
	for _, row := range apitest.DecodeBody[[]map[string]any](t, apitest.DispatchRequest(t, f.rig.Handler, http.MethodGet, "/api/v1/issues/"+f.issue+"/comments", nil, "ana")) {
		old[fmt.Sprint(row["id"])] = row
	}
	if len(old) != len(want) {
		t.Errorf("the older address lists %d comments, want %d", len(old), len(want))
	}
	for index, item := range page.Items {
		shared := 0
		for name, value := range item {
			before, held := old[fmt.Sprint(item["id"])][name]
			if !held || name == "mentions" {
				continue
			}
			shared++
			if !reflect.DeepEqual(value, before) {
				t.Errorf("%s of %q is %v, want %v as the older address gives it", name, want[index], value, before)
			}
		}
		if shared < 15 {
			t.Errorf("%q has %d members of the older address, want 15 or more: %v", want[index], shared, item)
		}
	}
	deleted := page.Items[len(want)-1]
	if deleted["body"] != "" || deleted["deleted_at"] == nil || !reflect.DeepEqual(deleted["deleted_by"], map[string]any{"kind": "user", "id": "ben", "proven": true}) {
		t.Errorf("the deleted comment is %v, want no text, and who deleted it and when", deleted)
	}

	edited := page.Items[len(want)-2]
	edited["id"] = f.names[fmt.Sprint(edited["id"])]
	for name, said := range map[string]string{"resolved_at": "a time", "created_at": "a time", "edited_at": "a time", "words_revision": "a revision"} {
		if edited[name] != nil && edited[name] != "" {
			edited[name] = said
		}
	}
	var whole map[string]any
	if err := json.Unmarshal([]byte(strings.NewReplacer("ISSUE", f.issue, "DOCUMENT", f.document).Replace(listedCommentWhole)), &whole); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(edited, whole) {
		t.Errorf("a whole row is %v, want %v", edited, whole)
	}
}

// TestTheCommentListGivesTheTreeOfATextToWhoAsksForIt: a reader that draws the text sends the header, and no other reader gets the tree.
func TestTheCommentListGivesTheTreeOfATextToWhoAsksForIt(t *testing.T) {
	t.Parallel()
	f := newListedComments(t)
	for value, wants := range map[string]bool{"": false, "1": true} {
		request := apitest.NewDispatchRequest(t, http.MethodGet, f.address("&limit=1"), nil, "ana")
		if value != "" {
			request.Header.Set("Dispatch-Trees", value)
		}
		response := f.rig.Serve(request)
		apitest.RequireTaken(t, "the list with the header "+value, response, http.StatusOK)
		if tree := apitest.DecodeBody[listedPage](t, response).Items[0]["body_tree"]; (tree != nil) != wants {
			t.Errorf("with the header %q the tree is %v, want one: %t", value, tree, wants)
		}
	}
}

// TestTheCommentListPagesByTheAddressItGives follows next from the first page to the last, while a comment is written and another
// is deleted. Each page counts the whole list, and a page of no comment gives the count alone.
func TestTheCommentListPagesByTheAddressItGives(t *testing.T) {
	t.Parallel()
	f := newListedComments(t)
	got, address := []string{}, f.address("&limit=3")
	for pages, totals := 0, []int{7, 8, 8}; address != ""; pages++ {
		if pages == len(totals) {
			t.Fatalf("the list does not end after %d pages: %q", pages, got)
		}
		page := f.page(t, address)
		if page.Total != totals[pages] {
			t.Errorf("page %d counts %d comments, want %d", pages+1, page.Total, totals[pages])
		}
		got, address = append(got, f.named(page.Items)...), ""
		if page.Next != nil {
			address = *page.Next
		}
		if pages == 0 {
			f.write(t, "written meanwhile", "ana", map[string]any{"body": "And one more."})
			apitest.AsOfWrite(t, f.rig.Handler, http.MethodDelete, "/api/v2/comments/"+f.ids["on the text"], nil, "ana")
		}
	}
	want := []string{"on the text", "an agent's", "an agent's reply", "under the question", "the reply", "the edited one", "the deleted one", "written meanwhile"}
	if !slices.Equal(got, want) {
		t.Errorf("the pages give %q, want %q", got, want)
	}
	if none := f.page(t, f.address("&limit=0")); none.Items == nil || len(none.Items) != 0 || none.Total != 8 || none.Next != nil {
		t.Errorf("a page of no comment is %+v, want an empty list, the count 8 and no next", none)
	}
	if whole := f.page(t, f.address("&limit=8")); len(whole.Items) != 8 || whole.Next != nil {
		t.Errorf("a page that holds the whole list has %d comments and the next %v, want 8 and none", len(whole.Items), whole.Next)
	}
}

// TestTheCommentListGivesALongListOnOnePage: a reader that wants the whole list asks for the largest page, and gets the list with one
// request where it has no more comments than that.
func TestTheCommentListGivesALongListOnOnePage(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.FileIssue(t, handler)
	written := make([]string, 201)
	for index := range written {
		written[index] = testserver.CreatedID(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/comments", map[string]any{"body": "One of many."}, "alice"))
	}
	page := apitest.DecodeBody[listedPage](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/comments?issue="+issue+"&limit=5000", nil, "alice"))
	got := make([]string, len(page.Items))
	for index, item := range page.Items {
		got[index] = fmt.Sprint(item["id"])
	}
	if !slices.Equal(got, written) || page.Total != len(written) || page.Next != nil {
		t.Errorf("the largest page has %d comments of %d, and the next %v, want the %d written in their order and no next", len(got), page.Total, page.Next, len(written))
	}
}

// TestAnIssueWithoutAnyCommentHasAnEmptyList: the list is no error and no null.
func TestAnIssueWithoutAnyCommentHasAnEmptyList(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.FileIssue(t, handler)
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/comments?issue="+issue, nil, "alice")
	if want := `{"items":[],"total":0,"next":null}` + "\n"; response.Code != http.StatusOK || response.Body.String() != want {
		t.Errorf("the list of an issue with no comment: %d %s, want 200 %s", response.Code, response.Body, want)
	}
}

// TestTheCommentListRefusesWhatItCannotAnswer sends each query that the list refuses.
func TestTheCommentListRefusesWhatItCannotAnswer(t *testing.T) {
	t.Parallel()
	f := newListedComments(t)
	other := apitest.AsOfIssue(t, f.rig.Handler, map[string]any{"project": "RLST", "title": "Another issue"}).Key
	first := f.page(t, f.address("&limit=2"))
	if first.Next == nil {
		t.Fatal("the first of several pages gives no next")
	}
	next, err := url.Parse(*first.Next)
	if err != nil {
		t.Fatal(err)
	}
	asked := map[string]string{
		"no issue":                        "limit=2",
		"an empty issue":                  "issue=",
		"two issues":                      "issue=" + f.issue + "&issue=" + other,
		"an issue that does not exist":    "issue=RLST-999",
		"what is no key of an issue":      "issue=the-quay",
		"a limit past its bound":          "issue=" + f.issue + "&limit=5001",
		"a limit below its bound":         "issue=" + f.issue + "&limit=-1",
		"a limit that is no number":       "issue=" + f.issue + "&limit=few",
		"a page token that no page gave":  "issue=" + f.issue + "&page_token=none",
		"the page token of another issue": "issue=" + other + "&limit=2&page_token=" + url.QueryEscape(next.Query().Get("page_token")),
		"an offset":                       "issue=" + f.issue + "&offset=2",
		"a past time that is none":        "issue=" + f.issue + "&as_of=yesterday",
		"an author":                       "issue=" + f.issue + "&author=ana",
		"a part that no row has":          "issue=" + f.issue + "&include=history",
		"a document":                      "issue=" + f.issue + "&artifact=" + f.document,
	}
	for name, want := range listRefusals {
		t.Run(name, func(t *testing.T) {
			query, sent := asked[name]
			if !sent {
				t.Fatal("the test sends no such query")
			}
			response := apitest.DispatchRequest(t, f.rig.Handler, http.MethodGet, "/api/v2/comments?"+query, nil, "ana")
			if code, text := testserver.RefusalOf(t, response); response.Code != want.status || code != want.code || !strings.Contains(response.Body.String(), want.names) {
				t.Errorf("?%s: %d %s %q, want %d %s and the name %q", query, response.Code, code, text, want.status, want.code, want.names)
			}
		})
	}
}

// TestTheLegionDaemonsCommentsStandInTheList: a comment that a program wrote for its issue is a comment as any other.
func TestTheLegionDaemonsCommentsStandInTheList(t *testing.T) {
	t.Parallel()
	f := newListedComments(t)
	f.say(t, "the daemon's", core.LegionDaemonSessionOf(f.issue), map[string]any{"body": "The worker stopped."})
	if names := f.named(f.page(t, f.address("")).Items); names[len(names)-1] != "the daemon's" {
		t.Errorf("the list ends with %q, want the daemon's comment", names[len(names)-1])
	}
}

// TestTheCommentListHoldsTheMessagesOfAnIssue: each message that GET /api/v2/issues/{key}/messages gives, a first one and a reply,
// stands in the list with its id and its text, in its place by the time of writing.
func TestTheCommentListHoldsTheMessagesOfAnIssue(t *testing.T) {
	t.Parallel()
	f := newListedComments(t)
	messages := "/api/v2/issues/" + f.issue + "/messages"
	send := func(name string, body map[string]any) {
		t.Helper()
		f.hold(name, testserver.CreatedID(t, apitest.AsOfWrite(t, f.rig.Handler, http.MethodPost, messages, body, "ana")))
	}
	send("a message", map[string]any{"body": "Is it dry?", "target": "session:" + apitest.AsOfListenerSession, "delivery": "btw"})
	f.write(t, "written between", "ben", map[string]any{"body": "Not before noon."})
	send("its answer", map[string]any{"body": "It is dry now.", "in_reply_to": f.ids["a message"]})
	type message struct {
		ID      string    `json:"id"`
		Body    string    `json:"body"`
		Replies []message `json:"replies"`
	}
	threads := apitest.DecodeBody[struct {
		Items []message `json:"items"`
	}](t, apitest.DispatchRequest(t, f.rig.Handler, http.MethodGet, messages, nil, "ana")).Items
	if len(threads) != 1 || len(threads[0].Replies) != 1 {
		t.Fatalf("the messages of the issue: %+v, want one thread with one reply", threads)
	}
	page := f.page(t, f.address(""))
	if names := f.named(page.Items); !slices.Equal(names[len(names)-3:], []string{"a message", "written between", "its answer"}) {
		t.Errorf("the list ends with %q, want the message, the comment written after it, and the answer", names)
	}
	for _, sent := range []message{threads[0], threads[0].Replies[0]} {
		if index := slices.IndexFunc(page.Items, func(item map[string]any) bool { return item["id"] == sent.ID }); index < 0 || page.Items[index]["body"] != sent.Body {
			t.Errorf("the message %s with the text %q does not stand in the list", sent.ID, sent.Body)
		}
	}
}
