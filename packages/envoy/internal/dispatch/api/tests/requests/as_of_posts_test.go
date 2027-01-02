//go:build testhooks

package requests_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type postsAtACut struct {
	rig                                                    *testserver.AsOfRig
	issue, laterIssue, spec, handbook                      string
	cut                                                    asof.Cut
	thread, removedReply, settled, anchored                string
	quietIssue                                             string
	rejected, rejectedLater, laterComment                  string
	reserved, reservedLater                                string
	delivered, editedMessage, removedMessage, laterMessage string
}

func newPostsAtACut(t *testing.T) *postsAtACut {
	t.Helper()
	const project = "ASDP"
	rig := testserver.NewAsOfRig(t)
	w := &postsAtACut{rig: rig}
	write := func(method, target string, body map[string]any) string {
		t.Helper()
		return apitest.DecodeBody[struct {
			ID string `json:"id"`
		}](t, apitest.AsOfWrite(t, rig.Handler, method, target, body, "alice")).ID
	}
	apitest.AsOfWrite(t, rig.Handler, http.MethodPost, "/api/v2/projects", map[string]string{"key": project, "name": "Posts at a cut"}, "alice")
	issue := apitest.AsOfIssue(t, rig.Handler, map[string]any{"project": project, "title": "Posts read at a cut", "spec": "Intro.\n\nThe second paragraph.\n"})
	w.issue, w.spec = issue.Key, issue.PrimaryArtifactID
	w.handbook = apitest.AsOfUpload(t, rig.Handler, "/api/v1/projects/"+project, "handbook.md", "# Handbook\n").ID
	w.quietIssue = apitest.AsOfIssue(t, rig.Handler, map[string]any{"project": project, "title": "An issue with no comment before the cut"}).Key
	onTheHandbook := "/api/v1/artifacts/" + w.handbook + "/comments"
	comments, messages := "/api/v1/issues/"+w.issue+"/comments", "/api/v1/issues/"+w.issue+"/messages"
	comment := func(id string) string { return "/api/v1/comments/" + id }
	message := func(id string) string { return "/api/v1/messages/" + id }
	anchor := map[string]any{"artifact": "spec", "quote": "Intro."}

	w.thread = write(http.MethodPost, comments, map[string]any{"body": "The thread as first written."})
	write(http.MethodPatch, comment(w.thread), map[string]any{"body": "The thread as edited before the cut."})
	write(http.MethodPost, comments, map[string]any{"body": "A reply before the cut.", "reply_to": w.thread})
	w.removedReply = write(http.MethodPost, comments, map[string]any{"body": "A reply withdrawn after the cut.", "reply_to": w.thread})
	write(http.MethodPatch, comment(w.removedReply), map[string]any{"body": "A reply withdrawn after the cut, corrected."})
	w.settled = write(http.MethodPost, comments, map[string]any{"body": "A comment resolved after the cut."})
	resolved := write(http.MethodPost, comments, map[string]any{"body": "A comment resolved before the cut."})
	write(http.MethodPost, comment(resolved)+"/resolve", map[string]any{})
	w.anchored = write(http.MethodPost, comments, map[string]any{"body": "On the intro.", "anchor": anchor})
	w.rejected = write(http.MethodPost, comments, map[string]any{"body": "Say more.", "anchor": anchor, "suggestion": map[string]string{"replace_with": "An intro."}})
	write(http.MethodPost, comment(w.rejected)+"/reject", map[string]any{})
	w.rejectedLater = write(http.MethodPost, comments, map[string]any{"body": "Say less.", "anchor": anchor, "suggestion": map[string]string{"replace_with": "In."}})
	w.reserved = write(http.MethodPost, comments, map[string]any{"body": "A comment its author keeps to herself."})
	apitest.ReserveForItsAuthor(t, rig.Database, graphstore.KindComment, w.reserved)
	w.reservedLater = write(http.MethodPost, comments, map[string]any{"body": "A comment its author keeps to herself after the cut."})
	onHandbook := write(http.MethodPost, onTheHandbook, map[string]any{"body": "On the handbook, as first written."})
	write(http.MethodPatch, comment(onHandbook), map[string]any{"body": "On the handbook, as edited before the cut."})
	write(http.MethodPost, onTheHandbook, map[string]any{"body": "A reply on the handbook.", "reply_to": onHandbook})
	removedFromHandbook := write(http.MethodPost, onTheHandbook, map[string]any{"body": "Withdrawn from the handbook after the cut."})
	w.delivered = write(http.MethodPost, messages, map[string]any{"body": "Please check the reads.", "target": "session:" + apitest.AsOfListenerSession, "delivery": "btw"})
	if attempt := testserver.SettledMessageDelivery(t, rig.Database, w.delivered, 1); attempt.State != "sent" {
		t.Fatalf("the targeted message's attempt = %+v, want sent", attempt)
	}
	write(http.MethodPost, messages, map[string]any{"body": "A reply before the cut.", "in_reply_to": w.delivered})
	w.editedMessage = write(http.MethodPost, messages, map[string]any{"body": "The message as first written."})
	write(http.MethodPatch, message(w.editedMessage), map[string]any{"body": "The message as edited before the cut."})
	w.removedMessage = write(http.MethodPost, messages, map[string]any{"body": "A message withdrawn after the cut.", "target": "session:" + apitest.AsOfListenerSession, "delivery": "btw"})

	rig.Settle(t)
	w.cut = rig.Cut(t)
	apitest.AwaitDatabasePast(t, rig.Database, w.cut.Time())

	write(http.MethodPatch, comment(w.thread), map[string]any{"body": "The thread as edited after the cut."})
	write(http.MethodPost, comments, map[string]any{"body": "A reply after the cut.", "reply_to": w.thread})
	apitest.AsOfWrite(t, rig.Handler, http.MethodDelete, comment(w.removedReply), nil, "alice")
	write(http.MethodPost, comment(w.settled)+"/resolve", map[string]any{})
	write(http.MethodPost, comment(w.rejectedLater)+"/reject", map[string]any{})
	w.laterComment = write(http.MethodPost, comments, map[string]any{"body": "A comment after the cut."})
	write(http.MethodPost, "/api/v1/issues/"+w.quietIssue+"/comments", map[string]any{"body": "Its first comment, after the cut."})
	apitest.ReserveForItsAuthor(t, rig.Database, graphstore.KindComment, w.reservedLater)
	write(http.MethodPatch, comment(onHandbook), map[string]any{"body": "On the handbook, as edited after the cut."})
	write(http.MethodPost, onTheHandbook, map[string]any{"body": "On the handbook after the cut."})
	apitest.AsOfWrite(t, rig.Handler, http.MethodDelete, comment(removedFromHandbook), nil, "alice")
	write(http.MethodPost, messages, map[string]any{"body": "A reply after the cut.", "in_reply_to": w.delivered})
	write(http.MethodPatch, message(w.editedMessage), map[string]any{"body": "The message as edited after the cut."})
	apitest.AsOfWrite(t, rig.Handler, http.MethodDelete, message(w.removedMessage), nil, "alice")
	w.laterMessage = write(http.MethodPost, messages, map[string]any{"body": "A message after the cut."})
	w.laterIssue = apitest.AsOfIssue(t, rig.Handler, map[string]any{"project": project, "title": "An issue made after the cut"}).Key
	rig.Settle(t)
	return w
}

type postReading struct {
	caller apitest.AsOfReader
	read   func(t *testing.T, target string) apitest.AsOfAnswer
}

func (w *postsAtACut) readings(t *testing.T) map[string]postReading {
	t.Helper()
	readings := map[string]postReading{}
	for _, caller := range w.rig.Callers(t) {
		readings["with as_of, "+caller.Name] = postReading{caller, func(t *testing.T, target string) apitest.AsOfAnswer {
			t.Helper()
			return w.rig.Read(t, caller, testserver.WithAsOf(t, target, w.cut), false)
		}}
	}
	token := w.rig.CutCaller(t, w.cut)
	readings[token.Name] = postReading{token, func(t *testing.T, target string) apitest.AsOfAnswer {
		t.Helper()
		return w.rig.Read(t, token, target, false)
	}}
	return readings
}

// TestAnAPIV2PostReadAtACutAnswersWhatItsV1ReadDoes holds each /api/v2 read of comments, which are
// what messages are stored as too, to the /api/v1 read it succeeds, at one past time: the same posts with the same members, and the
// same members named absent.
func TestAnAPIV2PostReadAtACutAnswersWhatItsV1ReadDoes(t *testing.T) {
	t.Parallel()
	w := newPostsAtACut(t)
	issue1, issue2 := "/api/v1/issues/"+w.issue, "/api/v2/issues/"+w.issue
	type pair struct{ name, old, new string }
	pairs := []pair{
		{"the issue's comments", issue1 + "/comments", issue2 + "/comments"},
		{"the comments on its spec", issue1 + "/comments?artifact=" + w.spec, issue2 + "/comments?artifact=" + w.spec},
		{"the comments of an issue that had none", "/api/v1/issues/" + w.quietIssue + "/comments", "/api/v2/issues/" + w.quietIssue + "/comments"},
		{"the comments on a project's document", "/api/v1/artifacts/" + w.handbook + "/comments", "/api/v2/artifacts/" + w.handbook + "/comments"},
	}
	for name, id := range map[string]string{
		"a thread edited since": w.thread, "a reply withdrawn since": w.removedReply, "a comment resolved since": w.settled,
		"a comment on the spec": w.anchored, "a suggestion rejected then": w.rejected, "a suggestion rejected since": w.rejectedLater,
		"a comment kept for its author": w.reserved, "a comment kept for its author since": w.reservedLater,
		"a message sent to a session": w.delivered, "a message edited since": w.editedMessage, "a message withdrawn since": w.removedMessage,
	} {
		pairs = append(pairs, pair{name, "/api/v1/comments/" + id, "/api/v2/comments/" + id},
			pair{name + ", its corrections", "/api/v1/comments/" + id + "/history", "/api/v2/comments/" + id + "/corrections"})
	}
	for how, reading := range w.readings(t) {
		for _, pair := range pairs {
			t.Run(pair.name+" "+how, func(t *testing.T) {
				old, successor := reading.read(t, pair.old), reading.read(t, pair.new)
				if !reading.caller.Person && old.Status != http.StatusOK {
					var was, is apitest.RefusalAnswer
					_, _ = json.Unmarshal(old.Body, &was), json.Unmarshal(successor.Body, &is)
					if successor.Status != old.Status || is.Code != was.Code {
						t.Errorf("GET %s answers %d %s, want the %d %s of GET %s", pair.new, successor.Status,
							apitest.AbbreviateAnswer(successor.Body), old.Status, was.Code, pair.old)
					}
					return
				}
				for target, answer := range map[string]apitest.AsOfAnswer{pair.old: old, pair.new: successor} {
					if answer.Status != http.StatusOK || answer.Header.Get(contracts.DispatchAsOfHeader) != w.cut.String() {
						t.Fatalf("GET %s answers %d as of %q, want 200 as of the cut %s: %s", target, answer.Status,
							answer.Header.Get(contracts.DispatchAsOfHeader), w.cut, apitest.AbbreviateAnswer(answer.Body))
					}
				}
				want, got := v1PostsAsV2(t, old), v2PostsOfV1(t, successor)
				if !reflect.DeepEqual(got, want) {
					t.Errorf("GET %s answers\n%s\nwant what GET %s answers\n%s", pair.new, wholeValue(got), pair.old, wholeValue(want))
				}
				wantAbsent, gotAbsent := v1AbsentAsV2(old), absentPointers(successor)
				if !slices.Equal(gotAbsent, wantAbsent) {
					t.Errorf("GET %s names %v absent, want %v, which GET %s names", pair.new, gotAbsent, wantAbsent, pair.old)
				}
			})
		}
	}
}

func wholeValue(value any) string {
	encoded, _ := json.MarshalIndent(value, "", " ")
	return string(encoded)
}

func decodedAnswer(t *testing.T, answer apitest.AsOfAnswer) any {
	t.Helper()
	doc, err := apitest.DecodeAsOfBody(answer.Body)
	if err != nil {
		t.Fatalf("decode %s: %v", apitest.AbbreviateAnswer(answer.Body), err)
	}
	return doc
}

func v1PostsAsV2(t *testing.T, answer apitest.AsOfAnswer) any {
	t.Helper()
	doc := decodedAnswer(t, answer)
	if rows, listed := doc.([]any); listed {
		items := make([]any, len(rows))
		for index, row := range rows {
			items[index] = flatThread(row)
		}
		return map[string]any{"items": items}
	}
	root, _ := doc.(map[string]any)
	if entries, history := root["entries"]; history {
		delete(root, "entries")
		root["items"] = entries
	}
	return flatThread(root)
}

func flatThread(row any) any {
	thread, _ := row.(map[string]any)
	if post, nested := thread["comment"].(map[string]any); nested {
		post["replies"] = thread["replies"]
		return post
	}
	return row
}

func v2PostsOfV1(t *testing.T, answer apitest.AsOfAnswer) any {
	t.Helper()
	doc := decodedAnswer(t, answer)
	root, _ := doc.(map[string]any)
	items, listed := root["items"].([]any)
	if !listed {
		delete(root, "suggestion_decision")
		return doc
	}
	if total, _ := root["total"].(json.Number); total.String() != strconv.Itoa(len(items)) {
		t.Errorf("the page counts %q items and holds %d", total, len(items))
	}
	for _, member := range []string{"total", "limit", "offset"} {
		delete(root, member)
	}
	for _, item := range items {
		if row, _ := item.(map[string]any); row["edited_by"] != nil {
			delete(row, "id")
		}
	}
	return doc
}

var (
	listedPost  = regexp.MustCompile(`^/(\d+|\*)/`)
	wrappedPost = regexp.MustCompile(`^/comment/`)
)

func v1AbsentAsV2(answer apitest.AsOfAnswer) []string {
	absent := absentPointers(answer)
	for index, pointer := range absent {
		absent[index] = wrappedPost.ReplaceAllString(listedPost.ReplaceAllString(pointer, "/items/$1/"), "/")
	}
	slices.Sort(absent)
	return absent
}

func absentPointers(answer apitest.AsOfAnswer) []string {
	absent := apitest.AbsentPointers(answer.Header.Get(contracts.DispatchAsOfAbsentHeader))
	slices.Sort(absent)
	return absent
}

// TestAnAPIV2PostReadAtACutHoldsWhatOnlyItGives holds what an /api/v2 read of comments
// answers at a past time and no /api/v1 read does: the decision of a suggestion, a page's total, a
// refusal for what was made later, and the refusal of the blocks, which keep no past state.
func TestAnAPIV2PostReadAtACutHoldsWhatOnlyItGives(t *testing.T) {
	t.Parallel()
	w := newPostsAtACut(t)
	withBlocks := "/api/v2/comments/" + w.thread + "?include=blocks"
	for how, reading := range w.readings(t) {
		if reading.caller.Login != apitest.BrokerTestPerson {
			continue
		}
		read := reading.read
		t.Run(how, func(t *testing.T) {
			for id, decided := range map[string]bool{w.rejected: true, w.rejectedLater: false} {
				answer := read(t, "/api/v2/comments/"+id)
				var comment struct {
					Decision *struct {
						Actor model.Actor `json:"actor"`
					} `json:"suggestion_decision"`
				}
				if err := json.Unmarshal(answer.Body, &comment); err != nil || (comment.Decision != nil) != decided {
					t.Errorf("the suggestion %s answers the decision %+v at the cut (%v), want one %t", id, comment.Decision, err, decided)
				}
			}
			for list, want := range map[string]struct{ items, total int }{
				"issues/" + w.issue + "/comments?limit=1&offset=1":       {1, 14},
				"issues/" + w.issue + "/comments?limit=1&offset=14":      {0, 14},
				"issues/" + w.quietIssue + "/comments":                   {0, 0},
				"artifacts/" + w.handbook + "/comments?limit=1&offset=1": {1, 3},
				"artifacts/" + w.handbook + "/comments?limit=1&offset=3": {0, 3},
			} {
				var page struct {
					Items []json.RawMessage `json:"items"`
					Total int               `json:"total"`
				}
				answer := read(t, "/api/v2/"+list)
				if err := json.Unmarshal(answer.Body, &page); err != nil || page.Items == nil || page.Total != want.total || len(page.Items) != want.items {
					t.Errorf("GET /api/v2/%s at the cut holds %d of %d (%v), want %d of the %d that were there then: %s",
						list, len(page.Items), page.Total, err, want.items, want.total, apitest.AbbreviateAnswer(answer.Body))
				}
			}
			for target, code := range map[string]string{
				"/api/v2/comments/" + w.laterComment:                  "COMMENT_NOT_FOUND",
				"/api/v2/comments/" + w.laterComment + "/corrections": "COMMENT_NOT_FOUND",
				"/api/v2/comments/" + w.laterMessage:                  "COMMENT_NOT_FOUND",
				"/api/v2/comments/" + w.laterMessage + "/corrections": "COMMENT_NOT_FOUND",
				"/api/v2/issues/" + w.laterIssue + "/comments":        "ISSUE_NOT_FOUND",
			} {
				requireRefusedAtCut(t, "GET "+target+" "+how, read(t, target), http.StatusNotFound, code)
			}
			answer := read(t, withBlocks)
			requireRefusedAtCut(t, "GET "+withBlocks+" "+how, answer, http.StatusBadRequest, contracts.DispatchAsOfNotServed)
			var refusal apitest.RefusalAnswer
			_ = json.Unmarshal(answer.Body, &refusal)
			if !strings.HasPrefix(refusal.Error, "include=blocks: ") {
				t.Errorf("GET %s %s is refused with %q, want a refusal that names include=blocks", withBlocks, how, refusal.Error)
			}
		})
	}
	if now := apitest.DispatchRequest(t, w.rig.Handler, http.MethodGet, withBlocks, nil, "alice"); now.Code != http.StatusOK {
		t.Errorf("GET %s now answers %d %s, want 200", withBlocks, now.Code, apitest.AbbreviateAnswer(now.Body.Bytes()))
	}
}

// TestAMessageOfTheReleaseBeforeReadsAsACommentAtACut: a message that an older build wrote is carried
// into a comment that no comment event dates, and the reads of comments give it at each time from
// its writing on.
func TestAMessageOfTheReleaseBeforeReadsAsACommentAtACut(t *testing.T) {
	t.Parallel()
	const written, edited = "As the older build wrote it.", "As edited after the cut."
	world, takeCut := testserver.NewAsOfThreadWorld(t, "ASMV")
	database := api.ServerDepsForTest(world.Served).Store
	before := takeCut()
	apitest.AwaitDatabasePast(t, database, before.Time())
	var message string
	if err := database.Pool.QueryRow(t.Context(), `
		insert into messages (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', $2) returning id::text`,
		world.Issue, written).Scan(&message); err != nil {
		t.Fatalf("write a message as the release before does: %v", err)
	}
	cut := takeCut()
	apitest.AwaitDatabasePast(t, database, cut.Time())
	apitest.AsOfWrite(t, world.Handler, http.MethodPatch, "/api/v1/messages/"+message, map[string]any{"body": edited}, "alice")
	world.Settle(t)

	own, list := "/api/v2/comments/"+message, "/api/v2/issues/"+world.Issue+"/comments"
	for _, target := range []string{own, list} {
		then, _ := world.ReadAt(t, target, cut)
		for when, read := range map[string]struct {
			doc  any
			body string
		}{"at the cut": {then, written}, "now": {world.ReadNow(t, target), edited}} {
			if posts := apitest.PostsByID(read.doc)[message]; len(posts) != 1 || posts[0].Object["body"] != read.body {
				t.Errorf("GET %s %s gives the message as %v, want it once, with the body %q", target, when, posts, read.body)
			}
		}
	}
	if earlier, _ := world.ReadAt(t, list, before); len(apitest.PostsByID(earlier)[message]) != 0 {
		t.Errorf("GET %s before the message was written holds it: %s", list, apitest.AbbreviateValue(earlier))
	}
	if earlier := apitest.DispatchRequest(t, world.Handler, http.MethodGet, testserver.WithAsOf(t, own, before), nil, "alice"); earlier.Code != http.StatusNotFound {
		t.Errorf("GET %s before the message was written answers %d %s, want 404", own, earlier.Code, apitest.AbbreviateAnswer(earlier.Body.Bytes()))
	}
}

// TestAnAPIV2CommentListAtACutKeepsItsETag and the document's test beside it hold that the ETag of
// the list at a past time is one of that time: a later write leaves it, and neither time's list is
// answered 304 for the other's ETag.
func TestAnAPIV2CommentListAtACutKeepsItsETag(t *testing.T) {
	t.Parallel()
	world, takeCut := testserver.NewAsOfThreadWorld(t, "ASDQ")
	requireAnETagOfItsOwnAtACut(t, world, takeCut, "/api/v2/issues/"+world.Issue+"/comments", func(body string) {
		world.Comment(t, map[string]any{"body": body})
	})
}

func TestADocumentsCommentsETagAtACutIsNotThePresentsETag(t *testing.T) {
	t.Parallel()
	const project = "ASDC"
	world, takeCut := testserver.NewAsOfThreadWorld(t, project)
	comments := "/artifacts/" + apitest.AsOfUpload(t, world.Handler, "/api/v1/projects/"+project, "handbook.md", "# Handbook\n").ID + "/comments"
	requireAnETagOfItsOwnAtACut(t, world, takeCut, "/api/v2"+comments, func(body string) {
		apitest.AsOfWrite(t, world.Handler, http.MethodPost, "/api/v2"+comments, map[string]any{"body": body}, "alice")
	})
}

func requireAnETagOfItsOwnAtACut(t *testing.T, world *testserver.AsOfThreadWorld, takeCut func() asof.Cut, target string, write func(body string)) {
	t.Helper()
	write("Written before the cut.")
	world.Settle(t)
	thenRead := testserver.ListRead(t, world.Handler, target, apitest.ListReadOptions{})
	present := apitest.ListETagOf(t, thenRead, "the list at the cut")
	then := thenRead.Body.Bytes()
	cut := takeCut()
	apitest.AwaitDatabasePast(t, api.ServerDepsForTest(world.Served).Store, cut.Time())

	read := func(what, target, etag string) (int, string, []byte) {
		t.Helper()
		response := testserver.ListRead(t, world.Handler, target, apitest.ListReadOptions{Etag: etag})
		if strings.Contains(target, "as_of=") && response.Header().Get(contracts.DispatchAsOfHeader) == "" {
			t.Errorf("%s answered %d with no %s: the route answers the present", what, response.Code, contracts.DispatchAsOfHeader)
		}
		return response.Code, response.Header().Get("ETag"), response.Body.Bytes()
	}
	status, atTheCut, body := read("the list as of the cut, holding the present's ETag", testserver.WithAsOf(t, target, cut), present)
	if status != http.StatusOK || !bytes.Equal(body, then) {
		t.Fatalf("the list as of the cut, holding the present's ETag: status=%d body=%s, want 200 and the list read at the cut", status, apitest.AbbreviateAnswer(body))
	}
	if atTheCut == "" || atTheCut == present {
		t.Fatalf("the list as of the cut goes out under the ETag %q, and the present list under %q: want an ETag of its own", atTheCut, present)
	}
	if status, _, _ := read("the list as of the cut, holding its ETag", testserver.WithAsOf(t, target, cut), atTheCut); status != http.StatusNotModified {
		t.Errorf("the list as of the cut, holding its own ETag: status=%d, want 304", status)
	}
	later := takeCut()
	if status, etag, _ := read("the list as of a later cut, holding the first cut's ETag", testserver.WithAsOf(t, target, later), atTheCut); status != http.StatusOK || etag == atTheCut {
		t.Errorf("the list as of a later cut, holding the first cut's ETag: status=%d ETag=%q, want 200 under an ETag of its own", status, etag)
	}

	write("Written after the cut.")
	world.Settle(t)
	if status, etag, body := read("the present list, holding the ETag at the cut", target, atTheCut); status != http.StatusOK || etag == atTheCut || bytes.Equal(body, then) {
		t.Errorf("the present list, holding the ETag at the cut: status=%d ETag=%q, want 200 holding the comment written after the cut under the present's ETag", status, etag)
	}
	if status, _, _ := read("the present list, holding the present's ETag at the cut", target, present); status != http.StatusOK {
		t.Errorf("the present list, holding the ETag the present had at the cut: status=%d, want 200: a comment moved it", status)
	}
	if status, etag, body := read("the list as of the cut after a later write", testserver.WithAsOf(t, target, cut), ""); status != http.StatusOK || etag != atTheCut || !bytes.Equal(body, then) {
		t.Errorf("the list as of the cut after a later write: status=%d ETag=%q body=%s, want 200 under %q holding the list read at the cut",
			status, etag, apitest.AbbreviateAnswer(body), atTheCut)
	}
}

// TestAPrivateProjectsPostsAreMissingAtEveryCutToAPersonItDoesNotList holds that a person whom a
// private project does not list reads none of its posts at a past time, one when the project was
// still public included, and that each /api/v2 read answers each person with the status of the
// /api/v1 read it succeeds.
func TestAPrivateProjectsPostsAreMissingAtEveryCutToAPersonItDoesNotList(t *testing.T) {
	t.Parallel()
	const restricted, restrictedElsewhere = "dora@example.com", "erin@example.com"
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := "/issues/" + rig.Issue(t, apitest.PrivateTestProject, "The posts of a private project", map[string]any{})
	document := "/artifacts/" + apitest.AsOfUpload(t, rig.Handler, "/api/v1/projects/"+apitest.PrivateTestProject, "handbook.md", "# Handbook\n").ID
	post := func(owner, kind string) string {
		t.Helper()
		return "/" + kind + "/" + apitest.DecodeBody[struct {
			ID string `json:"id"`
		}](t, apitest.AsOfWrite(t, rig.Handler, http.MethodPost, "/api/v1"+owner+"/"+kind, map[string]any{"body": "A post of a private project."}, apitest.BrokerTestPerson)).ID
	}
	comment, remark := post(issue, "comments"), post(document, "comments")
	message := strings.Replace(post(issue, "messages"), "/messages/", "/comments/", 1)
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.ListedPerson, "full", apitest.PrivateTestProject)
	testserver.SeedMember(t, rig.Database, rig.Deps, restricted, "restricted", apitest.PrivateTestProject)
	testserver.SeedMember(t, rig.Database, rig.Deps, restrictedElsewhere, "restricted", apitest.BrokerTestProject)
	whilePublic := apitest.DatabaseCut(t, rig.Database)
	apitest.AwaitDatabasePast(t, rig.Database, whilePublic.Time())
	rig.MakePrivate(t)
	whilePrivate := apitest.DatabaseCut(t, rig.Database)
	apitest.AwaitDatabasePast(t, rig.Database, whilePrivate.Time())
	people := map[string]int{
		apitest.BrokerTestPerson: http.StatusOK, apitest.ListedPerson: http.StatusOK, restricted: http.StatusOK,
		apitest.UnlistedPerson: http.StatusNotFound, restrictedElsewhere: http.StatusNotFound, "": http.StatusUnauthorized,
	}
	for when, cut := range map[string]asof.Cut{"while the project was public": whilePublic, "while the project was private": whilePrivate} {
		for _, pair := range [][2]string{
			{comment, comment}, {comment + "/history", comment + "/corrections"}, {message, message}, {message + "/history", message + "/corrections"},
			{remark, remark}, {remark + "/history", remark + "/corrections"},
			{issue + "/comments", issue + "/comments"}, {document + "/comments", document + "/comments"},
		} {
			old, successor := testserver.WithAsOf(t, "/api/v1"+pair[0], cut), testserver.WithAsOf(t, "/api/v2"+pair[1], cut)
			for person, want := range people {
				was := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, old, nil, person)
				answer := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, successor, nil, person)
				if answer.Code != want || was.Code != want {
					t.Errorf("GET %s by %q at a cut %s answers %d %s, and GET %s %d, want %d of both", successor, person, when, answer.Code,
						apitest.AbbreviateAnswer(answer.Body.Bytes()), old, was.Code, want)
				}
			}
		}
	}
}
