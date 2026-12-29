package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const retainedRoleTreeBytes = 1063163

func requirePlanTrees(t *testing.T, plan *planRecordRead, tasks int) {
	t.Helper()
	if plan == nil || len(plan.Tasks) != tasks {
		t.Fatalf("the answer's plan is %v, want one of %d tasks", plan, tasks)
	}
	for index, task := range plan.Tasks {
		if len(task.RolePromptTree) != retainedRoleTreeBytes || len(task.TextTree) == 0 {
			t.Fatalf("task %d carries a role tree of %d bytes and a text tree of %d", index, len(task.RolePromptTree), len(task.TextTree))
		}
	}
}

func requirePlanEventTrees(t *testing.T, event model.Event, tasks int) {
	t.Helper()
	if len(event.Trees) != 2*tasks {
		t.Fatalf("event %d carries %d trees, want %d", event.ID, len(event.Trees), 2*tasks)
	}
	for index := range tasks {
		at := "payload.tasks." + strconv.Itoa(index)
		if role, text := event.Trees[at+".role_prompt"], event.Trees[at+".text"]; len(role) != retainedRoleTreeBytes || len(text) == 0 {
			t.Fatalf("%s carries a role tree of %d bytes and a text tree of %d", at, len(role), len(text))
		}
	}
}

func eventWithID(t *testing.T, events []model.Event, id int64) model.Event {
	t.Helper()
	for _, event := range events {
		if event.ID == id {
			return event
		}
	}
	t.Fatalf("the answer lists no event %d", id)
	return model.Event{}
}

func decodeStreamed[T any](t *testing.T, body []byte) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(body, &value); err != nil {
		t.Fatalf("decode the streamed answer: %v", err)
	}
	return value
}

func planOfIssue(issues []finishedIssueRead, issue string) *planRecordRead {
	for _, finished := range issues {
		if finished.Issue == issue {
			return finished.Plan
		}
	}
	return nil
}

func TestStreamingPlanRoutesAndLiveRelayKeepEveryRepeatedTree(t *testing.T) {
	t.Parallel()
	const tasks = 17
	rig := newTaskWorkflowRig(t)
	var markdown strings.Builder
	markdown.WriteString(":::plan_role{#prober type=\"testing\" model=\"fixture-unavailable\"}\n[")
	markdown.WriteString(strings.Repeat("**a**b", 64))
	markdown.WriteString("](https://example.com/" + strings.Repeat("x", 8192) + ")\n:::\n\n")
	definitions := make([]map[string]any, tasks)
	for index := range definitions {
		id := "task-" + strconv.Itoa(index)
		fmt.Fprintf(&markdown, ":::plan_task{#%s role=\"prober\" agent=\"probe-team\"}\nRead the **complete** plan.\n:::\n\n", id)
		definitions[index] = map[string]any{"id": id, "role": "prober", "type": "testing", "agent": "probe-team", "model": "fixture-unavailable"}
	}
	document := createIssueDocument(t, rig.handler, rig.issue.Key, "plan.md", markdown.String())

	server := httptest.NewServer(rig.handler)
	t.Cleanup(server.Close)
	url := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/live?web_build=dev"
	client := openLiveSocketAt(t, gws.DefaultDialer, url, asUser("alice")).servedBy(rig.database).read()
	subscribeEvents(t, client, "plans", nil)
	wantStatus(t, "select the plan", rig.call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.daemon, map[string]any{
		"source": "owner", "generation": 1, "artifact_id": document.ID, "version": 1, "tasks": definitions,
	}), http.StatusOK)
	frame, _ := eventOfType(t, client, "plans", model.PlanRecordedEventType)
	if len(frame.Event) <= maxLiveReplayBytes {
		t.Fatalf("the live event is %d bytes, want one above the replay allowance of %d", len(frame.Event), maxLiveReplayBytes)
	}
	live := decodeStreamed[model.Event](t, frame.Event)
	requirePlanEventTrees(t, live, tasks)

	closeIssue(t, rig.handler, rig.issue.Key)
	issue, project := rig.issue.Key, legionProjectOf(rig.issue.Key)
	after := strconv.FormatInt(live.ID-1, 10)
	for _, read := range []struct {
		name, target string
		tagged       bool
		require      func(t *testing.T, body []byte)
	}{
		{"the workflow", "/api/v2/issues/" + issue + "/workflow", true, func(t *testing.T, body []byte) {
			requirePlanTrees(t, decodeStreamed[struct {
				Plan *planRecordRead `json:"plan"`
			}](t, body).Plan, tasks)
		}},
		{"the v1 plans", "/api/v1/projects/" + project + "/plans", false, func(t *testing.T, body []byte) {
			requirePlanTrees(t, planOfIssue(decodeStreamed[projectPlansRead](t, body).Issues, issue), tasks)
		}},
		{"the v2 plans", "/api/v2/projects/" + project + "/plans?limit=200", true, func(t *testing.T, body []byte) {
			requirePlanTrees(t, planOfIssue(decodeStreamed[page[finishedIssueRead]](t, body).Items, issue), tasks)
		}},
		{"the v1 event log", "/api/v1/events/log?after=" + after, false, func(t *testing.T, body []byte) {
			requirePlanEventTrees(t, eventWithID(t, decodeStreamed[[]model.Event](t, body), live.ID), tasks)
		}},
		{"the v2 event log", "/api/v2/events?limit=100&after=" + after, true, func(t *testing.T, body []byte) {
			requirePlanEventTrees(t, eventWithID(t, decodeStreamed[logPage[model.Event]](t, body).Items, live.ID), tasks)
		}},
	} {
		t.Run(read.name, func(t *testing.T) {
			plain := listRead(t, rig.handler, read.target, listReadOptions{trees: true})
			if plain.Code != http.StatusOK || !bytes.HasSuffix(plain.Body.Bytes(), []byte("}\n")) && !bytes.HasSuffix(plain.Body.Bytes(), []byte("]\n")) {
				t.Fatalf("GET %s answered %d without a complete JSON line", read.target, plain.Code)
			}
			read.require(t, plain.Body.Bytes())
			gzipped := listRead(t, rig.handler, read.target, listReadOptions{trees: true, gzip: true})
			if gzipped.Header().Get("Content-Encoding") != "gzip" || !bytes.Equal(gunzip(t, gzipped.Body.Bytes()), plain.Body.Bytes()) {
				t.Fatalf("GET %s under gzip carries another body", read.target)
			}
			if read.tagged {
				for _, answer := range []*httptest.ResponseRecorder{plain, gzipped} {
					if tag := answer.Header().Get("ETag"); tag != bodyETag(answer.Body.Bytes()) {
						t.Fatalf("GET %s carries ETag %s, want the hash of the bytes it sent", read.target, tag)
					}
				}
				tag := gzipped.Header().Get("ETag")
				requireNotModified(t, listRead(t, rig.handler, read.target, listReadOptions{trees: true, gzip: true, etag: tag}), tag, "GET "+read.target)
			}
			bare := listRead(t, rig.handler, read.target, listReadOptions{}).Body.Bytes()
			if bytes.Contains(bare, []byte(`"trees":`)) || bytes.Contains(bare, []byte(`_tree":`)) {
				t.Fatalf("GET %s without the header carries trees", read.target)
			}
		})
	}
}

func TestStreamingListKeepsASmallAnswerAndSendsALargeOneWhole(t *testing.T) {
	t.Parallel()
	const alphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	random := rand.New(rand.NewPCG(1, 2))
	text := func(size int) string {
		letters := make([]byte, size)
		for index := range letters {
			letters[index] = alphabet[random.IntN(len(alphabet))]
		}
		return string(letters)
	}
	for _, row := range []struct {
		name string
		size int
		gzip bool
		kept bool
	}{
		{"small", 4096, false, true},
		{"small under gzip", 4096, true, true},
		{"large", 3 << 20, false, false},
		{"large under gzip", 3 << 20, true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := &server{listAnswers: newListAnswerCache(listAnswerCacheBytes)}
			body := []model.Event{{Payload: map[string]any{"text": text(row.size)}}}
			request := httptest.NewRequest(http.MethodGet, "/", nil)
			if row.gzip {
				request.Header.Set("Accept-Encoding", "gzip")
			}
			key := listAnswerKeyFor(request, eventFeedRoute, "STREAM-1", `"own-validator"`)
			response := httptest.NewRecorder()
			compressAnswers(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("ETag", key.etag)
				s.writeStreamingList(w, r, key, body, true)
			})(response, request)

			sent := response.Body.Bytes()
			decoded := sent
			if row.gzip {
				decoded = gunzip(t, sent)
			}
			var want bytes.Buffer
			if err := json.NewEncoder(&want).Encode(body); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(decoded, want.Bytes()) {
				t.Fatalf("the list went out as %d bytes, want the %d of its whole encoding", len(decoded), want.Len())
			}
			cached := httptest.NewRecorder()
			if held := s.listAnswers.answer(cached, key); held != row.kept {
				t.Fatalf("the list is kept: %t, want %t", held, row.kept)
			}
			if row.kept && !bytes.Equal(cached.Body.Bytes(), sent) {
				t.Fatal("the kept list answers other bytes than the first read")
			}
		})
	}
}
