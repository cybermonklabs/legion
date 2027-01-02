//go:build testhooks

package graph_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

type wordsNode struct {
	Kind          string  `json:"kind"`
	ID            string  `json:"id"`
	Text          string  `json:"text"`
	State         string  `json:"state"`
	Revision      *string `json:"revision"`
	WordsRevision *string `json:"words_revision"`
}

type wordsAnswer struct {
	Body          string  `json:"body"`
	Question      string  `json:"question"`
	WordsRevision *string `json:"words_revision"`
}

func (a wordsAnswer) words() string { return a.Body + a.Question }

func (a wordsAnswer) revision() string {
	if a.WordsRevision == nil {
		return "none"
	}
	return *a.WordsRevision
}

type wordsRefusal struct {
	Code                 string  `json:"code"`
	Error                string  `json:"error"`
	Node                 string  `json:"node"`
	CurrentRevision      *string `json:"current_revision"`
	CurrentWordsRevision *string `json:"current_words_revision"`
}

type wordsRoute struct{ name, kind, path, field string }

var wordsRoutes = []wordsRoute{
	{"PATCH /api/v1/comments/{id}", graphstore.KindComment, "/api/v1/comments/", "body"},
	{"PATCH /api/v2/comments/{id}", graphstore.KindComment, "/api/v2/comments/", "body"},
	{"PATCH /api/v2/asks/{id}", graphstore.KindAsk, "/api/v2/asks/", "question"},
}

func (route wordsRoute) under(rig treeOrderRig) string {
	issue := "dispatch://" + rig.issue
	if route.kind == graphstore.KindAsk {
		return rig.ask(issue, "")
	}
	return rig.post("The first words.", issue, "")
}

func (route wordsRoute) edit(words string, extra ...any) map[string]any {
	body := map[string]any{route.field: words}
	for index := 0; index+1 < len(extra); index += 2 {
		body[extra[index].(string)] = extra[index+1]
	}
	return body
}

func (r treeOrderRig) patchWords(route wordsRoute, address string, body map[string]any) *httptest.ResponseRecorder {
	r.t.Helper()
	return apitest.DispatchRequest(r.t, r.handler, http.MethodPatch, route.path+addressedNode(address).ID, body, "alice")
}

func (r treeOrderRig) treeNode(address string) wordsNode {
	r.t.Helper()
	response := apitest.WantStatus(r.t, "read the conversation", apitest.DispatchRequest(r.t, r.handler, http.MethodGet,
		"/api/v2/issues/"+r.issue+"/tree?view=conversation", nil, "alice"), http.StatusOK)
	nodes := apitest.DecodeBody[struct {
		Nodes []wordsNode `json:"nodes"`
	}](r.t, response).Nodes
	at := addressedNode(address)
	index := slices.IndexFunc(nodes, func(node wordsNode) bool { return node.Kind == at.Kind && node.ID == at.ID })
	if index < 0 {
		r.t.Fatalf("the conversation read lists no %s", address)
	}
	return nodes[index]
}

func (r treeOrderRig) wordsRevision(what, address string) string {
	r.t.Helper()
	node := r.treeNode(address)
	if node.WordsRevision == nil {
		r.t.Fatalf("%s: the conversation read gives %s no words_revision", what, address)
	}
	return *node.WordsRevision
}

// The page sends the revision it read beside the words. A move compares another number, so a post
// answers the number of its words under a name of its own and no revision.
func TestTheConversationReadGivesACommentAndAQuestionTheRevisionOfTheirWords(t *testing.T) {
	t.Parallel()
	rig := newTreeOrderRig(t)
	issue := "dispatch://" + rig.issue
	message := rig.source()
	requirement := rig.rule(message, "")

	if node := rig.treeNode(message); node.WordsRevision == nil || node.Revision != nil {
		t.Errorf("the message answers revision %v and words_revision %v, want its words_revision alone", node.Revision, node.WordsRevision)
	}
	if node := rig.treeNode(requirement); node.WordsRevision != nil || node.Revision == nil {
		t.Errorf("the requirement answers revision %v and words_revision %v, want its revision alone", node.Revision, node.WordsRevision)
	}
	for _, route := range wordsRoutes {
		address := route.under(rig)
		before := rig.wordsRevision(route.name, address)
		if node := rig.treeNode(address); node.Revision != nil {
			t.Errorf("%s: the %s answers revision %s, which a move of today's page would send", route.name, route.kind, *node.Revision)
		}
		apitest.WantStatus(t, route.name, rig.patchWords(route, address, route.edit("Other words.")), http.StatusOK)
		if after := rig.wordsRevision(route.name, address); after == before {
			t.Errorf("%s: the edit left words_revision at %s", route.name, before)
		}
	}

	question := rig.ask(issue, "")
	rig.wordsRevision("an open question", question)
	rig.answer(question)
	if node := rig.treeNode(question); node.WordsRevision != nil {
		t.Errorf("an answered question, whose words no edit changes, answers words_revision %s", *node.WordsRevision)
	}
	gone := rig.post("Taken back.", issue, "")
	rig.comment("alice", map[string]any{"body": "It keeps the thread.", "reply_to": addressedNode(gone).ID})
	apitest.WantStatus(t, "delete the comment", apitest.DispatchRequest(t, rig.handler, http.MethodDelete,
		"/api/v1/comments/"+addressedNode(gone).ID, nil, "alice"), http.StatusOK)
	if node := rig.treeNode(gone); node.State != "deleted" || node.WordsRevision != nil {
		t.Errorf("the deleted comment is %s and answers words_revision %v, want deleted and none", node.State, node.WordsRevision)
	}
}

func TestAnEditThatNamesTheRevisionOfItsWordsIsWrittenOverThatRevisionAlone(t *testing.T) {
	t.Parallel()
	rig := newTreeOrderRig(t)
	for _, route := range wordsRoutes {
		t.Run(route.name, func(t *testing.T) {
			rig := treeOrderRig{rig.nodeOperationsRig}
			rig.t = t
			address := route.under(rig)
			read := rig.wordsRevision("the page's read", address)

			written := apitest.DecodeBody[wordsAnswer](t, apitest.WantStatus(t, "an edit over the words it read",
				rig.patchWords(route, address, route.edit("The second words.", "words_revision", read)), http.StatusOK))
			current := rig.wordsRevision("after the edit", address)
			if written.words() != "The second words." || written.WordsRevision == nil || *written.WordsRevision != current || current == read {
				t.Fatalf("the edit over %s answers %q at %v, want its words at the tree's new revision %s", read, written.words(), written.WordsRevision, current)
			}

			events := eventRows(t, rig)
			for _, old := range []struct{ name, revision string }{
				{"the revision before", read}, {"no number", "the first"}, {"an empty revision", ""},
			} {
				response := rig.patchWords(route, address, route.edit("Older words.", "words_revision", old.revision))
				t.Logf("an edit over %s: status=%d body=%s", old.name, response.Code, response.Body.String())
				if response.Code != http.StatusConflict {
					t.Fatalf("an edit over %s: status=%d body=%s, want 409", old.name, response.Code, response.Body.String())
				}
				refused := apitest.DecodeBody[wordsRefusal](t, response)
				if refused.Code != "NODE_CHANGED" || refused.Error == "" || refused.Node != address || refused.CurrentRevision != nil ||
					refused.CurrentWordsRevision == nil || *refused.CurrentWordsRevision != current {
					t.Fatalf("an edit over %s answers %+v, want NODE_CHANGED naming %s at current_words_revision %s and no current_revision",
						old.name, refused, address, current)
				}
			}
			if node := rig.treeNode(address); node.Text != "The second words." || *node.WordsRevision != current {
				t.Fatalf("after the refused edits the %s holds %q at %s, want the second words at %s", route.kind, node.Text, *node.WordsRevision, current)
			}
			if after := eventRows(t, rig); after != events {
				t.Fatalf("the refused edits appended %d events, want none", after-events)
			}

			unnamed := apitest.DecodeBody[wordsAnswer](t, apitest.WantStatus(t, "an edit that names no revision",
				rig.patchWords(route, address, route.edit("The third words.")), http.StatusOK))
			if last := rig.wordsRevision("after the edit that names none", address); unnamed.words() != "The third words." ||
				unnamed.WordsRevision == nil || *unnamed.WordsRevision != last || last == current {
				t.Fatalf("an edit that names no revision answers %q at %v, want its words at the tree's new revision %s", unnamed.words(), unnamed.WordsRevision, last)
			}
		})
	}
}

func TestADeleteThatNamesTheRevisionOfItsWordsDeletesOverThatRevisionAlone(t *testing.T) {
	t.Parallel()
	rig := newTreeOrderRig(t)
	address := rig.post("The first words.", "dispatch://"+rig.issue, "")
	rig.comment("alice", map[string]any{"body": "It keeps the thread.", "reply_to": addressedNode(address).ID})
	route := wordsRoutes[1]
	read := rig.wordsRevision("the page's read", address)
	apitest.WantStatus(t, "an edit from another tab", rig.patchWords(route, address, route.edit("Words from another tab.")), http.StatusOK)
	current := rig.wordsRevision("after the other tab's edit", address)
	remove := func(revision string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.handler, http.MethodDelete,
			"/api/v2/comments/"+addressedNode(address).ID+"?words_revision="+revision, nil, "alice")
	}

	events := eventRows(t, rig)
	response := remove(read)
	if response.Code != http.StatusConflict {
		t.Fatalf("a delete over %s after the words moved to %s: status=%d body=%s, want 409", read, current, response.Code, response.Body.String())
	}
	refused := apitest.DecodeBody[wordsRefusal](t, response)
	if refused.Code != "NODE_CHANGED" || refused.Node != address || refused.CurrentWordsRevision == nil || *refused.CurrentWordsRevision != current {
		t.Fatalf("a delete over changed words answers %+v, want NODE_CHANGED naming %s at current_words_revision %s", refused, address, current)
	}
	if node := rig.treeNode(address); node.State == "deleted" || node.Text != "Words from another tab." {
		t.Fatalf("after the refused delete the post is %s holding %q, want its words from the other tab", node.State, node.Text)
	}
	if after := eventRows(t, rig); after != events {
		t.Fatalf("the refused delete appended %d events, want none", after-events)
	}

	apitest.WantStatus(t, "a delete over the words it read", remove(current), http.StatusOK)
	if node := rig.treeNode(address); node.State != "deleted" {
		t.Fatalf("after a delete over its current words the post is %s, want deleted", node.State)
	}
}

func TestAKeyedRepeatOfAnEditOverItsWordsAnswersAsTheEditDid(t *testing.T) {
	t.Parallel()
	rig := newTreeOrderRig(t)
	for _, route := range wordsRoutes {
		t.Run(route.name, func(t *testing.T) {
			rig := treeOrderRig{rig.nodeOperationsRig}
			rig.t = t
			address := route.under(rig)
			read, key := rig.wordsRevision("the page's read", address), uuid.NewString()
			send := func() *httptest.ResponseRecorder {
				return apitest.KeyedRequest(t, rig.handler, http.MethodPatch, route.path+addressedNode(address).ID,
					route.edit("The second words.", "words_revision", read), "alice", key)
			}
			first := apitest.WantStatus(t, "the edit", send(), http.StatusOK)
			again := apitest.WantStatus(t, "its repeat", send(), http.StatusOK)
			if !apitest.Replayed(again) {
				t.Fatal("the repeat is no replay")
			}
			written, repeated := apitest.DecodeBody[map[string]any](t, first), apitest.DecodeBody[map[string]any](t, again)
			if written["words_revision"] != rig.wordsRevision("after the edit", address) || !reflect.DeepEqual(repeated, written) {
				t.Fatalf("the repeat answers %v, want what the edit answered, %v", repeated, written)
			}

			apitest.WantStatus(t, "a later edit", rig.patchWords(route, address, route.edit("The third words.")), http.StatusOK)
			apitest.WantStatus(t, "the repeat after a later edit", send(), http.StatusOK)
			if node := rig.treeNode(address); node.Text != "The third words." {
				t.Fatalf("the repeat left the %s at %q, want the later edit's words", route.kind, node.Text)
			}
		})
	}
}

func TestAKeyedRepeatAnswersOneRevisionWithItsWordsWhileLaterEditsCommit(t *testing.T) {
	t.Parallel()
	afterEach := &apitest.StatementHook{Request: "the repeat"}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: afterEach})
	issue := apitest.CreateInteractionIssue(t, handler, "TREE", "A conversation tree", "The quick brown fox jumps.\n")
	rig := treeOrderRig{nodeOperationsRig{t: t, handler: handler, database: database, issue: issue.Key}}
	for _, route := range wordsRoutes {
		t.Run(route.name, func(t *testing.T) {
			rig := treeOrderRig{rig.nodeOperationsRig}
			rig.t = t
			address, key := route.under(rig), uuid.NewString()
			send := func(handler http.Handler) wordsAnswer {
				response := apitest.KeyedRequest(t, handler, http.MethodPatch, route.path+addressedNode(address).ID,
					route.edit("The second words."), "alice", key)
				return apitest.DecodeBody[wordsAnswer](t, apitest.WantStatus(t, "the keyed edit", response, http.StatusOK))
			}
			first := send(rig.handler)
			revisions := map[string]string{first.words(): first.revision()}
			afterEach.After = func() {
				words := fmt.Sprintf("The words of later edit %d.", len(revisions))
				response := rig.patchWords(route, address, route.edit(words))
				var edited wordsAnswer
				if err := json.Unmarshal(response.Body.Bytes(), &edited); err != nil || response.Code != http.StatusOK {
					t.Errorf("a later edit: status=%d body=%s, want 200", response.Code, response.Body.String())
				}
				revisions[words] = edited.revision()
			}
			repeated := send(afterEach.On(rig.handler))
			if len(revisions) == 1 {
				t.Fatal("no edit committed while the repeat ran")
			}
			if want := revisions[repeated.words()]; repeated.revision() != want {
				t.Fatalf("the repeat answers %q at words_revision %s, want %s, the revision of those words", repeated.words(), repeated.revision(), want)
			}
		})
	}
}

func TestOfTwoEditsOverOneRevisionSentAtOnceOneIsWritten(t *testing.T) {
	t.Parallel()
	rig := newTreeOrderRig(t)
	for _, route := range wordsRoutes {
		t.Run(route.name, func(t *testing.T) {
			rig := treeOrderRig{rig.nodeOperationsRig}
			rig.t = t
			address := route.under(rig)
			read := rig.wordsRevision("both pages' read", address)
			hold := apitest.HoldIssueElsewhere(t, rig.database, rig.issue)
			words := [2]string{"From one tab.", "From the other."}
			var answers [2]chan *httptest.ResponseRecorder
			for index := range words {
				answers[index] = make(chan *httptest.ResponseRecorder, 1)
				go func() {
					answers[index] <- rig.patchWords(route, address, route.edit(words[index], "words_revision", read))
				}()
			}
			apitest.WaitForDatabaseLocks(t, hold.Tx, 1)
			hold.Release()
			statuses, kept := []int{}, ""
			for index := range answers {
				response := apitest.AwaitResponse(t, answers[index])
				statuses = append(statuses, response.Code)
				if response.Code == http.StatusOK {
					kept = words[index]
				}
			}
			slices.Sort(statuses)
			if !slices.Equal(statuses, []int{http.StatusOK, http.StatusConflict}) {
				t.Fatalf("two edits over revision %s answer %v, want one 200 and one 409", read, statuses)
			}
			if node := rig.treeNode(address); node.Text != kept {
				t.Fatalf("the %s holds %q, want %q, the words of the edit that was written", route.kind, node.Text, kept)
			}
		})
	}
}

func TestEveryEditOfAPostsWordsRaisesTheirRevision(t *testing.T) {
	t.Parallel()
	rig := newTreeOrderRig(t)
	issue := "dispatch://" + rig.issue
	raises := func(name, address string, edit func()) {
		t.Helper()
		before := rig.wordsRevision(name, address)
		edit()
		if after := rig.wordsRevision(name, address); after == before {
			t.Errorf("%s left words_revision at %s", name, before)
		}
	}
	patch := func(name, path, login string, body map[string]any) {
		t.Helper()
		if login == nodeOperationsAgent {
			body["actor"] = apitest.SessionActor()
			apitest.WantStatus(t, name, apitest.SessionRequest(t, rig.handler, http.MethodPatch, path, body), http.StatusOK)
			return
		}
		apitest.WantStatus(t, name, apitest.DispatchRequest(t, rig.handler, http.MethodPatch, path, body, login), http.StatusOK)
	}

	comment := rig.post("One.\n\nTwo.", issue, "")
	commentID := addressedNode(comment).ID
	raises("PUT of the comment's body", comment, func() {
		_, etag := testserver.CommentBodyRead(t, rig.handler, commentID)
		apitest.WantStatus(t, "PUT the body", apitest.PutCommentBody(t, rig.handler, commentID, []string{etag},
			map[string]any{"body": "One.\n\nThree."}), http.StatusOK)
	})
	raises("a comment edit that adds an empty line alone", comment, func() {
		patch("add an empty line", "/api/v2/comments/"+commentID, "alice", map[string]any{"body": "One.\n\n\nThree."})
	})

	question := rig.ask(issue, "")
	askID := addressedNode(question).ID
	raises("the v1 reword of a question by its own session", question, func() {
		patch("reword it on v1", "/api/v1/asks/"+askID, nodeOperationsAgent, map[string]any{"question": "What comes next?"})
	})
	raises("the v2 reword of a question by a person", question, func() {
		patch("reword it on v2", "/api/v2/asks/"+askID, "alice", map[string]any{"question": "What comes after?"})
	})
	raises("a reword of a question's options", question, func() {
		patch("reword its options", "/api/v2/asks/"+askID, "alice",
			map[string]any{"options": []map[string]string{{"label": "Now"}, {"label": "Later"}}})
	})
}

// A server that indexes no blocks writes a post that no index has counted, and the counter then
// reads 0, as it does where the post has no counter.
func TestAPostWhoseWordsNoIndexCountedIsHeldToRevisionZero(t *testing.T) {
	t.Parallel()
	rig := newTreeOrderRig(t)
	for _, route := range wordsRoutes {
		address := route.under(rig)
		if tag, err := rig.database.Pool.Exec(context.Background(),
			`delete from `+route.kind+`_block_state where `+route.kind+`_id = $1::uuid`, addressedNode(address).ID); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("drop the counter of %s: %d rows, %v", address, tag.RowsAffected(), err)
		}
		if read := rig.wordsRevision(route.name, address); read != "0" {
			t.Fatalf("%s: a %s with no counter answers words_revision %s, want 0", route.name, route.kind, read)
		}
		if response := rig.patchWords(route, address, route.edit("Other words.", "words_revision", "1")); response.Code != http.StatusConflict {
			t.Errorf("%s: an edit over revision 1: status=%d body=%s, want 409", route.name, response.Code, response.Body.String())
		}
		apitest.WantStatus(t, route.name, rig.patchWords(route, address, route.edit("Other words.", "words_revision", "0")), http.StatusOK)
		if read := rig.wordsRevision(route.name, address); read != "1" {
			t.Errorf("%s: the edit left words_revision at %s, want 1", route.name, read)
		}
	}
}

func TestAHandOnOfAQuestionTakesNoRevisionOfItsWords(t *testing.T) {
	t.Parallel()
	rig := newTreeOrderRig(t)
	question := rig.ask("dispatch://"+rig.issue, "")
	rig.refused("hand the question on over its words", apitest.DispatchRequest(t, rig.handler, http.MethodPatch,
		"/api/v2/asks/"+addressedNode(question).ID, map[string]any{"asked_of": "alice", "words_revision": "1"}, "alice"),
		http.StatusBadRequest, "INVALID_ASK")
}

// The page sends a node's revision on each of its operations where the read gave one. A post's
// place and its words change apart, so an edit of the words refuses no move.
func TestAMoveOfAPostAsThePageSendsItIsWrittenAfterAnEditOfItsWords(t *testing.T) {
	t.Parallel()
	rig := newTreeOrderRig(t)
	above := rig.post("Above them.", "dispatch://"+rig.issue, "")
	first := rig.post("First beneath.", above, "")
	want := []string{first}
	for _, route := range wordsRoutes {
		address := route.under(rig)
		page := rig.treeNode(address)
		apitest.WantStatus(t, route.name, rig.patchWords(route, address, route.edit("Edited in another tab.")), http.StatusOK)
		op := moveOp(address, above, "after", want[len(want)-1])
		if page.Revision != nil {
			op["revision"] = *page.Revision
		}
		rig.write("move the "+route.kind+" after an edit of its words", "alice", op)
		want = append(want, address)
		rig.wantOrder("the moved "+route.kind, above, want...)
	}
}
