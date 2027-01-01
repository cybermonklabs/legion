//go:build testhooks

package conversations_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type mentionFrame struct {
	Event struct {
		IssueKey   *string                   `json:"issue_key"`
		ArtifactID *string                   `json:"artifact_id"`
		Project    string                    `json:"project"`
		Type       string                    `json:"type"`
		Actor      model.Actor               `json:"actor"`
		Payload    model.CommentEventPayload `json:"payload"`
	} `json:"event"`
	Delivery struct {
		Attempt   int    `json:"attempt"`
		CommentID string `json:"comment_id"`
	} `json:"delivery"`
}

// A mention in a comment on a project document is sent to its session in a frame whose event names
// the document's project, on every road a send of it takes: the comment's create, whose intent the
// relay sends from the event it appended, and the three that read that event back from the log
// (loadCommentCreatedEvent) - a keyed repeat of the create that finds the mention's one attempt
// left pending, a retry, and the relay's adoption of an attempt an older build left with no
// intent of its own (dispatch://INFRA-7343, W6). The event has no issue, so its project is all a
// reader of the frame has to tell whose document it is, and a listener that hands an outside
// session only the frames of the projects its token lists withholds a frame that names none. A
// mention in an issue's comment names the issue's project the same way.
//
// A process that died between its send and its settle leaves the attempt pending with its intent
// pending under the claim its write wrote, so each road that resumes one is given its rows as that
// process leaves them, written here directly (strandIntentsOf). The attempts to adopt are left
// before the first outbox runs: an outbox adopts when it takes its hold, and then once a minute.
func TestACommentsMentionFrameNamesItsOwnersProject(t *testing.T) {
	t.Parallel()
	const sessions = `[{"session_id":"s1","title":"planner","capabilities":["steer"]}]`
	var mu sync.Mutex
	frames := []mentionFrame{}
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			apitest.WriteSessionRecord(t, w, sessions, "s1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var request struct {
				Payload string `json:"payload"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode mention send: %v", err)
			}
			var frame mentionFrame
			if err := json.Unmarshal([]byte(request.Payload), &frame); err != nil {
				t.Errorf("decode mention delivery frame %s: %v", request.Payload, err)
			}
			mu.Lock()
			frames = append(frames, frame)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
	apitest.CreateTestProject(t, handler, "OWN", "OTHER")
	strand := func(t *testing.T, what, statement, commentID string) {
		t.Helper()
		if _, err := database.Pool.Exec(context.Background(), statement, commentID); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}

	type mentionRow struct {
		project, path, issue, document string
	}
	document := func(project string) mentionRow {
		id := testserver.CreateProjectDocument(t, handler, project, "Runbook", "# Runbook\n\nStep one.\n").ID
		return mentionRow{project: project, path: "/api/v1/artifacts/" + id + "/comments", document: id}
	}
	issue := testserver.CreateTestIssue(t, handler, "TASK", "Runbook")
	rows := map[string]mentionRow{
		"a mention on a document of the session's own project carries that project": document("OWN"),
		"a mention on a document of another project carries the other project":      document("OTHER"),
		"a mention on an issue carries the issue's project":                         {project: "TASK", path: "/api/v2/issues/" + issue + "/comments", issue: issue},
	}
	body := map[string]any{
		"body": "@s1 is step one right?", "mentions": []map[string]any{{"target": "session:s1"}},
	}
	requireFrames := func(t *testing.T, comment string, row mentionRow, roads []string, want []int) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		attempts := []int{}
		for _, frame := range frames {
			if frame.Delivery.CommentID != comment {
				continue
			}
			road := "an unexpected send"
			if len(attempts) < len(roads) {
				road = roads[len(attempts)]
			}
			attempts = append(attempts, frame.Delivery.Attempt)
			event := frame.Event
			if event.Type != "comment.created" || core.DerefForTest(event.IssueKey) != row.issue || core.DerefForTest(event.ArtifactID) != row.document {
				t.Errorf("%s's frame (attempt %d) carries a %s event of issue %q, document %q; want the comment.created of issue %q, document %q",
					road, frame.Delivery.Attempt, event.Type, core.DerefForTest(event.IssueKey), core.DerefForTest(event.ArtifactID), row.issue, row.document)
			}
			if event.Project != row.project {
				t.Errorf("%s's frame (attempt %d) names project %q, want its owner's project %q",
					road, frame.Delivery.Attempt, event.Project, row.project)
			}
		}
		if !slices.Equal(attempts, want) {
			t.Fatalf("the listener was sent attempts %v of comment %s, want %v by %q", attempts, comment, want, roads)
		}
	}

	owed := map[string]string{}
	for name, row := range rows {
		owed[name] = apitest.DecodeMentionedComment(t, apitest.KeyedRequest(t, handler, http.MethodPost, row.path, body, "alice", "owed-"+row.project)).ID
		apitest.AsAnOlderBuildsAttempts(t, database, owed[name], 2*time.Minute)
	}

	for name, row := range rows {
		t.Run(name, func(t *testing.T) {
			testserver.SettledCommentDeliveries(t, database, owed[name])
			requireFrames(t, owed[name], row, []string{"the relay's adoption"}, []int{1})

			key := "mention-" + row.project
			comment := apitest.DecodeMentionedComment(t, apitest.KeyedRequest(t, handler, http.MethodPost, row.path, body, "alice", key))
			testserver.SettledCommentDeliveries(t, database, comment.ID)

			strand(t, "leave attempt 1 pending after its send", `
				update comment_deliveries set state = 'pending', envelope_id = null, claimed_at = now() - interval '2 minutes'
				where comment_id = $1 and attempt = 1
			`, comment.ID)
			apitest.StrandIntentsOf(t, database, comment.ID)
			if repeat := apitest.KeyedRequest(t, handler, http.MethodPost, row.path, body, "alice", key); repeat.Code != http.StatusCreated || !apitest.Replayed(repeat) {
				t.Fatalf("repeat the create: status=%d body=%s, want the made comment replayed", repeat.Code, repeat.Body.String())
			}
			testserver.SettledCommentDeliveries(t, database, comment.ID)

			retry := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/comments/"+comment.ID+"/deliveries",
				map[string]any{"delivery": "steer"}, "alice")
			if retry.Code != http.StatusCreated {
				t.Fatalf("retry the mention: status=%d body=%s", retry.Code, retry.Body.String())
			}
			testserver.SettledCommentDeliveries(t, database, comment.ID)

			requireFrames(t, comment.ID, row, []string{"the create", "the keyed repeat", "the retry"}, []int{1, 1, 2})
		})
	}
}
