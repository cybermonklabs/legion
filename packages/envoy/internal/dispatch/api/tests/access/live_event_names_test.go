//go:build testhooks

package access_test

import (
	"math"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type eventSocket struct {
	*testserver.SocketClient
	reader string
	person bool
}

func plantSocketEvents(t *testing.T, f *testserver.SightFixture) (planted []namingEvent, after int64) {
	t.Helper()
	planted, after = plantNamingEvents(t, f)
	apitest.SeedExec(t, f.Rig.Database, "tie the visible agent to a person of no hidden project", `
		insert into session_owners (session_id, login) select session_id, $1 from session_projects where project_key = $2
	`, apitest.SightOutsider, f.Seen.Key)
	return planted, after
}

func openEventSocket(t *testing.T, f *testserver.SightFixture, server *httptest.Server, reader eventReader) eventSocket {
	t.Helper()
	header := reader.request("/ws/live").Header
	client := testserver.OpenLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=dev", header)
	return eventSocket{client.ServedBy(f.Rig.Database).Read(), "the socket of " + reader.name, reader.marks != ""}
}

func (socket eventSocket) next(t *testing.T, event namingEvent) string {
	t.Helper()
	frame := testserver.EventFeedEvent(t, socket.SocketClient, "events")
	if id := strconv.FormatInt(event.id, 10); frame.ID != id {
		t.Fatalf("%s gives event %s in place of %s, event %s", socket.reader, frame.ID, event.name, id)
	}
	return string(frame.Event)
}

// TestAnOpenSocketNamesNothingOfAHiddenProject reads the planted events of TestEventListsNameNothingOfAHiddenProject from an open
// socket, as a page gets them. An outsider gets each event without what it holds of the hidden project, and so does an agent whose
// token names only another project, though its person is on the list. What the event says of the visible project stays, and so do its
// authors. An agent gets no answer of the conversation with the visible agent, which acts for another person, before and after.
// Controls: the member on the list and an agent of theirs on the project get each event whole, and so do the others once the
// project is public.
func TestAnOpenSocketNamesNothingOfAHiddenProject(t *testing.T) {
	t.Parallel()
	f := testserver.NewSightFixture(t)
	planted, after := plantSocketEvents(t, f)
	server := httptest.NewServer(f.Rig.Handler)
	testcleanup.Add(t, server.Close)
	require := func(reader eventReader, sees bool) {
		t.Helper()
		socket := openEventSocket(t, f, server, reader)
		testserver.SubscribeEvents(t, socket.SocketClient, "events", &after)
		for _, event := range planted {
			if event.direct && !socket.person {
				continue
			}
			event.check(t, socket.reader, socket.next(t, event), sees)
		}
	}
	unseen := []eventReader{personReader(t, apitest.SightOutsider), agentReader(t, f, f.Seen.Key), tokenReader(t, f, apitest.LiveNamedToken, f.Seen.Key)}
	for _, reader := range unseen {
		require(reader, false)
	}
	require(personReader(t, apitest.SightControl), true)
	require(agentReader(t, f, f.Hidden.Key), true)
	require(tokenReader(t, f, apitest.LiveNamedToken, f.Hidden.Key), true)
	f.HiddenNoLonger(t)
	for _, reader := range unseen {
		require(reader, true)
	}
}

// TestAnEventThatASocketReadsAgainNamesNothingOfAHiddenProject holds a socket's writes until the planted events of
// TestEventListsNameNothingOfAHiddenProject wait behind the start of the page, and ends the access that the socket holds, so that the
// server reads each waiting event again. An outsider gets each without what it holds of the hidden project. Control: the member on the
// list gets each whole.
func TestAnEventThatASocketReadsAgainNamesNothingOfAHiddenProject(t *testing.T) {
	t.Parallel()
	for login, sees := range map[string]bool{apitest.SightOutsider: false, apitest.SightControl: true} {
		t.Run(login, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewSightFixture(t)
			planted, after := plantSocketEvents(t, f)
			held := &testserver.HeldWrites{}
			server := httptest.NewUnstartedServer(f.Rig.Handler)
			server.Listener = held.Listen(server.Listener)
			server.Start()
			testcleanup.Add(t, server.Close)
			socket := openEventSocket(t, f, server, personReader(t, login))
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
				event.check(t, socket.reader, socket.next(t, event), sees)
			}
		})
	}
}

// TestAFailedQuestionHidesWhatItAskedAboutAndTheEventGoesOut fails one of the questions that a page asks about what its events name. The
// member on the list, who may read all of it, gets every planted event, without what the failed question asked about and with what
// another question did.
func TestAFailedQuestionHidesWhatItAskedAboutAndTheEventGoesOut(t *testing.T) {
	t.Parallel()
	const follower, result, words = "a new follower", "a result of a hidden issue", "an answer to a message to a hidden agent"
	for name, tc := range map[string]struct {
		statement string
		hides     []string
	}{
		"about agents":            {access.RosterSessionsSQL, []string{follower}},
		"about check results":     {"select r.id::text, r.role from check_results r", []string{result}},
		"about answered messages": {"select m.id::text from messages m where m.id = any", []string{words}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			failing := &apitest.FailingStatement{Marker: tc.statement, Passes: math.MaxInt32}
			f := testserver.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true, Tracer: failing}), nil)
			planted, after := plantSocketEvents(t, f)
			server := httptest.NewServer(f.Rig.Handler)
			testcleanup.Add(t, server.Close)
			socket := openEventSocket(t, f, server, personReader(t, apitest.SightControl))
			failing.Passes = 0
			testserver.SubscribeEvents(t, socket.SocketClient, "events", &after)
			for _, event := range planted {
				row := socket.next(t, event)
				if slices.Contains([]string{follower, result, words}, event.name) {
					event.check(t, socket.reader+" while the question "+name+" fails", row, !slices.Contains(tc.hides, event.name))
				}
			}
			if failing.Failed.Load() == 0 {
				t.Errorf("no question %s failed", name)
			}
		})
	}
}
