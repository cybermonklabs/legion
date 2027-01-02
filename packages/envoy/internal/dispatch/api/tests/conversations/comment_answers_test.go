//go:build testhooks

package conversations_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func requireAnswers(t *testing.T, what string, got *string, want *string) {
	t.Helper()
	switch {
	case want == nil && got != nil:
		t.Fatalf("%s answers = %s, want null", what, *got)
	case want != nil && got == nil:
		t.Fatalf("%s answers = null, want %s", what, *want)
	case want != nil && *got != *want:
		t.Fatalf("%s answers = %s, want %s", what, *got, *want)
	}
}

func requireReplyTo(t *testing.T, what string, got *string, want string) {
	t.Helper()
	if got == nil || *got != want {
		t.Fatalf("%s reply_to = %v, want %s", what, got, want)
	}
}

// A reply keeps the comment it answers. The write climbs the reply chain to the head of the
// thread before it stores, so reply_to holds the head and the comment the writer answered was
// lost; comments.answers holds the comment the request named. In a three-deep thread the leaf's
// reply_to is still the root, exactly as before, and its answers is the middle comment; a reply
// to the root records the root in both, so a reader never has to guess which replies carry it.
func TestAReplyKeepsTheCommentItAnswers(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Nested replies", "A spec")

	root := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "The root."}, "alice")
	if root.ReplyTo != nil {
		t.Fatalf("the root's reply_to = %s, want null", *root.ReplyTo)
	}
	requireAnswers(t, "the root", root.Answers, nil)

	middle := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "On the root.", "reply_to": root.ID,
	}, "bob")
	requireReplyTo(t, "a reply to the root", middle.ReplyTo, root.ID)
	requireAnswers(t, "a reply to the root", middle.Answers, &root.ID)

	leaf := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "On the reply.", "reply_to": middle.ID,
	}, "alice")
	requireReplyTo(t, "a reply to a reply", leaf.ReplyTo, root.ID)
	requireAnswers(t, "a reply to a reply", leaf.Answers, &middle.ID)

	for _, row := range []struct {
		what string
		id   string
		want *string
	}{
		{"the root's row", root.ID, nil},
		{"the middle comment's row", middle.ID, &root.ID},
		{"the leaf's row", leaf.ID, &middle.ID},
	} {
		var stored *string
		if err := database.Pool.QueryRow(context.Background(),
			`select answers::text from comments where id = $1`, row.id).Scan(&stored); err != nil {
			t.Fatalf("read answers of %s: %v", row.what, err)
		}
		requireAnswers(t, row.what, stored, row.want)
	}

	read := apitest.ReadCommentThread(t, handler, leaf.ID)
	requireReplyTo(t, "GET the leaf", read.Comment.ReplyTo, root.ID)
	requireAnswers(t, "GET the leaf", read.Comment.Answers, &middle.ID)
	if len(read.Replies) != 0 {
		t.Fatalf("the leaf's replies = %#v, want none", read.Replies)
	}
	focused := apitest.ReadCommentThread(t, handler, middle.ID)
	if len(focused.Replies) != 1 || focused.Replies[0].ID != leaf.ID {
		t.Fatalf("the focused reply's chain = %#v, want the leaf %s", focused.Replies, leaf.ID)
	}
	requireAnswers(t, "the leaf in the focused read", focused.Replies[0].Answers, &middle.ID)
	requireReplyTo(t, "the leaf in the focused read", focused.Replies[0].ReplyTo, root.ID)
	thread := apitest.ReadCommentThread(t, handler, root.ID)
	if len(thread.Replies) != 2 {
		t.Fatalf("the root's replies = %#v, want the two replies", thread.Replies)
	}
	for _, reply := range thread.Replies {
		requireReplyTo(t, "a reply in the root's thread", reply.ReplyTo, root.ID)
		switch reply.ID {
		case middle.ID:
			requireAnswers(t, "the middle comment in the thread read", reply.Answers, &root.ID)
		case leaf.ID:
			requireAnswers(t, "the leaf in the thread read", reply.Answers, &middle.ID)
		default:
			t.Fatalf("the root's thread holds an unexpected reply %s", reply.ID)
		}
	}
	for _, comment := range apitest.ListIssueComments(t, handler, issue.Key) {
		switch comment.ID {
		case root.ID:
			requireAnswers(t, "the root in the issue's comment list", comment.Answers, nil)
		case middle.ID:
			requireAnswers(t, "the middle comment in the issue's comment list", comment.Answers, &root.ID)
		case leaf.ID:
			requireAnswers(t, "the leaf in the issue's comment list", comment.Answers, &middle.ID)
		}
	}

	descendant := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "Below the leaf.", "reply_to": leaf.ID,
	}, "bob")
	apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "On the root, not the middle comment.", "reply_to": root.ID,
	}, "alice")
	focused = apitest.ReadCommentThread(t, handler, middle.ID)
	if len(focused.Replies) != 2 || focused.Replies[0].ID != leaf.ID || focused.Replies[1].ID != descendant.ID {
		t.Fatalf("the focused reply's chain = %#v, want %s then %s", focused.Replies, leaf.ID, descendant.ID)
	}
}

// A reply that names an ask and no comment answers no comment: its thread hangs under the ask,
// which ask_id records, and answers stays null.
func TestAReplyNamingAnAskAnswersNoComment(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Replies to an ask", "A spec")
	ask := apitest.CreatePartAsk(t, handler, issue.Key, "Which day do we ship?")

	onAsk := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "Monday works.", "ask_id": ask.ID,
	}, "alice")
	if onAsk.AskID == nil || *onAsk.AskID != ask.ID {
		t.Fatalf("the reply's ask_id = %v, want %s", onAsk.AskID, ask.ID)
	}
	requireAnswers(t, "a reply naming the ask", onAsk.Answers, nil)
	if onAsk.ReplyTo != nil {
		t.Fatalf("a reply naming the ask has reply_to = %s, want null", *onAsk.ReplyTo)
	}
	var stored *string
	if err := database.Pool.QueryRow(context.Background(),
		`select answers::text from comments where id = $1`, onAsk.ID).Scan(&stored); err != nil {
		t.Fatalf("read answers of the ask reply: %v", err)
	}
	requireAnswers(t, "the ask reply's row", stored, nil)
	requireAnswers(t, "GET the ask reply", apitest.ReadCommentThread(t, handler, onAsk.ID).Comment.Answers, nil)

	under := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "Monday then.", "reply_to": onAsk.ID,
	}, "bob")
	if under.AskID == nil || *under.AskID != ask.ID {
		t.Fatalf("the nested reply's ask_id = %v, want the thread's ask %s", under.AskID, ask.ID)
	}
	requireAnswers(t, "a reply under the ask's thread", under.Answers, &onAsk.ID)
	focused := apitest.ReadCommentThread(t, handler, onAsk.ID)
	if len(focused.Replies) != 1 || focused.Replies[0].ID != under.ID {
		t.Fatalf("the focused ask comment's chain = %#v, want %s", focused.Replies, under.ID)
	}
}

// A reply that names a block of a comment keeps both pointers: replies_to_block for the block
// and answers for the comment it is a block of, while reply_to stays the thread's head.
func TestAReplyNamingABlockKeepsBothPointers(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A block and its comment", "A spec")
	root := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "The root."}, "alice")
	middle := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "Alpha.\n\nBeta.", "reply_to": root.ID,
	}, "bob")
	beta := &model.ReplyBlock{
		Node:    "comment/" + middle.ID + "#b2",
		Ref:     "dispatch://" + issue.Key + "/comment/" + middle.ID + "#b-b2",
		BlockID: "b2",
		Text:    "Beta.",
	}

	onBlock := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "On beta.", "reply_to": middle.ID, "reply_to_block": "b2",
	}, "alice")
	requireReplyTo(t, "a reply naming a block", onBlock.ReplyTo, root.ID)
	apitest.RequireReplyBlock(t, "a reply naming a block", onBlock.ReplyBlock, beta)
	requireAnswers(t, "a reply naming a block", onBlock.Answers, &middle.ID)

	var block, answers *string
	if err := database.Pool.QueryRow(context.Background(),
		`select replies_to_block, answers::text from comments where id = $1`, onBlock.ID).Scan(&block, &answers); err != nil {
		t.Fatalf("read the reply's pointers: %v", err)
	}
	if block == nil || *block != beta.Node {
		t.Fatalf("replies_to_block = %v, want %s", block, beta.Node)
	}
	requireAnswers(t, "the row of a reply naming a block", answers, &middle.ID)

	read := apitest.ReadCommentThread(t, handler, onBlock.ID)
	apitest.RequireReplyBlock(t, "GET a reply naming a block", read.Comment.ReplyBlock, beta)
	requireAnswers(t, "GET a reply naming a block", read.Comment.Answers, &middle.ID)
	parentRef := "dispatch://" + issue.Key + "/comment/" + middle.ID
	if edges := apitest.ReadGraph(t, handler, url.Values{"to": {parentRef}}).Edges; len(edges) != 1 ||
		edges[0].Kind != "replies_to" || edges[0].Node.ID != onBlock.ID || edges[0].Block == nil || edges[0].Block.Ref != beta.Ref {
		t.Errorf("a nested comment's block reply is listed %#v, want once under its block", edges)
	}
	if edges := apitest.ReadGraph(t, handler, url.Values{"to": {parentRef}, "kind": {"answers"}}).Edges; len(edges) != 1 ||
		edges[0].Kind != "answers" || edges[0].Node.ID != onBlock.ID {
		t.Fatalf("explicit answers to the nested comment = %#v, want its block reply", edges)
	}
	replyRef := "dispatch://" + issue.Key + "/comment/" + onBlock.ID
	links := apitest.ReadGraph(t, handler, url.Values{"from": {replyRef}}).Edges
	if len(links) != 2 {
		t.Errorf("a block reply's default links = %#v, want its thread and block parent", links)
	}
	for _, edge := range links {
		if edge.Kind != "replies_to" || (edge.Node.ID != root.ID && edge.Node.ID != beta.Node) {
			t.Errorf("a block reply's default links duplicate its parent answer: %#v", edge)
		}
	}
	if edges := apitest.ReadGraph(t, handler, url.Values{"from": {replyRef}, "kind": {"answers"}}).Edges; len(edges) != 1 ||
		edges[0].Kind != "answers" || edges[0].Node.ID != middle.ID {
		t.Fatalf("the block reply's explicit answers = %#v, want its nested parent", edges)
	}
	apitest.RequireEdit(t, "remove the nested parent's block", apitest.DispatchRequest(t, handler, http.MethodPatch,
		"/api/v2/comments/"+middle.ID, map[string]any{"body": "Alpha."}, "bob"))
	if edges := apitest.ReadGraph(t, handler, url.Values{"to": {parentRef}}).Edges; len(edges) != 1 ||
		edges[0].Kind != "answers" || edges[0].Node.ID != onBlock.ID {
		t.Fatalf("a reply to a removed nested block = %#v, want its whole-comment answer", edges)
	}
}

// A delivery callback's reply answers the comment it was handed, not the head of that comment's
// thread: its reply_to climbs to the head exactly as before, and answers is comment {id}.
func TestADeliveryCallbackReplyAnswersTheCommentItWasHanded(t *testing.T) {
	t.Parallel()
	const sessions = `[{"session_id":"s1","title":"planner","capabilities":["btw","steer"]}]`
	clock := clocktest.Held()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			apitest.WriteSessionRecordAt(t, w, sessions, "s1", clock.Now())
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	handler, database := testserver.NewTargetedMessageHandlerOn(t, listener.URL, clock)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A callback's reply", "before")

	root := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "The root."}, "alice")
	mentioned := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Can this ship, @s1?", "reply_to": root.ID,
		"mentions": []map[string]any{{"target": "session:s1"}},
	}))
	testserver.AwaitIntentsSettled(t, database, mentioned.ID)
	requireReplyTo(t, "the mentioned reply", mentioned.ReplyTo, root.ID)

	answered := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v2/comments/"+mentioned.ID+"/replies", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "Yes, it can ship.",
	})
	if answered.Code != http.StatusCreated {
		t.Fatalf("answer the mention: status=%d body=%s", answered.Code, answered.Body.String())
	}
	reply := apitest.DecodeBody[apitest.MentionedCommentRead](t, answered)
	requireReplyTo(t, "the callback's reply", reply.ReplyTo, root.ID)
	read := apitest.ReadCommentThread(t, handler, reply.ID).Comment
	requireReplyTo(t, "GET the callback's reply", read.ReplyTo, root.ID)
	requireAnswers(t, "GET the callback's reply", read.Answers, &mentioned.ID)
}

func TestARootsDirectReplyIsReferencedOnce(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "One direct reply", "A spec")
	root := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Root."}, "alice")
	direct := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Direct.", "reply_to": root.ID}, "bob")
	rootRef := "dispatch://" + issue.Key + "/comment/" + root.ID
	directRef := "dispatch://" + issue.Key + "/comment/" + direct.ID
	for _, read := range []struct {
		query url.Values
		want  string
	}{
		{url.Values{"to": {rootRef}}, direct.ID},
		{url.Values{"from": {directRef}}, root.ID},
	} {
		edges := apitest.ReadGraph(t, handler, read.query).Edges
		if len(edges) != 1 || edges[0].Node.ID != read.want || edges[0].Kind != "replies_to" {
			t.Fatalf("%s lists %#v, want one replies_to edge to %s", read.query.Encode(), edges, read.want)
		}
	}
}

// TestAReplyIsReferencedByThePostItRepliesToAlone holds the one link of a reply, in the thread of a
// comment and in the thread of an ask: the first post lists the reply to itself, that reply lists the
// reply to it, and a request for answers gets the link between two comments under that name. The
// thread still shows every reply.
func TestAReplyIsReferencedByThePostItRepliesToAlone(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Which colour?", "A spec")
	comment := func(input map[string]any, login string) model.Comment {
		return apitest.CreateThreadComment(t, handler, issue.Key, input, login)
	}
	question := comment(map[string]any{"body": "Which colour?"}, "alice")
	ask := apitest.CreatePartAsk(t, handler, issue.Key, "Which colour?")
	for _, thread := range []struct {
		first, id, field string
		answers          []string
		replies          func() []model.Comment
	}{
		{"comment", question.ID, "reply_to", []string{"answers in the first reply"}, func() []model.Comment {
			return apitest.ReadCommentThread(t, handler, question.ID).Replies
		}},
		{"ask", ask.ID, "ask_id", nil, func() []model.Comment {
			return apitest.DecodeBody[apitest.CommentThreadRead](t, apitest.SessionRequest(t, handler, http.MethodGet, "/api/v1/asks/"+ask.ID, nil)).Replies
		}},
	} {
		t.Run(thread.first, func(t *testing.T) {
			blue := comment(map[string]any{"body": "Blue.", thread.field: thread.id}, "bob")
			why := comment(map[string]any{"body": "Why blue?", "reply_to": blue.ID}, "carol")
			names := map[string]string{thread.id: "the first post", blue.ID: "the first reply", why.ID: "the reply to it"}
			first := "dispatch://" + issue.Key + "/" + thread.first + "/" + thread.id
			reply, nested := "dispatch://"+issue.Key+"/comment/"+blue.ID, "dispatch://"+issue.Key+"/comment/"+why.ID
			for _, read := range []struct {
				direction, node, kind string
				want                  []string
			}{
				{"to", first, "replies_to", []string{"replies_to in the first reply"}},
				{"to", first, "answers", thread.answers},
				{"to", reply, "", []string{"replies_to in the reply to it"}},
				{"to", reply, "replies_to", []string{"replies_to in the reply to it"}},
				{"to", reply, "answers", []string{"answers in the reply to it"}},
				{"from", reply, "", []string{"replies_to out the first post"}},
				{"from", nested, "", []string{"replies_to out the first reply"}},
				{"from", nested, "answers", []string{"answers out the first reply"}},
				{"from", nested, "answers,replies_to", []string{"replies_to out the first reply"}},
			} {
				query := url.Values{read.direction: {read.node}}
				if read.kind != "" {
					query.Set("kind", read.kind)
				}
				var got []string
				for _, edge := range apitest.ReadGraph(t, handler, query).Edges {
					got = append(got, edge.Kind+" "+edge.Direction+" "+names[edge.Node.ID])
				}
				if !slices.Equal(got, read.want) {
					t.Errorf("%s=%s with kind=%q lists %q, want %q", read.direction, names[read.node[strings.LastIndex(read.node, "/")+1:]], read.kind, got, read.want)
				}
			}
			var shown []string
			for _, reply := range thread.replies() {
				shown = append(shown, names[reply.ID])
			}
			if want := []string{"the first reply", "the reply to it"}; !slices.Equal(shown, want) {
				t.Errorf("the thread shows the replies %q, want %q", shown, want)
			}
		})
	}
}
