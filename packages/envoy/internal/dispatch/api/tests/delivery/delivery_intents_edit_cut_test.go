//go:build testhooks

package delivery_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestAReadAtACutBeforeAnEditShowsNoMentionTheEditAdded: the edit of a comment that adds a
// mention writes that mention's comment_mentions row, dated by its added_at, so a read of the
// comment at a cut between its create and the edit shows the mention the create made alone, and a
// read after the edit - now, or at a cut past it - shows both (dispatch://INFRA-7343, plan v9,
// W2 and W3, the shapes table's comment_mentions row; the past-time read of comment_mentions,
// asof.CutReadTables). The comment's create mentions one session through its mentions member,
// and the edit's body names a second (text.ExtractAt).
func TestAReadAtACutBeforeAnEditShowsNoMentionTheEditAdded(t *testing.T) {
	t.Parallel()
	world, takeCut := testserver.NewAsOfThreadWorld(t, "CUT")
	first, added := "session:"+apitest.AsOfListenerSession, "session:s-added"
	comment := world.Comment(t, map[string]any{
		"body": "A comment that names one session at its create.", "mentions": []map[string]any{{"target": first}},
	})
	beforeEdit := takeCut()
	apitest.AwaitDatabasePast(t, api.ServerDepsForTest(world.Served).System, beforeEdit.Time())
	apitest.AsOfWrite(t, world.Handler, http.MethodPatch, "/api/v1/comments/"+comment,
		map[string]any{"body": "A comment that names one session at its create, and [another](dispatch://agent/s-added) since its edit."}, "alice")
	afterEdit := takeCut()
	apitest.AwaitDatabasePast(t, api.ServerDepsForTest(world.Served).System, afterEdit.Time())

	both := slices.Sorted(slices.Values([]string{first, added}))
	for _, version := range []string{"v1", "v2"} {
		if got := world.CommentMentionsNow(t, version, comment); !slices.Equal(got, both) {
			t.Fatalf("the %s comment list after the edit reads the comment's mentions %q, want %q: the edit that adds a mention writes its comment_mentions row (dispatch://INFRA-7343's W3)",
				version, got, both)
		}
	}
	read := "/api/v1/issues/" + world.Issue + "/comments"
	if got := world.CommentMentionsAt(t, read, comment, afterEdit); !slices.Equal(got, both) {
		t.Errorf("GET %s at a cut after the edit reads the comment's mentions %q, want %q", read, got, both)
	}
	if got := world.CommentMentionsAt(t, read, comment, beforeEdit); !slices.Equal(got, []string{first}) {
		t.Errorf("GET %s at a cut between the comment's create and its edit reads its mentions %q, want %q alone: "+
			"the read at a cut keeps a mention only where it was added at or before the cut (comment_mentions.added_at, dispatch://INFRA-7343's W2 and W3)",
			read, got, []string{first})
	}
}

func TestMeInboxReplyMentionsRespectTheCutBeforeAndAfterEdit(t *testing.T) {
	t.Parallel()
	world, takeCut := testserver.NewAsOfThreadWorld(t, "IMNT")
	ask := apitest.DecodeBody[model.Ask](t, apitest.AsOfSessionWrite(t, world.Handler, http.MethodPost,
		"/api/v1/issues/"+world.Issue+"/asks", map[string]any{"question": "Who was mentioned at the read cutoff?"})).ID
	first, added := "session:"+apitest.AsOfListenerSession, "session:s-added"
	reply := world.Comment(t, map[string]any{
		"body": "The first mention.", "ask_id": ask, "mentions": []map[string]any{{"target": first}},
	})
	beforeEdit := takeCut()
	apitest.AwaitDatabasePast(t, api.ServerDepsForTest(world.Served).System, beforeEdit.Time())
	apitest.AsOfWrite(t, world.Handler, http.MethodPatch, "/api/v1/comments/"+reply,
		map[string]any{"body": "The first mention and [one more](dispatch://agent/s-added)."}, "alice")
	afterEdit := takeCut()

	for _, target := range []string{"/api/v1/inbox?assignee=me", "/api/v2/me/inbox"} {
		t.Run(target, func(t *testing.T) {
			for _, row := range []struct {
				cut  asof.Cut
				want []string
			}{{beforeEdit, []string{first}}, {afterEdit, slices.Sorted(slices.Values([]string{first, added}))}} {
				doc, _ := world.ReadAt(t, target, row.cut)
				posts := apitest.PostsByID(doc)[reply]
				if len(posts) != 1 {
					t.Fatalf("the inbox at %s holds the reply %d times, want once", row.cut, len(posts))
				}
				mentions, _ := posts[0].Object["mentions"].([]any)
				got := make([]string, 0, len(mentions))
				for _, value := range mentions {
					mention, _ := value.(map[string]any)
					session, _ := mention["target"].(string)
					got = append(got, session)
				}
				slices.Sort(got)
				if !slices.Equal(got, row.want) {
					t.Errorf("inbox reply at %s mentions %q, want %q", row.cut, got, row.want)
				}
			}
		})
	}
}
