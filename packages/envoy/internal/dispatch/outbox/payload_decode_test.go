package outbox

import (
	"encoding/json"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

func withAndWithoutRecordedRecipients(t *testing.T, check func(t *testing.T, recorded bool)) {
	t.Helper()
	for name, recorded := range map[string]bool{"with the recipients its write recorded": true, "with no recorded recipients": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			check(t, recorded)
		})
	}
}

func brokerThat(records bool) *events.Broker {
	broker := events.NewBroker()
	if !records {
		broker.LeaveRecipients()
	}
	return broker
}

func TestUndecodedPayloadPublishesOnlyToOwner(t *testing.T) {
	t.Parallel()
	key := "TEST-1"
	event := model.Event{ID: 42, Type: "issue.updated", IssueKey: &key, Project: "TEST", Notify: true,
		Payload: model.UndecodedEventPayload(`{"title":7,"parent":"PRIVATE-1","thread_logins":["person@example.com"],"future":1e400}`)}
	item, err := envelope(event, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	batch := &batchEvent{pendingEvent: pendingEvent{event: event, routing: routing{route: new("session:router"), claimant: "claimant"}}, item: item}
	selected, err := eventDestinations(batch, &lookups{})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, destination := range selected.list {
		got = append(got, destination.subject)
	}
	want := []string{"notifications.dispatch.issue.TEST.TEST-1.issue.updated"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("undecoded destinations = %q, want only %q", got, want)
	}
}

func readBack(t *testing.T, kind, raw string) any {
	t.Helper()
	payload, err := model.DecodeEventPayload(kind, []byte(raw))
	if err != nil {
		t.Fatalf("decode the stored %s: %v", kind, err)
	}
	return payload
}

func TestAMarkedUndecodedMessageSendsItsIntentBeforeItsRecordedRecipients(t *testing.T) {
	t.Parallel()
	event := model.Event{ID: 42, Type: "message.created", IssueKey: new("TEST-1"), Project: "TEST",
		Payload: model.UndecodedEventPayload(`{"target":"session:recipient","future":1e400}`)}
	item, err := envelope(event, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	intent := model.DeliveryIntent{ID: "intent-1", EventID: new(event.ID), PostKind: model.IntentPostMessage, PostID: "message-1",
		Target: "session:recipient", Attempt: 1, State: model.IntentPending}
	selected, err := eventDestinations(&batchEvent{
		pendingEvent: pendingEvent{event: event, marked: true, recipients: []eventRecipient{
			{Kind: model.RecipientKindSession, Addressee: "recorded", Reason: model.RecipientReasonRoute},
		}},
		item: item,
	}, &lookups{eventIntents: map[int64][]eventIntent{event.ID: {{intent: intent}}}})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, destination := range selected.list {
		got = append(got, destination.subject)
		if destination.postIntentComment != "" {
			t.Errorf("the copy to %s waits for the mentions of comment %q, want none of a message", destination.subject, destination.postIntentComment)
		}
	}
	want := append(ownerSubjects(event, item), intentSubject(intent.ID), contracts.LegacyAgentSubject("recorded"))
	if !slices.Equal(got, want) {
		t.Fatalf("the marked undecoded message goes to %q, want %q", got, want)
	}
}

func TestUndecodedPayloadWithholdsTheSameMembersAsDecoded(t *testing.T) {
	t.Parallel()
	key := "TEST-1"
	for _, undecoded := range []bool{false, true} {
		const members = `"parent":"PRIVATE-1","blocked_by":["PRIVATE-2","TEST-2"],"thread_logins":["person@example.com"],"future":{"kept":true}}`
		payload := readBack(t, "issue.updated", `{"title":"Renamed",`+members)
		if undecoded {
			payload = model.UndecodedEventPayload(`{"title":7,` + members)
		}
		item, err := envelope(model.Event{ID: 42, Type: "issue.updated", IssueKey: &key, Project: "TEST", Payload: payload}, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		var published struct {
			Payload json.RawMessage `json:"payload"`
			Quiet   bool            `json:"quiet"`
		}
		if err := json.Unmarshal([]byte(item.Payload), &published); err != nil {
			t.Fatal(err)
		}
		var sent map[string]json.RawMessage
		if err := json.Unmarshal(published.Payload, &sent); err != nil {
			t.Fatal(err)
		}
		if _, leaked := sent["thread_logins"]; leaked {
			t.Fatalf("undecoded=%v: leaked routing logins", undecoded)
		}
		projected, err := contracts.ProjectableDispatchEvent("issue.updated").Apply(published.Payload, sent, func(project string) bool { return project == "TEST" }, func() bool { return false }, func() bool { return false }, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(projected, &sent); err != nil {
			t.Fatal(err)
		}
		if string(sent["parent"]) != "null" || string(sent["blocked_by"]) != `["TEST-2"]` || string(sent["future"]) != `{"kept":true}` {
			t.Fatalf("undecoded=%v: projected payload = %s", undecoded, projected)
		}
	}
}

func TestAPayloadThatDoesNotDecodeIsQuietOnlyByItsType(t *testing.T) {
	t.Parallel()
	key := "TEST-1"
	for _, tc := range []struct {
		kind  string
		raw   string
		quiet bool
	}{
		{"ask.resolved", `{"quiet":true,"id":42}`, false},
		{"artifact.version", `{"version":{"named":false},"artifact_id":42}`, false},
		{"deploy.written", `{"repo":42}`, true},
	} {
		item, err := envelope(model.Event{ID: 42, Type: tc.kind, IssueKey: &key, Project: "TEST", Payload: model.UndecodedEventPayload(tc.raw)}, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		var published struct {
			Quiet bool `json:"quiet"`
		}
		if err := json.Unmarshal([]byte(item.Payload), &published); err != nil {
			t.Fatal(err)
		}
		if published.Quiet != tc.quiet {
			t.Errorf("%s quiet = %v, want %v", tc.kind, published.Quiet, tc.quiet)
		}
	}
}

func TestPayloadDecodeFailurePublishesAndAdvancesItsOwner(t *testing.T) {
	t.Parallel()
	withAndWithoutRecordedRecipients(t, func(t *testing.T, recorded bool) {
		database := storetest.Open(t)
		broker := brokerThat(recorded)
		seedIssue(t, database, "TT-1", new("session:router"))
		first := appendEvent(t, database, broker, model.Event{IssueKey: new("TT-1"), Type: "issue.updated", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.IssueEventPayload{Issue: model.Issue{Title: "before"}}})
		if _, err := database.Pool.Exec(t.Context(), `update events set payload = '{"title":7,"parent":"PRIVATE-1","thread_logins":["person@example.com"],"future":1e400}'::jsonb where id = $1`, first.ID); err != nil {
			t.Fatal(err)
		}
		next := appendEvent(t, database, broker, model.Event{IssueKey: new("TT-1"), Type: "issue.updated", Actor: model.Actor{Kind: "session", ID: "writer"},
			Payload: model.IssueEventPayload{Issue: model.Issue{Title: "next"}}})
		recorder := &logtest.Recorder{}
		publisher := &recordingPublisher{}
		deps := Deps{Store: database, Publisher: publisher, Logger: slog.New(recorder)}
		if _, err := scanBatch(t.Context(), deps, unfenced{}, holding(t, deps).instance); err != nil {
			t.Fatal(err)
		}
		found := map[int64]int{}
		for _, item := range publisher.all() {
			var event struct {
				ID      int64                      `json:"id"`
				Payload map[string]json.RawMessage `json:"payload"`
			}
			if err := json.Unmarshal([]byte(item.Payload), &event); err != nil {
				t.Fatal(err)
			}
			found[event.ID]++
			if event.ID == first.ID {
				if strings.Contains(item.Topic, "router") && !recorded {
					t.Fatalf("undecoded payload went to the owner's route, which its write did not record: %s", item.Topic)
				}
				if _, leaked := event.Payload["thread_logins"]; leaked {
					t.Fatal("undecoded payload exposed thread_logins")
				}
				if string(event.Payload["title"]) != "7" || len(event.Payload["future"]) == 0 {
					t.Fatalf("undecoded payload was replaced: %s", item.Payload)
				}
			}
		}
		copies := 1
		if recorded {
			copies = 2
		}
		if found[first.ID] != copies || found[next.ID] != 1 {
			t.Fatalf("published event copies = %v, want %d for %d, the owner subject and the route if its write recorded it, and the owner subject for %d",
				found, copies, first.ID, next.ID)
		}
		var done bool
		var attempts int
		if err := database.Pool.QueryRow(t.Context(), `select published_at is not null, attempt_count from event_delivery where id = $1`, first.ID).Scan(&done, &attempts); err != nil {
			t.Fatal(err)
		}
		if !done || attempts != 0 {
			t.Fatalf("undecoded event published=%v attempts=%d, want published without back-off", done, attempts)
		}
		lines := 0
		for _, record := range recorder.Records() {
			if record.Message != "dispatch outbox: decode event payload" {
				continue
			}
			lines++
			fields := map[string]any{}
			record.Attrs(func(attr slog.Attr) bool { fields[attr.Key] = attr.Value.Any(); return true })
			if fields["event_id"] != first.ID || fields["event_type"] != "issue.updated" {
				t.Errorf("decode log fields = %v", fields)
			}
		}
		if lines != 1 {
			t.Errorf("decode log lines = %d, want one", lines)
		}
	})
}

func TestWriteRecipientAnswerKeepsTheRecipientsBesideAnUndecodablePayload(t *testing.T) {
	t.Parallel()
	withAndWithoutRecordedRecipients(t, func(t *testing.T, recorded bool) {
		database := storetest.Open(t)
		seedIssue(t, database, "TT-1", new("session:router"))
		update := model.Event{IssueKey: new("TT-1"), Type: "issue.updated", Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: model.IssueEventPayload{}}
		written := appendEvents(t, database, brokerThat(recorded), update, update, update)
		unreadable, undeclared, readable := written[0].ID, written[1].ID, written[2].ID
		if _, err := database.Pool.Exec(t.Context(), `
			update events set notify = true, type = case id when $2 then 'future.event' else type end,
				payload = case id when $1 then '{"title":7}' else payload end
			where id in ($1, $2, $3)
		`, unreadable, undeclared, readable); err != nil {
			t.Fatal(err)
		}
		router := []model.WriteRecipient{{Kind: "session", ID: "router", State: "routed"}}
		var unreadableReaches []model.WriteRecipient
		if recorded {
			unreadableReaches = router
		}
		for _, row := range []struct {
			name  string
			ids   []int64
			items [][]model.WriteRecipient
			fails bool
		}{
			{"the readable event alone", []int64{readable}, [][]model.WriteRecipient{router}, false},
			{"beside a payload that does not decode", []int64{unreadable, readable}, [][]model.WriteRecipient{unreadableReaches, router}, !recorded},
			{"beside a type that this build does not declare", []int64{undeclared, readable}, [][]model.WriteRecipient{router, router}, !recorded},
		} {
			answer, err := SelectWriteDestinations(t.Context(), t.Context, Deps{Store: database}, row.ids)
			if (err != nil) != row.fails || len(answer) != len(row.items) {
				t.Errorf("%s: write recipients = %+v (%v), want one answer for each of %d events and an error: %t", row.name, answer, err, len(row.items), row.fails)
				continue
			}
			for index, want := range row.items {
				if !reflect.DeepEqual(answer[index].Items, want) || len(answer[index].Subjects) == 0 {
					t.Errorf("%s: event %d reaches %+v on %q, want %+v and the owner's topic", row.name, row.ids[index], answer[index].Items, answer[index].Subjects, want)
				}
			}
		}
	})
}

func TestOutboxPreservesUnknownPayloadMembersAndEventTypes(t *testing.T) {
	t.Parallel()
<<<<<<< HEAD
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "TT-1", new("session:router"))
	declared := appendEvent(t, database, broker, model.DeployRecorded.New(model.Event{IssueKey: new("TT-1")}, model.Actor{Kind: "session", ID: "writer"}, model.DeployRecordedEventPayload{Repo: "acme/widgets"}))
	unknown := appendEvent(t, database, broker, model.PlanRecorded.New(model.Event{IssueKey: new("TT-1")}, model.Actor{Kind: "session", ID: "writer"}, model.PlanRecordedEventPayload{}))
	if _, err := database.Pool.Exec(t.Context(), `update events set type = 'future.event', payload = '{"future":"kept"}', notify = true where id = $1`, unknown.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `update events set payload = payload || '{"future":{"count":9007199254740993}}'::jsonb where id = $1`, declared.ID); err != nil {
		t.Fatal(err)
	}
	publisher := &recordingPublisher{}
	deps := Deps{Store: database, Publisher: publisher, ControllerDeliveryGate: true}
	if _, err := scanBatch(t.Context(), deps, unfenced{}, holding(t, deps).instance); err != nil {
		t.Fatal(err)
	}
	found := map[int64]int{}
	var routed []int64
	for _, item := range publisher.all() {
		var event struct {
			ID      int64                      `json:"id"`
			Payload map[string]json.RawMessage `json:"payload"`
		}
		if err := json.Unmarshal([]byte(item.Payload), &event); err != nil {
=======
	withAndWithoutRecordedRecipients(t, func(t *testing.T, recorded bool) {
		database := storetest.Open(t)
		broker := brokerThat(recorded)
		seedIssue(t, database, "TT-1", new("session:router"))
		declared := appendEvent(t, database, broker, model.DeployRecorded.New(model.Event{IssueKey: new("TT-1")}, model.Actor{Kind: "session", ID: "writer"}, model.DeployRecordedEventPayload{Repo: "acme/widgets"}))
		unknown := appendEvent(t, database, broker, model.Event{IssueKey: new("TT-1"), Type: "issue.updated", Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: model.IssueEventPayload{}})
		if _, err := database.Pool.Exec(t.Context(), `update issues set route = 'session:successor' where key = 'TT-1'`); err != nil {
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
			t.Fatal(err)
		}
		if _, err := database.Pool.Exec(t.Context(), `update events set type = 'future.event', payload = '{"future":"kept"}', notify = true where id = $1`, unknown.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := database.Pool.Exec(t.Context(), `update events set payload = payload || '{"future":{"count":9007199254740993}}'::jsonb where id = $1`, declared.ID); err != nil {
			t.Fatal(err)
		}
		publisher := &recordingPublisher{}
		deps := Deps{Store: database, Publisher: publisher}
		if _, err := scanBatch(t.Context(), deps, unfenced{}, holding(t, deps).instance); err != nil {
			t.Fatal(err)
		}
		found := map[int64]int{}
		routed := map[string][]int64{}
		for _, item := range publisher.all() {
			var event struct {
				ID      int64                      `json:"id"`
				Payload map[string]json.RawMessage `json:"payload"`
			}
			if err := json.Unmarshal([]byte(item.Payload), &event); err != nil {
				t.Fatal(err)
			}
			found[event.ID]++
			for _, session := range []string{"router", "successor"} {
				if strings.Contains(item.Topic, session) {
					routed[session] = append(routed[session], event.ID)
				}
			}
			if event.ID == declared.ID && string(event.Payload["future"]) != `{"count":9007199254740993}` {
				t.Errorf("declared event lost its unknown member: %s", item.Payload)
			}
			if event.ID == unknown.ID && string(event.Payload["future"]) != `"kept"` {
				t.Errorf("unknown event lost its payload: %s", item.Payload)
			}
		}
		route := "successor"
		if recorded {
			route = "router"
		}
		if found[declared.ID] != 1 || found[unknown.ID] != 2 || !reflect.DeepEqual(routed, map[string][]int64{route: {unknown.ID}}) {
			t.Fatalf("published copies = %v, by route %v, want the owner subject for each and the route to %s for the notifying event %d alone", found, routed, route, unknown.ID)
		}
	})
}

func TestUndecodedControllerEventsKeepTheirOwnerWithholding(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		kind, raw    string
		destinations int
	}{
		{model.ControllerFeedEventType, `{"changes":7}`, 1},
		{model.RoleUndeliveredEventType, `{"event_type":"controller.feed","event_id":"invalid"}`, 0},
	} {
		event := model.Event{ID: 42, Type: tc.kind, Project: "TEST", Payload: model.UndecodedEventPayload(tc.raw)}
		frame, err := envelope(event, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		item := &batchEvent{pendingEvent: pendingEvent{event: event}, item: frame}
		to, err := eventDestinations(item, &lookups{})
		if err != nil || len(to.list) != tc.destinations {
			t.Fatalf("%s destinations=%+v (%v), want %d", tc.kind, to, err, tc.destinations)
		}
		for _, dest := range to.list {
			if dest.role != contracts.ControllerRoleToken("test") {
				t.Errorf("controller event exposed on %s", dest.subject)
			}
		}
	}
}

func TestUndecodedIssueUpdateWakesDependentsWithoutReadingChanged(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		payload any
		wakes   bool
	}{
		{"undecodable", model.UndecodedEventPayload(`{"changed":7}`), true},
		{"decodable unrelated change", readBack(t, "issue.updated", `{"changed":["title"]}`), false},
		{"decodable change of the needs", readBack(t, "issue.updated", `{"changed":["blocked_by"]}`), true},
		{"written change of the status", model.IssueEventPayload{Changed: []string{"title", "status"}}, true},
	} {
		source, wakes, own := taskDependencySource(model.Event{IssueKey: new("TEST-1"), Type: "issue.updated", Payload: tc.payload}, nil)
		if wakes != tc.wakes || own || (wakes && source != "TEST-1") {
			t.Errorf("%s: source=%q wakes=%v own=%v, want wakes=%v", tc.name, source, wakes, own, tc.wakes)
		}
	}
}

func TestTheHolderOfATaskIsWokenAtEachEventThatCanEndOrReadyIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, kind, payload string
		holder, dependents  bool
	}{
		{"a change of a task", report.TaskChangedEvent, `{}`, true, true},
		{"a change of the status", "issue.updated", `{"changed":["status"],"status":"todo"}`, true, true},
		{"the legion label goes", "issue.updated", `{"changed":["labels"],"status":"todo","legion_label_change":"removed"}`, true, false},
		{"the legion label comes", "issue.updated", `{"changed":["labels"],"status":"todo","legion_label_change":"added"}`, false, false},
		{"a repeated move to the backlog", "issue.updated", `{"changed":[],"status":"backlog","status_rights":true}`, true, false},
		{"a repeated backlog of one who may not move it", "issue.updated", `{"changed":[],"status":"backlog","status_rights":false}`, false, false},
		{"another title", "issue.updated", `{"changed":["title"],"status":"backlog"}`, false, false},
		{"a stop from above", contracts.DispatchIssueStopped, `{}`, true, false},
		{"a settled check", model.CheckStateChangedEventType, `{}`, true, false},
		{"an approved document", "artifact.approved", `{}`, true, false},
		{"a withdrawn approval", "artifact.changes_requested", `{}`, true, false},
		{"a comment", "comment.created", `{}`, false, false},
	} {
		event := model.Event{IssueKey: new("TEST-1"), Type: row.kind, Payload: readBack(t, row.kind, row.payload)}
		source, holder := taskHolderSource(event, nil)
		_, dependents, _ := taskDependencySource(event, nil)
		if holder != row.holder || holder && source != "TEST-1" || dependents != row.dependents {
			t.Errorf("%s wakes the holders of a task of %q: %v, and the issue's dependents: %v; want %v and %v", row.name, source, holder, dependents, row.holder, row.dependents)
		}
	}
	ofProject := model.Event{ArtifactID: new("artifact-1"), Type: "artifact.approved", Payload: readBack(t, "artifact.approved", `{}`)}
	if source, wakes := taskHolderSource(ofProject, nil); wakes {
		t.Errorf("the approval of a document of no issue wakes the holders of a task of %q, want none", source)
	}
}

func TestUndecodedUnsubscribeRequestGoesOutAsTheRemoval(t *testing.T) {
	t.Parallel()
	withAndWithoutRecordedRecipients(t, func(t *testing.T, recorded bool) {
		database := storetest.Open(t)
		seedIssue(t, database, "TT-1", new("session:router"))
		request := appendEvent(t, database, brokerThat(recorded), model.Event{IssueKey: new("TT-1"), Type: "subscription.remove_requested",
			Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: model.SubscriptionRemovedEventPayload{SessionID: "planner"}})
		if _, err := database.Pool.Exec(t.Context(), `update events set payload = payload || '{"topics":7}'::jsonb where id = $1`, request.ID); err != nil {
			t.Fatal(err)
		}
		publisher := &recordingPublisher{}
		deps := Deps{Store: database, Publisher: publisher, Logger: slog.New(&logtest.Recorder{})}
		if _, err := scanBatch(t.Context(), deps, unfenced{}, holding(t, deps).instance); err != nil {
			t.Fatal(err)
		}
		want := []string{"notifications.dispatch.issue.TT.TT-1.subscription.removed"}
		if recorded {
			want = append(want, contracts.LegacyAgentSubject("router"), contracts.LegacyAgentSubject("planner"))
		}
		got := topicsOf(publisher.all())
		slices.Sort(got)
		slices.Sort(want)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("undecoded request went out on %q, want only %q", got, want)
		}
	})
}

func TestAMessageThatDoesNotDecodeIsNeverQuiet(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"message.created", "message.answered"} {
		item, err := envelope(model.Event{ID: 42, Type: kind, IssueKey: new("TEST-1"), Project: "TEST",
			Payload: model.UndecodedEventPayload(`{"target":"session:recipient","future":1e400}`)}, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		var frame struct {
			Quiet bool `json:"quiet"`
		}
		if err := json.Unmarshal([]byte(item.Payload), &frame); err != nil {
			t.Fatal(err)
		}
		if frame.Quiet {
			t.Errorf("%s with a payload that does not decode is quiet", kind)
		}
	}
}

func TestAChildEventThatDoesNotDecodeAsksForTheChildsProjectToo(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string][]string{
		`{"child_key":"SIDE-7","to":7}`: {"SIDE", "TEST"},
		`{"child_key":7,"to":7}`:        {"TEST"},
	} {
		event := model.Event{ID: 42, Type: "child.status", IssueKey: new("TEST-1"), Project: "TEST", Payload: model.UndecodedEventPayload(raw)}
		send := throughRoleService(event, "legion-test-test-1-architect", &roleForward{})
		if !slices.Equal(send.service.projects, want) {
			t.Errorf("%s: the role service is asked for a holder who sees %v, want %v", raw, send.service.projects, want)
		}
	}
}

func TestUndecodedPayloadSummaryNamesNoMember(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		kind  string
		actor model.Actor
		want  string
	}{
		{kind: "controller.feed", want: "TEST controller feed"},
		{kind: "handoff.recorded", want: "TEST-1 handoff recorded"},
		{kind: "plan.recorded", want: "TEST-1 plan recorded"},
		{kind: "project.updated", actor: model.DeliveryRankCutoverActor, want: "TEST-1 project updated: " + deliveryRankCutoverSummary},
		{kind: "step.recorded", want: "TEST-1 step recorded"},
	} {
		for _, raw := range []string{
			`{"version":1e400}`,
			`{"version":1e400,"thread_logins":["person@example.com"]}`,
		} {
			item, err := envelope(model.Event{ID: 42, Type: tc.kind, IssueKey: new("TEST-1"), Project: "TEST", Actor: tc.actor, Payload: model.UndecodedEventPayload(raw)}, "", nil)
			if err != nil {
				t.Fatal(err)
			}
			if item.PayloadSummary != tc.want {
				t.Errorf("%s %s: summary=%q, want %q", tc.kind, raw, item.PayloadSummary, tc.want)
			}
		}
	}
}

func TestAStoredPayloadSummaryNamesItsMembers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ kind, raw, want string }{
		{"handoff.recorded", `{"handoff_id":"h-1","phase":"review","version":2}`, "TEST-1 handoff recorded: review version 2"},
		{"plan.recorded", `{"id":"p-1","issue":"TEST-1","generation":1,"source":"default","version":null,"tasks":[],"changed":["source"]}`,
			"TEST-1 plan recorded: generation 1 default"},
		{"plan.recorded", `{"id":"p-1","issue":"TEST-1","generation":2,"source":"owner","version":3,"tasks":[],"changed":["version"]}`,
			"TEST-1 plan recorded: generation 2 owner version 3"},
		{"step.recorded", `{"id":"s-1","issue":"TEST-1","step":3,"kind":"step","role":"tester","result":"failed","returned_to":1,"changed":["result"]}`,
			"TEST-1 step recorded: tester step 3 failed, back to step 1"},
		{"step.recorded", `{"id":"s-1","issue":"TEST-1","step":0,"kind":"retro","role":"implementer","result":"","returned_to":null,"changed":["started_at"]}`,
			"TEST-1 step recorded: retro started"},
		{"controller.feed", `{"project":"TEST","text":"Created TEST-1: Test issue\nTEST-1 now serves board"}`,
			"TEST controller feed: Created TEST-1: Test issue"},
	} {
		payload, err := model.DecodeEventPayload(tc.kind, []byte(tc.raw))
		if err != nil {
			t.Fatal(err)
		}
		item, err := envelope(model.Event{ID: 42, Type: tc.kind, IssueKey: new("TEST-1"), Project: "TEST", Payload: payload}, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		if item.PayloadSummary != tc.want {
			t.Errorf("%s %s: summary=%q, want %q", tc.kind, tc.raw, item.PayloadSummary, tc.want)
		}
	}
}

func TestPostReadersReadWrittenAndStoredPayloadsAlike(t *testing.T) {
	t.Parallel()
	person := model.Actor{Kind: "user", ID: "alice"}
	read := func(event model.Event) map[string]any {
		item, err := envelope(event, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		_, id, delivered := deliveredItem(event)
		mention, reached := mentionReached(event)
		followed := newWanted()
		if err := addFollowerRoutes(event, followed, &destinations{seen: map[string]struct{}{}}, false); err != nil {
			t.Fatal(err)
		}
		return map[string]any{
			"parties": namedTargets(event), "urgency": item.Urgency, "asks": slices.Sorted(maps.Keys(followed.asks)),
			"roles": addressedRoles(event), "thread": eventThread(event), "document": commentedDocument(event),
			"mentions": carriesMentionIntents(event), "summary": item.PayloadSummary, "reply": item.InReplyTo,
			"follower": followerSession(event), "delivered": []any{id, delivered}, "reached": []any{mention.comment, mention.session, reached},
		}
	}
	asked := model.Ask{ID: "a-1", Question: "Ship it?", Urgency: "high"}
	decided := asked
	decided.Answer = &model.AskAnswer{User: "alice", Selected: []string{"Ship"}, Text: new("today")}
	none := map[string]any{
		"parties": []string(nil), "urgency": "", "asks": []string(nil),
		"roles": []string(nil), "thread": "", "document": "", "mentions": false, "reply": "",
		"follower": "", "delivered": []any{"", false}, "reached": []any{"", "", false},
	}
	for _, tc := range []struct {
		kind    string
		payload any
		want    map[string]any
	}{
		{"comment.created", model.CommentEventPayload{Comment: model.Comment{
			ID: "c-1", Body: "look", ReplyTo: new("c-0"), Anchor: anchorOn("doc-1"),
			Mentions: []model.Mention{{Target: "role:reviewer", Delivery: "steer"}},
		}}, map[string]any{
			"roles": []string{"reviewer"}, "thread": "c-0", "document": "doc-1", "mentions": true, "reply": "c-0",
			"summary": "TEST-1 comment created: look", "delivered": []any{"c-1", true},
		}},
		{"comment.answered", model.CommentEventPayload{Comment: model.Comment{ID: "c-2", Body: "yes", ReplyTo: new("c-1"), AskID: new("a-1")}}, map[string]any{
			"reply": "a-1", "summary": "TEST-1 comment answered: yes", "delivered": []any{"c-2", true},
		}},
		{"comment.delivery", model.CommentDeliveryEventPayload{CommentID: "c-1", State: model.DeliveryStateSent, SessionID: new(" s-1 ")}, map[string]any{
			"summary": "TEST-1 comment delivery", "reached": []any{"c-1", "s-1", true},
		}},
		{"message.created", model.MessageEventPayload{Message: model.Message{
			ID: "m-1", Body: "go", Target: new("role:reviewer"), InReplyTo: new("m-0"),
		}}, map[string]any{
			"roles": []string{"reviewer"}, "reply": "m-0", "summary": "TEST-1 message created: go",
		}},
		{"thread.follower_added", model.ThreadFollowerEventPayload{CommentID: "c-1", SessionID: "s-1", By: person}, map[string]any{
			"follower": "s-1", "summary": "TEST-1 thread follower_added: s-1",
		}},
		{"ask.answered", answeredPayload(decided, "session:s-2", "role:reviewer"), map[string]any{
			"roles": []string{"reviewer"}, "reply": "a-1", "summary": "TEST-1 ask answered: Ship - today",
			"parties": []string{"session:s-2", "role:reviewer"}, "urgency": "high", "asks": []string{"a-1"},
		}},
		{"ask.edited", model.AskEditEventPayload{Ask: asked}, map[string]any{
			"summary": "TEST-1 ask edited: Ship it?", "urgency": "high", "asks": []string{"a-1"},
		}},
		{"ask.edited", model.AskEditEventPayload{Ask: asked, Quiet: true}, map[string]any{
			"summary": "TEST-1 ask edited: Ship it?", "urgency": "high",
		}},
		{"ask.resolved", model.AskEventPayload{Ask: asked}, map[string]any{
			"reply": "a-1", "summary": "TEST-1 ask resolved: Ship it?", "urgency": "high", "asks": []string{"a-1"},
		}},
		{"ask.resolved", model.AskEventPayload{Ask: asked, Quiet: true}, map[string]any{
			"reply": "a-1", "summary": "TEST-1 ask resolved: Ship it?", "urgency": "high",
		}},
		{"ask.handed_back", model.AskEventPayload{Ask: asked}, map[string]any{
			"summary": "TEST-1 ask handed_back: Ship it?", "urgency": "high", "asks": []string{"a-1"},
		}},
		{"ask.follower_removed", model.AskFollowerEventPayload{AskID: "a-1", SessionID: "s-1", By: person}, map[string]any{
			"follower": "s-1", "summary": "TEST-1 ask follower_removed: s-1",
		}},
		{"ask.rewriting", model.AskRewriteEventPayload{ID: "a-1"}, map[string]any{"summary": "TEST-1 ask rewriting"}},
		{"subscription.removed", model.SubscriptionRemovedEventPayload{SessionID: "s-1", By: person}, map[string]any{
			"follower": "s-1", "summary": "TEST-1 subscription removed: s-1",
		}},
	} {
		want := maps.Clone(none)
		maps.Copy(want, tc.want)
		event := model.Event{ID: 42, Type: tc.kind, IssueKey: new("TEST-1"), Project: "TEST", Actor: person, Payload: tc.payload}
		if got := read(event); !reflect.DeepEqual(got, want) {
			t.Errorf("written %s = %v, want %v", tc.kind, got, want)
		}
		raw, err := json.Marshal(tc.payload)
		if err != nil {
			t.Fatal(err)
		}
		if event.Payload, err = model.DecodeEventPayload(tc.kind, raw); err != nil {
			t.Fatal(err)
		}
		if got := read(event); !reflect.DeepEqual(got, want) {
			t.Errorf("stored %s = %v, want %v", tc.kind, got, want)
		}
		event.Payload = model.UndecodedEventPayload(raw)
		undecoded := maps.Clone(none)
		undecoded["summary"], _, _ = strings.Cut(want["summary"].(string), ":")
		if got := read(event); !reflect.DeepEqual(got, undecoded) {
			t.Errorf("undecoded %s = %v, want %v", tc.kind, got, undecoded)
		}
	}
}

func TestIssueReadersReadWrittenAndStoredPayloadsAlike(t *testing.T) {
	t.Parallel()
	type reading struct {
		roles, lost []string
		summary     string
		quiet       bool
	}
	read := func(event model.Event) reading {
		item, err := envelope(event, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		var frame struct {
			Quiet bool `json:"quiet"`
		}
		if err := json.Unmarshal([]byte(item.Payload), &frame); err != nil {
			t.Fatal(err)
		}
		told := &destinations{seen: map[string]struct{}{}}
		addPreviousClaimant(event, told)
		var lost []string
		for _, dest := range told.list {
			lost = append(lost, dest.id)
		}
		return reading{roles: addressedRoles(event), lost: lost, summary: item.PayloadSummary, quiet: frame.Quiet}
	}
	for _, tc := range []struct {
		kind      string
		payload   any
		want      reading
		undecoded reading
	}{
		{"issue.created", model.IssueEventPayload{Issue: model.Issue{Key: "TEST-1", Route: new("role:reviewer")}},
			reading{roles: []string{"reviewer"}, summary: "TEST-1 issue created"}, reading{summary: "TEST-1 issue created"}},
		{"issue.updated", model.IssueEventPayload{Issue: model.Issue{Route: new("role:reviewer")}, Changed: []string{"rank"}, Cause: &model.IssueEventCause{Kind: model.IssueEventCauseRank}},
			reading{roles: []string{"reviewer"}, summary: "TEST-1 issue updated", quiet: true}, reading{summary: "TEST-1 issue updated"}},
		{"issue.claimed", model.IssueClaimEventPayload{Reason: "takeover", Previous: &model.IssueClaim{Actor: model.Actor{Kind: "session", ID: "s-1"}}},
			reading{lost: []string{"s-1"}, summary: "TEST-1 issue claimed: takeover"}, reading{summary: "TEST-1 issue claimed"}},
		{"issue.released", model.IssueClaimEventPayload{Reason: "released", Previous: &model.IssueClaim{Actor: model.Actor{Kind: "user", ID: "bob"}}},
			reading{summary: "TEST-1 issue released: released"}, reading{summary: "TEST-1 issue released"}},
		{"artifact.version", model.ArtifactVersionEventPayload{Version: model.Version{Named: true}},
			reading{summary: "TEST-1 artifact version"}, reading{summary: "TEST-1 artifact version"}},
	} {
		raw, err := json.Marshal(tc.payload)
		if err != nil {
			t.Fatal(err)
		}
		for _, form := range []struct {
			name    string
			payload any
			want    reading
		}{
			{"written", tc.payload, tc.want},
			{"stored", readBack(t, tc.kind, string(raw)), tc.want},
			{"undecoded", model.UndecodedEventPayload(raw), tc.undecoded},
		} {
			event := model.Event{ID: 42, Type: tc.kind, IssueKey: new("TEST-1"), Project: "TEST", Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: form.payload}
			if got := read(event); !reflect.DeepEqual(got, form.want) {
				t.Errorf("%s %s = %+v, want %+v", form.name, tc.kind, got, form.want)
			}
		}
	}
}
