//go:build testhooks

package sight_test

import (
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type ruledRow struct{ table, key, id, sets string }

type ruledEvent struct {
	plantedEvent
	row   ruledRow
	text  string
	stays bool
}

func sightFixtureBesideRequests(t *testing.T) (*routedrives.SightFixture, *storetest.RequestRoles) {
	t.Helper()
	roles := &storetest.RequestRoles{}
	return routedrives.NewSightFixtureServing(t, besideRequests(t, roles, storetest.Request, apptest.RegisterModules)), roles
}

func storedEventOf(t *testing.T, f *routedrives.SightFixture, kind, item string) (payload map[string]any, id int64) {
	t.Helper()
	var stored []byte
	if err := f.Rig.Database.Pool.QueryRow(t.Context(), `select id, payload from events where type = $1 and payload->>'id' = $2 order by id limit 1`,
		kind, item).Scan(&id, &stored); err != nil {
		t.Fatalf("read the event %s of %s: %v", kind, item, err)
	}
	if err := json.Unmarshal(stored, &payload); err != nil {
		t.Fatalf("decode the event %s of %s: %v", kind, item, err)
	}
	return payload, id
}

func ruledEventsOf(t *testing.T, f *routedrives.SightFixture) []ruledEvent {
	t.Helper()
	const words = "The words of the message that is answered"
	database, seen := f.Rig.Database, f.Seen
	session, first, second := uuid.NewString(), uuid.NewString(), uuid.NewString()
	apitest.SeedSession(t, database, session, seen.Key)
	head, direct := plantMessage(t, f, "person:alice", "session:"+session), plantDirectComment(t, f, "person:alice", session)
	message := plantMessageBy(t, f, "", &head, "person:alice", "session:"+session)
	question := plantDocumentQuestion(t, f, seen.Document)
	result := testserver.SeedCheckResult(t, f.Rig, seen).Result
	pass := func(like, commit string, carried bool) string {
		t.Helper()
		id := uuid.NewString()
		apitest.SeedExec(t, database, "a pass with the words of "+like, `
			insert into check_results (id, issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256,
				role, surface, run, negative_control, commit_sha, carried_from, verdict, actor)
			select $1::uuid, issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256,
				role, surface, run, negative_control, $3::text, case when $4::boolean then commit_sha end, verdict, actor
			from check_results where id = $2`, id, like, commit, carried)
		return id
	}
	source := pass(result, apitest.FormerA, false)
	carried, orphan := pass(result, apitest.FormerB, true), pass(source, apitest.FormerB, true)
	testserver.SettleServed(t, f.Rig.Served)
	alice := model.Actor{Kind: "user", ID: "alice"}
	seedStepRun(t, database, first, seen.Issue, alice, 1)
	seedStepRun(t, database, second, seen.Issue, alice, 2)
	anchored := testserver.SeededID(t, f.Rig, "ask", "/api/v1/issues/"+seen.Issue+"/asks",
		map[string]any{"question": "What does it mean?", "anchor": map[string]string{"artifact": "spec", "quote": "A passage"}})
	apitest.AnswerAskV2(t, f.Rig.Handler, seen.Ask, "alice", map[string]any{"text": "This way."})
	asked, _ := storedEventOf(t, f, "ask.opened", anchored)
	answered, _ := storedEventOf(t, f, "ask.answered", seen.Ask)
	_, opening := storedEventOf(t, f, "ask.opened", seen.Ask)
	posted, _ := storedEventOf(t, f, "comment.created", seen.Comment)
	var spec string
	if err := database.Pool.QueryRow(t.Context(), `select anchor->>'artifact_id' from asks where id = $1`, anchored).Scan(&spec); err != nil {
		t.Fatalf("read the document of the question: %v", err)
	}
	events := []ruledEvent{
		{plantedEvent{name: "the event itself", kind: "issue.updated", payload: map[string]any{"title": "A title"}}, ruledRow{"events", "subject_project", "", ""}, "", false},
		{plantedEvent{name: "a carried pass", kind: model.CheckStateChangedEventType,
			payload: map[string]any{"issue": seen.Issue, "state": "yes", "results": []string{carried}, "roles": []string{"tester"}}}, ruledRow{"check_results", "project_key", carried, ""}, carried, true},
		{plantedEvent{name: "a carried pass whose source moves", kind: model.CheckStateChangedEventType,
			payload: map[string]any{"issue": seen.Issue, "state": "yes", "results": []string{orphan}, "roles": []string{"tester"}}},
			ruledRow{"check_results", "", source, `issue_key = '` + f.Hidden.Issue + `'`}, orphan, false},
		{plantedEvent{name: "the message that an answer repeats", kind: "message.answered", direct: true, payload: map[string]any{
			"id": plantMessageBy(t, f, "", &message, "session:"+session, "person:alice"), "body": "An answer", "target": "person:alice", "thread_target": "session:" + session,
			"in_reply_to": message, "reply_body": words,
		}}, ruledRow{"messages", "project_key", message, ""}, words, false},
		{plantedEvent{name: "a direct post", kind: "comment.created", direct: true, payload: map[string]any{"id": direct, "direct_session_id": session, "body": "A note"}},
			ruledRow{"comments", "project_key", direct, ""}, "", false},
		{plantedEvent{name: "a question that a text cites", kind: "references.published",
			payload: map[string]any{"references_changed": []map[string]any{{"kind": "ask", "id": question, "artifact_id": seen.Document}}}},
			ruledRow{"asks", "project_key", question, ""}, question, false},
		{plantedEvent{name: "an earlier run of a step", kind: model.StepRecordedEventType, payload: map[string]any{"id": second, "issue": seen.Issue, "attempt": 2}},
			ruledRow{"workflow_nodes", "", first, ""}, `"attempt":2`, false},
		{plantedEvent{name: "the document of a question", kind: "ask.opened", payload: asked}, ruledRow{"artifacts", "subject_project", spec, ""}, `"anchor_artifact":{`, false},
		{plantedEvent{name: "the event that opened a question", kind: "ask.answered", payload: answered},
			ruledRow{"events", "subject_project", strconv.FormatInt(opening, 10), ""}, `"opened_event_id":` + strconv.FormatInt(opening, 10), true},
		{plantedEvent{name: "a deleted comment", kind: "comment.created", payload: posted},
			ruledRow{"comments", "", seen.Comment, `deleted_at = now(), deleted_by = author`}, "A remark on " + seen.Key, false},
		{plantedEvent{name: "the last event", kind: "references.published", payload: map[string]any{}}, ruledRow{}, "", true},
	}
	for index := range events {
		if !events[index].direct {
			events[index].issue = seen.Issue
		}
	}
	return events
}

func plantRuled(t *testing.T, f *routedrives.SightFixture, events []ruledEvent, from int) []ruledEvent {
	t.Helper()
	planted := make([]plantedEvent, len(events))
	for index, event := range events {
		event.seq = from + index
		planted[index] = event.plantedEvent
	}
	plantEvents(t, f, planted)
	ruled := slices.Clone(events)
	for index := range ruled {
		ruled[index].plantedEvent = planted[index]
	}
	return ruled
}

func hideRuled(t *testing.T, f *routedrives.SightFixture, events []ruledEvent) {
	t.Helper()
	for _, event := range events {
		row := event.row
		if row.table == "" {
			continue
		}
		if row.id == "" {
			row.id = strconv.FormatInt(event.id, 10)
		}
		sets := row.sets
		if row.key == "" {
			storetest.HideFromRequests(t, f.Rig.Database, row.table, `id::text = '`+row.id+`'`)
		} else {
			sets = row.key + ` = '` + f.Hidden.Key + `'`
		}
		if sets == "" {
			continue
		}
		tables := []string{row.table}
		if row.table == "messages" {
			tables = append(tables, "comments")
		}
		for _, table := range tables {
			apitest.SeedExec(t, f.Rig.Database, "change what "+event.name+" is read from", `set local session_replication_role = replica;
				update `+table+` set `+sets+` where id::text = '`+row.id+`'`)
		}
	}
}

func (socket eventSocket) requireRuled(t *testing.T, events []ruledEvent, hidden bool) {
	t.Helper()
	rows := socket.rowsThrough(t, events[len(events)-1].plantedEvent)
	for _, event := range events {
		row, given := rows[event.id]
		shown := !hidden || event.stays
		if event.text == "" {
			if given != shown {
				t.Errorf("%s gives %s: %t, want %t", socket.reader, event.name, given, shown)
			}
			continue
		}
		if !given || strings.Contains(row, event.text) != shown {
			t.Errorf("%s gives the event of %s: %t, and it holds %q: %t, want the event and %t: %s", socket.reader, event.name, given, event.text, !shown, shown, row)
		}
	}
}

// TestAPageOfLiveEventsIsReadUnderTheRowRules hides rows of a visible project from the role of requests, and the server's own check still
// passes each event but that of a direct post, which it judges by the post's row. Most rows get the key of a hidden project, in the
// column that only the rules in the database read: an event, and what other events name, a carried pass, a message with the comment
// that it is kept as, a direct post, a question and a document. A run of a step and a deleted comment get a rule of the test, because
// no rule holds the table of the runs, and the next event of a comment takes the key of the comment. The pass that another one was
// carried from gets one too, and moves to a hidden issue. An outsider gets the event that is hidden and the event of the direct post no
// longer, and the others without what they name, from a replay, on an open page and from frames that the server reads again. On the open
// page three events are hidden: the next one of a comment with the hidden key, that of the direct post, and an answer that is written
// once the message that it answers has that key, since the event of a reply takes the keys of that message. Three facts stay although
// their row is hidden: which event opened a question, that a comment was deleted, whose text is left out, and a carried pass while the
// outsider sees its words in the pass that it was carried from. Control: before the change the same outsider gets each event whole.
func TestAPageOfLiveEventsIsReadUnderTheRowRules(t *testing.T) {
	t.Parallel()
	open := func(t *testing.T, f *routedrives.SightFixture) eventSocket {
		t.Helper()
		server := httptest.NewServer(f.Rig.Handler)
		testcleanup.Add(t, server.Close)
		return openEventSocket(t, f, server, personReader(t, apitest.SightOutsider))
	}
	t.Run("a replay", func(t *testing.T) {
		t.Parallel()
		f, roles := sightFixtureBesideRequests(t)
		events := ruledEventsOf(t, f)
		after := apitest.EventHead(t, f.Rig.Database)
		events = plantRuled(t, f, events, 1000)
		before := open(t, f)
		testserver.SubscribeEvents(t, before.SocketClient, "events", &after)
		before.requireRuled(t, events, false)
		hideRuled(t, f, events)
		again := open(t, f)
		testserver.SubscribeEvents(t, again.SocketClient, "events", &after)
		again.requireRuled(t, events, true)
		roles.Require(t, "with row security on", store.RequestRole)
	})
	t.Run("an open page", func(t *testing.T) {
		t.Parallel()
		f, roles := sightFixtureBesideRequests(t)
		events := ruledEventsOf(t, f)
		moved := testserver.SeededID(t, f.Rig, "comment", "/api/v1/issues/"+f.Seen.Issue+"/comments", map[string]any{"body": "A remark that moves"})
		posted, _ := storedEventOf(t, f, "comment.created", moved)
		events[0] = ruledEvent{plantedEvent{name: "the next event of a comment", issue: f.Seen.Issue, kind: "comment.created", payload: posted},
			ruledRow{"comments", "project_key", moved, ""}, "", false}
		events[slices.IndexFunc(events, func(event ruledEvent) bool { return event.kind == "message.answered" })].text = ""
		page := open(t, f)
		testserver.SubscribeEvents(t, page.SocketClient, "events", nil)
		planted := plantRuled(t, f, events, 1000)
		page.requireRuled(t, planted, false)
		hideRuled(t, f, planted)
		page.requireRuled(t, plantRuled(t, f, events, 2000), true)
		roles.Require(t, "with row security on", store.RequestRole)
	})
	t.Run("frames that are read again", func(t *testing.T) {
		t.Parallel()
		f, roles := sightFixtureBesideRequests(t)
		events := ruledEventsOf(t, f)
		after := apitest.EventHead(t, f.Rig.Database)
		events = plantRuled(t, f, events, 1000)
		held := &testserver.HeldWrites{}
		server := httptest.NewUnstartedServer(f.Rig.Handler)
		server.Listener = held.Listen(server.Listener)
		server.Start()
		testcleanup.Add(t, server.Close)
		page := openEventSocket(t, f, server, personReader(t, apitest.SightOutsider))
		held.Hold(t)
		testserver.SendEventsSubscribe(t, page.SocketClient, "events", &after)
		apitest.WaitUntil(t, "the planted events behind the start of the page", func() bool {
			sockets := core.LiveSocketSetAllForTest(api.ServerLiveSocketsForTest(f.Rig.Served))
			return len(sockets) == 1 && held.Waiting.Load() > 0 && len(*core.LiveSocketStreamForTest(sockets[0])) == len(events)
		})
		hideRuled(t, f, events)
		changes := api.ServerSocketAccessForTest(f.Rig.Served)
		ended := changes.Epoch()
		changes.Invalidate()
		testwait.Receive(t, "the end of the access that the socket holds", ended)
		held.Release()
		testserver.EventsStart(t, page.SocketClient, "events")
		page.requireRuled(t, events, true)
		roles.Require(t, "with row security on", store.RequestRole)
	})
}

// TestAHiddenEventLeavesThePlaceOfAPageAsItIs plants a hidden event between two visible ones and a hidden one at the end of the log. An
// outsider's page starts where it asked, whole, also from the place of a hidden event, gets the visible events and goes on with the
// next one. Control: the member on the list gets the same starts, and every event.
func TestAHiddenEventLeavesThePlaceOfAPageAsItIs(t *testing.T) {
	t.Parallel()
	f, roles := sightFixtureBesideRequests(t)
	after := apitest.EventHead(t, f.Rig.Database)
	event := func(name, issue string) plantedEvent {
		return plantedEvent{name: name, issue: issue, kind: "references.published", payload: map[string]any{}}
	}
	planted := []plantedEvent{event("a visible event", f.Seen.Issue), event("a hidden event", f.Hidden.Issue), event("a second visible event", f.Seen.Issue), event("a hidden event at the end", f.Hidden.Issue)}
	plantEvents(t, f, planted)
	server := httptest.NewServer(f.Rig.Handler)
	testcleanup.Add(t, server.Close)
	type page struct {
		eventSocket
		want []int64
	}
	var pages []page
	for login, sees := range map[string]bool{apitest.SightOutsider: false, apitest.SightControl: true} {
		for from, since := range map[int]int64{0: after, 2: planted[1].id, 4: planted[3].id} {
			socket := openEventSocket(t, f, server, personReader(t, login))
			start := testserver.SubscribeEventsStart(t, socket.SocketClient, "events", &since)
			if start.Since != strconv.FormatInt(since, 10) || !start.ReplayComplete {
				t.Errorf("%s from event %d starts from %s, complete %t, want %d and complete", socket.reader, since, start.Since, start.ReplayComplete, since)
			}
			var want []int64
			for _, event := range planted[from:] {
				if sees || event.issue == f.Seen.Issue {
					want = append(want, event.id)
				}
			}
			pages = append(pages, page{socket, want})
		}
	}
	later := []plantedEvent{event("a later hidden event", f.Hidden.Issue), event("a later visible event", f.Seen.Issue)}
	for index := range later {
		later[index].seq = 2000 + index
	}
	plantEvents(t, f, later)
	for _, page := range pages {
		given := page.through(t, later[1])
		want := append(slices.Clone(page.want), later[1].id)
		if strings.Contains(page.reader, apitest.SightControl) {
			want = append(want, later[0].id)
		}
		if len(given) != len(want) || slices.ContainsFunc(want, func(id int64) bool { return !given[id] }) {
			t.Errorf("%s gives the events %v, want %v", page.reader, given, want)
		}
	}
	roles.Require(t, "with row security on", store.RequestRole)
}

func limitedMembersPages(t *testing.T, f *routedrives.SightFixture, logins ...string) (live, replayed map[string]eventSocket) {
	t.Helper()
	server := httptest.NewServer(f.Rig.Handler)
	testcleanup.Add(t, server.Close)
	live, replayed = map[string]eventSocket{}, map[string]eventSocket{}
	for _, login := range logins {
		live[login] = openEventSocket(t, f, server, personReader(t, login))
		replayed[login] = openEventSocket(t, f, server, personReader(t, login))
	}
	return live, replayed
}

// TestALimitedMembersPageKeepsTheEventsThatNoRowRuleGives plants an event that names repositories by their numbers alone, and the
// limited member's own mark on an agent that they don't see. The rows of both are for full members. The limited member still gets both
// from a replay and on an open page. Controls: somebody else's mark on an agent, hidden or not, reaches no page of theirs, nor does an
// event of the deployment.
func TestALimitedMembersPageKeepsTheEventsThatNoRowRuleGives(t *testing.T) {
	t.Parallel()
	f, roles := sightFixtureBesideRequests(t)
	const visible = "session-in-seen-0001"
	apitest.SeedSession(t, f.Rig.Database, visible, f.Seen.Key)
	apitest.SeedExec(t, f.Rig.Database, "make the visible agent their own", `update agent_sessions set person = $2 where id = $1`, visible, apitest.SightRestricted)
	mark := func(login, session string) map[string]any {
		return map[string]any{"session_id": session, "login": login}
	}
	events := []plantedEvent{
		{name: "a change of repositories", kind: "github_repository.invalidated", actor: map[string]any{"kind": "system", "id": "dispatch"},
			payload: map[string]any{"repository_ids": []int{1}, "every_repository": false}},
		{name: "their own mark", kind: model.UserAgentStateUpdatedEventType, payload: mark(apitest.SightRestricted, f.HiddenSession)},
		{name: "another person's mark", kind: model.UserAgentStateUpdatedEventType, payload: mark("alice", f.HiddenSession), closed: true},
		{name: "another person's mark on their own agent", kind: model.UserAgentStateUpdatedEventType, payload: mark("alice", visible), closed: true},
		{name: "a priority of the deployment", kind: model.PriorityUpdatedEventType, payload: map[string]any{}, closed: true},
		{name: "the last event", issue: f.Seen.Issue, kind: "references.published", payload: map[string]any{}},
	}
	lives, replays := limitedMembersPages(t, f, apitest.SightRestricted)
	live, replayed := lives[apitest.SightRestricted], replays[apitest.SightRestricted]
	after := testserver.SubscribeEvents(t, live.SocketClient, "events", nil)
	plantEvents(t, f, events)
	testserver.SubscribeEvents(t, replayed.SocketClient, "events", &after)
	for way, socket := range map[string]eventSocket{"an open page": live, "a replay": replayed} {
		given := socket.through(t, events[len(events)-1])
		for _, event := range events {
			if given[event.id] == event.closed {
				t.Errorf("%s gives a limited member %s: %t, want %t", way, event.name, given[event.id], !event.closed)
			}
		}
	}
	roles.Require(t, "with row security on", store.RequestRole)
}

// TestALimitedMembersPageNamesWhomTheEventListNames plants the event of a comment whose thread also holds a person whom nothing in the
// project names. An open page and a replay of a limited member leave that person out of thread_logins, as the list of the issue's events
// does. Control: a full member gets everybody from each of the three.
func TestALimitedMembersPageNamesWhomTheEventListNames(t *testing.T) {
	t.Parallel()
	const quiet = "quiet-subscriber@example.com"
	f, roles := sightFixtureBesideRequests(t)
	testserver.SeedMember(t, f.Rig.Database, f.Rig.Deps, quiet, "full", "")
	posted, _ := storedEventOf(t, f, "comment.created", f.Seen.Comment)
	posted["thread_logins"] = []string{apitest.SightRestricted, quiet}
	events := []plantedEvent{{name: "the event of a comment", issue: f.Seen.Issue, kind: "comment.created", payload: posted}}
	logins := map[string][]string{apitest.SightRestricted: {apitest.SightRestricted}, apitest.SightOutsider: {apitest.SightRestricted, quiet}}
	live, replayed := limitedMembersPages(t, f, apitest.SightRestricted, apitest.SightOutsider)
	after := apitest.EventHead(t, f.Rig.Database)
	for login := range logins {
		testserver.SubscribeEvents(t, live[login].SocketClient, "events", nil)
	}
	plantEvents(t, f, events)
	planted := events[0]
	for login, want := range logins {
		testserver.SubscribeEvents(t, replayed[login].SocketClient, "events", &after)
		_, listed := eventRows(t, f, "/api/v2/issues/"+f.Seen.Issue+"/events?ids="+strconv.FormatInt(planted.id, 10), personReader(t, login))
		for way, row := range map[string]string{
			"an open page": live[login].rowsThrough(t, planted)[planted.id], "a replay": replayed[login].rowsThrough(t, planted)[planted.id], "the list": listed[planted.id],
		} {
			var event struct {
				Payload struct {
					ThreadLogins []string `json:"thread_logins"`
				} `json:"payload"`
			}
			if err := json.Unmarshal([]byte(row), &event); err != nil {
				t.Fatalf("%s gives %s the event %q: %v", way, login, row, err)
			}
			if got := event.Payload.ThreadLogins; !slices.Equal(got, want) {
				t.Errorf("%s names %q to %s in thread_logins, want %q", way, got, login, want)
			}
		}
	}
	roles.Require(t, "with row security on", store.RequestRole)
}

// TestAPageWhoseRowsCannotBeReadEnds takes the right to read events from the role of requests under an open page of an outsider. The next
// event ends the page's view. Control: before that the page gets its event.
func TestAPageWhoseRowsCannotBeReadEnds(t *testing.T) {
	t.Parallel()
	f, _ := sightFixtureBesideRequests(t)
	server := httptest.NewServer(f.Rig.Handler)
	testcleanup.Add(t, server.Close)
	socket := openEventSocket(t, f, server, personReader(t, apitest.SightOutsider))
	testserver.SubscribeEvents(t, socket.SocketClient, "events", nil)
	apitest.RenameIssue(t, f.Rig.Handler, f.Seen.Issue, "Renamed while the page can read it")
	testserver.EventFeedEvent(t, socket.SocketClient, "events")
	apitest.SeedExec(t, f.Rig.Database, "take the events from the role of requests", `revoke select on public.events from `+store.RequestRole)
	apitest.RenameIssue(t, f.Rig.Handler, f.Seen.Issue, "Renamed while nobody can read it")
	if reason := socket.EndedAs(t, "events"); reason != apiaccess.LiveEndedBehindForTest {
		t.Errorf("the view ended as %q, want %q", reason, apiaccess.LiveEndedBehindForTest)
	}
}
