//go:build testhooks

package rest_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestTheAnswersRouteListsATakenDirectPostAndAMovedDirectMessage: v1 GET /agents/S/answers, its
// after read and its v2 row list a person's new direct post to S, which S took, and a person's
// moved direct message to S, whose attempt to S, copied with it, S had taken, each with its body,
// to the person and to a credential that names another session, as main lists a direct message.
// The v2 row, and a v1 reader that sends targeted_comments, get both as comments
// marked targeted. A v1 reader that does not gets the moved message, which the base's message frame
// brought to S, as a message marked targeted, and the direct post, like a mention of S, as a comment
// with no mark. A flag value other than one true or false is 400 INVALID_QUERY on each v1 read, and
// the v2 row takes no flag at all.
func TestTheAnswersRouteListsATakenDirectPostAndAMovedDirectMessage(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	cursor := apitest.DecodeBody[displaymodel.SessionAnswersResponse](t,
		apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/agents/"+apitest.DirectSession+"/answers", nil, "alice")).Cursor
	if cursor == "" {
		t.Fatal("the first read answered no cursor")
	}

	postText := apitest.DirectText("A new direct post S takes.")
	post := rig.Post(t, apitest.DirectSession, postText)
	if taken := rig.Take(t, post, 1, apitest.DirectSession, nil); taken.Code != http.StatusOK {
		t.Fatalf("S's take of the direct post: status=%d body=%s", taken.Code, taken.Body.String())
	}

	movedText := apitest.DirectText("A base direct message S took.")
	moved := rig.CarriedMessage(t, model.Actor{Kind: "user", ID: "alice"}, "session:"+apitest.DirectSession, apitest.DirectSession, model.DeliveryStateSent, movedText)
	apitest.SeedExec(t, rig.Database, "the base's take of the moved message's attempt", `
		update comment_deliveries set accepted_at = now(), accepted_as = 'user_turn' where comment_id = $1`, moved)
	apitest.SeedExec(t, rig.Database, "the base's send receipt of the moved message's attempt", `
		with receipt as (
			insert into events (seq, type, actor, payload, notify)
			values (0, 'message.delivery', '{"kind":"user","id":"alice"}',
			        jsonb_build_object('message_id', $1::text, 'attempt', 1, 'delivery', 'steer', 'session_id', $2::text,
			                           'target', 'session:' || $2, 'state', 'sent'), false)
			returning id
		), published as (
			insert into event_delivery_state (id, published_at) select id, now() from receipt
		)
		insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id, state, settled_at, receipt_event_id)
		select 'message', $1::uuid, 'session:' || $2, 1, $2, 'direct', 'steer', $1::text || ':steer', 'sent', now(), id from receipt`,
		moved, apitest.DirectSession)
	mentionText := apitest.DirectText("An issue post sent to S.")
	mention := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, rig.Handler, rig.Issue, map[string]any{
		"body": mentionText, "mentions": []map[string]any{{"target": "session:" + apitest.DirectSession}},
	}))
	testserver.AwaitIntentsSettled(t, rig.Database, mention.ID)

	type shape struct {
		kind     string
		targeted bool
	}
	texts := map[string]string{post: postText, moved: movedText, mention.ID: mentionText}
	other := rig.SessionToken(apitest.StrangerSession, false)
	for _, caller := range []struct {
		name string
		read func(t *testing.T, path string) *httptest.ResponseRecorder
	}{
		{"the person", func(t *testing.T, path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, "alice")
		}},
		{"a credential that names another session", func(t *testing.T, path string) *httptest.ResponseRecorder {
			return rig.AsSession(t, other, http.MethodGet, path, nil)
		}},
	} {
		flagged := map[string]shape{post: {model.SessionAnswerKindComment, true}, moved: {model.SessionAnswerKindComment, true}}
		unflagged := map[string]shape{post: {model.SessionAnswerKindComment, false}, moved: {model.SessionAnswerKindMessage, true}}
		if caller.name == "the person" {
			flagged[mention.ID] = shape{model.SessionAnswerKindComment, true}
			unflagged[mention.ID] = shape{model.SessionAnswerKindComment, false}
		}
		for _, read := range []string{"v1", "v1 after", "v2", "v1 with no flag", "v1 after with no flag"} {
			t.Run(fmt.Sprintf("%s, %s", caller.name, read), func(t *testing.T) {
				query, want := url.Values{"targeted_comments": {"true"}}, flagged
				read, noFlag := strings.CutSuffix(read, " with no flag")
				if noFlag {
					query, want = url.Values{}, unflagged
				}
				path := "/api/v1/agents/" + apitest.DirectSession + "/answers"
				switch read {
				case "v1 after":
					query.Set("after", cursor)
				case "v2":
					query.Del("targeted_comments")
					path = "/api/v2/agents/" + apitest.DirectSession + "/answers"
				}
				path += "?" + query.Encode()
				response := caller.read(t, path)
				if response.Code != http.StatusOK {
					t.Fatalf("GET %s: status=%d body=%s", path, response.Code, response.Body.String())
				}
				var items []displaymodel.SessionAnswerWithTrees
				switch read {
				case "v1":
					items = apitest.DecodeBody[displaymodel.SessionAnswersResponse](t, response).Items
				case "v1 after":
					items = apitest.DecodeBody[displaymodel.SessionAnswersChanges](t, response).Changed
				case "v2":
					items = apitest.DecodeBody[conversations.SessionAnswersV2ForTest](t, response).Items
				}
				got := map[string]shape{}
				for _, item := range items {
					if _, seeded := want[item.ID]; !seeded {
						continue
					}
					got[item.ID] = shape{item.Kind, item.Targeted}
					if item.Text != texts[item.ID] {
						t.Errorf("%s comes with the text %q, want %q", item.ID, item.Text, texts[item.ID])
					}
				}
				if len(got) != len(want) {
					t.Fatalf("GET %s lists %v, want %v: %s", path, got, want, response.Body.String())
				}
				for id, wanted := range want {
					if got[id] != wanted {
						t.Errorf("GET %s gives %s as %+v, want %+v", path, id, got[id], wanted)
					}
				}
			})
		}
	}
	for _, path := range []string{
		"/api/v1/agents/" + apitest.DirectSession + "/answers?targeted_comments=yes",
		"/api/v1/agents/" + apitest.DirectSession + "/answers?" + url.Values{"after": {cursor}, "targeted_comments": {"yes"}}.Encode(),
	} {
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, "alice")
		if response.Code != http.StatusBadRequest || apitest.ResponseCode(t, response) != "INVALID_QUERY" {
			t.Errorf("GET %s: status=%d body=%s, want 400 INVALID_QUERY", path, response.Code, response.Body.String())
		}
	}
	path := "/api/v2/agents/" + apitest.DirectSession + "/answers?targeted_comments=true"
	response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, "alice")
	if response.Code != http.StatusBadRequest || apitest.ResponseCode(t, response) != "QUERY_KEY_UNKNOWN" {
		t.Errorf("GET %s: status=%d body=%s, want 400 QUERY_KEY_UNKNOWN", path, response.Code, response.Body.String())
	}
}
