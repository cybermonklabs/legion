//go:build testhooks

package graph_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/outbox"
	"github.com/cybermonklabs/legion/packages/envoy/internal/frameprojects"
)

// The listener cuts each frame of a Dispatch event for the session that reads it. A session that
// wrote a requirement or a check is in no frame of its node.changed that another session reads,
// as it is in no frame of another event of the same author: an agent that acted for a person
// (its answer of an ask), and a session of a project the reader does not see (its comment and
// its ask, each under the requirement). Each frame is searched whole, so a member a later change
// adds cannot carry the session past the cut. The session itself reads its own id in each frame,
// which shows that the search finds the id where it is, and in each node.changed it reads the id in
// each node's author, where a client finds the nodes its session wrote: the author's act.session
// for an agent that acted for a person, and the author's id for a session that wrote as itself. The
// writes give each member this branch adds to these events: under, serves, fields and text.
func TestNoFrameOfANodeChangedShowsItsWritingSessionToAnotherSession(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Broker")
	other := testserver.SeedProject(t, rig, "OTHER", "Other")
	sent := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+other.Issue+"/messages", map[string]any{"body": "Keep every write in order."})
	if sent.Code != http.StatusCreated {
		t.Fatalf("alice writes the source: status=%d body=%s", sent.Code, sent.Body.String())
	}
	source := "dispatch://" + other.Issue + "/message/" + apitest.DecodeBody[writtenID](t, sent).ID

	agent := newTreeAgent(t, rig, "ses_c0ffee0a1b2c")
	named := testserver.NewBrokerCaller(t)
	const namedToken = "a-named-token-of-another-project"
	rig.Broker.Says(namedToken, apitest.LiveNamedToken(named.Jkt))
	type writes func(what, path string, want int, body map[string]any) string
	for _, writer := range []struct {
		name, session string
		send          func(method, path string, body map[string]any) *httptest.ResponseRecorder
		own           frameprojects.Reader
		controls      func(write writes, requirement string) []string
		events        map[string]int
		wrote         func(author model.Actor) string
	}{
		{
			name: "an agent that acts for a person", session: agent.session,
			send: func(method, path string, body map[string]any) *httptest.ResponseRecorder {
				return rig.Serve(agent.caller.Presenting(t, method, path, agent.session, body))
			},
			own: frameprojects.Reader{Session: agent.session, Sees: func(project string) bool { return project == "OTHER" }},
			controls: func(write writes, requirement string) []string {
				opened := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+other.Issue+"/asks", map[string]any{
					"question": "Which order holds?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}}, "under": requirement,
				})
				if opened.Code != http.StatusCreated {
					t.Fatalf("alice opens the ask: status=%d body=%s", opened.Code, opened.Body.String())
				}
				ask := apitest.DecodeBody[writtenID](t, opened).ID
				write("the answer", "/api/v1/asks/"+ask+"/answer", http.StatusOK, map[string]any{"selected": []string{"Yes"}, "expected_edited_at": nil})
				return []string{ask}
			},
			events: map[string]int{"node.changed": 2, "ask.answered": 1},
			wrote: func(author model.Actor) string {
				if author.Kind != "user" || author.Act == nil {
					return ""
				}
				return author.Act.Session
			},
		},
		{
			name: "a session of a project the reader does not see", session: apitest.BrokerTestSession,
			send: func(method, path string, body map[string]any) *httptest.ResponseRecorder {
				body["actor"] = map[string]any{"kind": "session", "id": apitest.BrokerTestSession}
				return rig.Serve(named.Presenting(t, method, path, namedToken, body))
			},
			own: frameprojects.Reader{Session: apitest.BrokerTestSession, Sees: func(project string) bool {
				return project == "OTHER" || project == apitest.BrokerTestProject
			}},
			controls: func(write writes, requirement string) []string {
				return []string{
					write("the comment", "/api/v1/issues/"+other.Issue+"/comments", http.StatusCreated, map[string]any{
						"body": "Does the order hold?", "under": requirement,
					}),
					write("the ask", "/api/v1/issues/"+other.Issue+"/asks", http.StatusCreated, map[string]any{
						"question": "Which order holds?", "under": requirement,
					}),
				}
			},
			events: map[string]int{"node.changed": 2, "comment.created": 1, "ask.opened": 1},
			wrote: func(author model.Actor) string {
				if author.Kind != "session" {
					return ""
				}
				return author.ID
			},
		},
	} {
		t.Run(writer.name, func(t *testing.T) {
			write := func(what, path string, want int, body map[string]any) string {
				t.Helper()
				response := writer.send(http.MethodPost, path, body)
				if response.Code != want {
					t.Fatalf("%s: status=%d body=%s, want %d", what, response.Code, response.Body.String(), want)
				}
				return apitest.DecodeBody[writtenID](t, response).ID
			}
			operations := "/api/v2/issues/" + other.Issue + "/node-operations"
			created := writer.send(http.MethodPost, operations, map[string]any{
				"ops": []map[string]any{{"op": "create", "kind": "requirement", "text": "Writes keep their order.", "under": source}},
			})
			if created.Code != http.StatusOK {
				t.Fatalf("the requirement: status=%d body=%s, want 200", created.Code, created.Body.String())
			}
			requirement := apitest.DecodeBody[nodeOperationsAnswer](t, created).Nodes[0].Address
			if checked := writer.send(http.MethodPost, operations, map[string]any{"ops": []map[string]any{{
				"op": "create", "kind": "check", "text": "Two writes read back in the order sent.",
				"serves": []string{requirement}, "fields": map[string]string{"when": "after_merge", "surface": "api"},
			}}}); checked.Code != http.StatusOK {
				t.Fatalf("the check: status=%d body=%s, want 200", checked.Code, checked.Body.String())
			}
			ids := writer.controls(write, requirement)

			stored, err := access.Of(rig.Served.Server).ReadEventRows(t.Context(), model.BrowserActor(apitest.BrokerTestPerson),
				core.EventSelect+` where e.issue_key = $1 and (e.type = 'node.changed' or e.payload->>'id' = any($2)) order by e.id`,
				other.Issue, ids)
			if err != nil {
				t.Fatal(err)
			}
			another := frameprojects.Reader{Session: "ses_frame_reader", Sees: func(project string) bool { return project == "OTHER" }}
			naming := map[string]int{}
			for _, event := range stored {
				item, _, err := outbox.Envelope(event, "")
				if err != nil {
					t.Fatal(err)
				}
				whole, err := json.Marshal(item)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Contains(whole, []byte(writer.session)) {
					continue
				}
				naming[event.Type]++
				for _, reader := range []struct {
					name  string
					cut   frameprojects.Reader
					shown bool
				}{{"another session", another, false}, {"the writing session", writer.own, true}} {
					frame, err := frameprojects.Read(whole).Cut(reader.cut)
					if err != nil {
						t.Fatalf("cut the %s %d for %s: %v", event.Type, event.ID, reader.name, err)
					}
					if shown := bytes.Contains(frame, []byte(writer.session)); shown != reader.shown {
						t.Errorf("the %s %d for %s shows the writing session %s: %t, want %t: %s",
							event.Type, event.ID, reader.name, writer.session, shown, reader.shown, frame)
					}
					if reader.shown && event.Type == model.NodeChangedEventType {
						for _, node := range nodesOfFrame(t, frame) {
							if wrote := writer.wrote(node.Author); wrote != writer.session {
								t.Errorf("the node.changed %d for the writing session gives %s an author that names %q as its writer, want %s: %s",
									event.ID, node.Address, wrote, writer.session, frame)
							}
						}
					}
				}
			}
			if len(naming) != len(writer.events) {
				t.Fatalf("UNKNOWN: the stored events that name %s are %v; want %v", writer.session, naming, writer.events)
			}
			for kind, count := range writer.events {
				if naming[kind] != count {
					t.Fatalf("UNKNOWN: the stored events that name %s are %v; want %v", writer.session, naming, writer.events)
				}
			}
		})
	}
}

func nodesOfFrame(t *testing.T, frame []byte) []model.ChangedNode {
	t.Helper()
	var envelope struct {
		Payload string `json:"payload"`
	}
	if err := json.Unmarshal(frame, &envelope); err != nil {
		t.Fatalf("read the frame: %v: %s", err, frame)
	}
	var event struct {
		Payload model.NodeChangedEventPayload `json:"payload"`
	}
	if err := json.Unmarshal([]byte(envelope.Payload), &event); err != nil {
		t.Fatalf("read the frame's event: %v: %s", err, envelope.Payload)
	}
	if len(event.Payload.Nodes) == 0 {
		t.Fatalf("UNKNOWN: the frame's node.changed names no node: %s", frame)
	}
	return event.Payload.Nodes
}

type writtenID struct {
	ID string `json:"id"`
}
