package api

import (
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storedrowstest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// testStoredRowsSocketEvents compares what the events view of GET /ws/live sends with what each reader who signs in gets.
// The ledger of the access cases switches it: while the socket's row there says leaks, the socket sends every event to
// everybody, and TestTheAccessCasesReadAsTheLedgerSays asks for another verdict once it no longer does.
func testStoredRowsSocketEvents(t *testing.T, f *storedRowsFixture) {
	ledger, err := os.ReadFile(accessCaseLedger)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(ledger), "\n"+accessCaseLiveSocketRow().key()+"\t"+string(accessCaseLeaks)+"\t") {
		t.Skip("the ledger of the access cases says that GET /ws/live leaks")
	}
	first, _ := f.eventLogBounds(t)
	server := httptest.NewServer(f.drive.rig.handler)
	testcleanup.Add(t, server.Close)
	address := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/live?" + url.Values{contracts.LiveSocketWebBuildParam: {"dev"}}.Encode()
	ends := map[string]int64{
		storedrowstest.Hidden: seedEvents(t, f.drive.raw, "HUSH-1", 1, 0),
		storedrowstest.Open:   seedEvents(t, f.drive.raw, storedrowstest.OpenIssue, 1, 0),
	}
	for reader, login := range storedRowsLogins {
		end := ends[storedrowstest.Open]
		if !f.sees(reader, storedrowstest.Open) {
			end = ends[storedrowstest.Hidden]
		}
		client := openLiveSocketAt(t, gws.DefaultDialer, address, asUser(login)).servedBy(f.drive.raw).read()
		since := first - 1
		if start := subscribeEventsStart(t, client, "events", &since); !start.ReplayComplete {
			t.Fatalf("the replay of %s skips events: %+v", reader, start)
		}
		var replayed []json.RawMessage
		for {
			frame, event := nextEvent(t, client, "events")
			if event.ID >= end {
				break
			}
			replayed = append(replayed, json.RawMessage(frame.Event))
		}
		body, err := json.Marshal(replayed)
		if err != nil {
			t.Fatal(err)
		}
		requireStoredRowsEvents(t, f, "the live event feed", reader, string(body))
		requireNamedBeside(t, f, "the live event feed", model.CheckStateChangedEventType, reader, string(body))
	}
}
