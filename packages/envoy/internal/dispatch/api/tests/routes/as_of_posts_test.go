//go:build testhooks

package routes_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type postsAtACut struct {
	rig                                                    *testserver.AsOfRig
	issue, laterIssue, spec                                string
	cut                                                    asof.Cut
	thread, removedReply, settled, anchored                string
	rejected, rejectedLater, laterComment                  string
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
	apitest.AsOfWrite(t, rig.Handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "Posts at a cut"}, "alice")
	issue := apitest.AsOfIssue(t, rig.Handler, map[string]any{"project": project, "title": "Posts read at a cut", "spec": "Intro.\n\nThe second paragraph.\n"})
	w.issue, w.spec = issue.Key, issue.PrimaryArtifactID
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
	w.delivered = write(http.MethodPost, messages, map[string]any{"body": "Please check the reads.", "target": "session:" + apitest.AsOfListenerSession, "delivery": "btw"})
	if attempt := testserver.SettledMessageDelivery(t, rig.Database, w.delivered, 1); attempt.State != "sent" {
		t.Fatalf("the targeted message's attempt = %+v, want sent", attempt)
	}
	write(http.MethodPost, messages, map[string]any{"body": "A reply before the cut.", "in_reply_to": w.delivered})
	w.editedMessage = write(http.MethodPost, messages, map[string]any{"body": "The message as first written."})
	write(http.MethodPatch, message(w.editedMessage), map[string]any{"body": "The message as edited before the cut."})
	w.removedMessage = write(http.MethodPost, messages, map[string]any{"body": "A message withdrawn after the cut."})

	rig.Settle(t)
	w.cut = rig.Cut(t)
	apitest.AwaitDatabasePast(t, rig.Database, w.cut.Time())

	write(http.MethodPatch, comment(w.thread), map[string]any{"body": "The thread as edited after the cut."})
	write(http.MethodPost, comments, map[string]any{"body": "A reply after the cut.", "reply_to": w.thread})
	apitest.AsOfWrite(t, rig.Handler, http.MethodDelete, comment(w.removedReply), nil, "alice")
	write(http.MethodPost, comment(w.settled)+"/resolve", map[string]any{})
	write(http.MethodPost, comment(w.rejectedLater)+"/reject", map[string]any{})
	w.laterComment = write(http.MethodPost, comments, map[string]any{"body": "A comment after the cut."})
	write(http.MethodPost, messages, map[string]any{"body": "A reply after the cut.", "in_reply_to": w.delivered})
	write(http.MethodPatch, message(w.editedMessage), map[string]any{"body": "The message as edited after the cut."})
	apitest.AsOfWrite(t, rig.Handler, http.MethodDelete, message(w.removedMessage), nil, "alice")
	w.laterMessage = write(http.MethodPost, messages, map[string]any{"body": "A message after the cut."})
	w.laterIssue = apitest.AsOfIssue(t, rig.Handler, map[string]any{"project": project, "title": "An issue made after the cut"}).Key
	rig.Settle(t)
	return w
}

func (w *postsAtACut) readings(t *testing.T) map[string]func(t *testing.T, target string) apitest.AsOfAnswer {
	t.Helper()
	callers, token := w.rig.Callers(t), w.rig.CutCaller(t, w.cut)
	named := slices.IndexFunc(callers, func(caller apitest.AsOfReader) bool { return caller.Login == token.Login })
	if named < 0 {
		t.Fatalf("no caller of the harness names %s, the person the cut token names", token.Login)
	}
	return map[string]func(t *testing.T, target string) apitest.AsOfAnswer{
		"with as_of": func(t *testing.T, target string) apitest.AsOfAnswer {
			t.Helper()
			return w.rig.Read(t, callers[named], testserver.WithAsOf(t, target, w.cut), false)
		},
		"with a cut token": func(t *testing.T, target string) apitest.AsOfAnswer {
			t.Helper()
			return w.rig.Read(t, token, target, false)
		},
	}
}

// TestAnAPIV2PostReadAtACutAnswersWhatItsV1ReadDoes holds each /api/v2 read of comments and messages
// to the /api/v1 read it succeeds, at one past time: the same posts with the same members, and the
// same members named absent.
func TestAnAPIV2PostReadAtACutAnswersWhatItsV1ReadDoes(t *testing.T) {
	t.Parallel()
	w := newPostsAtACut(t)
	issue1, issue2 := "/api/v1/issues/"+w.issue, "/api/v2/issues/"+w.issue
	type pair struct{ name, old, new string }
	pairs := []pair{
		{"the issue's comments", issue1 + "/comments", issue2 + "/comments"},
		{"the comments on its spec", issue1 + "/comments?artifact=" + w.spec, issue2 + "/comments?artifact=" + w.spec},
		{"the issue's messages", issue1 + "/messages", issue2 + "/messages"},
	}
	for name, id := range map[string]string{
		"a thread edited since": w.thread, "a reply withdrawn since": w.removedReply, "a comment resolved since": w.settled,
		"a comment on the spec": w.anchored, "a suggestion rejected then": w.rejected, "a suggestion rejected since": w.rejectedLater,
	} {
		pairs = append(pairs, pair{name, "/api/v1/comments/" + id, "/api/v2/comments/" + id},
			pair{name + ", its corrections", "/api/v1/comments/" + id + "/history", "/api/v2/comments/" + id + "/corrections"})
	}
	for name, id := range map[string]string{
		"a message sent to a session": w.delivered, "a message edited since": w.editedMessage, "a message withdrawn since": w.removedMessage,
	} {
		pairs = append(pairs, pair{name, "/api/v1/messages/" + id, "/api/v2/messages/" + id},
			pair{name + ", read under its issue", issue1 + "/messages/" + id, "/api/v2/messages/" + id},
			pair{name + ", its corrections", "/api/v1/messages/" + id + "/history", "/api/v2/messages/" + id + "/corrections"})
	}
	for how, read := range w.readings(t) {
		for _, pair := range pairs {
			t.Run(pair.name+" "+how, func(t *testing.T) {
				old, successor := read(t, pair.old), read(t, pair.new)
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
	for _, member := range []string{"comment", "message"} {
		if post, nested := thread[member].(map[string]any); nested {
			post["replies"] = thread["replies"]
			return post
		}
	}
	return row
}

// v2PostsOfV1 takes out of an /api/v2 answer only what /api/v2 adds, so an answer in the shape of
// /api/v1 stays unequal.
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
	wrappedPost = regexp.MustCompile(`^((?:/items/(?:\d+|\*))?)/(?:comment|message)/`)
)

func v1AbsentAsV2(answer apitest.AsOfAnswer) []string {
	absent := absentPointers(answer)
	for index, pointer := range absent {
		absent[index] = wrappedPost.ReplaceAllString(listedPost.ReplaceAllString(pointer, "/items/$1/"), "$1/")
	}
	slices.Sort(absent)
	return absent
}

func absentPointers(answer apitest.AsOfAnswer) []string {
	absent := apitest.AbsentPointers(answer.Header.Get(contracts.DispatchAsOfAbsentHeader))
	slices.Sort(absent)
	return absent
}

// TestAnAPIV2PostReadAtACutHoldsWhatOnlyItGives holds what an /api/v2 read of comments and messages
// answers at a past time and no /api/v1 read does: the decision of a suggestion, a page's total, a
// refusal for what was made later, and the refusal of the blocks, which keep no past state.
func TestAnAPIV2PostReadAtACutHoldsWhatOnlyItGives(t *testing.T) {
	t.Parallel()
	w := newPostsAtACut(t)
	for how, read := range w.readings(t) {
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
			for list, total := range map[string]int{"comments": 8, "messages": 3} {
				var page struct {
					Items []json.RawMessage `json:"items"`
					Total int               `json:"total"`
				}
				answer := read(t, "/api/v2/issues/"+w.issue+"/"+list+"?limit=1&offset=1")
				if err := json.Unmarshal(answer.Body, &page); err != nil || page.Total != total || len(page.Items) != 1 {
					t.Errorf("a page of the %s at the cut holds %d of %d (%v), want 1 of the %d that were there then: %s",
						list, len(page.Items), page.Total, err, total, apitest.AbbreviateAnswer(answer.Body))
				}
			}
			for target, code := range map[string]string{
				"/api/v2/comments/" + w.laterComment:                  "COMMENT_NOT_FOUND",
				"/api/v2/comments/" + w.laterComment + "/corrections": "COMMENT_NOT_FOUND",
				"/api/v2/messages/" + w.laterMessage:                  "MESSAGE_NOT_FOUND",
				"/api/v2/messages/" + w.laterMessage + "/corrections": "MESSAGE_NOT_FOUND",
				"/api/v2/issues/" + w.laterIssue + "/comments":        "ISSUE_NOT_FOUND",
				"/api/v2/issues/" + w.laterIssue + "/messages":        "ISSUE_NOT_FOUND",
			} {
				requireRefusedAtCut(t, "GET "+target+" "+how, read(t, target), http.StatusNotFound, code)
			}
			for _, target := range []string{"/api/v2/comments/" + w.thread + "?include=blocks", "/api/v2/messages/" + w.delivered + "?include=blocks"} {
				answer := read(t, target)
				requireRefusedAtCut(t, "GET "+target+" "+how, answer, http.StatusBadRequest, contracts.DispatchAsOfNotServed)
				var refusal apitest.RefusalAnswer
				_ = json.Unmarshal(answer.Body, &refusal)
				if !strings.HasPrefix(refusal.Error, "include=blocks: ") {
					t.Errorf("GET %s %s is refused with %q, want a refusal that names include=blocks", target, how, refusal.Error)
				}
			}
		})
	}
	for _, target := range []string{"/api/v2/comments/" + w.thread + "?include=blocks", "/api/v2/messages/" + w.delivered + "?include=blocks"} {
		if now := apitest.DispatchRequest(t, w.rig.Handler, http.MethodGet, target, nil, "alice"); now.Code != http.StatusOK {
			t.Errorf("GET %s now answers %d %s, want 200", target, now.Code, apitest.AbbreviateAnswer(now.Body.Bytes()))
		}
	}
}

// TestAnAPIV2CommentListAtACutKeepsItsETag holds that the ETag of the list at a past time is one of
// that time: a later write leaves it, and a request that holds it is answered 304.
func TestAnAPIV2CommentListAtACutKeepsItsETag(t *testing.T) {
	t.Parallel()
	world, takeCut := testserver.NewAsOfThreadWorld(t, "ASDQ")
	world.Comment(t, map[string]any{"body": "A comment before the cut."})
	cut := takeCut()
	target := "/api/v2/issues/" + world.Issue + "/comments"
	read := func(target, held string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, target, nil)
		request.Header.Set("X-Dispatch-User", "alice")
		if held != "" {
			request.Header.Set("If-None-Match", held)
		}
		response := httptest.NewRecorder()
		world.Handler.ServeHTTP(response, request)
		return response
	}
	past := testserver.WithAsOf(t, target, cut)
	first, present := read(past, ""), read(target, "")
	etag := first.Header().Get("ETag")
	if first.Code != http.StatusOK || etag == "" || etag == present.Header().Get("ETag") {
		t.Fatalf("GET %s answers %d under the ETag %q, want 200 under one that the present list's, %q, is not", past, first.Code, etag, present.Header().Get("ETag"))
	}
	world.Comment(t, map[string]any{"body": "A comment after the cut."})
	world.Settle(t)
	if again := read(past, etag); again.Code != http.StatusNotModified || again.Header().Get("ETag") != etag {
		t.Errorf("GET %s with its ETag after a later write answers %d under %q, want 304 under %q", past, again.Code, again.Header().Get("ETag"), etag)
	}
}

// TestAPrivateProjectsPostsAreMissingAtEveryCutToAPersonItDoesNotList holds that a person whom a
// private project does not list reads none of its posts at a past time, one when the project was
// still public included.
func TestAPrivateProjectsPostsAreMissingAtEveryCutToAPersonItDoesNotList(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := "/issues/" + rig.Issue(t, apitest.PrivateTestProject, "The posts of a private project", map[string]any{})
	post := func(kind string) string {
		t.Helper()
		return "/" + kind + "/" + apitest.DecodeBody[struct {
			ID string `json:"id"`
		}](t, apitest.AsOfWrite(t, rig.Handler, http.MethodPost, "/api/v1"+issue+"/"+kind, map[string]any{"body": "A post of a private project."}, apitest.BrokerTestPerson)).ID
	}
	comment, message := post("comments"), post("messages")
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	whilePublic := apitest.DatabaseCut(t, rig.Database)
	apitest.AwaitDatabasePast(t, rig.Database, whilePublic.Time())
	rig.MakePrivate(t)
	whilePrivate := apitest.DatabaseCut(t, rig.Database)
	apitest.AwaitDatabasePast(t, rig.Database, whilePrivate.Time())
	for when, cut := range map[string]asof.Cut{"while the project was public": whilePublic, "while the project was private": whilePrivate} {
		for _, read := range []string{comment, comment + "/corrections", message, message + "/corrections", issue + "/comments", issue + "/messages"} {
			target := testserver.WithAsOf(t, "/api/v2"+read, cut)
			for person, want := range map[string]int{apitest.BrokerTestPerson: http.StatusOK, apitest.UnlistedPerson: http.StatusNotFound} {
				answer := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, person)
				if answer.Code != want {
					t.Errorf("GET %s by %s at a cut %s answers %d %s, want %d", target, person, when, answer.Code, apitest.AbbreviateAnswer(answer.Body.Bytes()), want)
				}
			}
		}
	}
}
