//go:build testhooks

package access_test

import (
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestAnOpenSocketNamesNothingOfAHiddenProject reads the planted events of TestEventListsNameNothingOfAHiddenProject from an open
// socket, as a page gets them. An outsider gets each event without what it holds of the hidden project, and so does an agent whose
// token names only another project, though its person is on the list. What the event says of the visible project stays, and so do its
// authors. Controls: the member on the list and an agent of theirs on the project get each event whole, and so do the others once the
// project is public.
func TestAnOpenSocketNamesNothingOfAHiddenProject(t *testing.T) {
	t.Parallel()
	f := testserver.NewSightFixture(t)
	planted, after := plantNamingEvents(t, f)
	server := httptest.NewServer(f.Rig.Handler)
	testcleanup.Add(t, server.Close)
	require := func(reader eventReader, sees bool) {
		t.Helper()
		header := reader.request(core.LiveSocketPatternForTest).Header
		client := testserver.OpenLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+core.LiveSocketPatternForTest, header).
			ServedBy(f.Rig.Database).Read()
		testserver.SubscribeEvents(t, client, "events", &after)
		for _, event := range planted {
			frame := testserver.EventFeedEvent(t, client, "events")
			if id := strconv.FormatInt(event.id, 10); frame.ID != id {
				t.Fatalf("the socket of %s gives event %s in place of %s, event %s", reader.name, frame.ID, event.name, id)
			}
			event.check(t, "the socket of "+reader.name, string(frame.Event), sees)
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
