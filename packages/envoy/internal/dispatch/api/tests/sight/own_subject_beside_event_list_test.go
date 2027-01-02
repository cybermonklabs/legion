//go:build testhooks

package sight_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
	sentUnderAnotherType   = map[string]string{"subscription.remove_requested": "subscription.removed"}
	onNoOwnSubject         = []string{"check_in.changed", "controller.feed", "plan.recorded", "step.recorded"}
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

const publicProject, otherPublicProject, otherPrivateProject = "PUB", "PUC", "PRU"

var authors = []struct {
	agent          string
	works          []string
	entry          string
	keepsItsOrigin bool
}{
	{"an agent of the visible project", []string{apitest.BrokerTestProject}, apitest.BrokerTestProject, true},
	{"an agent of the visible project, whose entry names no project", []string{apitest.BrokerTestProject}, "", true},
	{"an agent of a public project", []string{publicProject}, publicProject, true},
	{"an agent of both projects", []string{apitest.BrokerTestProject, apitest.PrivateTestProject}, apitest.BrokerTestProject, false},
	{"an agent of the hidden project, whose entry names the visible one", []string{apitest.PrivateTestProject}, apitest.BrokerTestProject, false},
	{"an agent of the hidden project, whose entry names it", []string{apitest.PrivateTestProject}, apitest.PrivateTestProject, false},
	{"an agent of the hidden project, whose entry names no project", []string{apitest.PrivateTestProject}, "", false},
	{"an agent of the visible project, whose entry names the hidden one", []string{apitest.BrokerTestProject}, apitest.PrivateTestProject, false},
	{"an agent of two hidden projects, whose entry names one", []string{apitest.PrivateTestProject, otherPrivateProject}, apitest.PrivateTestProject, false},
	{"an agent that no record places in a project", nil, "", true},
}

func storeEventsOfEachAuthor(t *testing.T, rig *testserver.PrivateProjectRig, issue string) map[int64]recordedEvent {
	t.Helper()
	recorded := map[int64]recordedEvent{}
	for _, author := range authors {
		session := uuid.NewString()
		for _, project := range author.works {
			apitest.SeedExec(t, rig.Database, "place "+author.agent, `insert into session_projects (session_id, project_key) values ($1, $2)`, session, project)
		}
		actor := map[string]any{"kind": "session", "id": session, "origin": map[string]any{
			"host": "omp", "machine": "a-machine", "cwd": "/a/folder", "session_title": author.agent,
		}}
		if author.entry != "" {
			actor["project"] = author.entry
		}
		for _, event := range []recordedEvent{
			{kind: "issue.updated", payload: json.RawMessage(fmt.Sprintf(`{"key": %q, "title": "A title", "changed": ["title"],
				"created_by": %[2]s, "claim": {"actor": %[2]s, "at": "2026-12-20T10:00:00Z"}}`, issue, encoded(actor)))},
			{kind: model.HandoffRecorded.Type(), payload: json.RawMessage(`{"phase": "implement", "version": 1}`)},
		} {
			event.recording, event.actor = event.kind+" of "+author.agent, json.RawMessage(encoded(actor))
			recorded[event.store(t, rig, issue)] = event
		}
	}
	return recorded
}

type neighbour struct {
	issue string
	shown bool
}

type ownMessages struct {
	rig        *testserver.PrivateProjectRig
	names      hiddenNames
	daemon     string
	recorded   map[int64]recordedEvent
	neighbours map[int64]neighbour
	events     []model.Event
	whole      map[int64]contracts.Envelope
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

func ownSubject(issue *string, kind string) string {
	if issue == nil {
		return contracts.DispatchProjectSubject(apitest.BrokerTestProject, kind)
	}
	return contracts.DispatchIssueSubject(apitest.BrokerTestProject, *issue, kind)
}

func saidElsewhere(event recordedEvent) bool {
	return stillPending(event) || slices.Contains(onNoOwnSubject, event.kind) ||
		event.kind == model.RoleUndeliveredEventType && model.StoredPayloadString(model.UndecodedEventPayload(event.payload), "event_type") == model.ControllerFeedEventType
}

func stillPending(event recordedEvent) bool {
	var payload struct{ Pending bool }
	return json.Unmarshal(event.payload, &payload) == nil && payload.Pending
}

func wholeOwnMessages(t *testing.T, rig *testserver.PrivateProjectRig,
	recorded map[int64]recordedEvent,
) (events []model.Event, whole map[int64]contracts.Envelope) {
	t.Helper()
	whole = map[int64]contracts.Envelope{}
	for id, recording := range recorded {
		if stillPending(recording) {
			continue
		}
		event := model.Event{ID: id, Project: apitest.BrokerTestProject, Type: recording.kind}
		var actor, payload []byte
		if err := rig.Database.Pool.QueryRow(t.Context(), `select issue_key, seq, actor, notify, created_at, payload from events where id = $1`, id).
			Scan(&event.IssueKey, &event.Seq, &actor, &event.Notify, &event.CreatedAt, &payload); err != nil {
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
		if slices.Equal(subjects, []string{item.Topic}) && strings.HasPrefix(item.Topic, ownSubject(event.IssueKey, "")) {
			events, whole[id] = append(events, event), item
		}
	}
	return events, whole
}

func recordOwnMessages(t *testing.T, private ...string) ownMessages {
	t.Helper()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	rig.CreateProject(t, publicProject)
	rig.CreateProject(t, otherPublicProject)
	rig.CreateProject(t, otherPrivateProject)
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
	for _, event := range maps.Clone(recorded) {
		if strings.HasPrefix(event.kind, "project.") || event.kind == model.GroupRecordedEventType {
			event.recording += " on the project"
			recorded[event.storeOnProject(t, rig, apitest.BrokerTestProject)] = event
		}
	}
	for _, event := range []recordedEvent{
		{recording: "a receipt of a role of the visible project", kind: "comment.delivery", payload: receiptOf("role:legion-brk-reviewer")},
		{recording: "a receipt of a role of the hidden project", kind: "comment.delivery", payload: receiptOf("role:legion-priv-reviewer")},
		{
			recording: "a check with a result of a hidden issue", kind: "check.state_changed",
			payload: json.RawMessage(fmt.Sprintf(`{"issue": %q, "repo": "acme/widgets", "head": "a-head", "pull_requests": [1], "checks": ["b-unit"], "check": "b-unit",
				"state": "no", "reason": "fail", "roles": ["tester", "reviewer"], "results": [%q, %q], "result_sources": %s, "ci_case": "", "serial": 1}`,
				names.owner, uuid.NewString(), uuid.NewString(), encoded([]contracts.DispatchCheckResultSource{
					{Project: apitest.BrokerTestProject, Role: "tester"}, {Project: apitest.PrivateTestProject, Role: "reviewer"},
				}))),
		},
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
	neighbours := map[int64]neighbour{}
	for _, beside := range []neighbour{
		{rig.Issue(t, apitest.BrokerTestProject, "Another issue of the same project", nil), true},
		{rig.Issue(t, publicProject, "An issue of a public project", nil), true},
		{names.issue, false},
	} {
		event := recordedEvent{
			recording: "an issue under " + beside.issue + " that waits on it", kind: "issue.updated", actor: json.RawMessage(actor),
			payload: json.RawMessage(fmt.Sprintf(`{"key": %q, "title": "It waits", "parent": %[2]q, "ancestors": [%[2]q], "blocked_by": [%[2]q],
				"needs": [%[2]q], "unmet_blockers": [%[2]q], "eligible": false, "changed": ["title"]}`, names.owner, beside.issue)),
		}
		id := event.store(t, rig, names.owner)
		recorded[id], neighbours[id] = event, beside
	}
	maps.Copy(recorded, storeEventsOfEachAuthor(t, rig, names.owner))
	events, whole := wholeOwnMessages(t, rig, recorded)
	maps.DeleteFunc(recorded, func(id int64, event recordedEvent) bool {
		missing := whole[id].Topic == ""
		if missing != saidElsewhere(event) {
			t.Errorf("%s has no message on its own subject: %t, want %t", event.recording, missing, !missing)
		}
		return missing
	})
	for _, project := range private {
		rig.MakeProjectPrivate(t, project)
	}
	testserver.SettleServed(t, rig.Served)
	return ownMessages{rig: rig, names: names, daemon: daemon, recorded: recorded, neighbours: neighbours, events: events, whole: whole}
}

func (m ownMessages) ids() []int64 { return slices.Sorted(maps.Keys(m.recorded)) }

func (m ownMessages) sent(t *testing.T, options ...func(*outbox.Deps)) map[int64]contracts.Envelope {
	t.Helper()
	publisher := &apitest.RecordingOutboxPublisher{}
	testserver.RunOutboxBeside(t, m.rig.Deps, publisher, append(options, func(deps *outbox.Deps) {
		deps.RoleClaims, deps.Sessions = apitest.ClaimedRole{}, apitest.ClaimedRole{}
	})...)
	issue, project := ownSubject(&m.names.owner, ""), ownSubject(nil, "")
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
			if (strings.HasPrefix(item.Topic, issue) || strings.HasPrefix(item.Topic, project)) && json.Unmarshal([]byte(item.Payload), &event) == nil {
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

func (m ownMessages) listed(t *testing.T) map[int64]map[string]any {
	t.Helper()
	listed := map[int64]map[string]any{}
	for path, position := range map[string]string{"/api/v2/events": "id", "/api/v2/issues/" + m.names.owner + "/events": "seq"} {
		for cursor := 0; ; {
			response := m.rig.Send(t, m.daemon, http.MethodGet, fmt.Sprintf("%s?after=%d&limit=%d", path, cursor, core.MaxEventPageForTest), nil)
			apitest.RequireTaken(t, path, response, http.StatusOK)
			rows := eventItems(t, path, response)
			for _, row := range rows {
				var event map[string]any
				if err := json.Unmarshal(row, &event); err != nil {
					t.Fatal(err)
				}
				cursor = int(event[position].(float64))
				if position == "seq" || event["issue_key"] == nil {
					listed[int64(event["id"].(float64))] = event
				}
			}
			if len(rows) < core.MaxEventPageForTest {
				break
			}
		}
	}
	return listed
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
	return []any{shown.PayloadSummary, withoutAuthors(event)}
}

func withoutAuthors(value any) any {
	switch value := value.(type) {
	case map[string]any:
		if kind, _ := value["kind"].(string); slices.Contains([]string{"session", "user", "system"}, kind) {
			for _, member := range []string{"kind", "id", "owner", "service"} {
				delete(value, member)
			}
			if act, acts := value["act"].(map[string]any); acts {
				delete(act, "session")
			}
		}
		for _, held := range value {
			withoutAuthors(held)
		}
	case []any:
		for _, held := range value {
			withoutAuthors(held)
		}
	}
	return value
}

func quietIn(t *testing.T, item contracts.Envelope) bool {
	t.Helper()
	var event struct{ Quiet *bool }
	if err := json.Unmarshal([]byte(item.Payload), &event); err != nil || event.Quiet == nil {
		t.Fatalf("the message does not say whether it is quiet (%v): %s", err, item.Payload)
	}
	return *event.Quiet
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

func TestAMessageOnItsOwnSubjectTellsItsProjectNothingOfAPrivateOne(t *testing.T) {
	t.Parallel()
	for project, private := range map[string][]string{
		"an event of a public project":  {apitest.PrivateTestProject, otherPrivateProject},
		"an event of a private project": {apitest.PrivateTestProject, otherPrivateProject, apitest.BrokerTestProject},
	} {
		t.Run(project, func(t *testing.T) {
			t.Parallel()
			requireNothingHiddenIn(t, recordOwnMessages(t, private...))
		})
	}
}

func requireNothingHiddenIn(t *testing.T, messages ownMessages) {
	t.Helper()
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
				t.Errorf("%s: its own subject has a message: %t; it is withheld: %t", event.recording, sent, withheld)
			}
			if !sent {
				continue
			}
			var message map[string]any
			if err := json.Unmarshal([]byte(item.Payload), &message); err != nil {
				t.Fatal(err)
			}
			if told, whole := quietIn(t, item), quietIn(t, messages.whole[id]); told != whole {
				t.Errorf("%s: the message is quiet: %t; the whole one: %t", event.recording, told, whole)
			}
			if sentAs, renamed := sentUnderAnotherType[event.kind]; renamed {
				answer["type"] = sentAs
			}
			if found := differences("", message, answer); len(found) != 0 {
				t.Errorf("%s:\n  %s", event.recording, strings.Join(found, "\n  "))
			}
			answered := messages.names.counted(encoded(answer))
			if item.SourceSession == messages.names.session {
				answered[hiddenAgentLabel]++
			}
			envelope := item
			envelope.Payload = ""
			for what, count := range messages.names.counted(encoded(envelope) + item.Payload) {
				if count > answered[what] {
					t.Errorf("%s: the message names %s %d times, and its answer %d times: %s", event.recording, what, count, answered[what], encoded(item))
				}
			}
		}
	})

	t.Run("it does not say where an agent of a hidden project works", func(t *testing.T) {
		for _, author := range authors {
			for id, event := range messages.recorded {
				if !strings.HasSuffix(event.recording, " of "+author.agent) {
					continue
				}
				var message struct{ Actor, Payload json.RawMessage }
				if err := json.Unmarshal([]byte(said[id].Payload), &message); err != nil {
					t.Errorf("read the message of %s: %v", event.recording, err)
					continue
				}
				for place, text := range map[string]struct{ stored, told json.RawMessage }{
					"its author": {event.actor, message.Actor}, "the same agent in its payload": {event.payload, message.Payload},
				} {
					want, title := 0, []byte(`"session_title":`+encoded(author.agent))
					if author.keepsItsOrigin {
						want = bytes.Count(text.stored, title)
					}
					if says := bytes.Count(text.told, title); says != want {
						t.Errorf("%s: the message says %d times where %s works, want %d: %s", event.recording, says, place, want, text.told)
					}
				}
			}
		}
	})

	t.Run("an issue names a parent and a blocker that its project sees, and waits on a hidden one without its name", func(t *testing.T) {
		for id, beside := range messages.neighbours {
			recording := messages.recorded[id].recording
			var message struct{ Payload map[string]json.RawMessage }
			if err := json.Unmarshal([]byte(said[id].Payload), &message); err != nil {
				t.Errorf("read the message of %s: %v", recording, err)
				continue
			}
			parent, blockers := "null", "[]"
			if beside.shown {
				parent, blockers = encoded(beside.issue), encoded([]string{beside.issue})
			}
			for member, want := range map[string]string{
				"parent": parent, "ancestors": blockers, "blocked_by": blockers, "needs": blockers, "unmet_blockers": blockers, "eligible": "false",
			} {
				if got := string(message.Payload[member]); got != want {
					t.Errorf("%s: %s is %s in the message, want %s", recording, member, got, want)
				}
			}
		}
	})

	t.Run("no text is told while it cannot be read where the agents work", func(t *testing.T) {
		for first, what := range []string{"the agents that the events name", "their authors"} {
			unread := &apitest.FailingStatement{Marker: access.RosterSessionsSQL, Passes: int32(first)}
			deps := messages.rig.Deps
			deps.Store = storetest.TracedStore(t, messages.rig.Database, unread)
			told, err := api.ServerBackgroundForTest(testserver.DirectServer(deps)).OwnSubjectEvents(t.Context(), messages.events)
			if err == nil || len(told) != 0 || unread.Failed.Load() == 0 {
				t.Errorf("%s: %d texts were told with the error %v, after %d failed reads; want none, and the failure", what, len(told), err, unread.Failed.Load())
			}
		}
	})

	t.Run("the texts of more events, or of more public projects, ask the database no more often, and each private project asks once more", func(t *testing.T) {
		statements := &storetest.StatementCounter{}
		deps := messages.rig.Deps
		deps.Store = storetest.TracedStore(t, messages.rig.Database, statements)
		read := api.ServerBackgroundForTest(testserver.DirectServer(deps)).OwnSubjectEvents
		asked := func(events []model.Event) int64 {
			before := statements.Count()
			if _, err := read(t.Context(), events); err != nil {
				t.Fatalf("read the texts of %d events: %v", len(events), err)
			}
			return statements.Count() - before
		}
		ofEachType := slices.CompactFunc(slices.SortedFunc(slices.Values(messages.events), func(a, b model.Event) int { return strings.Compare(a.Type, b.Type) }),
			func(a, b model.Event) bool { return a.Type == b.Type })
		of := func(projects ...string) (events []model.Event) {
			for _, project := range projects {
				for _, event := range ofEachType {
					event.Project = project
					events = append(events, event)
				}
			}
			return events
		}
		const whoSeesWhat = 1
		page := asked(of(publicProject)) - whoSeesWhat
		if page < 1 {
			t.Fatalf("the events of one public project asked %d statements beside the one of who sees what", page)
		}
		for _, batch := range []struct {
			projects []string
			pages    int64
		}{
			{[]string{publicProject}, 1},
			{[]string{publicProject, otherPublicProject}, 1},
			{[]string{apitest.PrivateTestProject}, 1},
			{[]string{apitest.PrivateTestProject, otherPrivateProject}, 2},
			{[]string{publicProject, apitest.PrivateTestProject, otherPublicProject, otherPrivateProject}, 3},
		} {
			events, want := of(batch.projects...), whoSeesWhat+batch.pages*page
			if once, twice := asked(events), asked(append(slices.Clone(events), events...)); once != want || twice != want {
				t.Errorf("%d events of %v asked %d statements, and twice as many events %d; want %d both times", len(events), batch.projects, once, twice, want)
			}
		}
	})

	t.Run("the listener shows no agent more of it than of the whole message, and keeps back only a hidden issue's results", func(t *testing.T) {
		given, lost := 0, map[string][]string{}
		for _, id := range messages.ids() {
			item, sent := said[id]
			if !sent {
				continue
			}
			for reader, projects := range map[string][]string{
				"an agent of its own project": {apitest.BrokerTestProject, publicProject},
				"an agent of both projects":   {apitest.BrokerTestProject, publicProject, apitest.PrivateTestProject},
			} {
				short, whole := heard(t, item, projects...), heard(t, messages.whole[id], projects...)
				if short == nil {
					if kind := messages.recorded[id].kind; whole != nil && !slices.Contains(lost[reader], kind) {
						lost[reader] = append(lost[reader], kind)
					}
					continue
				}
				given++
				if whole == nil {
					t.Errorf("%s: %s gets the message on the event's own subject, and not the whole one", messages.recorded[id].recording, reader)
					continue
				}
				before := texts(whole, map[string]int{})
				for text, count := range texts(short, map[string]int{}) {
					if count > before[text] && text != "" {
						t.Errorf("%s: %s reads %q %d times, and %d times in the whole message", messages.recorded[id].recording, reader, text, count, before[text])
					}
				}
			}
		}
		if given == 0 {
			t.Fatal("the listener gives no agent any of the messages, so nothing was compared")
		}
		for _, kinds := range lost {
			slices.Sort(kinds)
		}
		if want := map[string][]string{"an agent of both projects": {"result.recorded", "result.retracted"}}; !reflect.DeepEqual(lost, want) {
			t.Errorf("the listener gives the whole message and not the shorter one for %v, want %v", lost, want)
		}
	})
}

// TestAGroupOfTheMergeBotIsToldOnAProjectsSubjectWhereItsReadersSeeEveryProject holds the group of a project that is the only private
// one: its readers see every project. requireNothingHiddenIn holds that no subject has the group while another project is private.
func TestAGroupOfTheMergeBotIsToldOnAProjectsSubjectWhereItsReadersSeeEveryProject(t *testing.T) {
	t.Parallel()
	messages := recordOwnMessages(t, apitest.BrokerTestProject)
	said, groups := messages.sent(t), 0
	for _, id := range messages.ids() {
		if messages.recorded[id].kind != model.GroupRecordedEventType {
			continue
		}
		groups++
		if _, sent := said[id]; !sent {
			t.Errorf("%s: no message on its own subject", messages.recorded[id].recording)
		}
	}
	if groups == 0 {
		t.Fatal("no group of the merge bot is recorded")
	}
}

// TestAGroupOfTheMergeBotIsToldWhereItsReadersSeeEachPullRequestInIt: a group is on the subject of a public project while another
// project is private if no pull request that it names is hidden, in whichever place of the event it stands.
func TestAGroupOfTheMergeBotIsToldWhereItsReadersSeeEachPullRequestInIt(t *testing.T) {
	t.Parallel()
	const unlinked, unknown = 903, 904
	f := routedrives.NewSightFixture(t)
	seen, hidden := plantPullRequests(t, f)
	plantPullRequest(t, f, unlinked, nil)
	member := func(number, lower int) []model.GroupRecordedMember {
		return []model.GroupRecordedMember{{Number: number, Lower: lower}}
	}
	wait := func(number, behind int) []model.GroupRecordedWait {
		return []model.GroupRecordedWait{{Number: number, Behind: behind}}
	}
	groups := []struct {
		name    string
		repo    string
		members []model.GroupRecordedMember
		waits   []model.GroupRecordedWait
		told    bool
	}{
		{"visible pull requests", namedRepository, member(seen, unlinked), wait(unlinked, seen), true},
		{"no pull request", namedRepository, nil, nil, true},
		{"a hidden member", namedRepository, append(member(seen, 0), member(hidden, 0)...), nil, false},
		{"a hidden layer under a member", namedRepository, member(seen, hidden), nil, false},
		{"a hidden one that waits", namedRepository, member(seen, 0), wait(hidden, seen), false},
		{"a hidden one that another waits for", namedRepository, member(seen, 0), wait(seen, hidden), false},
		{"one that Dispatch has no record of, in a repository that no hidden issue links to", "acme/open", member(unknown, 0), nil, true},
		{"one that Dispatch has no record of, in a repository that a hidden issue links to", namedRepository, member(unknown, 0), nil, false},
	}
	events := make([]plantedEvent, len(groups))
	for index, group := range groups {
		payload := map[string]any{"repo": group.repo, "group": uuid.NewString(), "judgement": index + 1, "pass_at": "2026-12-07T09:00:00Z",
			"mode": "print", "members": group.members, "waits": group.waits}
		events[index] = plantedEvent{name: group.name, project: f.Seen.Key, kind: model.GroupRecordedEventType, payload: payload}
	}
	plantEvents(t, f, events)
	ids := make([]int64, len(events))
	for index, event := range events {
		ids[index] = event.id
	}

	publisher := &apitest.RecordingOutboxPublisher{}
	testserver.RunOutboxBeside(t, f.Rig.Deps, publisher)
	testwait.Until(t, "the outbox to be through with each group", func() (string, bool) {
		var through int
		if err := f.Rig.Database.Pool.QueryRow(t.Context(), `select count(*) from event_delivery where id = any($1) and published_at is not null`, ids).
			Scan(&through); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%d of %d", through, len(ids)), through == len(ids)
	})
	publisher.Mu.Lock()
	defer publisher.Mu.Unlock()
	for index, group := range groups {
		told := slices.ContainsFunc(publisher.Items, func(item contracts.Envelope) bool {
			var event struct{ ID int64 }
			return item.Topic == contracts.DispatchProjectSubject(f.Seen.Key, model.GroupRecordedEventType) &&
				json.Unmarshal([]byte(item.Payload), &event) == nil && event.ID == ids[index]
		})
		if told != group.told {
			t.Errorf("a group with %s is on its project's subject: %t, want %t", group.name, told, group.told)
		}
	}
}

func TestAMessageOnItsOwnSubjectIsWholeWhileEveryProjectIsPublic(t *testing.T) {
	t.Parallel()
	messages := recordOwnMessages(t)
	said := messages.sent(t, func(deps *outbox.Deps) {
		deps.OwnSubjectEvents = func(_ context.Context, events []model.Event) (map[int64]model.Event, error) {
			t.Errorf("the outbox asks what to tell of %d events while every project is public", len(events))
			return nil, nil
		}
	})
	for _, id := range messages.ids() {
		item, sent := said[id]
		if !sent {
			t.Errorf("%s: no message on its own subject", messages.recorded[id].recording)
			continue
		}
		if got, want := encoded(item), encoded(messages.whole[id]); got != want {
			t.Errorf("%s: the message is\n  %s\nwant\n  %s", messages.recorded[id].recording, got, want)
		}
	}
}
