package api

import (
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storedrowstest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// testStoredRowsSocketEvents compares what the events view of GET /ws/live sends each reader who signs in with what that
// reader gets: in the replay of the log, and of the same events when they are written while the view is open.
func testStoredRowsSocketEvents(t *testing.T, f *storedRowsFixture) {
	first, last := f.eventLogBounds(t)
	server := httptest.NewServer(f.drive.rig.handler)
	testcleanup.Add(t, server.Close)
	address := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/live?" + url.Values{contracts.LiveSocketWebBuildParam: {"dev"}}.Encode()
	t.Cleanup(func() {
		seedExec(t, f.drive.raw, "take the events of this part out of the log", `delete from events where id > $1`, last)
	})
	ends := func() map[string]int64 {
		return map[string]int64{
			storedrowstest.Hidden: seedEvents(t, f.drive.raw, "HUSH-1", 1, 0),
			storedrowstest.Open:   seedEvents(t, f.drive.raw, storedrowstest.OpenIssue, 1, 0),
		}
	}
	clients := map[storedrowstest.Reader]*socketClient{}
	check := func(where string, ends map[string]int64) {
		for reader, client := range clients {
			end := ends[storedrowstest.Open]
			if !f.sees(reader, storedrowstest.Open) {
				end = ends[storedrowstest.Hidden]
			}
			var sent []json.RawMessage
			for {
				frame, event := nextEvent(t, client, "events")
				if event.ID == end {
					break
				}
				sent = append(sent, json.RawMessage(frame.Event))
			}
			body, err := json.Marshal(sent)
			if err != nil {
				t.Fatal(err)
			}
			requireStoredRowsEvents(t, f, where, reader, string(body))
			requireNamedBeside(t, f, where, model.CheckStateChangedEventType, reader, string(body))
		}
	}
	replayed := ends()
	for reader, login := range storedRowsLogins {
		client := openLiveSocketAt(t, gws.DefaultDialer, address, asUser(login)).servedBy(f.drive.raw).read()
		since := first - 1
		if start := subscribeEventsStart(t, client, "events", &since); !start.ReplayComplete {
			t.Fatalf("the replay of %s skips events: %+v", reader, start)
		}
		clients[reader] = client
	}
	check("the replay of the live event feed", replayed)

	seedExec(t, f.drive.raw, "write the events of the world again", `
		insert into events (issue_key, project_key, seq, type, actor, payload, notify)
		select e.issue_key, e.project_key, row_number() over (partition by e.issue_key, e.project_key order by e.id)
				+ (select max(held.seq) from events held where held.issue_key = e.issue_key or held.project_key = e.project_key),
			e.type, e.actor, e.payload, false
		from events e where e.id between $1 and $2 and e.type = any($3) order by e.id`,
		first, last, append([]string{model.CheckStateChangedEventType}, storedrowstest.CopiedEventTypes...))
	seedExec(t, f.drive.raw, "move the sequence of the issues", `update issues i set last_seq = (select max(e.seq) from events e where e.issue_key = i.key)
		where exists (select from events e where e.issue_key = i.key and e.seq > i.last_seq)`)
	check("the live event feed", ends())
}
