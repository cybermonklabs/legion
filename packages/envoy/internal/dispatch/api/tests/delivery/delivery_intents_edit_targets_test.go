//go:build testhooks

package delivery_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"
)

// An edit stores the text it is given, as it did at the base: before dispatch://INFRA-7343 the
// edit of a comment (editCommentAs) wrote no mention row and refused no body for the parties it
// names, and the clients already deployed (the web app's editor, the dispatch command) edit a
// comment on that contract. INFRA-7343's R1 adds only that the edit commits an intent for each
// delivery target it adds, while the comment holds fewer than maxCommentMentions mentions, in the
// body's order; a target past that bound stays text in the stored body, with no mention, no attempt
// and no intent (the architect's decision, dispatch://INFRA-7343/comment/29cb30a4-2047-401c-911b-181b34bd74f6).
// So an edit whose body names more delivery targets than a comment's create takes is stored, on
// /api/v1 and on /api/v2, is not answered 400 MENTION_INPUT - a code the committed /api/v2 document
// does not list for PATCH /api/v2/comments/{id} - and leaves the comment holding the first
// maxCommentMentions of them as its mentions, which the edit's own answer names too.
func TestACommentEditNamingMoreTargetsThanACreateTakesIsStoredAsAtTheBase(t *testing.T) {
	t.Parallel()
	listener, _ := apitest.PartyListener(t)
	defer listener.Close()
	handler, database := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "An edit names eleven targets", "before")

	names := make([]string, 0, conversations.MaxCommentMentionsForTest+1)
	targets := make([]string, 0, conversations.MaxCommentMentionsForTest+1)
	for index := range conversations.MaxCommentMentionsForTest + 1 {
		names = append(names, fmt.Sprintf("[s%d](dispatch://agent/s-eleven-%d)", index, index))
		targets = append(targets, fmt.Sprintf("session:s-eleven-%d", index))
	}
	body := "Text after the edit, naming " + strings.Join(names, ", ") + "."
	held := slices.Sorted(slices.Values(targets[:conversations.MaxCommentMentionsForTest]))
	targetsOf := func(mentions []apitest.CommentMentionRead) []string {
		out := make([]string, 0, len(mentions))
		for _, mention := range mentions {
			out = append(out, mention.Target)
		}
		return slices.Sorted(slices.Values(out))
	}
	for _, route := range []string{"/api/v1/comments/", "/api/v2/comments/"} {
		created := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
			"body": "Text before the edit, naming nobody.",
		}))
		response := apitest.DispatchRequest(t, handler, http.MethodPatch, route+created.ID, map[string]any{"body": body}, "alice")
		if response.Code != http.StatusOK {
			t.Errorf("PATCH %s{id} with a body naming %d delivery targets answered %d %s, want 200 and the body stored: the edit stored any text at the base",
				route, conversations.MaxCommentMentionsForTest+1, response.Code, strings.TrimSpace(response.Body.String()))
			continue
		}
		if route == "/api/v1/comments/" {
			if answered := targetsOf(apitest.DecodeBody[apitest.MentionedCommentRead](t, response).Mentions); !slices.Equal(answered, held) {
				t.Errorf("PATCH %s{id} answered the mentions %q, want the first %d targets of the body: %q", route, answered, conversations.MaxCommentMentionsForTest, held)
			}
		}
		got := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/comments/"+created.ID, nil, "alice")
		if got.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/comments/%s: status=%d body=%s", created.ID, got.Code, got.Body.String())
		}
		read := apitest.DecodeBody[struct {
			Comment apitest.MentionedCommentRead `json:"comment"`
		}](t, got).Comment
		if read.Body != body {
			t.Errorf("after PATCH %s{id} the comment's body reads %q, want the text the edit sent", route, read.Body)
		}
		if mentions := targetsOf(read.Mentions); !slices.Equal(mentions, held) {
			t.Errorf("after PATCH %s{id} the comment holds the mentions %q, want the first %d targets of the body: %q", route, mentions, conversations.MaxCommentMentionsForTest, held)
		}
		var intended []string
		for _, intent := range testserver.IntentsOf(t, database, created.ID) {
			intended = append(intended, intent.Target)
		}
		if intended = slices.Sorted(slices.Values(intended)); !slices.Equal(intended, held) {
			t.Errorf("after PATCH %s{id} the comment's delivery intents target %q, want one for each of the first %d targets: %q", route, intended, conversations.MaxCommentMentionsForTest, held)
		}
	}
}
