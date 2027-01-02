//go:build testhooks

package conversations_test

import (
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// byID are the rows of the whole list of the issue, each with its deliveries.
func (f *listedComments) byID(t *testing.T) map[string]map[string]any {
	t.Helper()
	rows := map[string]map[string]any{}
	for _, item := range f.page(t, f.address("&include=deliveries&limit=5000")).Items {
		rows[fmt.Sprint(item["id"])] = item
	}
	return rows
}

// requireThreads holds items to threads, each as the name of its first comment and those of its replies, and each comment to the row
// that the whole list of the issue has for it.
func (f *listedComments) requireThreads(t *testing.T, how string, items []map[string]any, rows map[string]map[string]any, threads ...[]string) {
	t.Helper()
	got := [][]string{}
	for _, item := range items {
		replies, given := item["replies"].([]any)
		if !given {
			t.Errorf("%s: %q has the replies %v, want a list", how, f.names[fmt.Sprint(item["id"])], item["replies"])
		}
		delete(item, "replies")
		thread := []map[string]any{item}
		for _, reply := range replies {
			thread = append(thread, reply.(map[string]any))
		}
		for _, comment := range thread {
			if want := rows[fmt.Sprint(comment["id"])]; !reflect.DeepEqual(comment, want) {
				t.Errorf("%s: a comment of a thread is\n%v\nwant its row in the whole list\n%v", how, comment, want)
			}
		}
		got = append(got, f.named(thread))
	}
	if !reflect.DeepEqual(got, threads) {
		t.Errorf("%s: the threads are %q, want %q", how, got, threads)
	}
}

// TestTheCommentListGivesWholeThreads: with reply_to=none a row is the first comment of a thread, and include=replies puts each comment
// below it into the row, the replies to a reply among them, with its deliveries where they are asked for.
func TestTheCommentListGivesWholeThreads(t *testing.T) {
	t.Parallel()
	f := newListedComments(t)
	f.deliver(t)
	f.write(t, "the delivered reply", "ben", map[string]any{"body": "See this.", "reply_to": f.ids["the reply"], "mentions": []map[string]any{{"target": "session:" + apitest.AsOfListenerSession}}, "delivery": "btw"})
	testserver.AwaitBackgroundWrites(t, f.rig.Served)
	threads := [][]string{
		{"on the text", "the reply", "the delivered reply"}, {"an agent's", "an agent's reply"}, {"under the question"}, {"the edited one"}, {"the deleted one"}, {"the delivered one"},
	}
	rows := f.byID(t)
	page := f.page(t, f.address("&reply_to=none&include=replies,deliveries"))
	if page.Total != len(threads) || page.Next != nil {
		t.Errorf("the list counts %d threads, with the next %v, want %d and none", page.Total, page.Next, len(threads))
	}
	f.requireThreads(t, "the whole list", page.Items, rows, threads...)

	paged := []map[string]any{}
	for address := f.address("&reply_to=none&include=replies,deliveries&sort=-created_at&limit=4"); address != ""; {
		page := f.page(t, address)
		if address = ""; page.Next != nil {
			address = *page.Next
		}
		paged = append(paged, page.Items...)
	}
	slices.Reverse(threads)
	f.requireThreads(t, "the newest first", paged, rows, threads...)

	alone := f.page(t, f.address("&reply_to=none"))
	for _, item := range alone.Items {
		if _, given := item["replies"]; given {
			t.Errorf("%q has replies that nobody asked for", f.names[fmt.Sprint(item["id"])])
		}
	}
	slices.Reverse(threads)
	first := make([]string, len(threads))
	for index, thread := range threads {
		first[index] = thread[0]
	}
	if got := f.named(alone.Items); !slices.Equal(got, first) || alone.Total != len(first) {
		t.Errorf("the first comments are %q, %d in all, want %q", got, alone.Total, first)
	}
}

// TestTheCommentListGivesTheNewestFirst reads the list backwards, page after page, while a comment is written: it is in front of the
// page that the reader has, so no page holds it, and none of the others comes twice.
func TestTheCommentListGivesTheNewestFirst(t *testing.T) {
	t.Parallel()
	f := newListedComments(t)
	want := []string{"the deleted one", "the edited one", "the reply", "under the question", "an agent's reply", "an agent's", "on the text"}
	got := []string{}
	for address, pages := f.address("&sort=-created_at&limit=3"), 0; address != ""; pages++ {
		page := f.page(t, address)
		if pages == 0 {
			f.write(t, "written meanwhile", "ana", map[string]any{"body": "And one more."})
		}
		got, address = append(got, f.named(page.Items)...), ""
		if page.Next != nil {
			address = *page.Next
		}
		if pages > len(want) {
			t.Fatalf("the list does not end: %q", got)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("the pages give %q, want %q", got, want)
	}
	if newest := f.named(f.page(t, f.address("&sort=-created_at&limit=1")).Items); !slices.Equal(newest, []string{"written meanwhile"}) {
		t.Errorf("the newest comment is %q, want the one written last", newest)
	}
}

// TestTheCommentListOfADocumentHoldsItsComments: of a document of a project each comment, as GET /api/v1/artifacts/{id}/comments gives
// them, also once it is deleted, and of a document of an issue the threads that begin at its text with their replies, and no other comment
// of the issue.
func TestTheCommentListOfADocumentHoldsItsComments(t *testing.T) {
	t.Parallel()
	f := newListedComments(t)
	rows := f.byID(t)
	onTheText := "/api/v2/comments?artifact=" + f.document
	page := f.page(t, onTheText+"&include=deliveries")
	if got, want := f.named(page.Items), []string{"on the text", "the reply"}; !slices.Equal(got, want) || page.Total != len(want) || page.Next != nil {
		t.Errorf("the list of an issue's document: %q, %d in all, next %v, want %q and no next", got, page.Total, page.Next, want)
	}
	for _, item := range page.Items {
		if want := rows[fmt.Sprint(item["id"])]; !reflect.DeepEqual(item, want) {
			t.Errorf("a row of the document's list is\n%v\nwant the one of the issue's list\n%v", item, want)
		}
	}
	f.requireThreads(t, "the threads of an issue's document", f.page(t, onTheText+"&reply_to=none&include=replies,deliveries").Items, rows, []string{"on the text", "the reply"})

	handler := f.rig.Handler
	document := apitest.DecodeBody[apitest.Uploaded](t, apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/projects/RLST/artifacts",
		map[string]any{"name": "colours.md", "content": "# Colours\n\nGreen.\n"}, "ana")).Artifact.ID
	written := []string{}
	for _, body := range []map[string]any{{"body": "Dark green?"}, {"body": "Yes."}} {
		if len(written) > 0 {
			body["reply_to"] = written[0]
		}
		written = append(written, testserver.CreatedID(t, apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/"+document+"/comments", body, "ana")))
	}
	testserver.AwaitBackgroundWrites(t, f.rig.Served)
	ofProject := "/api/v2/comments?artifact=" + document
	page = f.page(t, ofProject+"&limit=1")
	if len(page.Items) != 1 || page.Items[0]["id"] != written[0] || page.Total != 2 || page.Next == nil {
		t.Fatalf("the first page of a project's document: %+v, want %s alone of 2, and a next", page, written[0])
	}
	if page = f.page(t, *page.Next); len(page.Items) != 1 || page.Items[0]["id"] != written[1] || page.Next != nil {
		t.Errorf("the last page of a project's document: %+v, want %s alone and no next", page, written[1])
	}
	if page = f.page(t, ofProject+"&reply_to=none"); len(page.Items) != 1 || page.Items[0]["id"] != written[0] || page.Total != 1 {
		t.Errorf("the threads of a project's document: %+v, want the one of %s", page, written[0])
	}
	older := apitest.DecodeBody[[]map[string]any](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+document+"/comments", nil, "ana"))
	if len(older) != len(written) || older[0]["id"] != written[0] || older[1]["id"] != written[1] {
		t.Errorf("the older address gives %v for a project's document, want %v as the list", older, written)
	}

	sketch := apitest.DecodeBody[apitest.Uploaded](t, apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+f.issue+"/artifacts",
		map[string]any{"name": "sketch.md", "content": "# Sketch\n\nA red door.\n"}, "ana")).Artifact.ID
	f.write(t, "on the sketch", "ana", map[string]any{"body": "Why red?", "anchor": map[string]any{"artifact": sketch, "quote": "red"}})
	testserver.AwaitBackgroundWrites(t, f.rig.Served)
	apitest.MarkDeleted(t, f.rig.Database, sketch, 1)
	if got := f.named(f.page(t, "/api/v2/comments?artifact="+sketch).Items); !slices.Equal(got, []string{"on the sketch"}) {
		t.Errorf("the comments of a deleted document are %q, want the one on its text", got)
	}
}

// TestThePastListOfADocumentAndOfThreadsIsTheIssuesList compares each comment that these lists give at a past time with its row in the
// list of the issue at that time. They name a member absent, of a row or of its replies, only where the issue's list names it.
func TestThePastListOfADocumentAndOfThreadsIsTheIssuesList(t *testing.T) {
	t.Parallel()
	f := newListedComments(t)
	f.rig.Settle(t)
	cut := f.rig.Cut(t)
	apitest.AwaitDatabasePast(t, f.rig.Database, cut.Time())
	apitest.AsOfWrite(t, f.rig.Handler, http.MethodPatch, "/api/v2/comments/"+f.ids["on the text"], map[string]any{"body": "Why not blue?"}, "ana")
	apitest.AsOfWrite(t, f.rig.Handler, http.MethodDelete, "/api/v2/comments/"+f.ids["the reply"], nil, "ben")
	f.write(t, "a later reply", "ana", map[string]any{"body": "It was not.", "reply_to": f.ids["on the text"]})
	f.rig.Settle(t)
	for how, read := range f.pastReadings(t, cut) {
		rows := map[string]map[string]any{}
		whole := read(f.address("&include=deliveries"))
		for _, item := range decodedPast(t, whole)["items"].([]any) {
			row := item.(map[string]any)
			rows[fmt.Sprint(row["id"])] = row
		}
		for _, address := range []string{
			"/api/v2/comments?artifact=" + f.document + "&reply_to=none&include=replies,deliveries", f.address("&reply_to=none&include=replies,deliveries"), "/api/v2/comments?artifact=" + f.document + "&include=deliveries",
		} {
			answer := read(address)
			if answer.Status != http.StatusOK || answer.Header.Get(contracts.DispatchAsOfHeader) != cut.String() {
				t.Errorf("%s: GET %s answers %d as of %q, want 200 as of %s", how, address, answer.Status, answer.Header.Get(contracts.DispatchAsOfHeader), cut)
				continue
			}
			given, replied := []string{}, false
			hold := func(comment map[string]any) {
				id := fmt.Sprint(comment["id"])
				given = append(given, f.names[id])
				if !reflect.DeepEqual(comment, rows[id]) {
					t.Errorf("%s: GET %s gives\n%v\nwant the row of the issue's list\n%v", how, address, comment, rows[id])
				}
			}
			for _, item := range decodedPast(t, answer)["items"].([]any) {
				row := item.(map[string]any)
				replies, _ := row["replies"].([]any)
				delete(row, "replies")
				hold(row)
				for _, reply := range replies {
					replied = true
					hold(reply.(map[string]any))
				}
			}
			absent, ofTheIssue := absentMembers(answer), absentMembers(whole)
			for _, member := range absent {
				if !slices.Contains(ofTheIssue, strings.Replace(member, "/replies/*", "", 1)) {
					t.Errorf("%s: GET %s names %s absent, and the issue's list names %q", how, address, member, ofTheIssue)
				}
			}
			if !slices.Contains(absent, "/items/*/words_revision") || slices.Contains(absent, "/items/*/replies/*/words_revision") != replied {
				t.Errorf("%s: GET %s names %q absent, want the words_revision of each row, and of each reply where there are any: %t", how, address, absent, replied)
			}
			if !slices.Contains(given, "on the text") || !slices.Contains(given, "the reply") || slices.Contains(given, "a later reply") {
				t.Errorf("%s: GET %s gives %q, want the thread on the text as it was then", how, address, given)
			}
		}
	}
}

// TestTheLargestPageOfThreadsIsWhole: limit counts the threads alone. Each one comes with every reply and every delivery, however many
// comments the page then holds.
func TestTheLargestPageOfThreadsIsWhole(t *testing.T) {
	t.Parallel()
	const threads, largest = 5001, 5000
	rig := testserver.NewAsOfRig(t)
	apitest.AsOfWrite(t, rig.Handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "RLST", "name": "Comments in a list"}, "ana")
	issue := apitest.AsOfIssue(t, rig.Handler, map[string]any{"project": "RLST", "title": "An issue of many threads"}).Key
	apitest.SeedExec(t, rig.Database, "no triggers", `alter table comments disable trigger user; alter table comment_deliveries disable trigger user`)
	apitest.SeedExec(t, rig.Database, "threads", `insert into comments (issue_key, author, body, created_at)
		select $1, '{"kind": "user", "id": "ana"}', 'Thread ' || n, now() - interval '9 days' + n * interval '1 second' from generate_series(1, $2::int) n`, issue, threads)
	apitest.SeedExec(t, rig.Database, "replies", `insert into comments (issue_key, author, body, reply_to, created_at)
		select $1, '{"kind": "user", "id": "ben"}', 'Reply to ' || first.body, first.id, first.created_at + interval '1 day' from comments first where first.issue_key = $1`, issue)
	apitest.SeedExec(t, rig.Database, "deliveries", `insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, created_at)
		select id, 'session:a', attempt, 'btw', 'a', 'sent', created_at from comments cross join generate_series(1, 2) attempt where issue_key = $1`, issue)
	apitest.SeedExec(t, rig.Database, "the statistics", `analyze`)
	address := "/api/v2/comments?issue=" + issue + "&reply_to=none&include=replies,deliveries&limit=" + strconv.Itoa(largest)
	attempts := func(comment map[string]any) int {
		deliveries, _ := comment["deliveries"].([]any)
		if len(deliveries) != 1 {
			return 0
		}
		return len(deliveries[0].(map[string]any)["attempts"].([]any))
	}
	read := 0
	for _, rows := range []int{largest, threads - largest} {
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, address, nil, "ana")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", address, response.Code, apitest.AbbreviateAnswer(response.Body.Bytes()))
		}
		page := apitest.DecodeBody[listedPage](t, response)
		if len(page.Items) != rows || page.Total != threads || (page.Next != nil) != (read == 0) {
			t.Fatalf("a page has %d threads of %d and the next %v, want %d of %d", len(page.Items), page.Total, page.Next, rows, threads)
		}
		for _, item := range page.Items {
			read++
			text := "Thread " + strconv.Itoa(read)
			replies, _ := item["replies"].([]any)
			if item["body"] != text || len(replies) != 1 || replies[0].(map[string]any)["body"] != "Reply to "+text || attempts(item) != 2 || attempts(replies[0].(map[string]any)) != 2 {
				t.Fatalf("row %d is %v, want %q with its one reply and both tries of each", read, item, text)
			}
		}
		if page.Next != nil {
			address = *page.Next
		}
	}
}

// TestTheCommentListReadsCommentsByTheirIDs: each comment that the reader may read comes once, in the order of writing. An id that is no
// id, that no comment has or that the reader may not read is left out, and total does not count it.
func TestTheCommentListReadsCommentsByTheirIDs(t *testing.T) {
	t.Parallel()
	f := newListedComments(t)
	rows := f.byID(t)
	apitest.AsOfWrite(t, f.rig.Handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "HIDE", "name": "A project of few"}, "ben")
	secret := apitest.AsOfIssue(t, f.rig.Handler, map[string]any{"project": "HIDE", "title": "A secret"}).Key
	hidden := testserver.CreatedID(t, apitest.AsOfWrite(t, f.rig.Handler, http.MethodPost, "/api/v2/issues/"+secret+"/comments", map[string]any{"body": "Not for ana."}, "ben"))
	testserver.AwaitBackgroundWrites(t, f.rig.Served)
	testserver.MakeProjectPrivateFor(t, f.rig.Database, f.rig.Deps, "HIDE", "ben")
	named := strings.Join([]string{f.ids["the reply"], "the-quay", f.ids["on the text"], hidden, "00000000-0000-4000-8000-000000000000", f.ids["the reply"], f.ids["the deleted one"]}, ",")
	page := f.page(t, "/api/v2/comments?include=deliveries&ids="+named)
	if got, want := f.named(page.Items), []string{"on the text", "the reply", "the deleted one"}; !slices.Equal(got, want) || page.Total != len(want) || page.Next != nil {
		t.Errorf("the comments of these ids are %q, %d in all, next %v, want %q and no next", got, page.Total, page.Next, want)
	}
	for _, item := range page.Items {
		if want := rows[fmt.Sprint(item["id"])]; !reflect.DeepEqual(item, want) {
			t.Errorf("a comment by its id is\n%v\nwant the row of the issue's list\n%v", item, want)
		}
	}
	threads := f.page(t, "/api/v2/comments?include=replies,deliveries&ids="+f.ids["on the text"]+","+hidden)
	f.requireThreads(t, "by ids with the replies", threads.Items, rows, []string{"on the text", "the reply"})
}
