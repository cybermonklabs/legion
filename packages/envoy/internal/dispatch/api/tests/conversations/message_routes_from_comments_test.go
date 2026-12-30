//go:build testhooks

package conversations_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type messageRouteRig struct {
	*testserver.DirectPostRig
	contracts map[string]*testserver.TourContract
}

func newMessageRouteRig(t *testing.T) *messageRouteRig {
	t.Helper()
	contracts := map[string]*testserver.TourContract{}
	for _, path := range []string{api.OpenAPIDocumentPath, api.OpenAPIV2DocumentPath, api.OpenAPITestHooksDocumentPath} {
		contracts[path] = testserver.NewDocumentContract(t, path)
	}
	return &messageRouteRig{
		DirectPostRig: testserver.NewDirectPostRigOn(t, testserver.TestServerOptions{TestHooks: true}),
		contracts:     contracts,
	}
}

type postKind string

const (
	movedPost      postKind = "a moved post"
	releaseOnePost postKind = "a release-1 post"
	unheardSession          = "s-unheard"
)

var postKinds = []postKind{movedPost, releaseOnePost}

type written struct {
	id, body string
}

func (rig *messageRouteRig) issuePost(t *testing.T, kind postKind) written {
	t.Helper()
	body := apitest.DirectText("An issue post to S")
	if kind == releaseOnePost {
		input := apitest.Mentioning(body, "session:"+apitest.DirectSession)
		response := rig.AnsweredComment(t, "/api/v1/issues/"+rig.Issue+"/comments", input)
		id := apitest.DecodeBody[struct {
			ID string `json:"id"`
		}](t, response).ID
		testserver.AwaitIntentsSettled(t, rig.Database, id)
		return written{id: id, body: input["body"].(string)}
	}
	ctx := context.Background()
	var id string
	if err := rig.Database.Pool.QueryRow(ctx, `
		insert into messages (issue_key, author, body, target) values ($1, '{"kind":"user","id":"alice"}', $2, $3) returning id::text`,
		rig.Issue, body, "session:"+apitest.DirectSession).Scan(&id); err != nil {
		t.Fatalf("write a base issue message: %v", err)
	}
	if _, err := rig.Database.Pool.Exec(ctx, `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, envelope_id, requested_by)
		values ($1, 1, 'steer', $2, 'sent', 'envelope-moved', '{"kind":"user","id":"alice"}')`, id, apitest.DirectSession); err != nil {
		t.Fatalf("write the attempt of the base issue message %s: %v", id, err)
	}
	return written{id: id, body: body}
}

func (rig *messageRouteRig) listedPost(t *testing.T, kind postKind) written {
	t.Helper()
	if kind == movedPost {
		return rig.issuePost(t, kind)
	}
	body := apitest.DirectText("An issue message to S")
	id := apitest.CreateIssueMessage(t, rig.Handler, rig.Issue, map[string]any{
		"body": body, "target": "session:" + apitest.DirectSession, "delivery": "steer",
	}, "alice").ID
	testserver.AwaitIntentsSettled(t, rig.Database, id)
	return written{id: id, body: body}
}

func (rig *messageRouteRig) directPostTo(t *testing.T, kind postKind, session string) written {
	t.Helper()
	body := apitest.DirectText("A direct post to " + session)
	if kind == releaseOnePost {
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/agents/"+session+"/comments", map[string]any{"body": body, "delivery": "steer"}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("alice's direct post to %s: status=%d body=%s", session, response.Code, response.Body.String())
		}
		id := apitest.DecodeBody[struct {
			ID string `json:"id"`
		}](t, response).ID
		testserver.AwaitIntentsSettled(t, rig.Database, id)
		return written{id: id, body: body}
	}
	return written{id: rig.CarriedMessage(t, model.Actor{Kind: "user", ID: "alice"}, "session:"+session, session, "sent", body), body: body}
}

func decodedAnswer(t *testing.T, what string, response *httptest.ResponseRecorder) any {
	t.Helper()
	var answer any
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatalf("%s: decode %s: %v", what, response.Body.String(), err)
	}
	return answer
}

func (rig *messageRouteRig) requireMessageFields(t *testing.T, what string, message any, id, body, target, inReplyTo string) {
	t.Helper()
	read := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/comments/"+id, nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("%s: read the comment %s: status=%d body=%s", what, id, read.Code, read.Body.String())
	}
	comment := apitest.Member(decodedAnswer(t, what, read), "comment")
	for _, name := range []string{"id", "body", "issue_key", "author"} {
		got, want := apitest.Member(message, name), apitest.Member(comment, name)
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%s: the message's %s is %v, and its comment's %v", what, name, got, want)
		}
	}
	for _, name := range []string{"created_at", "deleted_at", "edited_at"} {
		if got, want := instantOf(apitest.Member(message, name)), instantOf(apitest.Member(comment, name)); got != want {
			t.Errorf("%s: the message's %s is %v, and its comment's %v", what, name, apitest.Member(message, name), apitest.Member(comment, name))
		}
	}
	if body != "" && apitest.Member(message, "body") != body {
		t.Errorf("%s: the message's body is %v, want %q", what, apitest.Member(message, "body"), body)
	}
	for name, want := range map[string]string{"target": target, "in_reply_to": inReplyTo} {
		got, _ := apitest.Member(message, name).(string)
		if got != want {
			t.Errorf("%s: the message's %s is %q, want %q", what, name, got, want)
		}
	}
}

func instantOf(value any) string {
	text, _ := value.(string)
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		return text
	}
	return at.UTC().Format(time.RFC3339Nano)
}

func (rig *messageRouteRig) requireHeld(t *testing.T, version core.ApiVersionForTest, method, pattern string, response *httptest.ResponseRecorder) any {
	t.Helper()
	if response.Code < 200 || response.Code > 299 {
		t.Fatalf("%s %s: status=%d body=%s, want a 2xx", method, pattern, response.Code, response.Body.String())
	}
	answer := decodedAnswer(t, method+" "+pattern, response)
	held := httptest.NewRecorder()
	held.Code = response.Code
	maps.Copy(held.Header(), response.Header())
	if object, ok := answer.(map[string]any); ok {
		delete(object, "advice")
		encoded, err := json.Marshal(object)
		if err != nil {
			t.Fatal(err)
		}
		held.Body.Write(encoded)
	} else {
		held.Body.Write(response.Body.Bytes())
	}
	route := *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: method, Pattern: pattern}, Version: version})
	rig.contracts[testserver.OpenAPIPathOf(route)].Hold(t, route, held)
	return decodedAnswer(t, method+" "+pattern, response)
}

type messageRouteRow struct {
	version         core.ApiVersionForTest
	method, pattern string
	call            func(t *testing.T, rig *messageRouteRig, kind postKind) *httptest.ResponseRecorder
	check           func(t *testing.T, rig *messageRouteRig, answer any)
}

func messageRouteFiles() []messageRouteRow {
	var rows []messageRouteRow
	for _, version := range []core.ApiVersionForTest{core.ApiV1ForTest, core.ApiV2ForTest} {
		prefix := fmt.Sprintf("/api/v%d", version)
		var posted, recorded written
		rows = append(rows,
			messageRouteRow{version: version, method: http.MethodGet, pattern: prefix + "/agents/{session_id}/messages",
				call: func(t *testing.T, rig *messageRouteRig, kind postKind) *httptest.ResponseRecorder {
					posted, recorded = rig.directPostTo(t, kind, apitest.DirectSession), rig.listedPost(t, kind)
					return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, prefix+"/agents/"+apitest.DirectSession+"/messages", nil, "alice")
				},
				check: func(t *testing.T, rig *messageRouteRig, answer any) {
					rows, _ := answer.([]any)
					if version == core.ApiV2ForTest {
						rows, _ = apitest.Member(answer, "items").([]any)
					}
					found := map[string]any{}
					for _, row := range rows {
						message := row
						if version == core.ApiV1ForTest {
							message = apitest.Member(row, "message")
						}
						id, _ := apitest.Member(message, "id").(string)
						found[id] = message
					}
					for _, post := range []written{posted, recorded} {
						message, held := found[post.id]
						if !held {
							t.Fatalf("the list %v lacks the conversation %s", slices.Sorted(maps.Keys(found)), post.id)
						}
						rig.requireMessageFields(t, "a listed conversation", message, post.id, post.body, "session:"+apitest.DirectSession, "")
					}
				},
			},
			messageRouteRow{version: version, method: http.MethodPost, pattern: prefix + "/agents/{session_id}/messages",
				call: func(t *testing.T, rig *messageRouteRig, kind postKind) *httptest.ResponseRecorder {
					body := map[string]any{"body": apitest.DirectText("A send"), "delivery": "steer"}
					recorded = written{}
					if kind == movedPost {
						recorded = rig.directPostTo(t, kind, apitest.DirectSession)
						body["in_reply_to"] = recorded.id
					}
					posted = written{body: body["body"].(string)}
					return apitest.DispatchRequest(t, rig.Handler, http.MethodPost, prefix+"/agents/"+apitest.DirectSession+"/messages", body, "alice")
				},
				check: func(t *testing.T, rig *messageRouteRig, answer any) {
					id, _ := apitest.Member(answer, "id").(string)
					rig.requireMessageFields(t, "the send", answer, id, posted.body, "session:"+apitest.DirectSession, recorded.id)
					if session, _ := apitest.Member(decodedAnswer(t, "the send's comment", apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/comments/"+id, nil, "alice")), "comment", "direct_session_id").(string); session != apitest.DirectSession {
						t.Errorf("the send's comment is of session %q, want a direct post of %s", session, apitest.DirectSession)
					}
				},
			},
			messageRouteRow{version: version, method: http.MethodGet, pattern: prefix + "/issues/{key}/messages",
				call: func(t *testing.T, rig *messageRouteRig, kind postKind) *httptest.ResponseRecorder {
					recorded = rig.listedPost(t, kind)
					return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, prefix+"/issues/"+rig.Issue+"/messages", nil, "alice")
				},
				check: func(t *testing.T, rig *messageRouteRig, answer any) {
					rows, _ := answer.([]any)
					if version == core.ApiV2ForTest {
						rows, _ = apitest.Member(answer, "items").([]any)
					}
					for _, row := range rows {
						message := row
						if version == core.ApiV1ForTest {
							message = apitest.Member(row, "message")
						}
						if apitest.Member(message, "id") == recorded.id {
							rig.requireMessageFields(t, "the listed thread", message, recorded.id, recorded.body, "session:"+apitest.DirectSession, "")
							return
						}
					}
					t.Fatalf("the issue's threads lack %s: %v", recorded.id, answer)
				},
			},
			messageRouteRow{version: version, method: http.MethodPost, pattern: prefix + "/issues/{key}/messages",
				call: func(t *testing.T, rig *messageRouteRig, kind postKind) *httptest.ResponseRecorder {
					body := map[string]any{"body": apitest.DirectText("An issue message"), "target": "session:" + apitest.DirectSession, "delivery": "steer"}
					recorded = written{}
					if kind == movedPost {
						recorded = rig.issuePost(t, kind)
						body = map[string]any{"body": body["body"], "in_reply_to": recorded.id}
					}
					posted = written{body: body["body"].(string)}
					return apitest.DispatchRequest(t, rig.Handler, http.MethodPost, prefix+"/issues/"+rig.Issue+"/messages", body, "alice")
				},
				check: func(t *testing.T, rig *messageRouteRig, answer any) {
					id, _ := apitest.Member(answer, "id").(string)
					rig.requireMessageFields(t, "the issue message", answer, id, posted.body, "session:"+apitest.DirectSession, recorded.id)
				},
			},
		)
		for _, read := range []struct{ method, pattern, path string }{
			{http.MethodGet, prefix + "/messages/{id}", prefix + "/messages/%s"},
			{http.MethodGet, prefix + "/messages/{id}" + map[core.ApiVersionForTest]string{core.ApiV1ForTest: "/history", core.ApiV2ForTest: "/corrections"}[version], prefix + "/messages/%s" + map[core.ApiVersionForTest]string{core.ApiV1ForTest: "/history", core.ApiV2ForTest: "/corrections"}[version]},
		} {
			rows = append(rows, messageRouteRow{version: version, method: read.method, pattern: read.pattern,
				call: func(t *testing.T, rig *messageRouteRig, kind postKind) *httptest.ResponseRecorder {
					recorded = rig.directPostTo(t, kind, apitest.DirectSession)
					return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, fmt.Sprintf(read.path, recorded.id), nil, "alice")
				},
				check: func(t *testing.T, rig *messageRouteRig, answer any) {
					if strings.HasSuffix(read.pattern, "{id}") {
						root := answer
						if version == core.ApiV1ForTest {
							root = apitest.Member(answer, "message")
						}
						rig.requireMessageFields(t, "the conversation's root", root, recorded.id, recorded.body, "session:"+apitest.DirectSession, "")
					}
				},
			})
		}
		for _, write := range []struct {
			method string
			body   map[string]any
		}{{http.MethodPatch, map[string]any{"body": "The edited issue message."}}, {http.MethodDelete, nil}} {
			rows = append(rows, messageRouteRow{version: version, method: write.method, pattern: prefix + "/messages/{id}",
				call: func(t *testing.T, rig *messageRouteRig, kind postKind) *httptest.ResponseRecorder {
					recorded = rig.issuePost(t, kind)
					return apitest.DispatchRequest(t, rig.Handler, write.method, prefix+"/messages/"+recorded.id, write.body, "alice")
				},
				check: func(t *testing.T, rig *messageRouteRig, answer any) {
					body := ""
					if write.method == http.MethodPatch {
						body = "The edited issue message."
					}
					rig.requireMessageFields(t, "the corrected message", answer, recorded.id, body, "session:"+apitest.DirectSession, "")
				},
			})
		}
		rows = append(rows,
			messageRouteRow{version: version, method: http.MethodPost, pattern: prefix + "/messages/{id}/deliveries",
				call: func(t *testing.T, rig *messageRouteRig, kind postKind) *httptest.ResponseRecorder {
					recorded = rig.issuePost(t, kind)
					return apitest.DispatchRequest(t, rig.Handler, http.MethodPost, prefix+"/messages/"+recorded.id+"/deliveries", map[string]any{"delivery": "aside"}, "alice")
				},
				check: func(t *testing.T, rig *messageRouteRig, answer any) {
					requireAttemptOf(t, "the Retry", answer, recorded.id, 2, "aside")
				},
			},
			messageRouteRow{version: version, method: map[core.ApiVersionForTest]string{core.ApiV1ForTest: http.MethodPost, core.ApiV2ForTest: http.MethodPut}[version],
				pattern: prefix + map[core.ApiVersionForTest]string{core.ApiV1ForTest: "/messages/{id}/deliveries/{attempt}/accept", core.ApiV2ForTest: "/messages/{id}/deliveries/{attempt}/state"}[version],
				call: func(t *testing.T, rig *messageRouteRig, kind postKind) *httptest.ResponseRecorder {
					recorded = rig.directPostTo(t, kind, apitest.DirectSession)
					if version == core.ApiV1ForTest {
						return apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v1/messages/"+recorded.id+"/deliveries/1/accept", map[string]any{"actor": apitest.SessionActorOf(apitest.DirectSession)})
					}
					return apitest.BearerRequest(t, rig.Handler, http.MethodPut, "/api/v2/messages/"+recorded.id+"/deliveries/1/state", map[string]any{"state": "accepted", "actor": apitest.SessionActorOf(apitest.DirectSession)})
				},
				check: func(t *testing.T, rig *messageRouteRig, answer any) {
					requireAttemptOf(t, "the take", answer, recorded.id, 1, "steer")
					if apitest.Member(answer, "body") != recorded.body || apitest.Member(answer, "accepted_as") != "user_turn" {
						t.Errorf("the take answers body %v accepted as %v, want the post's body taken as user_turn", apitest.Member(answer, "body"), apitest.Member(answer, "accepted_as"))
					}
				},
			},
			messageRouteRow{version: version, method: http.MethodPost, pattern: prefix + map[core.ApiVersionForTest]string{core.ApiV1ForTest: "/messages/{id}/reply", core.ApiV2ForTest: "/messages/{id}/replies"}[version],
				call: func(t *testing.T, rig *messageRouteRig, kind postKind) *httptest.ResponseRecorder {
					recorded = rig.directPostTo(t, kind, apitest.DirectSession)
					posted = written{body: apitest.DirectText("S answers")}
					path := prefix + map[core.ApiVersionForTest]string{core.ApiV1ForTest: "/messages/%s/reply", core.ApiV2ForTest: "/messages/%s/replies"}[version]
					return apitest.BearerRequest(t, rig.Handler, http.MethodPost, fmt.Sprintf(path, recorded.id), apitest.SessionAnswerOf(apitest.DirectSession, posted.body))
				},
				check: func(t *testing.T, rig *messageRouteRig, answer any) {
					id, _ := apitest.Member(answer, "id").(string)
					rig.requireMessageFields(t, "S's answer", answer, id, posted.body, "session:"+apitest.DirectSession, recorded.id)
				},
			},
		)
	}
	var recorded written
	rows = append(rows,
		messageRouteRow{version: core.ApiV1ForTest, method: http.MethodGet, pattern: "/api/v1/issues/{key}/messages/{id}",
			call: func(t *testing.T, rig *messageRouteRig, kind postKind) *httptest.ResponseRecorder {
				recorded = rig.issuePost(t, kind)
				return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/issues/"+rig.Issue+"/messages/"+recorded.id, nil, "alice")
			},
			check: func(t *testing.T, rig *messageRouteRig, answer any) {
				rig.requireMessageFields(t, "the issue's message", apitest.Member(answer, "message"), recorded.id, recorded.body, "session:"+apitest.DirectSession, "")
			},
		},
		messageRouteRow{version: core.ApiV1ForTest, method: http.MethodGet, pattern: "/api/v1/messages/{id}/blocks",
			call: func(t *testing.T, rig *messageRouteRig, kind postKind) *httptest.ResponseRecorder {
				recorded = rig.issuePost(t, kind)
				return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/messages/"+recorded.id+"/blocks", nil, "alice")
			},
			check: func(t *testing.T, rig *messageRouteRig, answer any) {
				if item, _ := apitest.Member(answer, "item", "id").(string); item != recorded.id {
					t.Errorf("the blocks name the item %q, want the post %s's node", item, recorded.id)
				}
			},
		},
		messageRouteRow{version: core.ApiV1ForTest, method: http.MethodGet, pattern: "/api/v1/messages/_test/queued",
			call: func(t *testing.T, rig *messageRouteRig, kind postKind) *httptest.ResponseRecorder {
				recorded = rig.directPostTo(t, kind, unheardSession)
				if kind == movedPost {
					retried := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/messages/"+recorded.id+"/deliveries", map[string]any{"delivery": "steer"}, "alice")
					if retried.Code != http.StatusCreated {
						t.Fatalf("the moved post's Retry: status=%d body=%s", retried.Code, retried.Body.String())
					}
					testserver.AwaitIntentsSettled(t, rig.Database, recorded.id)
				}
				return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/messages/_test/queued", nil, "alice")
			},
			check: func(t *testing.T, rig *messageRouteRig, answer any) {
				queued, _ := apitest.Member(answer, "queued").([]any)
				for _, envelope := range queued {
					if strings.Contains(fmt.Sprint(apitest.Member(envelope, "payload")), recorded.body) {
						if kind := apitest.Member(envelope, "payload", "event", "type"); kind != nil && kind != "comment.created" {
							t.Errorf("the queued copy of %s is a %v frame, want comment.created", recorded.id, kind)
						}
						return
					}
				}
				t.Fatalf("nothing queued holds %s: %v", recorded.id, answer)
			},
		},
	)
	return rows
}

func requireAttemptOf(t *testing.T, what string, attempt any, post string, number int, mode string) {
	t.Helper()
	if apitest.Member(attempt, "message_id") != post || fmt.Sprint(apitest.Member(attempt, "attempt")) != fmt.Sprint(number) || apitest.Member(attempt, "delivery") != mode {
		t.Errorf("%s answers %v, want attempt %d of %s in mode %s in a message attempt's shape", what, attempt, number, post, mode)
	}
}

// TestEachMessageRouteAnswersInItsShapeFromComments: each of the 25 message route files, called on
// a moved post (a base write the bridge made a comment) and on a post release 1 wrote as a
// comment, answers 2xx in the shape the committed document declares for it, with the comment's
// own fields, and every write lands on the comment; the agent list holds a carried
// issue-targeted message beside the direct posts. A route that still read the message tables
// would miss the release-1 post, and one that answered the comment's shape would break the schema.
// Each read by id and each issue list answers a credential that cannot read a post - a person a
// private project leaves out, a token of another project - as the post's comment route answers it,
// and gives no text where that route gives none.
func TestEachMessageRouteAnswersInItsShapeFromComments(t *testing.T) {
	t.Parallel()
	rig := newMessageRouteRig(t)
	rows := messageRouteFiles()
	files := map[string]bool{}
	for _, row := range rows {
		files[row.method+" "+row.pattern] = true
	}
	var served []string
	for _, route := range api.ServerRoutesForTest((api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{TestHooks: core.TestHooks{Enabled: true}}}))) {
		if strings.Contains(route.Pattern, "/messages") && !strings.HasPrefix(route.Pattern, "/api/v2/_test") {
			served = append(served, route.Method+" "+route.Pattern)
		}
	}
	for _, name := range served {
		if !files[name] {
			t.Errorf("%s is a message route and no row calls it", name)
		}
	}
	if len(rows) != 25 {
		t.Errorf("the table holds %d message route files, want 25", len(rows))
	}
	for _, row := range rows {
		for _, kind := range postKinds {
			t.Run(fmt.Sprintf("%s %s on %s", row.method, strings.ReplaceAll(row.pattern, "/", "."), kind), func(t *testing.T) {
				answer := rig.requireHeld(t, row.version, row.method, row.pattern, row.call(t, rig, kind))
				row.check(t, rig, answer)
			})
		}
	}
	t.Run("a credential that cannot read the post", func(t *testing.T) {
		rig.requireMessageReadsAsCommentReads(t)
	})
}

func (rig *messageRouteRig) requireMessageReadsAsCommentReads(t *testing.T) {
	t.Helper()
	const private = "PRMR"
	if created := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/projects", map[string]any{"key": private, "name": private}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create %s: status=%d body=%s", private, created.Code, created.Body.String())
	}
	issue := apitest.CreatedIssue(t, "a private issue", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": private, "title": "A private issue", "force": true}, "alice")).Key
	document := testserver.CreateProjectDocument(t, rig.Handler, private, "Private message notes", "# Private message notes\n").ID
	ctx := context.Background()
	tx, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the visibility write: %v", err)
	}
	by := model.Actor{Kind: "user", ID: "alice"}
	if _, _, err := access.SetOwner(ctx, tx, api.ServerDepsForTest(rig.Served).Events, private, "alice", by); err != nil {
		t.Fatalf("give %s to alice: %v", private, err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, api.ServerDepsForTest(rig.Served).Events, private, model.ProjectPrivate, by); err != nil {
		t.Fatalf("make %s private: %v", private, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the visibility write: %v", err)
	}
	comment := func(path, what string) written {
		body := apitest.DirectText(what)
		response := rig.AnsweredComment(t, path, apitest.Mentioning(body, "session:"+apitest.DirectSession))
		return written{id: apitest.DecodeBody[struct {
			ID string `json:"id"`
		}](t, response).ID, body: body}
	}
	posts := []written{
		comment("/api/v1/issues/"+issue+"/comments", "A private issue's comment"),
		comment("/api/v1/artifacts/"+document+"/comments", "A private document's comment"),
		rig.directPostTo(t, releaseOnePost, apitest.DirectSession),
	}
	readers := []struct {
		name string
		read func(path string) *httptest.ResponseRecorder
	}{
		{"a person the private project leaves out", func(path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, "bob")
		}},
		{"a token of another project", func(path string) *httptest.ResponseRecorder {
			return rig.AsSession(t, rig.SessionToken(apitest.DirectSession, false), http.MethodGet, path, nil)
		}},
	}
	pairs := []struct{ message, comment string }{
		{"/api/v1/messages/%s", "/api/v1/comments/%s"},
		{"/api/v2/messages/%s", "/api/v2/comments/%s"},
		{"/api/v1/messages/%s/history", "/api/v1/comments/%s/history"},
		{"/api/v2/messages/%s/corrections", "/api/v2/comments/%s/corrections"},
		{"/api/v1/messages/%s/blocks", "/api/v1/comments/%s/blocks"},
	}
	for _, reader := range readers {
		for _, post := range posts {
			for _, pair := range pairs {
				compareReads(t, reader.name, post.body, reader.read(fmt.Sprintf(pair.message, post.id)), reader.read(fmt.Sprintf(pair.comment, post.id)))
			}
		}
		for _, version := range []string{"v1", "v2"} {
			compareReads(t, reader.name, posts[0].body,
				reader.read("/api/"+version+"/issues/"+issue+"/messages"), reader.read("/api/"+version+"/issues/"+issue+"/comments"))
		}
	}
}

func compareReads(t *testing.T, reader, text string, message, comment *httptest.ResponseRecorder) {
	t.Helper()
	if message.Code != comment.Code {
		t.Errorf("%s: the message route answers %d %s, and the comment route %d %s", reader, message.Code, message.Body.String(), comment.Code, comment.Body.String())
	}
	if strings.Contains(message.Body.String(), text) && !strings.Contains(comment.Body.String(), text) {
		t.Errorf("%s: the message route gives the post's text, which the comment route does not: %s", reader, message.Body.String())
	}
}

type keyedMessageWrite struct {
	name    string
	path    string
	body    func(rig *messageRouteRig) map[string]any
	header  map[string]string
	members []string
	id      func(t *testing.T, response *httptest.ResponseRecorder) string
	count   func(t *testing.T, rig *messageRouteRig, id string) int
}

func commentsCounted(t *testing.T, rig *messageRouteRig, id string) int {
	t.Helper()
	var count int
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		select count(*) from comments where body = (select body from comments where id = $1)`, id).Scan(&count); err != nil {
		t.Fatalf("count the comments of %s's body: %v", id, err)
	}
	return count
}

func keyedMessageWrites() []keyedMessageWrite {
	return []keyedMessageWrite{
		{name: "an agent message", path: "/api/v1/agents/" + apitest.DirectSession + "/messages",
			body: func(*messageRouteRig) map[string]any {
				return map[string]any{"body": apitest.DirectText("A keyed send"), "delivery": "steer"}
			},
			header:  map[string]string{contracts.DispatchMessageSourceHeader: contracts.DispatchLiveViewMessageSource},
			members: []string{"comment_id", "delivery", "live_view"}, id: testserver.PostID, count: commentsCounted},
		{name: "an issue message", path: "/api/v1/issues/{key}/messages",
			body: func(*messageRouteRig) map[string]any {
				return map[string]any{"body": apitest.DirectText("A keyed issue message"), "target": "session:" + apitest.DirectSession, "delivery": "steer"}
			},
			members: []string{"comment_id", "delivery"}, id: testserver.PostID, count: commentsCounted},
		{name: "a broadcast", path: "/api/v1/broadcasts",
			body: func(*messageRouteRig) map[string]any {
				return map[string]any{"body": apitest.DirectText("A keyed broadcast"), "delivery": "steer", "session_ids": []string{apitest.DirectSession, apitest.StrangerSession}}
			},
			members: []string{"broadcast_id", "excluded"}, id: testserver.PostID,
			count: func(t *testing.T, rig *messageRouteRig, id string) int {
				var count int
				if err := rig.Database.Pool.QueryRow(context.Background(), `select count(*) from comments where broadcast_id = $1`, id).Scan(&count); err != nil {
					t.Fatalf("count the copies of broadcast %s: %v", id, err)
				}
				return count / 2
			}},
	}
}

func (rig *messageRouteRig) sendKeyed(t *testing.T, method, path string, body any, key string, header map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	request := apitest.NewDispatchRequest(t, method, path, body, "alice")
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	for name, value := range header {
		request.Header.Set(name, value)
	}
	response := httptest.NewRecorder()
	rig.Handler.ServeHTTP(response, request)
	return response
}

type keptKeyRow struct {
	login, method, path, digest string
	recovery                    map[string]json.RawMessage
}

func (rig *messageRouteRig) keptKeyRow(t *testing.T, key string) keptKeyRow {
	t.Helper()
	var held keptKeyRow
	var recovery []byte
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		select login, method, path, request_digest, coalesce(recovery, 'null'::jsonb) from request_keys where idempotency_key = $1`, key).Scan(
		&held.login, &held.method, &held.path, &held.digest, &recovery); err != nil {
		t.Fatalf("read the row of key %s: %v", key, err)
	}
	if err := json.Unmarshal(recovery, &held.recovery); err != nil {
		t.Fatalf("decode the recovery point %s: %v", recovery, err)
	}
	return held
}

// TestAKeyedMessageWriteRepeatedOnReleaseOneAnswersTheFirstPost: each keyed write of a message
// route - the agent message, the issue message, the broadcast - keeps the base's request_keys row
// (the caller's login and key, the method, the route's own path, a digest) with its recovery
// point naming the post as a comment (comment_id, delivery and live_view, and no message_id), or,
// for a broadcast, the broadcast and who it left out; and a repeat under the key answers the first
// post with the replay's header and stores nothing more. A recovery point that named message_id
// would send a base process's replay to a messages row no release-1 post has.
func TestAKeyedMessageWriteRepeatedOnReleaseOneAnswersTheFirstPost(t *testing.T) {
	t.Parallel()
	rig := newMessageRouteRig(t)
	for _, send := range keyedMessageWrites() {
		t.Run(send.name, func(t *testing.T) {
			key := uuid.NewString()
			path := strings.Replace(send.path, "{key}", rig.Issue, 1)
			body := send.body(rig)
			first := rig.sendKeyed(t, http.MethodPost, path, body, key, send.header)
			if first.Code != http.StatusCreated {
				t.Fatalf("the first send: status=%d body=%s", first.Code, first.Body.String())
			}
			id := send.id(t, first)
			held := rig.keptKeyRow(t, key)
			if held.login != "alice" || held.method != http.MethodPost || held.path != path || held.digest == "" {
				t.Errorf("the key's row is %+v, want alice's POST %s with a digest", held, path)
			}
			if names := slices.Sorted(maps.Keys(held.recovery)); !slices.Equal(names, send.members) {
				t.Errorf("the recovery point names %v, want %v", names, send.members)
			}
			if send.members[0] == "comment_id" {
				var named string
				if err := json.Unmarshal(held.recovery["comment_id"], &named); err != nil || named != id {
					t.Errorf("the recovery point names the comment %s, want the post %s", held.recovery["comment_id"], id)
				}
			}
			repeat := rig.sendKeyed(t, http.MethodPost, path, body, key, send.header)
			if repeat.Code != http.StatusCreated || repeat.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
				t.Fatalf("the repeat: status=%d %s=%q body=%s, want the replayed 201", repeat.Code, contracts.IdempotencyReplayedHeader,
					repeat.Header().Get(contracts.IdempotencyReplayedHeader), repeat.Body.String())
			}
			if again := send.id(t, repeat); again != id {
				t.Errorf("the repeat answers %s, want the first post %s", again, id)
			}
			if stored := send.count(t, rig, id); stored != 1 {
				t.Errorf("the write and its repeat stored %d posts, want one", stored)
			}
		})
	}
}

// TestAKeptSendResumesOnTheRouteItWentOutOn: a send a base tab kept and that went out on a message
// route resumes on that route under its key and is answered with the first post, whether a base
// process wrote it (the key's recovery point names message_id, the id of the post the bridge
// carried) or release 1 did (comment_id), and so does a re-pressed Retry the base kept with no
// request of its own, which the tab rebuilds as that message request; the same key on a comment
// route is 422 KEY_REUSED, since the key's digest covers the route; and a kept send whose key
// carried nothing is stored by the comment route. Control: a replay that read only comment_id
// would answer the base's kept send 500.
func TestAKeptSendResumesOnTheRouteItWentOutOn(t *testing.T) {
	t.Parallel()
	rig := newMessageRouteRig(t)
	sendPath := "/api/v1/agents/" + apitest.DirectSession + "/messages"
	for _, row := range []struct {
		name string
		base bool
	}{{"a send a base process wrote", true}, {"a send release 1 wrote", false}} {
		t.Run(row.name, func(t *testing.T) {
			key := uuid.NewString()
			body := map[string]any{"body": apitest.DirectText("A kept send"), "delivery": "steer"}
			first := rig.sendKeyed(t, http.MethodPost, sendPath, body, key, nil)
			if first.Code != http.StatusCreated {
				t.Fatalf("the send: status=%d body=%s", first.Code, first.Body.String())
			}
			id := testserver.PostID(t, first)
			if row.base {
				id = rig.directPostTo(t, movedPost, apitest.DirectSession).id
				if _, err := rig.Database.Pool.Exec(context.Background(), `
					update request_keys set recovery = jsonb_build_object('message_id', $2::text, 'delivery', 'steer')
					where idempotency_key = $1`, key, id); err != nil {
					t.Fatalf("keep the key as a base process kept it: %v", err)
				}
			}
			resumed := rig.sendKeyed(t, http.MethodPost, sendPath, body, key, nil)
			if resumed.Code != http.StatusCreated || resumed.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" || testserver.PostID(t, resumed) != id {
				t.Errorf("the kept send on its message route: status=%d body=%s, want the replayed first post %s", resumed.Code, resumed.Body.String(), id)
			}
			retried := rig.sendKeyed(t, http.MethodPost, sendPath, body, key, nil)
			if retried.Code != http.StatusCreated || testserver.PostID(t, retried) != id {
				t.Errorf("the re-pressed Retry rebuilt on the message route: status=%d body=%s, want the first post %s", retried.Code, retried.Body.String(), id)
			}
			moved := rig.sendKeyed(t, http.MethodPost, "/api/v1/agents/"+apitest.DirectSession+"/comments", body, key, nil)
			if moved.Code != http.StatusUnprocessableEntity || apitest.RefusalCode(moved.Body.Bytes()) != "KEY_REUSED" {
				t.Errorf("the kept send on the comment route: status=%d body=%s, want 422 KEY_REUSED", moved.Code, moved.Body.String())
			}
		})
	}
	t.Run("a kept send whose key carried nothing", func(t *testing.T) {
		key := uuid.NewString()
		sent := rig.sendKeyed(t, http.MethodPost, "/api/v1/agents/"+apitest.DirectSession+"/comments", map[string]any{"body": apitest.DirectText("Never sent"), "delivery": "steer"}, key, nil)
		if sent.Code != http.StatusCreated {
			t.Fatalf("the send on the comment route: status=%d body=%s, want 201", sent.Code, sent.Body.String())
		}
	})
}

// TestAMessageWriteAppendsCommentCreated: each create of a message route appends comment.created
// for the post it answers, and no message.* event: an issue message, a reply in its thread and an
// agent message, at each version. A route that still wrote a message would append message.created.
func TestAMessageWriteAppendsCommentCreated(t *testing.T) {
	t.Parallel()
	rig := newMessageRouteRig(t)
	for _, version := range []string{"v1", "v2"} {
		for _, write := range []struct {
			name, path string
			body       func() map[string]any
		}{
			{"an issue message", "/api/" + version + "/issues/" + rig.Issue + "/messages", func() map[string]any {
				return map[string]any{"body": apitest.DirectText("An issue message"), "target": "role:" + apitest.DirectRole, "delivery": "btw"}
			}},
			{"a reply in an issue thread", "/api/" + version + "/issues/" + rig.Issue + "/messages", func() map[string]any {
				return map[string]any{"body": apitest.DirectText("A reply"), "in_reply_to": rig.issuePost(t, movedPost).id}
			}},
			{"an agent message", "/api/" + version + "/agents/" + apitest.DirectSession + "/messages", func() map[string]any {
				return map[string]any{"body": apitest.DirectText("An agent message"), "delivery": "aside"}
			}},
		} {
			t.Run(version+" "+write.name, func(t *testing.T) {
				var since int64
				if err := rig.Database.Pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from events`).Scan(&since); err != nil {
					t.Fatal(err)
				}
				response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, write.path, write.body(), "alice")
				if response.Code != http.StatusCreated {
					t.Fatalf("the write: status=%d body=%s", response.Code, response.Body.String())
				}
				id := testserver.PostID(t, response)
				testserver.AwaitIntentsSettled(t, rig.Database, id)
				if created := postEventCount(t, rig.Database, "comment.created", id); created != 1 {
					t.Errorf("the write appended %d comment.created events of %s, want one", created, id)
				}
				rows, err := rig.Database.Pool.Query(context.Background(), `select type from events where id > $1 and type like 'message.%'`, since)
				if err != nil {
					t.Fatal(err)
				}
				defer rows.Close()
				for rows.Next() {
					var kind string
					if err := rows.Scan(&kind); err != nil {
						t.Fatal(err)
					}
					t.Errorf("the write appended a %s event", kind)
				}
			})
		}
	}
}

// TestAnOlderPluginsMessageReplyToADirectPostIsStored: a plugin of the base release answers a
// release-1 direct post at POST /api/v1/messages/{id}/reply, as `dispatch message --in-reply-to`
// does: its answer to attempt 1 is stored as S's comment reply in the conversation, the attempt
// names it and comment.answered is appended; and its follow-up under follow_up=true is stored
// under it. A message reply route that read the message tables answers such a post 404.
func TestAnOlderPluginsMessageReplyToADirectPostIsStored(t *testing.T) {
	t.Parallel()
	rig := newMessageRouteRig(t)
	post := rig.directPostTo(t, releaseOnePost, apitest.DirectSession)
	answer := apitest.DirectText("S answers the post")
	response := apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v1/messages/"+post.id+"/reply", apitest.SessionAnswerOf(apitest.DirectSession, answer))
	if response.Code != http.StatusCreated {
		t.Fatalf("S's answer: status=%d body=%s, want 201", response.Code, response.Body.String())
	}
	reply := testserver.PostID(t, response)
	var answers, session string
	var author []byte
	var replyID *string
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		select c.answers::text, c.direct_session_id, c.author, (select d.reply_id::text from comment_deliveries d where d.comment_id = $2 and d.attempt = 1)
		from comments c where c.id = $1 and c.body = $3`, reply, post.id, answer).Scan(&answers, &session, &author, &replyID); err != nil {
		t.Fatalf("read S's stored answer %s: %v", reply, err)
	}
	if answers != post.id || session != apitest.DirectSession || !strings.Contains(string(author), apitest.DirectSession) || replyID == nil || *replyID != reply {
		t.Errorf("S's answer is stored answering %s in %s's conversation by %s, the attempt naming %v; want it answering %s, by S, named by attempt 1",
			answers, session, author, replyID, post.id)
	}
	if answered := postEventCount(t, rig.Database, "comment.answered", reply); answered != 1 {
		t.Errorf("the answer appended %d comment.answered events, want one", answered)
	}
	more := apitest.DirectText("S follows up")
	followUp := apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v1/messages/"+post.id+"/reply?follow_up=true", apitest.SessionAnswerOf(apitest.DirectSession, more))
	if followUp.Code != http.StatusCreated {
		t.Fatalf("S's follow-up: status=%d body=%s, want 201", followUp.Code, followUp.Body.String())
	}
	var stored int
	if err := rig.Database.Pool.QueryRow(context.Background(), `select count(*) from comments where body = $1 and direct_session_id = $2`, more, apitest.DirectSession).Scan(&stored); err != nil || stored != 1 {
		t.Errorf("the follow-up is stored %d times (%v), want once in the conversation", stored, err)
	}
}

// TestAPersonsDirectPostReplyMarksTheSessionsRepliesRead: a person's own reply in a direct
// conversation marks the session's unread replies there read for that person, as their reply to
// a direct message did before release 1 (ownAgentReplyMarksRead), at both agent message routes and
// at the direct post route; a reply an agent writes for the person (a personal token) marks
// nothing. The conversation is one the release before began, whose Agent row the Inbox reads
// today. With the mark taken out of the direct post's write, the session's reply stays unread and
// each person's row fails.
func TestAPersonsDirectPostReplyMarksTheSessionsRepliesRead(t *testing.T) {
	t.Parallel()
	rig := newMessageRouteRig(t)
	token := apitest.MintPersonalToken(t, rig.Handler, "alice", "msgroutes-reply-for-alice", nil).Token
	for _, row := range []struct {
		name, route, field, token string
		marks                     bool
	}{
		{"v1 agent message", "/api/v1/agents/%s/messages", "in_reply_to", "", true},
		{"v2 agent message", "/api/v2/agents/%s/messages", "in_reply_to", "", true},
		{"direct post", "/api/v1/agents/%s/comments", "reply_to", "", true},
		{"an agent's reply for alice", "/api/v1/agents/%s/messages", "in_reply_to", token, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			root := rig.directPostTo(t, movedPost, apitest.DirectSession)
			answered := apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v1/messages/"+root.id+"/reply", apitest.SessionAnswerOf(apitest.DirectSession, apitest.DirectText("S answers")))
			if answered.Code != http.StatusCreated {
				t.Fatalf("S's answer: status=%d body=%s, want 201", answered.Code, answered.Body.String())
			}
			reply := testserver.PostID(t, answered)
			if slices.Contains(agentRepliesRead(t, rig.Database, "alice", apitest.DirectSession), reply) {
				t.Fatalf("S's reply %s reads as read for alice before her reply", reply)
			}
			body := map[string]any{"body": apitest.DirectText("Thanks"), "delivery": "btw", row.field: root.id}
			path := fmt.Sprintf(row.route, apitest.DirectSession)
			var response *httptest.ResponseRecorder
			if row.token == "" {
				response = apitest.DispatchRequest(t, rig.Handler, http.MethodPost, path, body, "alice")
			} else {
				response = apitest.BearerTokenRequest(t, rig.Handler, http.MethodPost, path, row.token, body)
			}
			if response.Code != http.StatusCreated {
				t.Fatalf("alice's reply: status=%d body=%s, want 201", response.Code, response.Body.String())
			}
			if read := slices.Contains(agentRepliesRead(t, rig.Database, "alice", apitest.DirectSession), reply); read != row.marks {
				t.Errorf("after the reply S's reply %s reads as read for alice: %t, want %t", reply, read, row.marks)
			}
		})
	}
}

func agentRepliesRead(t *testing.T, database *store.Store, login, session string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select reply_id::text from user_agent_reply_read where login = $1 and session_id = $2`, login, session)
	if err != nil {
		t.Fatalf("read %s's read replies of %s: %v", login, session, err)
	}
	read, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read %s's read replies of %s: %v", login, session, err)
	}
	return read
}

// TestTheMessageReplyRoutesOnADirectPostCheckTheSessionRule: POST /api/v1/messages/{id}/reply and
// POST /api/v2/messages/{id}/replies on a direct post, a moved one and one release 1 wrote, take
// S's answer and refuse T's 403 REPLY_FORBIDDEN, under the shared agent token and under a broker
// token naming a project, storing nothing for T; and take a successor's body and refuse its command
// outcome on a command S took. A route that took any session's answer stores T's; one that held the
// post's project check refuses S's broker token.
func TestTheMessageReplyRoutesOnADirectPostCheckTheSessionRule(t *testing.T) {
	t.Parallel()
	rig := newMessageRouteRig(t)
	named := ciphertoken.Caller{Person: apitest.BrokerTestPerson, ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{apitest.BrokerTestProject}}.Principal()
	rig.Listener.NameSuccessors(apitest.DirectSession, apitest.ReadAsBeforeSuccessors{Successors: []string{apitest.SuccessorSession}, Principal: named})
	credentials := []struct {
		name string
		send func(t *testing.T, path, session string, body map[string]any) *httptest.ResponseRecorder
	}{
		{"the shared agent token", func(t *testing.T, path, session string, body map[string]any) *httptest.ResponseRecorder {
			body["actor"] = apitest.SessionActorOf(session)
			return apitest.BearerRequest(t, rig.Handler, http.MethodPost, path, body)
		}},
		{"a broker token naming a project", func(t *testing.T, path, session string, body map[string]any) *httptest.ResponseRecorder {
			return rig.AsSession(t, rig.SessionToken(session, false), http.MethodPost, path, body)
		}},
	}
	routes := []string{"/api/v1/messages/%s/reply", "/api/v2/messages/%s/replies"}
	for _, route := range routes {
		for _, kind := range postKinds {
			for _, credential := range credentials {
				t.Run(credential.name+" "+strings.ReplaceAll(strings.ReplaceAll(route, "/", "."), "%s", "{id}")+" on "+string(kind), func(t *testing.T) {
					post := rig.directPostTo(t, kind, apitest.DirectSession)
					path := fmt.Sprintf(route, post.id)
					before := testserver.AnswersStored(t, rig.DirectPostRig)
					refused := credential.send(t, path, apitest.StrangerSession, map[string]any{"attempt": 1, "body": "Not mine."})
					apitest.RequireDirectRefusal(t, "T's answer", refused, http.StatusForbidden, "REPLY_FORBIDDEN", post.body)
					if after := testserver.AnswersStored(t, rig.DirectPostRig); after != before {
						t.Errorf("T's refused answer stored: before %s, after %s", before, after)
					}
					if stored := credential.send(t, path, apitest.DirectSession, map[string]any{"attempt": 1, "body": apitest.DirectText("S answers")}); stored.Code != http.StatusCreated {
						t.Errorf("S's answer: status=%d body=%s, want 201", stored.Code, stored.Body.String())
					}
					command := rig.Post(t, "v1", apitest.DirectSession, "/compact "+apitest.DirectText(""))
					if took := rig.Take(t, "v1", command, 1, apitest.DirectSession, nil); took.Code != http.StatusOK {
						t.Fatalf("S's take of the command: status=%d body=%s", took.Code, took.Body.String())
					}
					refused = credential.send(t, fmt.Sprintf(route, command), apitest.SuccessorSession, map[string]any{"attempt": 1, "body": "Compacted.", "command_outcome": "ran"})
					apitest.RequireDirectRefusal(t, "the successor's command outcome", refused, http.StatusForbidden, "REPLY_FORBIDDEN", "")
					if taken := credential.send(t, fmt.Sprintf(route, command), apitest.SuccessorSession, map[string]any{"attempt": 1, "body": "The successor's answer."}); taken.Code != http.StatusCreated {
						t.Errorf("the successor's body: status=%d body=%s, want 201", taken.Code, taken.Body.String())
					}
				})
			}
		}
	}
}

// TestTheMessageReplyRoutesTakeADelegatedTokenOnlyOnItsSessionsPost: POST
// /api/v1/messages/{id}/reply and POST /api/v2/messages/{id}/replies, on a direct post, a moved one
// and one release 1 wrote, take S's answer through the token a real broker delegated to S, and
// refuse that token with the delegated-token code on another session's post. It is a test of its
// own, beside TestTheMessageReplyRoutesOnADirectPostCheckTheSessionRule, so the broker it starts
// starts while that test makes its rows. A route that took the token on another session's post, or
// refused S's own answer, fails a row.
func TestTheMessageReplyRoutesTakeADelegatedTokenOnlyOnItsSessionsPost(t *testing.T) {
	t.Parallel()
	delegated := testserver.NewDelegationAPIRig(t)
	post := func(t *testing.T, kind postKind, session string) string {
		t.Helper()
		if kind == movedPost {
			var id string
			if err := delegated.Database.Pool.QueryRow(context.Background(), `
				insert into messages (author, body, target) values ('{"kind":"user","id":"alice"}', $1, $2) returning id::text`,
				apitest.DirectText("A moved post to "+session), "session:"+session).Scan(&id); err != nil {
				t.Fatalf("write a base message to %s: %v", session, err)
			}
			apitest.SeedExec(t, delegated.Database, "write the attempt of the base message", `
				insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
				values ($1, 1, 'steer', $2, 'sent', '{"kind":"user","id":"alice"}')`, id, session)
			return id
		}
		response := apitest.DispatchRequest(t, delegated.Handler, http.MethodPost, "/api/v1/agents/"+session+"/comments",
			map[string]any{"body": apitest.DirectText("A direct post to " + session), "delivery": "steer"}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("alice's post to %s: status=%d body=%s", session, response.Code, response.Body.String())
		}
		id := testserver.PostID(t, response)
		testserver.RelaySeededIntents(t, delegated.Served, delegated.Database, id)
		return id
	}
	for _, route := range []string{"/api/v1/messages/%s/reply", "/api/v2/messages/%s/replies"} {
		for _, kind := range postKinds {
			t.Run(strings.ReplaceAll(strings.ReplaceAll(route, "/", "."), "%s", "{id}")+" on "+string(kind), func(t *testing.T) {
				if response := delegated.Send(t, http.MethodPost, fmt.Sprintf(route, post(t, kind, delegated.Subject)), map[string]any{"attempt": 1, "body": "The subject's answer."}, ""); response.Code != http.StatusCreated {
					t.Errorf("the subject's answer to its own post: status=%d body=%s, want 201", response.Code, response.Body.String())
				}
				response := delegated.Send(t, http.MethodPost, fmt.Sprintf(route, post(t, kind, "another-subject")), map[string]any{"attempt": 1, "body": "Not mine."}, "")
				if response.Code != http.StatusForbidden || apitest.RefusalCode(response.Body.Bytes()) != apitest.DelegationOnlyCode {
					t.Errorf("the subject's answer to another session's post: status=%d body=%s, want 403 %s", response.Code, response.Body.String(), apitest.DelegationOnlyCode)
				}
			})
		}
	}
}

func postEventCount(t *testing.T, database *store.Store, eventType, post string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from events where type = $1 and payload->>'id' = $2`, eventType, post).Scan(&count); err != nil {
		t.Fatalf("count the %s events of %s: %v", eventType, post, err)
	}
	return count
}

func sendAs(t *testing.T, handler http.Handler, path string, input map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	if input["actor"] != nil {
		return apitest.SessionRequest(t, handler, http.MethodPost, path, input)
	}
	return apitest.DispatchRequest(t, handler, http.MethodPost, path, input, "alice")
}

func TestAnUnknownSessionIsQueuedForAPostSentToItAloneAndNotForAMention(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, route   string
		reply, queued bool
		input         map[string]any
	}{
		{name: "an issue message", route: "messages", queued: true, input: map[string]any{
			"body": "Can this ship?", "target": "session:s1", "delivery": "steer",
		}},
		{name: "a person's comment to one agent", route: "comments", queued: true, input: map[string]any{
			"body": "Can this ship?", "delivery": "steer", "mentions": []map[string]string{{"target": "session:s1"}},
		}},
		{name: "a person's reply to one agent", route: "comments", reply: true, queued: true, input: map[string]any{
			"body": "Can this ship?", "delivery": "steer", "mentions": []map[string]string{{"target": "session:s1"}},
		}},
		{name: "a comment whose text mentions it", route: "comments", input: map[string]any{
			"body": "[@s1](dispatch://agent/s1) can this ship?", "delivery": "steer",
		}},
		{name: "an agent's comment that mentions it", route: "comments", input: map[string]any{
			"body": "Can this ship?", "delivery": "steer", "mentions": []map[string]string{{"target": "session:s1"}},
			"actor": apitest.SessionActor(),
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			listener, _ := sendFindsNoSessionListener(t)
			handler, database, deps := testserver.NewTakeOverWindowServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Clock: clock.Real(), Relay: true})
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A mention whose send finds no session", "before")
			path := "/api/v1/issues/" + issue.Key + "/" + row.route
			if row.reply {
				row.input["reply_to"] = testserver.PostID(t, apitest.DispatchRequest(t, handler, http.MethodPost, path, map[string]any{"body": "The checks pass."}, "alice"))
			}
			created := sendAs(t, handler, path, row.input)
			if created.Code != http.StatusCreated {
				t.Fatalf("%s: status=%d body=%s", row.name, created.Code, created.Body.String())
			}
			id := testserver.PostID(t, created)
			attempt := testserver.QueuedAttempt(t, database, id)
			published := publishedBy(t, deps)
			receipts := apitest.MessageDeliveryReceiptRows(t, database, id)
			if !row.queued {
				if attempt.State != model.DeliveryStateFailed || attempt.Error == nil ||
					!strings.HasPrefix(*attempt.Error, "no live session s1") || attempt.EnvelopeID != nil {
					t.Fatalf("%s's attempt whose send was answered 404 = %#v, want it failed with the listener's answer", row.name, attempt)
				}
				if len(published) != 0 {
					t.Fatalf("%s: Dispatch published %#v, want nothing", row.name, published)
				}
				if len(receipts) != 1 || receipts[0] != (apitest.DeliveryReceipt{Attempt: 1, State: model.DeliveryStateFailed}) {
					t.Fatalf("%s's delivery receipts = %#v, want one carrying failed", row.name, receipts)
				}
				return
			}
			if attempt.State != model.DeliveryStateQueued || attempt.Error != nil || attempt.SessionID != "s1" {
				t.Fatalf("%s's attempt whose send was answered 404 = %#v, want it queued for s1 with no error", row.name, attempt)
			}
			if len(published) != 1 {
				t.Fatalf("%s: Dispatch published %d envelopes, want exactly one", row.name, len(published))
			}
			assertQueuedEnvelope(t, published[0], "s1", model.Message{ID: id}, "steer", 1, "steer")
			if attempt.EnvelopeID == nil || *attempt.EnvelopeID != published[0].EventID || attempt.Duplicate {
				t.Fatalf("%s's queued attempt names envelope %v (duplicate %v), want the published envelope %s",
					row.name, attempt.EnvelopeID, attempt.Duplicate, published[0].EventID)
			}
			if len(receipts) != 1 || receipts[0] != (apitest.DeliveryReceipt{Attempt: 1, State: model.DeliveryStateQueued}) {
				t.Fatalf("%s's delivery receipts = %#v, want one carrying queued", row.name, receipts)
			}

			retry := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/messages/"+id+"/deliveries", map[string]any{"delivery": "btw"}, "alice")
			if retry.Code != http.StatusCreated || apitest.DecodeBody[model.MessageDelivery](t, retry).Attempt != 2 {
				t.Fatalf("%s's Retry: status=%d body=%s, want attempt 2", row.name, retry.Code, retry.Body.String())
			}
			testserver.RelayOutOfItsRetries(t, database, id)
			if retried := testserver.SettledMessageDelivery(t, database, id, 2); retried.State != model.DeliveryStateQueued || retried.SessionID != "s1" {
				t.Fatalf("%s's Retry settled %#v, want attempt 2 queued for s1", row.name, retried)
			}
			if published := publishedBy(t, deps); len(published) != 2 {
				t.Fatalf("%s: Dispatch published %d envelopes after the Retry, want two", row.name, len(published))
			} else {
				assertQueuedEnvelope(t, published[1], "s1", model.Message{ID: id}, "steer", 2, "btw")
			}
		})
	}
}

func TestACommentsReadNamesTheOneAgentItWasSentToAsAMessageIs(t *testing.T) {
	t.Parallel()
	listener, _ := sendFindsNoSessionListener(t)
	handler, _ := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Posts sent to one agent", "before").Key
	document := testserver.CreateProjectDocument(t, handler, "TEST", "Notes", "# Notes\n").ID
	question := testserver.PostID(t, apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
		"question": "Which approach?", "actor": apitest.SessionActor(),
	}))
	on, one := "/api/v1/issues/"+issue, []map[string]string{{"target": "session:s1"}}
	for _, row := range []struct {
		name, path string
		input      map[string]any
		want       string
	}{
		{"a message", on + "/messages", map[string]any{"target": "session:s1", "delivery": "steer"}, "session:s1"},
		{"a person's comment to one agent, whose text names another", on + "/comments", map[string]any{
			"body": "Can [@s2](dispatch://agent/s2)'s work ship?", "delivery": "aside", "mentions": one,
		}, "session:s1"},
		{"a person's comment to one agent, whose text names it", on + "/comments", map[string]any{
			"body": "[@s1](dispatch://agent/s1) can this ship?", "delivery": "aside", "mentions": one,
		}, "session:s1"},
		{"a person's comment to two agents", on + "/comments", map[string]any{
			"delivery": "aside", "mentions": append([]map[string]string{{"target": "role:planner"}}, one...),
		}, ""},
		{"a comment whose text mentions one agent", on + "/comments", map[string]any{
			"body": "[@s1](dispatch://agent/s1) can this ship?", "delivery": "aside",
		}, ""},
		{"a person's comment that mentions one agent and gives no delivery", on + "/comments", map[string]any{"mentions": one}, ""},
		{"an agent's comment that mentions one agent", on + "/comments", map[string]any{"delivery": "aside", "mentions": one, "actor": apitest.SessionActor()}, ""},
		{"a person's reply on a question", on + "/comments", map[string]any{"delivery": "aside", "mentions": one, "ask_id": question}, ""},
		{"a person's comment on a document", "/api/v1/artifacts/" + document + "/comments", map[string]any{"delivery": "aside", "mentions": one}, ""},
	} {
		if row.input["body"] == nil {
			row.input["body"] = "Can this ship?"
		}
		created := sendAs(t, handler, row.path, row.input)
		if created.Code != http.StatusCreated {
			t.Fatalf("%s: status=%d body=%s", row.name, created.Code, created.Body.String())
		}
		read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/comments/"+testserver.PostID(t, created), nil, "alice")
		got := apitest.DecodeBody[struct {
			Comment struct {
				AddressedTo string `json:"addressed_to"`
			} `json:"comment"`
		}](t, read).Comment.AddressedTo
		if got != row.want {
			t.Errorf("%s reads addressed_to %q, want %q: %s", row.name, got, row.want, read.Body.String())
		}
	}
}

func TestAPostToOneAgentWhoseTextNamesAnotherIsThatAgentsMessageOnEveryRoute(t *testing.T) {
	t.Parallel()
	rig := newMessageRouteRig(t)
	comments, messages, target := "/api/v1/issues/"+rig.Issue+"/comments", "/api/v1/issues/"+rig.Issue+"/messages", "session:"+apitest.DirectSession
	key, input := uuid.NewString(), map[string]any{
		"body": "Ask [@T](dispatch://agent/" + apitest.StrangerSession + ") as well.", "delivery": "btw",
		"mentions": []map[string]any{{"target": target}},
	}
	first := rig.sendKeyed(t, http.MethodPost, comments, input, key, nil)
	if first.Code != http.StatusCreated {
		t.Fatalf("the post to S: status=%d body=%s", first.Code, first.Body.String())
	}
	id := testserver.PostID(t, first)
	testserver.AwaitIntentsSettled(t, rig.Database, id)
	for what, answer := range map[string]*httptest.ResponseRecorder{
		"the create": first, "its repeat under one key": rig.sendKeyed(t, http.MethodPost, comments, input, key, nil),
	} {
		if post := apitest.DecodeBody[map[string]any](t, answer); post["id"] != id || post["addressed_to"] != target {
			t.Errorf("%s answers %d for post %v addressed to %v, want post %s to %s", what, answer.Code, post["id"], post["addressed_to"], id, target)
		}
	}

	requireMessage := func(path, post string) {
		t.Helper()
		answer := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, "alice")
		found := postNamed(apitest.DecodeBody[any](t, answer), post)
		if answer.Code != http.StatusOK || found == nil || found["target"] != target {
			t.Errorf("GET %s: status=%d, message %v, want 200 with %s as its target: %s", path, answer.Code, found, target, answer.Body.String())
			return
		}
		for _, attempt := range found["deliveries"].([]any) {
			if session := attempt.(map[string]any)["session_id"]; session != apitest.DirectSession {
				t.Errorf("GET %s holds an attempt to %v, want %s's alone", path, session, apitest.DirectSession)
			}
		}
	}
	for _, path := range []string{
		"/api/v1/messages/" + id, messages + "/" + id, messages, "/api/v2/messages/" + id, "/api/v2/issues/" + rig.Issue + "/messages",
	} {
		requireMessage(path, id)
	}

	reply := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, messages, map[string]any{"body": "And the slow checks.", "in_reply_to": id}, "alice")
	if reply.Code != http.StatusCreated {
		t.Fatalf("a reply that names nobody: status=%d body=%s, want 201", reply.Code, reply.Body.String())
	}
	replied := apitest.DecodeBody[model.Message](t, reply)
	if len(replied.Deliveries) != 1 || replied.Deliveries[0].Delivery != "btw" {
		t.Errorf("a reply that names nobody opens %#v, want one attempt in the thread's mode btw", replied.Deliveries)
	}
	testserver.AwaitIntentsSettled(t, rig.Database, replied.ID)
	requireMessage("/api/v1/messages/"+replied.ID, replied.ID)

	retry := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/messages/"+id+"/deliveries", map[string]any{"delivery": "steer"}, "alice")
	if retry.Code != http.StatusCreated || apitest.DecodeBody[model.MessageDelivery](t, retry).Attempt != 2 {
		t.Errorf("the message Retry: status=%d body=%s, want attempt 2", retry.Code, retry.Body.String())
	}
	answered := apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v1/messages/"+id+"/reply", apitest.SessionAnswer(apitest.DirectSession, "They pass."))
	if answered.Code != http.StatusCreated || apitest.DecodeBody[model.Message](t, answered).InReplyTo == nil {
		t.Errorf("S's answer to its message: status=%d body=%s, want 201", answered.Code, answered.Body.String())
	}
}

// An edit that names the post's agent again leaves the agent's callback on the message route: the
// post's recipient is the one it was sent to, whatever an edit does to its mentions.
func TestAnEditThatNamesTheRecipientAgainLeavesTheMessageCallback(t *testing.T) {
	t.Parallel()
	rig := newMessageRouteRig(t)
	link := "[@S](dispatch://agent/" + apitest.DirectSession + ")"
	for name, input := range map[string]map[string]any{
		"a post sent to one agent": {"body": "Can this ship?", "delivery": "steer", "mentions": []map[string]any{{"target": "session:" + apitest.DirectSession}}},
		"a comment that names one": {"body": link + " can this ship?"},
	} {
		t.Run(name, func(t *testing.T) {
			created := sendAs(t, rig.Handler, "/api/v1/issues/"+rig.Issue+"/comments", input)
			if created.Code != http.StatusCreated {
				t.Fatalf("the post: status=%d body=%s", created.Code, created.Body.String())
			}
			id := testserver.PostID(t, created)
			testserver.AwaitIntentsSettled(t, rig.Database, id)
			for _, body := range []string{"Can this ship today?", link + ", can this ship today?"} {
				edited := apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v1/comments/"+id, map[string]any{"body": body}, "alice")
				if edited.Code != http.StatusOK {
					t.Fatalf("the edit to %q: status=%d body=%s", body, edited.Code, edited.Body.String())
				}
			}
			testserver.AwaitIntentsSettled(t, rig.Database, id)
			answered := apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v1/messages/"+id+"/reply", apitest.SessionAnswer(apitest.DirectSession, "It can."))
			if answered.Code != http.StatusCreated {
				t.Errorf("S's answer after the edits: status=%d body=%s, want 201", answered.Code, answered.Body.String())
			}
		})
	}
}

// A page of the build before release 1 that stays open sends a person's reply as {body, reply_to},
// with delivery where its text names an agent and never with mentions, whether its thread is an old
// message's or a New thread. The reply goes to the agent that the
// thread's first post was sent to, in its own delivery or else the mode of the newest one between the
// two, and is sent as a message is. A thread whose first post was sent to nobody so keeps such a reply to itself, as do an
// empty mentions list and an agent's own reply.
func TestAPersonsReplyThatNamesNoRecipientGoesToTheAgentOfItsThread(t *testing.T) {
	t.Parallel()
	rig := newMessageRouteRig(t)
	comments := "/api/v1/issues/" + rig.Issue + "/comments"
	toS, toT := "session:"+apitest.DirectSession, "session:"+apitest.StrangerSession
	one := []map[string]any{{"target": toS}}
	start := func(input map[string]any) func(t *testing.T) string {
		return func(t *testing.T) string {
			t.Helper()
			created := sendAs(t, rig.Handler, comments, input)
			if created.Code != http.StatusCreated {
				t.Fatalf("start the thread: status=%d body=%s", created.Code, created.Body.String())
			}
			id := testserver.PostID(t, created)
			testserver.AwaitIntentsSettled(t, rig.Database, id)
			return id
		}
	}
	oldMessage := func(t *testing.T) string { return rig.issuePost(t, movedPost).id }
	newThread := start(map[string]any{"body": "Can this ship?", "delivery": "btw", "mentions": one})
	answered := func(t *testing.T) string {
		t.Helper()
		head := newThread(t)
		start(map[string]any{"body": "And the slow checks?", "reply_to": head, "delivery": "aside", "mentions": one})(t)
		return head
	}
	inAnAsksThread := func(t *testing.T) string {
		t.Helper()
		ask := testserver.PostID(t, apitest.SessionRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/asks", map[string]any{
			"question": "Which approach?", "actor": apitest.SessionActorOf(apitest.StrangerSession),
		}))
		asked := sendAs(t, rig.Handler, comments, map[string]any{"body": "Say more.", "ask_id": ask})
		if asked.Code != http.StatusCreated {
			t.Fatalf("the person's reply to the ask: status=%d body=%s", asked.Code, asked.Body.String())
		}
		message := apitest.CreateIssueMessage(t, rig.Handler, rig.Issue, map[string]any{
			"body": "Do you know?", "in_reply_to": testserver.PostID(t, asked), "target": toS, "delivery": "aside",
		}, "alice").ID
		testserver.AwaitIntentsSettled(t, rig.Database, message)
		return message
	}
	for _, row := range []struct {
		name   string
		head   func(t *testing.T) string
		input  map[string]any
		sentTo string
		mode   string
		others []string
	}{
		{name: "an old message", head: oldMessage, sentTo: toS, mode: "steer"},
		{name: "a New thread", head: newThread, sentTo: toS, mode: "btw"},
		{name: "a New thread after a delivery in another mode", head: answered, sentTo: toS, mode: "aside"},
		{name: "a text that names the thread's agent", head: newThread,
			input: map[string]any{"body": "[@S](dispatch://agent/" + apitest.DirectSession + ") and now?"}, sentTo: toS, mode: "btw"},
		{name: "a text that names another agent", head: newThread,
			input: map[string]any{"body": "[@T](dispatch://agent/" + apitest.StrangerSession + ") knows."}, sentTo: toS, mode: "btw", others: []string{toT}},
		{name: "a text that names another agent, and a delivery", head: newThread,
			input: map[string]any{"body": "[@T](dispatch://agent/" + apitest.StrangerSession + ") knows.", "delivery": "steer"}, sentTo: toS, mode: "steer", others: []string{toT}},
		{name: "an empty mentions list", head: newThread, input: map[string]any{"mentions": []any{}}},
		{name: "an agent as the writer", head: newThread, input: map[string]any{"actor": apitest.SessionActorOf(apitest.StrangerSession)}},
		{name: "a message in an ask's thread", head: inAnAsksThread},
		{name: "an agent's comment that mentions S", head: start(map[string]any{
			"body": "Please look.", "mentions": one, "actor": apitest.SessionActorOf(apitest.StrangerSession),
		})},
		{name: "a person's comment whose text names S", head: start(map[string]any{
			"body": "[@S](dispatch://agent/" + apitest.DirectSession + ") can this ship?",
		})},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := map[string]any{"body": "And now?", "reply_to": row.head(t)}
			maps.Copy(input, row.input)
			created := sendAs(t, rig.Handler, comments, input)
			if created.Code != http.StatusCreated {
				t.Fatalf("the reply: status=%d body=%s", created.Code, created.Body.String())
			}
			reply := apitest.DecodeBody[struct {
				AddressedTo string `json:"addressed_to"`
				Deliveries  []struct{ Target, Delivery string }
			}](t, created)
			got, want := map[string]string{}, map[string]string{}
			for _, attempt := range reply.Deliveries {
				got[attempt.Target] = attempt.Delivery
			}
			for _, target := range append(row.others, row.sentTo) {
				if target != "" {
					want[target] = row.mode
				}
			}
			if reply.AddressedTo != row.sentTo || len(reply.Deliveries) != len(want) || !maps.Equal(got, want) {
				t.Errorf("the reply is addressed to %q and sent as %v, want %q and %v: %s", reply.AddressedTo, got, row.sentTo, want, created.Body.String())
			}
		})
	}
}

// The answer to a reply on an issue its caller may not see is the same whether the issue holds the post
// it names, sent to an agent or not, or no issue does.
func TestAReplyOnAHiddenIssueTellsNothingOfThePostItNames(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	hidden := rig.Issue(t, apitest.PrivateTestProject, "A hidden issue", nil)
	written := func(input map[string]any) string {
		created := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+hidden+"/comments", input)
		apitest.RequireTaken(t, "write on the hidden issue", created, http.StatusCreated)
		return testserver.PostID(t, created)
	}
	sent := written(map[string]any{"body": "Can this ship?", "delivery": "steer", "mentions": []map[string]any{{"target": "session:s1"}}})
	plain := written(map[string]any{"body": "A note."})
	rig.MakePrivate(t)
	for _, version := range []string{"v1", "v2"} {
		for _, delivery := range []any{nil, "steer"} {
			answer := func(parent string) string {
				input := map[string]any{"body": "Checking.", "reply_to": parent}
				if delivery != nil {
					input["delivery"] = delivery
				}
				path := "/api/" + version + "/issues/" + hidden + "/comments"
				response := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, path, input, "", ""), apitest.UnlistedPerson))
				if response.Code < 400 {
					t.Fatalf("%s took a reply on a hidden issue: status=%d body=%s", version, response.Code, response.Body.String())
				}
				return fmt.Sprintf("%d %s", response.Code, strings.ReplaceAll(response.Body.String(), parent, "<the post>"))
			}
			unknown := answer(uuid.NewString())
			for what, parent := range map[string]string{"a post sent to an agent": sent, "a plain post": plain} {
				if got := answer(parent); got != unknown {
					t.Errorf("%s with delivery %v: a reply to %s is answered %s, and to no post %s", version, delivery, what, got, unknown)
				}
			}
		}
	}
}

func postNamed(answer any, id string) map[string]any {
	switch value := answer.(type) {
	case map[string]any:
		if _, targeted := value["target"]; targeted && value["id"] == id {
			return value
		}
		for _, member := range value {
			if found := postNamed(member, id); found != nil {
				return found
			}
		}
	case []any:
		for _, member := range value {
			if found := postNamed(member, id); found != nil {
				return found
			}
		}
	}
	return nil
}

// TestAConfirmedSuccessorsReadOfADirectPostNamesTheSessionItReplaced: GET /api/v1/comments/{id}
// and GET /api/v1/messages/{id} on a direct post of S, each read with ?session= naming the session
// the listener confirms as S's successor, answer the post with replaced_session S, so a controller
// that took S's conversation over reads whose post it is; T is refused 403 THREAD_FORBIDDEN with
// none of the post's text. Production change that fails it: the comment read naming no
// replaced_session where the successor's confirmation admitted it.
func TestAConfirmedSuccessorsReadOfADirectPostNamesTheSessionItReplaced(t *testing.T) {
	t.Parallel()
	rig := newMessageRouteRig(t)
	rig.Listener.NameSuccessors(apitest.DirectSession, apitest.ReadAsBeforeSuccessors{Successors: []string{apitest.SuccessorSession}})
	post := rig.directPostTo(t, releaseOnePost, apitest.DirectSession)
	for _, route := range []string{"/api/v1/comments/", "/api/v1/messages/"} {
		read := apitest.BearerRequest(t, rig.Handler, http.MethodGet, route+post.id+"?session="+apitest.SuccessorSession, nil)
		if read.Code != http.StatusOK {
			t.Fatalf("the successor's read at %s: status=%d body=%s, want 200", route, read.Code, read.Body.String())
		}
		if replaced := apitest.DecodeBody[struct {
			ReplacedSession string `json:"replaced_session"`
		}](t, read).ReplacedSession; replaced != apitest.DirectSession {
			t.Errorf("the successor's read at %s names replaced_session %q, want %s", route, replaced, apitest.DirectSession)
		}
		refused := apitest.BearerRequest(t, rig.Handler, http.MethodGet, route+post.id+"?session="+apitest.StrangerSession, nil)
		apitest.RequireDirectRefusal(t, "T's read at "+route, refused, http.StatusForbidden, "THREAD_FORBIDDEN", post.body)
	}
}

// TestAReplyThatNamesNobodyTakesTheModeOfTheNewestDeliveryToItsThreadsTarget: a person's reply at
// POST /issues/{key}/messages that names no target goes to the party its thread's first post was
// written to, in the mode of the newest attempt of the thread that went to that party: one at that
// target, or, where it is a session, one that reached the session. The rows are the cases of the web
// composer's newestDelivery (features/conversation/composer-model.test.ts), so the two stay equal,
// and its order of two attempts of one time. A read of the newest attempt to anybody takes the mode
// of another party's.
func TestAReplyThatNamesNobodyTakesTheModeOfTheNewestDeliveryToItsThreadsTarget(t *testing.T) {
	t.Parallel()
	rig := newMessageRouteRig(t)
	const other = "s-other"
	session, role := "session:"+apitest.DirectSession, "role:"+apitest.DirectRole
	type sent struct {
		post                 int
		mode, target, holder string
		at                   time.Duration
	}
	thread := []sent{
		{0, "steer", session, apitest.DirectSession, 0},
		{0, "aside", role, "s-holder", time.Second},
		{1, "btw", session, apitest.DirectSession, 2 * time.Minute},
		{2, "aside", session, apitest.DirectSession, time.Minute},
		{3, "steer", "session:" + other, other, 3 * time.Minute},
	}
	for _, row := range []struct {
		name, target string
		sends        []sent
		mode         string
	}{
		{"the newest of the thread, whichever post made it", session, thread, "btw"},
		{"the newest at the role the thread is with", role, thread, "aside"},
		{"a Send where nothing went to it yet", "session:" + apitest.SuccessorSession, thread, "steer"},
		{"a role's attempt that reached the session", session, []sent{{0, "aside", role, apitest.DirectSession, 0}, {1, "btw", role, other, time.Minute}}, "aside"},
		{"the later post's of two of one time", session, []sent{{1, "aside", session, apitest.DirectSession, 0}, {0, "btw", session, apitest.DirectSession, 0}}, "aside"},
	} {
		t.Run(row.name, func(t *testing.T) {
			began := time.Now().Add(-time.Hour)
			posts := make([]string, 4)
			for index := range posts {
				posts[index] = uuid.NewString()
				var root *string
				if index > 0 {
					root = &posts[0]
				}
				apitest.SeedExec(t, rig.Database, "write a post of the thread", `
					insert into comments (id, issue_key, author, body, created_at, reply_to, answers)
					values ($1, $2, '{"kind":"user","id":"alice"}', 'A post of the thread.', $3, $4, $4)`,
					posts[index], rig.Issue, began.Add(time.Duration(index)*time.Millisecond), root)
			}
			apitest.SeedExec(t, rig.Database, "write whom the thread is with",
				`insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer')`, posts[0], row.target)
			for _, send := range row.sends {
				apitest.SeedExec(t, rig.Database, "write an attempt of the thread", `
					insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, created_at)
					values ($1, $2, 1, $3, $4, 'sent', $5)`, posts[send.post], send.target, send.mode, send.holder, began.Add(send.at))
			}
			response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/messages",
				map[string]any{"body": apitest.DirectText("A reply that names nobody"), "in_reply_to": posts[2]}, "alice")
			if response.Code != http.StatusCreated {
				t.Fatalf("alice's reply: status=%d body=%s, want 201", response.Code, response.Body.String())
			}
			reply := apitest.DecodeBody[model.Message](t, response)
			if reply.Target == nil || *reply.Target != row.target || len(reply.Deliveries) != 1 || reply.Deliveries[0].Delivery != row.mode {
				t.Errorf("the reply went as %s, want one attempt to %s in mode %s", response.Body.String(), row.target, row.mode)
			}
		})
	}
}

// TestASessionsAnswerNamesThePartyOfThePostItAnswers: at the message routes a session's answer to an
// attempt names the target of that attempt, as the release before stored it: the reply's own answer,
// a repeat of it, under its key or with none, and a follow-up do, on a post to a session and on one
// to a role, and so does the answer as its thread lists it and as an edit answers it, first and when
// the edit is repeated under its key. A person's Retry of the answer opens its attempt 1 at that
// target. A session's own post in the thread, which answers no attempt, names nobody. The comment
// route says who the answer mentions: nobody, until the Retry. A reread of a kept answer that is not
// marked as a message route's names nobody.
func TestASessionsAnswerNamesThePartyOfThePostItAnswers(t *testing.T) {
	t.Parallel()
	rig := newMessageRouteRig(t)
	for _, version := range []string{"v1", "v2"} {
		reply, edit := "/api/v1/messages/%s/reply", "/api/v1/messages/%s"
		if version == "v2" {
			reply, edit = "/api/v2/messages/%s/replies", "/api/v2/messages/%s"
		}
		for _, target := range []string{"session:" + apitest.DirectSession, "role:" + apitest.DirectRole} {
			t.Run(version+" "+target, func(t *testing.T) {
				root := apitest.CreateIssueMessage(t, rig.Handler, rig.Issue, map[string]any{
					"body": apitest.DirectText("A message to " + target), "target": target, "delivery": "steer",
				}, "alice")
				testserver.AwaitIntentsSettled(t, rig.Database, root.ID)
				requireTarget := func(what string, response *httptest.ResponseRecorder, status int, want string) string {
					t.Helper()
					if response.Code != status {
						t.Fatalf("%s: status=%d body=%s, want %d", what, response.Code, response.Body.String(), status)
					}
					message := apitest.DecodeBody[model.Message](t, response)
					if core.DerefForTest(message.Target) != want {
						t.Errorf("%s names the target %q, want %q", what, core.DerefForTest(message.Target), want)
					}
					return message.ID
				}
				first, key := apitest.SessionAnswerOf(apitest.DirectSession, "The answer."), uuid.NewString()
				keyed := func() *httptest.ResponseRecorder {
					return rig.SendUnderKey(t, rig.SessionToken(apitest.DirectSession, false), http.MethodPost, fmt.Sprintf(reply, root.ID), key, first)
				}
				answer := requireTarget("S's answer", keyed(), http.StatusCreated, target)
				requireTarget("S's repeat under its key", keyed(), http.StatusCreated, target)
				requireTarget("S's repeat", apitest.BearerRequest(t, rig.Handler, http.MethodPost, fmt.Sprintf(reply, root.ID), first), http.StatusOK, target)
				more := requireTarget("S's follow-up", apitest.BearerRequest(t, rig.Handler, http.MethodPost, fmt.Sprintf(reply, root.ID)+"?follow_up=true",
					apitest.SessionAnswerOf(apitest.DirectSession, "And more.")), http.StatusCreated, target)
				plain := requireTarget("S's own post", apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/messages",
					map[string]any{"body": "A post of its own.", "in_reply_to": root.ID, "actor": apitest.SessionActorOf(apitest.DirectSession)}), http.StatusCreated, "")
				better, editKey := map[string]any{"body": "The better answer.", "actor": apitest.SessionActorOf(apitest.DirectSession)}, uuid.NewString()
				keyedEdit := func() *httptest.ResponseRecorder {
					return rig.SendUnderKey(t, rig.SessionToken(apitest.DirectSession, false), http.MethodPatch, fmt.Sprintf(edit, answer), editKey, better)
				}
				requireTarget("S's edit of its answer", keyedEdit(), http.StatusOK, target)
				again := keyedEdit()
				requireTarget("S's repeat of the edit under its key", again, http.StatusOK, target)
				if !apitest.Replayed(again) {
					t.Errorf("S's repeat of the edit ran again: %s", again.Body.String())
				}
				listed := apitest.DecodeBody[api.MessageReadForTest](t, apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/messages/"+answer, nil, "alice"))
				got := map[string]string{}
				for _, reply := range listed.Replies {
					got[reply.ID] = core.DerefForTest(reply.Target)
				}
				if want := map[string]string{answer: target, more: target, plain: ""}; !maps.Equal(got, want) {
					t.Errorf("the thread's replies name the targets %v, want %v", got, want)
				}
				mentions := func() int {
					mentioned, _ := apitest.Member(decodedAnswer(t, "the answer's comment",
						apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/comments/"+answer, nil, "alice")), "comment", "mentions").([]any)
					return len(mentioned)
				}
				if held := mentions(); held != 0 {
					t.Errorf("the answer's comment mentions %d parties before the Retry, want none", held)
				}
				retried := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/"+version+"/messages/"+answer+"/deliveries", map[string]any{"delivery": "aside"}, "alice")
				if retried.Code != http.StatusCreated {
					t.Fatalf("alice's Retry of the answer: status=%d body=%s, want 201", retried.Code, retried.Body.String())
				}
				requireAttemptOf(t, "the Retry of the answer", decodedAnswer(t, "the Retry", retried), answer, 1, "aside")
				testserver.AwaitIntentsSettled(t, rig.Database, answer)
				if held := mentions(); held != 1 {
					t.Errorf("the answer's comment mentions %d parties after the Retry, want the one it went to", held)
				}
			})
		}
	}
}

// A queued issue message and its same-mode Retry reach the session's consumer once the session
// registers, each attempt as an envelope of its own, in their order, and nothing else before a marker
// published after them. Production change that fails it: the relay ignoring the stored queue mark
// (the post is never queued), a Retry that does not carry the mark (its attempt fails), or a Retry
// under the first attempt's key (the stream drops its copy).
func TestAQueuedIssueMessageReachesItsSessionWhenItRegisters(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	publisher, err := bus.ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatalf("connect the stream publisher: %v", err)
	}
	defer publisher.Close()
	live := false
	sent := []map[string]any{}
	listener := apitest.SessionListener(t, &live, &sent)
	defer listener.Close()
	handler, database, _ := testserver.NewTakeOverWindowServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, AgentPublisher: publisher, Clock: clock.Real(), Relay: true})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A queued message reaches its registration", "before")
	post := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "Pick up this post when you register.", "target": "session:s1", "delivery": "steer",
	}, "alice")
	attempt := testserver.QueuedAttempt(t, database, post.ID)
	if attempt.State != model.DeliveryStateQueued || attempt.EnvelopeID == nil {
		t.Fatalf("the first attempt = %+v, want queued with its stored envelope", attempt)
	}
	retry := apitest.RetryDelivery(t, handler, post.ID, "steer", "alice")
	if retry.Code != http.StatusCreated {
		t.Fatalf("the Retry: status=%d body=%s", retry.Code, retry.Body.String())
	}
	testserver.RelayOutOfItsRetries(t, database, post.ID)
	retried := testserver.SettledMessageDelivery(t, database, post.ID, 2)
	if retried.State != model.DeliveryStateQueued || retried.Duplicate || retried.EnvelopeID == nil {
		t.Fatalf("the Retry = %+v, want queued with a stored envelope of its own", retried)
	}
	consumers, err := bus.ConnectSessionConsumers([]string{uri}, 0, nil)
	if err != nil {
		t.Fatalf("connect session consumers: %v", err)
	}
	defer consumers.Close()
	ctx := testwait.Context(t)
	start, err := consumers.Ensure(ctx, "s1", []string{contracts.LegacyAgentSubject("s1")}, 0)
	if err != nil {
		t.Fatalf("register the session's consumer: %v", err)
	}
	pull, err := consumers.Pull(ctx, "s1", start.Name)
	if err != nil {
		t.Fatalf("start the session's delivery: %v", err)
	}
	defer pull.Stop()
	next := func() contracts.Envelope {
		t.Helper()
		message, err := pull.Next(ctx)
		if err != nil {
			t.Fatalf("receive the session's next message: %v", err)
		}
		var envelope contracts.Envelope
		if err := json.Unmarshal(message.Data, &envelope); err != nil {
			t.Fatalf("decode the session's envelope: %v", err)
		}
		if err := message.Ack(); err != nil {
			t.Fatalf("acknowledge the session's envelope: %v", err)
		}
		return envelope
	}
	for _, queued := range []string{*attempt.EnvelopeID, *retried.EnvelopeID} {
		if delivered := next(); delivered.EventID != queued || !strings.Contains(delivered.Payload, post.ID) {
			t.Fatalf("the registration received %+v, want the queued post's envelope %s", delivered, queued)
		}
	}
	marker := contracts.AgentSendEnvelope("s1", uuid.NewString(), contracts.Message{Source: "dispatch", Text: "After the queued post."})
	if _, err := publisher.PublishReportingDuplicateWithin(ctx, marker); err != nil {
		t.Fatalf("publish the marker: %v", err)
	}
	if delivered := next(); delivered.EventID != marker.EventID {
		t.Fatalf("the next envelope = %+v, want the marker: each attempt is stored once", delivered)
	}
}

// A base issue message to a session the listener holds no record of, with its attempt still owed,
// is queued for that session under the message's key once release 1 relays it, whether the copy
// made its comment (written on a store migrated through the base) or a trigger did (written after
// every migration), as the base queued every message. Production change that fails it: a bridge
// that leaves the attempt's queue mark false where it makes the comment (the copied row), or where
// it carries an attempt (the other).
func TestACarriedBaseMessageToAnUnknownSessionIsQueued(t *testing.T) {
	t.Parallel()
	for _, copied := range []bool{true, false} {
		name := "a trigger carries the attempt"
		if copied {
			name = "the copy carries the attempt"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			var database *store.Store
			if copied {
				database = apitest.OpenMovedPostsBase(t)
			} else {
				database = storetest.Open(t)
			}
			for _, statement := range []string{
				`insert into projects (key, name, default_assignee) values ('CARRY', 'A carried queue', 'alice')`,
				`insert into issues (key, project_key, number, title, created_by, rank)
				 values ('CARRY-1', 'CARRY', 1, 'A carried queue', '{"kind":"user","id":"alice"}', 'U0001')`,
			} {
				if _, err := database.Pool.Exec(ctx, statement); err != nil {
					t.Fatalf("write the base's issue: %v", err)
				}
			}
			var id string
			if err := database.Pool.QueryRow(ctx, `
				insert into messages (issue_key, author, body, target)
				values ('CARRY-1', '{"kind":"user","id":"alice"}', 'A message before its session registers.', 'session:s1')
				returning id::text`).Scan(&id); err != nil {
				t.Fatalf("write the base's message: %v", err)
			}
			if _, err := database.Pool.Exec(ctx, `
				insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
				values ($1, 1, 'steer', 's1', 'pending', '{"kind":"user","id":"alice"}')`, id); err != nil {
				t.Fatalf("write the base's pending attempt: %v", err)
			}
			if _, err := database.Pool.Exec(ctx, `
				insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery, dedupe_id)
				values ('message', $1, 'session:s1', 1, 'issue:CARRY-1', 's1', 'direct', 'steer', $2)`, id, id+":steer"); err != nil {
				t.Fatalf("write the base's committed intent: %v", err)
			}
			if copied {
				if err := database.Migrate(ctx); err != nil {
					t.Fatalf("carry the base's message through release one's migrations: %v", err)
				}
				storetest.CopyMovedPosts(t, database)
			}
			live := false
			sent := []map[string]any{}
			listener := apitest.SessionListener(t, &live, &sent)
			defer listener.Close()
			_, _, deps := testserver.NewTakeOverWindowServer(t, testserver.TestServerOptions{Store: database, EnvoyURL: listener.URL, Relay: true})
			attempt := testserver.QueuedAttempt(t, database, id)
			if attempt.State != model.DeliveryStateQueued || attempt.SessionID != "s1" || attempt.Error != nil {
				t.Fatalf("the carried attempt = %+v, want queued for s1 without an error", attempt)
			}
			envelopes := publishedBy(t, deps)
			if len(envelopes) != 1 || envelopes[0].DedupeKey != contracts.AgentSendDedupeKey("s1", id+":steer") {
				t.Fatalf("the carried attempt's envelopes = %+v, want its one copy under the base's key", envelopes)
			}
		})
	}
}

func publishedBy(t *testing.T, deps core.Deps) []contracts.Envelope {
	t.Helper()
	recorder, ok := deps.AgentPublisher.(*api.AgentPublishRecorder)
	if !ok {
		t.Fatalf("the test server publishes through %T, not a recorder", deps.AgentPublisher)
	}
	return recorder.Published()
}

func assertQueuedEnvelope(
	t *testing.T, envelope contracts.Envelope, session string, message model.Message, mentionMode string, attempt int, mode string,
) {
	t.Helper()
	wantKey := contracts.AgentSendDedupeKey(session, model.CommentMentionIdempotencyKey(message.ID, "session:"+session, mentionMode, attempt))
	if envelope.Topic != contracts.LegacyAgentSubject(session) || envelope.DedupeKey != wantKey || envelope.Source != "dispatch" {
		t.Fatalf("queued envelope on %q under %q from %q, want %q under %q from dispatch",
			envelope.Topic, envelope.DedupeKey, envelope.Source, contracts.LegacyAgentSubject(session), wantKey)
	}
	frame := decodeDeliveryFrame(t, map[string]any{"payload": envelope.Payload})
	if frame.Event.Type != "comment.created" || frame.Event.Payload.ID != message.ID ||
		frame.Delivery.Attempt != attempt || frame.Delivery.Mode != mode {
		t.Fatalf("queued frame = %s, want post %s's attempt %d in %s", envelope.Payload, message.ID, attempt, mode)
	}
}
