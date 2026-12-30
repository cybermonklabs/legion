//go:build testhooks

package access_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/frameprojects"
)

const hiddenAgentTitle = "The title of a hidden agent"

type hiddenNames struct{ owner, issue, session, project string }

var recordedIssue = regexp.MustCompile(`ACME-[0-9]+`)

func (names hiddenNames) in(value any, member string) any {
	switch value := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(value))
		for key, held := range value {
			out[key] = names.in(held, key)
		}
		if value["kind"] == "session" {
			out["id"], out["project"] = names.session, names.project
			return out
		}
		text, _ := json.Marshal(out)
		if held, named := out["project"].(string); named && held != "" && strings.Contains(string(text), names.issue) {
			out["project"] = names.project
		}
		return out
	case []any:
		out := make([]any, len(value))
		for i, held := range value {
			out[i] = names.in(held, member)
		}
		return out
	case string:
		return names.text(value, member)
	}
	return value
}

func (names hiddenNames) text(value, member string) string {
	switch {
	case member == "session_title":
		return hiddenAgentTitle
	case member == "reply_block_projects" || member == contracts.UndeliveredProjectsField:
		return names.project
	case value != "" && (strings.Contains(member, "session") || member == "suppressed_authors"):
		return names.session
	}
	if id, addressed := strings.CutPrefix(value, "session:"); addressed && id != "" {
		return "session:" + names.session
	}
	if value == "ACME" {
		return apitest.BrokerTestProject
	}
	return recordedIssue.ReplaceAllStringFunc(value, func(key string) string {
		if key == "ACME-1" {
			return names.owner
		}
		return names.issue
	})
}

func (names hiddenNames) counted(text string) map[string]int {
	counts := map[string]int{}
	for what, name := range map[string]string{
		"the hidden issue": names.issue, "the hidden agent": names.session, "the hidden project": `"` + names.project + `"`, "the hidden agent's title": hiddenAgentTitle,
	} {
		counts[what] = strings.Count(text, name)
	}
	return counts
}

func (names hiddenNames) beyond(shown, listener string) []string {
	theirs := names.counted(listener)
	var out []string
	for what, count := range names.counted(shown) {
		if count > theirs[what] {
			out = append(out, fmt.Sprintf("%s %d times, not %d", what, count, theirs[what]))
		}
	}
	slices.Sort(out)
	return out
}

func leftOutWholly(kind string) string {
	switch {
	case contracts.IsDispatchChildEvent(kind):
		return "the reader does not see the child"
	case contracts.IsDispatchResultEvent(kind):
		return "the reader does not see the issue that recorded the result"
	case kind == "role.undelivered":
		return "the reader does not see a project of the event that reached nobody"
	case kind == "pull_request.finalized" || kind == "workflow.task.github_readiness.changed":
		return "the reader does not see the issue of the workflow's record"
	case kind == core.AgentMarkEvent:
		return "only its person reads it"
	}
	return ""
}

func keptByTheListener(kind string) string {
	switch kind {
	case "artifact.human_edited":
		return "the difference is the text of a document that the reader sees"
	case "message.deleted":
		return "a target is text that somebody typed"
	case "project.updated":
		return "a project ranks its own issues alone"
	}
	return leftOutWholly(kind)
}

// TestEventAnswersNameNothingThatTheListenerLeavesOut: every recorded payload of every event type names one hidden issue and
// one hidden agent wherever the recording names another issue or an agent. What the listener cuts from the event for an agent
// outside the project is also absent from the lists of a person outside. The stored payloads fail the same comparison.
func TestEventAnswersNameNothingThatTheListenerLeavesOut(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")
	names := hiddenNames{
		owner:   rig.Issue(t, apitest.BrokerTestProject, "The issue of every event", nil),
		issue:   rig.Issue(t, apitest.PrivateTestProject, "A hidden issue", nil),
		session: uuid.NewString(), project: apitest.PrivateTestProject,
	}
	apitest.SeedExec(t, rig.Database, "the hidden agent", `insert into agent_sessions (id, project_key, placed_by_broker, person) values ($1, $2, true, 'alice')`,
		names.session, apitest.PrivateTestProject)
	asked := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+names.owner+"/asks", map[string]any{"question": "Which path?"})
	apitest.RequireTaken(t, "ask on the visible issue", asked, http.StatusCreated)
	ask := apitest.DecodeBody[model.Ask](t, asked).ID
	said := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+names.owner+"/messages", map[string]any{"body": "A visible message"})
	apitest.RequireTaken(t, "write on the visible issue", said, http.StatusCreated)
	message := apitest.DecodeBody[model.Message](t, said).ID
	after := apitest.EventHead(t, rig.Database)

	paths, err := filepath.Glob("../../../model/testdata/event_payloads/*.json")
	if err != nil || len(paths) == 0 {
		t.Fatalf("find the recorded payloads: %d files (%v)", len(paths), err)
	}
	type stored struct {
		recording, kind string
		payload         json.RawMessage
	}
	events := map[int64]stored{}
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var recorded struct {
			Type    string         `json:"type"`
			Payload map[string]any `json:"payload"`
		}
		if err := json.Unmarshal(raw, &recorded); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if recorded.Type == "" {
			continue
		}
		payload := names.in(recorded.Payload, "").(map[string]any)
		for prefix, id := range map[string]string{"ask.": ask, "message.": message} {
			for _, member := range []string{"id", "message_id"} {
				if strings.HasPrefix(recorded.Type, prefix) && payload[member] != nil {
					payload[member] = id
				}
			}
		}
		encoded, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		actor := fmt.Sprintf(`{"kind":"session","id":%q,"project":%q}`, names.session, names.project)
		var id int64
		if err := rig.Database.Pool.QueryRow(t.Context(), `with next as (update issues set last_seq = last_seq + 1 where key = $1 returning last_seq)
			insert into events (issue_key, seq, type, actor, payload, notify) select $1, last_seq, $2, $3::jsonb, $4::jsonb, false from next returning id`,
			names.owner, recorded.Type, actor, encoded).Scan(&id); err != nil {
			t.Fatalf("store %s: %v", filepath.Base(path), err)
		}
		events[id] = stored{filepath.Base(path), recorded.Type, encoded}
	}
	rig.MakePrivate(t)
	testserver.SettleServed(t, rig.Served)

	listener := frameprojects.Reader{Session: "an-agent-outside", Sees: func(project string) bool { return project == apitest.BrokerTestProject }}
	heard := map[int64]string{}
	named, cutFrom := map[string]bool{}, map[string]bool{}
	for id, event := range events {
		text, err := json.Marshal(map[string]any{
			"id": id, "type": event.kind, "issue_key": names.owner, "project": apitest.BrokerTestProject,
			"actor": json.RawMessage(fmt.Sprintf(`{"kind":"session","id":%q,"project":%q}`, names.session, names.project)), "payload": event.payload,
		})
		if err != nil {
			t.Fatal(err)
		}
		frame, err := json.Marshal(map[string]string{"topic": "notifications.dispatch.TEST", "source": "dispatch", "payload": string(text)})
		if err != nil {
			t.Fatal(err)
		}
		cut, err := frameprojects.Read(frame).Cut(listener)
		if err != nil {
			t.Fatalf("%s: the listener cuts it: %v", event.recording, err)
		}
		var shown struct{ Payload string }
		if err := json.Unmarshal(cut, &shown); err != nil {
			t.Fatal(err)
		}
		heard[id] = shown.Payload
		var kept struct{ Payload json.RawMessage }
		if err := json.Unmarshal([]byte(shown.Payload), &kept); err != nil {
			t.Fatal(err)
		}
		named[event.kind] = named[event.kind] || len(names.beyond(string(event.payload), "")) != 0
		cutFrom[event.kind] = cutFrom[event.kind] || len(names.beyond(string(event.payload), string(kept.Payload))) != 0
	}
	for _, kind := range contracts.DispatchEventTypes {
		if reason := keptByTheListener(kind); named[kind] && cutFrom[kind] == (reason != "") {
			t.Errorf("the listener takes a hidden name out of the stored payloads of %s: %t; the reason to keep it is %q", kind, cutFrom[kind], reason)
		}
	}
	t.Logf("no recorded payload names anything hidden: %v", slices.DeleteFunc(slices.Clone(contracts.DispatchEventTypes), func(kind string) bool { return named[kind] }))

	for _, path := range []string{"/api/v1/events/log", "/api/v2/events", "/api/v1/issues/" + names.owner + "/events", "/api/v2/issues/" + names.owner + "/events"} {
		t.Run(path, func(t *testing.T) {
			served := map[string]bool{}
			seen, cursor := 0, after
			owned := strings.Contains(path, "/issues/")
			if owned {
				cursor = 0
			}
			for {
				response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, fmt.Sprintf("%s?after=%d&limit=%d", path, cursor, core.MaxEventPageForTest), nil, "bob")
				apitest.RequireTaken(t, path, response, http.StatusOK)
				var rows []json.RawMessage
				if strings.HasPrefix(path, "/api/v1/") {
					rows = apitest.DecodeBody[[]json.RawMessage](t, response)
				} else {
					rows = apitest.DecodeBody[struct {
						Items []json.RawMessage `json:"items"`
					}](t, response).Items
				}
				for _, row := range rows {
					var event struct {
						ID   int64  `json:"id"`
						Seq  int64  `json:"seq"`
						Type string `json:"type"`
					}
					if err := json.Unmarshal(row, &event); err != nil {
						t.Fatal(err)
					}
					cursor = event.ID
					if owned {
						cursor = event.Seq
					}
					held, ours := events[event.ID]
					if !ours {
						continue
					}
					seen++
					served[event.Type] = true
					if beyond := names.beyond(string(row), heard[event.ID]); len(beyond) != 0 {
						t.Errorf("%s names %s: %s", held.recording, strings.Join(beyond, ", "), row)
					}
				}
				if len(rows) < core.MaxEventPageForTest {
					break
				}
			}
			for _, kind := range contracts.DispatchEventTypes {
				if reason := leftOutWholly(kind); served[kind] == (reason != "") {
					t.Errorf("the list serves an event of %s: %t; the reason to leave it out is %q", kind, served[kind], reason)
				}
			}
			t.Logf("%d of %d events served", seen, len(events))
		})
	}
}
