//go:build testhooks

package sight_test

import (
	"encoding/json"
	"fmt"
	"maps"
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

const hiddenAgentTitle, hiddenAgentLabel = "The title of a hidden agent", "the hidden agent"

type hiddenNames struct{ owner, issue, session, project string }

var recordedIssue = regexp.MustCompile(`ACME-[0-9]+`)

func (names hiddenNames) in(value any, member string) any {
	switch value := value.(type) {
	case map[string]any:
		if value["kind"] == "session" || member == "act" {
			return value
		}
		out := make(map[string]any, len(value))
		for key, held := range value {
			out[key] = names.in(held, key)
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
		"the hidden issue": names.issue, hiddenAgentLabel: names.session, "the hidden project": `"` + names.project + `"`, "the hidden agent's title": hiddenAgentTitle,
	} {
		counts[what] = strings.Count(text, name)
	}
	return counts
}

func (names hiddenNames) receiver(kind string, payload json.RawMessage) int {
	type delivery struct {
		Session *string `json:"session_id"`
	}
	var held struct {
		delivery
		Deliveries, Mentions []delivery
	}
	_ = json.Unmarshal(payload, &held)
	deliveries := slices.Concat(held.Deliveries, held.Mentions)
	if slices.Contains([]string{
		"message.delivery", "message.accepted", "message.withdrawn", "comment.delivery", "comment.accepted", "comment.withdrawn",
	}, kind) {
		deliveries = append(deliveries, held.delivery)
	}
	return len(slices.DeleteFunc(deliveries, func(to delivery) bool { return to.Session == nil || *to.Session != names.session }))
}

func (names hiddenNames) beyond(shown, listener string, receiver int) []string {
	theirs := names.counted(listener)
	theirs[hiddenAgentLabel] += receiver
	var out []string
	for what, count := range names.counted(shown) {
		if count > theirs[what] {
			out = append(out, fmt.Sprintf("%s %d times, not %d", what, count, theirs[what]))
		}
	}
	slices.Sort(out)
	return out
}

func leftOutOfTheLog(kind string) string {
	switch {
	case contracts.IsDispatchChildEvent(kind):
		return "the reader does not see the child"
	case contracts.IsDispatchResultEvent(kind):
		return "the reader does not see the issue that recorded the result"
	case kind == model.RoleUndeliveredEventType, kind == "result.superseded":
		return "only a reader of every project may read it"
	case kind == model.UserAgentStateUpdatedEventType:
		return "another person marked an agent that the reader does not see"
	case kind == model.ControllerFeedEventType:
		return "only the controllers of a project get it, whoever reads"
	}
	return ""
}

func leftOutOfTheIssuesList(kind string) string {
	if kind == model.MilestoneRecordedEventType {
		return "a milestone record does not belong to the issue's events"
	}
	return ""
}

type recordedEvent struct {
	recording, kind string
	actor, payload  json.RawMessage
}

func storeRecordedEvents(t *testing.T, rig *testserver.PrivateProjectRig, names hiddenNames, actor string) map[int64]recordedEvent {
	t.Helper()
	asked := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+names.owner+"/asks", map[string]any{"question": "Which path?"})
	apitest.RequireTaken(t, "ask on the visible issue", asked, http.StatusCreated)
	ask := apitest.DecodeBody[model.Ask](t, asked).ID
	said := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+names.owner+"/messages", map[string]any{"body": "A visible message"})
	apitest.RequireTaken(t, "write on the visible issue", said, http.StatusCreated)
	message := apitest.DecodeBody[model.Message](t, said).ID
	run := uuid.NewString()
	seedStepRun(t, rig.Database, run, names.owner, model.Actor{Kind: "session", ID: "an-agent"}, 1)

	paths, err := filepath.Glob("../../../model/testdata/event_payloads/*.json")
	if err != nil || len(paths) == 0 {
		t.Fatalf("find the recorded payloads: %d files (%v)", len(paths), err)
	}
	events := map[int64]recordedEvent{}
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
		if recorded.Type == "" || recorded.Type == model.MilestoneRecordedEventType {
			continue
		}
		payload := names.in(recorded.Payload, "").(map[string]any)
		for prefix, id := range map[string]string{"ask.": ask, "message.": message, "step.": run} {
			for _, member := range []string{"id", "message_id"} {
				if strings.HasPrefix(recorded.Type, prefix) && payload[member] != nil {
					payload[member] = id
				}
			}
		}
		if payload["write_id"] != nil {
			payload["write_id"] = uuid.NewString()
		}
		encoded, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		event := recordedEvent{filepath.Base(path), recorded.Type, json.RawMessage(actor), encoded}
		events[event.store(t, rig, names.owner)] = event
	}
	return events
}

func (event recordedEvent) store(t *testing.T, rig *testserver.PrivateProjectRig, issue string) (id int64) {
	t.Helper()
	if err := rig.Database.Pool.QueryRow(t.Context(), `with next as (update issues set last_seq = last_seq + 1 where key = $1 returning last_seq)
		insert into events (issue_key, seq, type, actor, payload, notify) select $1, last_seq, $2, $3::jsonb, $4::jsonb, false from next returning id`,
		issue, event.kind, event.actor, event.payload).Scan(&id); err != nil {
		t.Fatalf("store %s: %v", event.recording, err)
	}
	return id
}

func (event recordedEvent) storeOnProject(t *testing.T, rig *testserver.PrivateProjectRig, project string) (id int64) {
	t.Helper()
	if err := rig.Database.Pool.QueryRow(t.Context(), `with next as (update projects set last_seq = last_seq + 1 where key = $1 returning last_seq)
		insert into events (project_key, seq, type, actor, payload, notify) select $1, last_seq, $2, $3::jsonb, $4::jsonb, false from next returning id`,
		project, event.kind, event.actor, event.payload).Scan(&id); err != nil {
		t.Fatalf("store %s: %v", event.recording, err)
	}
	return id
}

// TestEventAnswersNameNothingThatTheListenerLeavesOut: every recorded payload of every event type names one hidden issue wherever the
// recording names another issue, and one hidden agent wherever it names an agent otherwise than as an author, whom the lists keep.
// What the listener cuts from the event for an agent outside the project is also absent from the lists of a person outside, but for
// the id of a delivery's receiver, which the lists keep. Control: the listener does cut names from stored payloads.
func TestEventAnswersNameNothingThatTheListenerLeavesOut(t *testing.T) {
	t.Parallel()
	const agentActor = `{"kind":"session","id":"an-agent"}`
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")
	names := hiddenNames{
		owner:   rig.Issue(t, apitest.BrokerTestProject, "The issue of every event", nil),
		issue:   rig.Issue(t, apitest.PrivateTestProject, "A hidden issue", nil),
		session: uuid.NewString(), project: apitest.PrivateTestProject,
	}
	apitest.SeedExec(t, rig.Database, "place the hidden agent", `insert into session_projects (session_id, project_key) values ($1, $2)`,
		names.session, apitest.PrivateTestProject)
	apitest.SeedExec(t, rig.Database, "mark the session pairs filled", `insert into session_projects_filled default values`)
	after := apitest.EventHead(t, rig.Database)
	milestone := rig.AsPerson(t, http.MethodPatch, "/api/v2/issues/"+names.owner, map[string]any{
		"milestones": map[string]any{"first-eval": map[string]any{"name": "First evaluation"}},
	})
	apitest.RequireTaken(t, "record a milestone on the visible issue", milestone, http.StatusOK)

	recordedMilestone := recordedEvent{recording: "the milestone write", kind: model.MilestoneRecordedEventType}
	var milestoneEventID int64
	var notify bool
	if err := rig.Database.Pool.QueryRow(t.Context(), `select id, actor, payload, notify from events
		where issue_key is null and payload ->> 'issue' = $1 and type = $2 and id > $3`, names.owner, recordedMilestone.kind, after).
		Scan(&milestoneEventID, &recordedMilestone.actor, &recordedMilestone.payload, &notify); err != nil {
		t.Fatalf("read the recorded milestone event: %v", err)
	}
	want := fmt.Sprintf(`{"id":"first-eval","issue":%q,"removed":false}`, names.owner)
	if got := string(apitest.SameShape(t, recordedMilestone.payload)); got != want || notify {
		t.Fatalf("the milestone event has payload %s and notify=%t, want %s and notify=false", got, notify, want)
	}
	events := storeRecordedEvents(t, rig, names, agentActor)
	events[milestoneEventID] = recordedMilestone
	rig.MakePrivate(t)
	testserver.SettleServed(t, rig.Served)

	listener := frameprojects.Reader{Session: "an-agent-outside", Sees: func(project string) bool { return project == apitest.BrokerTestProject }}
	heard := map[int64]string{}
	named, cutFrom := map[string]bool{}, map[string]bool{}
	for id, event := range events {
		text, err := json.Marshal(map[string]any{
			"id": id, "type": event.kind, "issue_key": names.owner, "project": apitest.BrokerTestProject,
			"actor": event.actor, "payload": event.payload,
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
		named[event.kind] = named[event.kind] || len(names.beyond(string(event.payload), "", 0)) != 0
		if len(names.beyond(string(event.payload), string(kept.Payload), 0)) != 0 {
			cutFrom[event.kind] = true
		}
	}
	if len(cutFrom) == 0 {
		t.Fatal("the listener takes no hidden name out of any stored payload, so the comparison below proves nothing")
	}
	t.Logf("the listener takes a hidden name out of %v", slices.Sorted(maps.Keys(cutFrom)))
	t.Logf("no recorded payload names anything hidden: %v", slices.DeleteFunc(slices.Clone(contracts.DispatchEventTypes), func(kind string) bool { return named[kind] }))

	for path, leftOut := range map[string]func(kind string) string{
		"/api/v1/events/log": leftOutOfTheLog, "/api/v1/issues/" + names.owner + "/events": leftOutOfTheIssuesList,
		"/api/v2/events": leftOutOfTheLog, "/api/v2/issues/" + names.owner + "/events": leftOutOfTheIssuesList,
	} {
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
				rows := eventItems(t, path, response)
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
					served[held.kind] = true
					if beyond := names.beyond(string(row), heard[event.ID], names.receiver(held.kind, held.payload)); len(beyond) != 0 {
						t.Errorf("%s names %s: %s", held.recording, strings.Join(beyond, ", "), row)
					}
				}
				if len(rows) < core.MaxEventPageForTest {
					break
				}
			}
			for _, kind := range contracts.DispatchEventTypes {
				if reason := leftOut(kind); served[kind] == (reason != "") {
					t.Errorf("the list serves an event of %s: %t; the reason to leave it out is %q", kind, served[kind], reason)
				}
			}
			t.Logf("%d of %d events served", seen, len(events))
		})
	}
}
