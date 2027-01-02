//go:build testhooks

package sight_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/internal/testwait"
)

var (
	inEachMessageAlone = []string{
		".quiet", ".payload.anchor_artifact", ".payload.approval_artifact",
		".payload." + contracts.CheckResultSourcesField, ".payload." + contracts.UndeliveredProjectsField,
	}
	inEachAnswerAlone = []string{
		".question_document", ".ask_question_document", ".payload.thread_logins", ".payload.revision", ".payload.referenced_by_count",
		".payload.advances", ".payload.advances_revision",
	}
	readAgainForEachAnswer = []string{".payload.opened_event_id", ".payload.revision"}
)

func differences(place string, message, answer any) []string {
	switch message := message.(type) {
	case map[string]any:
		answer, object := answer.(map[string]any)
		if !object {
			break
		}
		names := maps.Clone(message)
		maps.Copy(names, answer)
		var found []string
		for _, name := range slices.Sorted(maps.Keys(names)) {
			place := place + "." + name
			told, inMessage := message[name]
			answered, inAnswer := answer[name]
			switch {
			case !inAnswer && !slices.Contains(inEachMessageAlone, place):
				found = append(found, fmt.Sprintf("%s is in the message alone: %s", place, encoded(told)))
			case !inMessage && !slices.Contains(inEachAnswerAlone, place):
				found = append(found, fmt.Sprintf("%s is in the answer alone: %s", place, encoded(answered)))
			case inMessage && inAnswer && !slices.Contains(readAgainForEachAnswer, place):
				found = append(found, differences(place, told, answered)...)
			}
		}
		return found
	case []any:
		answer, list := answer.([]any)
		if !list || len(message) != len(answer) {
			break
		}
		var found []string
		for index, told := range message {
			found = append(found, differences(fmt.Sprintf("%s[%d]", place, index), told, answer[index])...)
		}
		return found
	}
	if told, answered := encoded(message), encoded(answer); told != answered {
		return []string{fmt.Sprintf("%s is %s in the message and %s in the answer", place, told, answered)}
	}
	return nil
}

func encoded(value any) string {
	text, _ := json.Marshal(value)
	return string(text)
}

type issueMessages struct {
	rig      *testserver.PrivateProjectRig
	names    hiddenNames
	daemon   string
	recorded map[int64]recordedEvent
	whole    map[int64]contracts.Envelope
}

func receiptOf(target string) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"comment_id": %q, "ask_id": null, "target": %q, "attempt": 1, "delivery": "btw", "session_id": null, "state": "failed",
		"error": "Nobody holds the role.", "reply_id": null}`, uuid.NewString(), target))
}

func undeliveredOf(projects ...string) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"event_id": 1, "event_type": "issue.updated", "role": "legion-brk-planner", "keeps": 1, "reason": "copy_gone",
		"kept_at": "2026-12-20T10:00:00Z", "dropped_at": "2026-12-20T11:00:00Z", %q: %s}`, contracts.UndeliveredProjectsField, encoded(projects)))
}

func undeliveredElsewhere(event recordedEvent) bool {
	var projects []string
	err := json.Unmarshal(model.StoredPayloadMembers(event.payload)[contracts.UndeliveredProjectsField], &projects)
	return event.kind == model.RoleUndeliveredEventType && (err != nil || !slices.Equal(projects, []string{apitest.BrokerTestProject}))
}

func wholeIssueMessages(t *testing.T, rig *testserver.PrivateProjectRig, key string, recorded map[int64]recordedEvent) map[int64]contracts.Envelope {
	t.Helper()
	whole := map[int64]contracts.Envelope{}
	for id, recording := range recorded {
		var pending struct{ Pending bool }
		if json.Unmarshal(recording.payload, &pending) == nil && pending.Pending {
			continue
		}
		event := model.Event{ID: id, IssueKey: &key, Project: apitest.BrokerTestProject, Type: recording.kind}
		var actor, payload []byte
		if err := rig.Database.Pool.QueryRow(t.Context(), `select seq, actor, notify, created_at, payload from events where id = $1`, id).
			Scan(&event.Seq, &actor, &event.Notify, &event.CreatedAt, &payload); err != nil {
			t.Fatalf("read event %d: %v", id, err)
		}
		if err := json.Unmarshal(actor, &event.Actor); err != nil {
			t.Fatal(err)
		}
		var err error
		if event.Payload, err = model.DecodeEventPayload(event.Type, payload); err != nil {
			t.Fatalf("decode the payload of %s: %v", recording.recording, err)
		}
		item, subjects, err := outbox.Envelope(event, "")
		if err != nil {
			t.Fatalf("build the message of %s: %v", recording.recording, err)
		}
		if slices.Equal(subjects, []string{item.Topic}) && strings.HasPrefix(item.Topic, contracts.DispatchIssueSubject(event.Project, key, "")) {
			whole[id] = item
		}
	}
	return whole
}

func recordIssueMessages(t *testing.T, private bool) issueMessages {
	t.Helper()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	names := hiddenNames{
		owner:   rig.Issue(t, apitest.BrokerTestProject, "The issue of every event", nil),
		issue:   rig.Issue(t, apitest.PrivateTestProject, "A hidden issue", nil),
		session: uuid.NewString(), project: apitest.PrivateTestProject,
	}
	apitest.SeedExec(t, rig.Database, "place the hidden agent", `insert into session_projects (session_id, project_key) values ($1, $2)`,
		names.session, apitest.PrivateTestProject)
	apitest.SeedExec(t, rig.Database, "mark the session pairs filled", `insert into session_projects_filled default values`)
	const daemon = "the-daemon-of-the-visible-project"
	rig.Broker.Says(daemon, testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.BrokerTestProject))
	actor := fmt.Sprintf(`{"kind":"session","id":%q,"origin":{"host":"omp","machine":"a-machine","cwd":"/a/folder","session_title":%q},"project":%q}`,
		names.session, hiddenAgentTitle, names.project)
	recorded := storeRecordedEvents(t, rig, names, actor)
	for _, event := range []recordedEvent{
		{recording: "a receipt of a role of the visible project", kind: "comment.delivery", payload: receiptOf("role:legion-brk-reviewer")},
		{recording: "a receipt of a role of the hidden project", kind: "comment.delivery", payload: receiptOf("role:legion-priv-reviewer")},
		{recording: "a visible child", kind: "child.added", payload: json.RawMessage(fmt.Sprintf(`{"child_key": %q}`, names.owner))},
		{recording: "an undelivered event of the visible project", kind: model.RoleUndeliveredEventType, payload: undeliveredOf(apitest.BrokerTestProject)},
		{
			recording: "an undelivered event of both projects", kind: model.RoleUndeliveredEventType,
			payload: undeliveredOf(apitest.BrokerTestProject, apitest.PrivateTestProject),
		},
	} {
		event.actor = json.RawMessage(actor)
		recorded[event.store(t, rig, names.owner)] = event
	}
	whole := wholeIssueMessages(t, rig, names.owner, recorded)
	maps.DeleteFunc(recorded, func(id int64, _ recordedEvent) bool { return whole[id].Topic == "" })
	if private {
		rig.MakePrivate(t)
		testserver.SettleServed(t, rig.Served)
	}
	return issueMessages{rig: rig, names: names, daemon: daemon, recorded: recorded, whole: whole}
}

func (m issueMessages) ids() []int64 { return slices.Sorted(maps.Keys(m.recorded)) }

func (m issueMessages) sent(t *testing.T) map[int64]contracts.Envelope {
	t.Helper()
	publisher := &apitest.RecordingOutboxPublisher{}
	testserver.RunOutboxBeside(t, m.rig.Deps, publisher, func(deps *outbox.Deps) {
		deps.RoleClaims, deps.Sessions = apitest.ClaimedRole{}, apitest.ClaimedRole{}
	})
	subject := contracts.DispatchIssueSubject(apitest.BrokerTestProject, m.names.owner, "")
	said := map[int64]contracts.Envelope{}
	testwait.Until(t, "the outbox to send each recorded event", func() (string, bool) {
		var through []int64
		if err := m.rig.Database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(id), '{}') from event_delivery
			where id = any($1) and published_at is not null`, m.ids()).Scan(&through); err != nil {
			t.Fatalf("read which events are through: %v", err)
		}
		publisher.Mu.Lock()
		defer publisher.Mu.Unlock()
		for _, item := range publisher.Items {
			var event struct{ ID int64 }
			if strings.HasPrefix(item.Topic, subject) && json.Unmarshal([]byte(item.Payload), &event) == nil {
				said[event.ID] = item
			}
		}
		waiting := slices.DeleteFunc(m.ids(), func(id int64) bool {
			_, sent := said[id]
			return sent || slices.Contains(through, id)
		})
		return fmt.Sprintf("%d of %d wait: %v", len(waiting), len(m.recorded), waiting), len(waiting) == 0
	})
	return said
}

func (m issueMessages) listed(t *testing.T) map[int64]map[string]any {
	t.Helper()
	listed := map[int64]map[string]any{}
	path := "/api/v2/issues/" + m.names.owner + "/events"
	for cursor := 0; ; {
		response := m.rig.Send(t, m.daemon, http.MethodGet, fmt.Sprintf("%s?after=%d&limit=%d", path, cursor, core.MaxEventPageForTest), nil)
		apitest.RequireTaken(t, path, response, http.StatusOK)
		rows := eventItems(t, path, response)
		for _, row := range rows {
			var event map[string]any
			if err := json.Unmarshal(row, &event); err != nil {
				t.Fatal(err)
			}
			listed[int64(event["id"].(float64))], cursor = event, int(event["seq"].(float64))
		}
		if len(rows) < core.MaxEventPageForTest {
			return listed
		}
	}
}

func heard(t *testing.T, item contracts.Envelope, projects ...string) any {
	t.Helper()
	sees := func(project string) bool { return slices.Contains(projects, project) }
	reader := frameprojects.Reader{Session: "an-agent", Sees: sees, SeesResult: sees}
	text := frameprojects.Read([]byte(encoded(item)))
	named, err := text.Projects()
	if err != nil || slices.ContainsFunc(append(named, text.UndeliveredProjects(reader)...), func(project string) bool { return !sees(project) }) {
		return nil
	}
	cut, err := text.Cut(reader)
	if err != nil {
		return nil
	}
	if cut, _, err = frameprojects.WithoutListenerFields(cut); err != nil {
		return nil
	}
	var shown struct {
		contracts.Envelope
		Payload json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(cut, &shown); err != nil {
		t.Fatal(err)
	}
	var payload string
	if err := json.Unmarshal(shown.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	var event any
	if err := json.Unmarshal([]byte(payload), &event); err != nil {
		t.Fatal(err)
	}
	return []any{shown.PayloadSummary, shown.SourceSession, event}
}

func texts(value any, counts map[string]int) map[string]int {
	switch value := value.(type) {
	case map[string]any:
		for _, held := range value {
			texts(held, counts)
		}
	case []any:
		for _, held := range value {
			texts(held, counts)
		}
	case string:
		counts[value]++
	}
	return counts
}

func TestAnIssuesMessageTellsItsProjectNothingOfAPrivateOne(t *testing.T) {
	t.Parallel()
	messages := recordIssueMessages(t, true)
	said, listed := messages.sent(t), messages.listed(t)

	t.Run("it says what the event list answers", func(t *testing.T) {
		for _, id := range messages.ids() {
			event := messages.recorded[id]
			answer, served := listed[id]
			if !served {
				t.Errorf("%s: the list answers nothing for event %d", event.recording, id)
				continue
			}
			item, sent := said[id]
			withheld := answer["type"] == contracts.DispatchWithheldEvent || undeliveredElsewhere(event)
			if sent == withheld {
				t.Errorf("%s: the issue's subject has a message: %t; it is withheld: %t", event.recording, sent, withheld)
			}
			if !sent {
				continue
			}
			var message map[string]any
			if err := json.Unmarshal([]byte(item.Payload), &message); err != nil {
				t.Fatal(err)
			}
			if found := differences("", message, answer); len(found) != 0 {
				t.Errorf("%s:\n  %s", event.recording, strings.Join(found, "\n  "))
			}
			for what, count := range messages.names.counted(encoded(item)) {
				if what != hiddenAgentLabel && count != 0 {
					t.Errorf("%s: the message names %s: %s", event.recording, what, encoded(item))
				}
			}
		}
	})

	t.Run("the listener shows no agent more of it than of the whole message", func(t *testing.T) {
		hidden := map[string]bool{"": true, "system": true, contracts.DispatchHiddenWorkflowActorID: true}
		given := 0
		for _, id := range messages.ids() {
			item, sent := said[id]
			if !sent {
				continue
			}
			for reader, projects := range map[string][]string{
				"an agent of its own project": {apitest.BrokerTestProject}, "an agent of both projects": {apitest.BrokerTestProject, apitest.PrivateTestProject},
			} {
				short, whole := heard(t, item, projects...), heard(t, messages.whole[id], projects...)
				if short == nil {
					continue
				}
				given++
				if whole == nil {
					t.Errorf("%s: %s gets the message that the issue's subject has, and not the whole one", messages.recorded[id].recording, reader)
					continue
				}
				before := texts(whole, map[string]int{})
				for text, count := range texts(short, map[string]int{}) {
					if count > before[text] && !hidden[text] {
						t.Errorf("%s: %s reads %q %d times, and %d times in the whole message", messages.recorded[id].recording, reader, text, count, before[text])
					}
				}
			}
		}
		if given == 0 {
			t.Fatal("the listener gives no agent any of the messages, so nothing was compared")
		}
	})
}

func TestAnIssuesMessageIsWholeWhileEveryProjectIsPublic(t *testing.T) {
	t.Parallel()
	messages := recordIssueMessages(t, false)
	said := messages.sent(t)
	for _, id := range messages.ids() {
		item, sent := said[id]
		if !sent {
			t.Errorf("%s: no message on the issue's subject", messages.recorded[id].recording)
			continue
		}
		if got, want := encoded(item), encoded(messages.whole[id]); got != want {
			t.Errorf("%s: the message is\n  %s\nwant\n  %s", messages.recorded[id].recording, got, want)
		}
	}
}
