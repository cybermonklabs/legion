//go:build testhooks

package sight_test

import (
	"encoding/json"
	"math"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type eventSocket struct {
	*testserver.SocketClient
	reader string
}

func openEventSocket(t *testing.T, f *routedrives.SightFixture, server *httptest.Server, reader eventReader) eventSocket {
	t.Helper()
	header := reader.request("/ws/live").Header
	client := testserver.OpenLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=dev", header)
	return eventSocket{client.ServedBy(f.Rig.Database).Read(), "the socket of " + reader.name}
}

func (socket eventSocket) next(t *testing.T, event namingEvent) string {
	t.Helper()
	frame := testserver.EventFeedEvent(t, socket.SocketClient, "events")
	if id := strconv.FormatInt(event.id, 10); frame.ID != id {
		t.Fatalf("%s gives event %s in place of %s, event %s", socket.reader, frame.ID, event.name, id)
	}
	return string(frame.Event)
}

func (socket eventSocket) through(t *testing.T, last plantedEvent) map[int64]bool {
	t.Helper()
	given := map[int64]bool{}
	for id := range socket.rowsThrough(t, last) {
		given[id] = true
	}
	return given
}

func (socket eventSocket) rowsThrough(t *testing.T, last plantedEvent) map[int64]string {
	t.Helper()
	rows := map[int64]string{}
	for rows[last.id] == "" {
		frame := testserver.EventFeedEvent(t, socket.SocketClient, "events")
		id, err := strconv.ParseInt(frame.ID, 10, 64)
		if err != nil {
			t.Fatalf("%s gives an event with the id %q: %v", socket.reader, frame.ID, err)
		}
		rows[id] = string(frame.Event)
	}
	return rows
}

// TestAnOpenSocketNamesNothingOfAHiddenProject reads the planted events of TestEventListsNameNothingOfAHiddenProject from an open
// socket, as a page gets them. An outsider gets each event without what it holds of the hidden project, and so do a limited member of the
// visible project and an agent whose token names only another project, though its person is on the list. What the event says of the
// visible project stays, and so do its authors. The event of a step that a writer of the hidden project recorded reaches none of them. A
// limited member, and an agent whose token lacks its person's scope, get no answer of the conversation with the visible agent, which acts
// for another person. Controls: the member on the list and an agent of theirs on the project get each event whole but the title of a
// delivery to a role, which nobody gets while a project is private, and the full members get each whole once the project is public.
func TestAnOpenSocketNamesNothingOfAHiddenProject(t *testing.T) {
	t.Parallel()
	f := routedrives.NewSightFixture(t)
	planted, after := plantNamingEvents(t, f)
	server := httptest.NewServer(f.Rig.Handler)
	testcleanup.Add(t, server.Close)
	public := false
	require := func(reader eventReader, sees bool) {
		t.Helper()
		socket := openEventSocket(t, f, server, reader)
		testserver.SubscribeEvents(t, socket.SocketClient, "events", &after)
		for _, event := range planted {
			if sees := public || sees && !event.forNobody; reader.gets(event.plantedEvent, sees) {
				event.check(t, socket.reader, socket.next(t, event), sees)
			}
		}
	}
	unseen := []eventReader{personReader(t, apitest.SightOutsider), agentReader(t, f, f.Seen.Key), tokenReader(t, f, apitest.LiveNamedToken, f.Seen.Key)}
	for _, reader := range unseen {
		require(reader, false)
	}
	require(personReader(t, apitest.SightRestricted), false)
	require(personReader(t, apitest.SightControl), true)
	require(agentReader(t, f, f.Hidden.Key), true)
	require(tokenReader(t, f, apitest.LiveNamedToken, f.Hidden.Key), true)
	f.HiddenNoLonger(t)
	public = true
	for _, reader := range unseen {
		require(reader, true)
	}
}

// TestAnEventWrittenUnderAnOpenSocketNamesNothingOfAHiddenProject has the pages of an outsider, of a limited member and of the member on
// the list open before the events of TestEventListsNameNothingOfAHiddenProject are planted, so that each socket gets every event as it
// happens and replays none. A planted row wakes the event relay as a real write does, by the server's read of the log (events.LogWaker).
func TestAnEventWrittenUnderAnOpenSocketNamesNothingOfAHiddenProject(t *testing.T) {
	t.Parallel()
	f := routedrives.NewSightFixture(t)
	rows := namingEventsOf(t, f)
	server := httptest.NewServer(f.Rig.Handler)
	testcleanup.Add(t, server.Close)
	readers := []struct {
		eventReader
		sees bool
	}{{personReader(t, apitest.SightOutsider), false}, {personReader(t, apitest.SightRestricted), false}, {personReader(t, apitest.SightControl), true}}
	sockets := make([]eventSocket, len(readers))
	for index, reader := range readers {
		sockets[index] = openEventSocket(t, f, server, reader.eventReader)
		testserver.SubscribeEvents(t, sockets[index].SocketClient, "events", nil)
	}
	plantNamingRows(t, f, rows)
	for index, reader := range readers {
		for _, event := range rows {
			if reader.gets(event.plantedEvent, reader.sees) {
				event.check(t, sockets[index].reader, sockets[index].next(t, event), reader.sees && !event.forNobody)
			}
		}
	}
}

// TestAnEventThatASocketReadsAgainNamesNothingOfAHiddenProject holds a socket's writes until the planted events of
// TestEventListsNameNothingOfAHiddenProject wait behind the start of the page, and ends the access that the socket holds, so that the
// server reads each waiting event again. An outsider and a limited member get each without what it holds of the hidden project. Control:
// the member on the list gets each whole but the title of a delivery to a role.
func TestAnEventThatASocketReadsAgainNamesNothingOfAHiddenProject(t *testing.T) {
	t.Parallel()
	for login, sees := range map[string]bool{apitest.SightOutsider: false, apitest.SightRestricted: false, apitest.SightControl: true} {
		t.Run(login, func(t *testing.T) {
			t.Parallel()
			f, reader := routedrives.NewSightFixture(t), personReader(t, login)
			planted, after := plantNamingEvents(t, f)
			planted = slices.DeleteFunc(planted, func(event namingEvent) bool { return !reader.gets(event.plantedEvent, sees) })
			held := &testserver.HeldWrites{}
			server := httptest.NewUnstartedServer(f.Rig.Handler)
			server.Listener = held.Listen(server.Listener)
			server.Start()
			testcleanup.Add(t, server.Close)
			socket := openEventSocket(t, f, server, reader)
			held.Hold(t)
			testserver.SendEventsSubscribe(t, socket.SocketClient, "events", &after)
			apitest.WaitUntil(t, "the planted events behind the start of the page", func() bool {
				open := core.LiveSocketSetAllForTest(api.ServerLiveSocketsForTest(f.Rig.Served))
				return len(open) == 1 && held.Waiting.Load() > 0 && len(*core.LiveSocketStreamForTest(open[0])) == len(planted)
			})
			changes := api.ServerSocketAccessForTest(f.Rig.Served)
			ended := changes.Epoch()
			changes.Invalidate()
			testwait.Receive(t, "the end of the access that the socket holds", ended)
			held.Release()
			testserver.EventsStart(t, socket.SocketClient, "events")
			for _, event := range planted {
				event.check(t, socket.reader, socket.next(t, event), sees && !event.forNobody)
			}
		})
	}
}

// TestAFailedQuestionHidesWhatItAskedAboutAndTheEventGoesOut fails one of the questions that a page asks about what its events name. The
// member on the list, who may read all of it, gets every planted event, without what the failed question asked about and with what
// another question did, and the server's log warns of it.
func TestAFailedQuestionHidesWhatItAskedAboutAndTheEventGoesOut(t *testing.T) {
	t.Parallel()
	const follower, result, words, question = "a new follower", "a result of a hidden issue", "an answer to a message to a hidden agent", "a question on a hidden document"
	for name, tc := range map[string]struct {
		statement string
		hides     []string
	}{
		"about agents":            {access.RosterSessionsSQL, []string{follower}},
		"about check results":     {"select r.id::text, r.role from check_results r", []string{result}},
		"about answered messages": {"select c.id::text from comments c where c.id = any", []string{words}},
		"about cited items":       {"select d.id::text from artifacts d where d.id = any", []string{question}},
		"about pull requests":     {"with recursive repository_identities as materialized", []string{hiddenMerge}},
		"about runs of a step":    {"select t.to_id, n.id, n.attributes, n.made_by", nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			failing := &apitest.FailingStatement{Marker: tc.statement, Passes: math.MaxInt32}
			logged, logger := apitest.ServerLog()
			f := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true, Tracer: failing, Logger: logger}), nil)
			planted, after := plantNamingEvents(t, f)
			server := httptest.NewServer(f.Rig.Handler)
			testcleanup.Add(t, server.Close)
			socket := openEventSocket(t, f, server, personReader(t, apitest.SightControl))
			failing.Passes = 0
			testserver.SubscribeEvents(t, socket.SocketClient, "events", &after)
			for _, event := range planted {
				row := socket.next(t, event)
				if slices.Contains([]string{follower, result, words, question, hiddenMerge}, event.name) {
					event.check(t, socket.reader+" while the question "+name+" fails", row, !slices.Contains(tc.hides, event.name))
				}
			}
			if failing.Failed.Load() == 0 {
				t.Errorf("no question %s failed", name)
			}
			if lines := logged.String(); !strings.Contains(lines, "level=WARN") || !strings.Contains(lines, "live events leave out agents, check results, answered messages, cited items or pull requests") {
				t.Errorf("the server's log does not warn that the question %s failed: %s", name, lines)
			}
		})
	}
}

// TestAPullRequestsEventsNameItAloneToWhoMaySeeItInEachStateOfRowSecurity plants the merge and the readiness of two pull requests of a
// visible issue, one of which an issue of a hidden project links too. In each state of row security, each reader gets all four events
// from the issue's two lists, from the general list and from a page. An outsider, an agent on the visible project and a person who is
// a limited member from the second state on get the two of the linked pull request with an empty payload. Controls: they get the two of
// the other whole, and the member on the hidden project's list and an agent of theirs on it get all four whole.
func TestAPullRequestsEventsNameItAloneToWhoMaySeeItInEachStateOfRowSecurity(t *testing.T) {
	t.Parallel()
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	f := routedrives.NewSightFixtureServing(t, testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest))
	rows, after := pullRequestEventsOf(t, f), apitest.EventHead(t, f.Rig.Database)
	plantNamingRows(t, f, rows)
	apitest.SeedExec(t, f.Rig.Database, "count the planted events", `update issues set last_seq = 2000 where key = $1`, f.Seen.Issue)
	server := httptest.NewServer(f.Rig.Handler)
	testcleanup.Add(t, server.Close)
	lists := []string{
		"/api/v1/issues/" + f.Seen.Issue + "/events?after=999", "/api/v2/issues/" + f.Seen.Issue + "/events?after=999",
		"/api/v2/events?after=" + strconv.FormatInt(after, 10),
	}
	member := func(kind, project string) func() {
		return func() { testserver.SeedMember(t, f.Rig.Database, f.Rig.Deps, apitest.SightRestricted, kind, project) }
	}
	member("full", "")()
	testserver.InEachRowSecurityState(t, f.Rig.Database, &roles, member("restricted", f.Seen.Key), func(state testserver.RowSecurityState) {
		for _, reader := range []struct {
			eventReader
			sees bool
		}{
			{personReader(t, apitest.SightOutsider), false}, {personReader(t, apitest.SightRestricted), false}, {agentReader(t, f, f.Seen.Key), false},
			{personReader(t, apitest.SightControl), true}, {agentReader(t, f, f.Hidden.Key), true},
		} {
			for _, path := range lists {
				if state.Policies && reader.name == apitest.SightRestricted && strings.HasPrefix(path, "/api/v2/events") {
					continue
				}
				_, got := eventRows(t, f, path, reader.eventReader)
				for _, event := range rows {
					event.check(t, path+" as "+reader.name+" while "+state.Name, got[event.id], reader.sees)
				}
			}
			socket := openEventSocket(t, f, server, reader.eventReader)
			testserver.SubscribeEvents(t, socket.SocketClient, "events", &after)
			for _, event := range rows {
				event.check(t, socket.reader+" while "+state.Name, socket.next(t, event), reader.sees)
			}
		}
	})
}

// TestAHiddenEventDoesNotMakeAPageReadItsReaderAgain counts how often a page of an agent's socket reads which projects the agent sees.
// An event that the agent does not get adds no such read, though it can name another issue. Control: one that the agent gets adds one.
func TestAHiddenEventDoesNotMakeAPageReadItsReaderAgain(t *testing.T) {
	t.Parallel()
	reads := func(t *testing.T, issueOf func(*routedrives.SightFixture) string) (count int) {
		t.Helper()
		statements := &apitest.PoolStatements{}
		f := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t,
			testserver.TestServerOptions{TestHooks: true, Tracer: statements, LiveSocketClock: clocktest.Held()}), nil)
		var planted []plantedEvent
		if issueOf != nil {
			planted = append(planted, plantedEvent{name: "an event that can name another issue", issue: issueOf(f), kind: "issue.updated", payload: map[string]any{}})
		}
		planted = append(planted, plantedEvent{name: "an event that names none", issue: f.Seen.Issue, kind: "references.published", payload: map[string]any{}})
		after := apitest.EventHead(t, f.Rig.Database)
		plantEvents(t, f, planted)
		server := httptest.NewServer(f.Rig.Handler)
		testcleanup.Add(t, server.Close)
		socket := openEventSocket(t, f, server, agentReader(t, f, f.Seen.Key))
		from, last := statements.Count(), strconv.FormatInt(planted[len(planted)-1].id, 10)
		testserver.SubscribeEvents(t, socket.SocketClient, "events", &after)
		for testserver.EventFeedEvent(t, socket.SocketClient, "events").ID != last {
			continue
		}
		for _, statement := range statements.Since(from) {
			if strings.Contains(statement.Sql, "VisibleProjectsSQL") {
				count++
			}
		}
		return count
	}
	alone := reads(t, nil)
	if hidden := reads(t, func(f *routedrives.SightFixture) string { return f.Hidden.Issue }); hidden != alone {
		t.Errorf("a page with a hidden event read its reader %d times, want %d, as often as without it", hidden, alone)
	}
	if shown := reads(t, func(f *routedrives.SightFixture) string { return f.Seen.Issue }); shown != alone+1 {
		t.Errorf("a page with a visible event of the same kind read its reader %d times, want %d", shown, alone+1)
	}
}

// TestAnAnswerInADirectConversationHidesTheTextThatItRepeats cuts an event of each form that a direct conversation's answer takes for
// a reader who may read one post. The text of any other post goes. A comment answers the post that its field answers names, and the first
// post of its thread where that field names none. Controls: the answer to the post that the reader may read keeps its text, and so does a
// comment of a document.
func TestAnAnswerInADirectConversationHidesTheTextThatItRepeats(t *testing.T) {
	t.Parallel()
	const readable, other = "00000000-0000-4000-8000-000000000001", "00000000-0000-4000-8000-000000000002"
	document := "00000000-0000-4000-8000-000000000003"
	names := core.EventNames{Answered: map[string]bool{readable: true}}
	for name, tc := range map[string]struct {
		kind, names string
		artifact    *string
		keeps       bool
	}{
		"a message that answers a readable one":                          {"message.answered", `"in_reply_to":"` + readable + `"`, nil, true},
		"a message that answers another":                                 {"message.answered", `"in_reply_to":"` + other + `"`, nil, false},
		"a direct comment that answers a readable one":                   {"comment.created", `"reply_to":"` + other + `","answers":"` + readable + `"`, nil, true},
		"a direct comment that answers another under a readable one":     {"comment.created", `"reply_to":"` + readable + `","answers":"` + other + `"`, nil, false},
		"a direct comment that names a readable first post alone":        {"comment.created", `"reply_to":"` + readable + `","answers":null`, nil, true},
		"a direct comment that names a first post it may not read alone": {"comment.edited", `"reply_to":"` + other + `"`, nil, false},
		"a comment of a document":                                        {"comment.created", `"reply_to":"` + other + `"`, &document, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			event := model.Event{Type: tc.kind, ArtifactID: tc.artifact, Payload: json.RawMessage(
				`{"body":"An answer",` + tc.names + `,"reply_body":"The words","reply_block":{"text":"The words"}}`)}
			if _, err := (&core.Server{}).ProjectEventRelationships(t.Context(), &event, model.Viewer{Open: true, AnyPrivate: true}, func() bool { return false }, names); err != nil {
				t.Fatal(err)
			}
			if payload := string(event.Payload.(json.RawMessage)); strings.Contains(payload, "The words") != tc.keeps || !strings.Contains(payload, "An answer") {
				t.Errorf("the event holds %s, want the repeated text in it: %t", payload, tc.keeps)
			}
		})
	}
}

// TestARunsAttemptIsThePlaceThatItsReaderCounts cuts the event of a run whose stored attempt is 3. Its reader gets the place that was
// counted for them, and 1 where none was. Controls: a reader of every project gets the stored attempt, and so does everyone in an event of
// another kind.
func TestARunsAttemptIsThePlaceThatItsReaderCounts(t *testing.T) {
	t.Parallel()
	const run = "00000000-0000-4000-8000-000000000001"
	counted := core.EventNames{Attempts: map[string]int{run: 2}}
	for name, tc := range map[string]struct {
		kind             string
		names            core.EventNames
		seesEveryProject bool
		want             string
	}{
		"counted":                         {model.StepRecordedEventType, counted, false, `"attempt":2`},
		"not counted":                     {model.StepRecordedEventType, core.EventNames{}, false, `"attempt":1`},
		"to a reader of every project":    {model.StepRecordedEventType, counted, true, `"attempt":3`},
		"an event of a mention's attempt": {"comment.delivery", counted, false, `"attempt":3`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			event := model.Event{Type: tc.kind, Payload: json.RawMessage(`{"id":"` + run + `","attempt":3}`)}
			if _, err := (&core.Server{}).ProjectEventRelationships(t.Context(), &event, model.Viewer{Open: true, AnyPrivate: true}, func() bool { return tc.seesEveryProject }, tc.names); err != nil {
				t.Fatal(err)
			}
			if payload := string(event.Payload.(json.RawMessage)); !strings.Contains(payload, tc.want) {
				t.Errorf("the event holds %s, want %s", payload, tc.want)
			}
		})
	}
}
