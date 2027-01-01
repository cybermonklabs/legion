//go:build testhooks

package issues_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

const controllerFeedReadDeadline = 20 * time.Second

type feedHolders struct {
	mu      sync.Mutex
	holders map[string]string
	reads   int
	fault   error
}

func (h *feedHolders) read(_ context.Context, project string) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.reads++
	if h.fault != nil {
		return "", h.fault
	}
	return h.holders[project], nil
}

func (h *feedHolders) set(project, session string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.holders[project] = session
}

func (h *feedHolders) fail(err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.fault = err
}

func (h *feedHolders) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.reads
}

type feedRow struct {
	ID      int64           `json:"id"`
	Type    string          `json:"type"`
	Project string          `json:"project"`
	Payload json.RawMessage `json:"payload"`
}

func newFeedReadRig(t *testing.T, holders *feedHolders) *testserver.ControllerAPIRig {
	t.Helper()
	return testserver.NewControllerAPIRig(t, testserver.TestServerOptions{IssuesTestOptions: apitest.IssuesTestOptions{
		ControllerFeedHolder: holders.read,
	}})
}

func seedControllerFeed(t *testing.T, rig *testserver.ControllerAPIRig, project string, textBytes int) (int64, []byte) {
	t.Helper()
	var id int64
	var stored []byte
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		with seq as (update projects set last_seq = last_seq + 1 where key = $1 returning last_seq)
		insert into events (project_key, seq, type, actor, payload, notify)
		select $1, seq.last_seq, 'controller.feed', '{"kind": "system", "id": "controller-feed"}'::jsonb,
			jsonb_build_object('project', $1::text,
				'write', jsonb_build_object('event_type', 'issue.updated', 'event_id', 1, 'actor', '{"kind": "system", "id": "controller-feed"}'::jsonb),
				'changes', '[]'::jsonb,
				'text', (select coalesce(string_agg(md5(n::text), '' order by n), '') from generate_series(1, $2::int / 32) n)),
			true
		from seq
		returning id, convert_to(payload::text, 'UTF8')`, project, textBytes).Scan(&id, &stored); err != nil {
		t.Fatalf("seed a controller feed of %d text bytes in %s: %v", textBytes, project, err)
	}
	return id, stored
}

func feedRows(t *testing.T, response *httptest.ResponseRecorder) []feedRow {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	return apitest.DecodeBody[core.LogPageForTest[feedRow]](t, response).Items
}

func rowIDs(rows []feedRow) []int64 {
	ids := []int64{}
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	return ids
}

func sameJSON(t *testing.T, left, right []byte) bool {
	t.Helper()
	var a, b any
	if err := json.Unmarshal(left, &a); err != nil {
		t.Fatalf("decode %d bytes: %v", len(left), err)
	}
	if err := json.Unmarshal(right, &b); err != nil {
		t.Fatalf("decode %d bytes: %v", len(right), err)
	}
	encodedA, _ := json.Marshal(a)
	encodedB, _ := json.Marshal(b)
	return bytes.Equal(encodedA, encodedB)
}

func TestTheControllerReadsItsFeedByItsIDAndNoOtherCallerDoes(t *testing.T) {
	t.Parallel()
	const first, replacement, outside, outsider = "ses_feed_ids_first", "ses_feed_ids_after", "ses_feed_ids_other", "bob@example.com"
	holders := &feedHolders{holders: map[string]string{apitest.BrokerTestProject: first, apitest.OtherControllerProject: outside}}
	rig := newFeedReadRig(t, holders)
	rig.SaySession("first", apitest.BrokerTestProject, first)
	rig.SaySession("successor", apitest.BrokerTestProject, replacement)
	rig.SaySession("other-project", apitest.OtherControllerProject, outside)
	rig.SaySession("wrong-project", apitest.OtherControllerProject, first)
	unbound := apitest.PersonScopedTokenAnswer(rig.Caller.Jkt)
	unbound.Session = outside
	rig.Broker.Says("unbound", unbound)
	apitest.SeedPeople(t, rig.Database, outsider)
	hidden := apitest.PersonScopedTokenAnswer(rig.Caller.Jkt)
	hidden.Person, hidden.Session = outsider, first
	rig.Broker.Says("hidden", hidden)
	apitest.SeedExec(t, rig.Database, "hide the feed's project from bob", `update projects set visibility = 'private' where key = $1`, apitest.BrokerTestProject)
	before := apitest.LastEventID(t, rig.Database)
	feed, stored := seedControllerFeed(t, rig, apitest.BrokerTestProject, 4096)
	unknown := apitest.LastEventID(t, rig.Database) + 1000
	read := func(token string, ids ...int64) *httptest.ResponseRecorder {
		t.Helper()
		list := ""
		for index, id := range ids {
			if index > 0 {
				list += ","
			}
			list += fmt.Sprint(id)
		}
		return rig.Send(t, token, http.MethodGet, "/api/v2/events?ids="+list, nil)
	}

	held := read("first", feed)
	rows := feedRows(t, held)
	if len(rows) != 1 || rows[0].ID != feed || rows[0].Type != "controller.feed" || rows[0].Project != apitest.BrokerTestProject || !sameJSON(t, rows[0].Payload, stored) {
		t.Fatalf("the holder read ids=%d as %+v, want the one controller.feed event with its stored payload", feed, rows)
	}
	if got := held.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("the holder's answer has Cache-Control %q, want no-store", got)
	}

	for _, token := range []string{"other-project", "wrong-project", "unbound", "hidden"} {
		present, absent := read(token, feed), read(token, unknown)
		if got := feedRows(t, present); len(got) != 0 {
			t.Errorf("%s read ids=%d as %v, want no item", token, feed, rowIDs(got))
		}
		if present.Body.String() != absent.Body.String() {
			t.Errorf("%s got %s for the feed and %s for an unknown id, want the same answer", token, present.Body, absent.Body)
		}
	}
	if t.Failed() {
		t.FailNow()
	}

	holders.fail(errors.New("injected role read failure"))
	if got := feedRows(t, read("first", feed)); len(got) != 0 {
		t.Fatalf("while the role read fails, the holder read %v, want no item", rowIDs(got))
	}
	holders.fail(nil)

	holders.set(apitest.BrokerTestProject, replacement)
	if got := feedRows(t, read("first", feed)); len(got) != 0 {
		t.Fatalf("the controller that lost the role read %v, want no item", rowIDs(got))
	}
	if got := rowIDs(feedRows(t, read("successor", feed))); !slices.Equal(got, []int64{feed}) {
		t.Fatalf("the new holder read %v, want [%d]", got, feed)
	}

	for _, target := range []string{fmt.Sprintf("/api/v2/events?after=%d", before), fmt.Sprintf("/api/v1/events/log?after=%d", before)} {
		response := rig.Send(t, "successor", http.MethodGet, target, nil)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
		}
		var listed []feedRow
		if target[:8] == "/api/v2/" {
			listed = apitest.DecodeBody[core.LogPageForTest[feedRow]](t, response).Items
		} else {
			listed = apitest.DecodeBody[[]feedRow](t, response)
		}
		if slices.Contains(rowIDs(listed), feed) {
			t.Fatalf("GET %s without ids gave the holder controller feed %d; the log leaves it out", target, feed)
		}
	}
}

func TestAReadByIDsReadsNoRoleUnlessOneIsAControllerFeed(t *testing.T) {
	t.Parallel()
	const first = "ses_feed_count_first"
	holders := &feedHolders{holders: map[string]string{apitest.BrokerTestProject: first}}
	rig := newFeedReadRig(t, holders)
	rig.SaySession("first", apitest.BrokerTestProject, first)
	issue := rig.Issue(t, apitest.BrokerTestProject, "An issue with ordinary events", nil)
	var ordinary int64
	if err := rig.Database.Pool.QueryRow(t.Context(), `select min(id) from events where issue_key = $1`, issue.Key).Scan(&ordinary); err != nil {
		t.Fatal(err)
	}
	feed, _ := seedControllerFeed(t, rig, apitest.BrokerTestProject, 1024)
	for _, row := range []struct {
		what  string
		ids   string
		want  []int64
		reads int
	}{
		{what: "an ordinary event alone", ids: fmt.Sprint(ordinary), want: []int64{ordinary}, reads: 0},
		{what: "an unknown id", ids: fmt.Sprint(feed + 1000), want: []int64{}, reads: 0},
		{what: "an ordinary event and the feed", ids: fmt.Sprintf("%d,%d", feed, ordinary), want: []int64{ordinary, feed}, reads: 1},
	} {
		reads := holders.count()
		got := rowIDs(feedRows(t, rig.Send(t, "first", http.MethodGet, "/api/v2/events?ids="+row.ids, nil)))
		if read := holders.count() - reads; !slices.Equal(got, row.want) || read != row.reads {
			t.Errorf("%s (ids=%s): items %v with %d role reads, want %v with %d", row.what, row.ids, got, read, row.want, row.reads)
		}
	}
	reads := holders.count()
	rig.Send(t, "first", http.MethodGet, "/api/v2/events", nil)
	rig.Send(t, "first", http.MethodGet, "/api/v1/events/log", nil)
	if read := holders.count() - reads; read != 0 {
		t.Errorf("the logs without ids read the role %d times, want 0", read)
	}
}

func TestTheControllerReadsAMultiMiBFeedInOneAnswerOverHTTP(t *testing.T) {
	t.Parallel()
	const first = "ses_feed_big_first"
	holders := &feedHolders{holders: map[string]string{apitest.BrokerTestProject: first}}
	rig := newFeedReadRig(t, holders)
	rig.SaySession("first", apitest.BrokerTestProject, first)
	server := httptest.NewServer(rig.Handler)
	t.Cleanup(server.Close)
	origin, err := url.Parse(apitest.TestServerURL)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: &http.Transport{DisableCompression: true}}
	for _, size := range []int{4 << 20, 16 << 20} {
		feed, stored := seedControllerFeed(t, rig, apitest.BrokerTestProject, size)
		path := fmt.Sprintf("/api/v2/events?ids=%d", feed)
		for _, compressed := range []bool{false, true} {
			signed := rig.Caller.Presenting(t, http.MethodGet, path, "first", nil)
			ctx, cancel := context.WithTimeout(t.Context(), controllerFeedReadDeadline)
			request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+path, nil)
			if err != nil {
				cancel()
				t.Fatal(err)
			}
			request.Host = origin.Host
			request.Header.Set("Authorization", signed.Header.Get("Authorization"))
			request.Header.Set("DPoP", signed.Header.Get("DPoP"))
			request.Header.Set("Accept-Encoding", map[bool]string{false: "identity", true: "gzip"}[compressed])
			started := time.Now()
			response, err := client.Do(request)
			if err != nil {
				cancel()
				t.Fatalf("%d MiB, gzip %v: %v", size>>20, compressed, err)
			}
			wire, err := io.ReadAll(response.Body)
			response.Body.Close()
			took := time.Since(started)
			cancel()
			if err != nil || response.StatusCode != http.StatusOK {
				t.Fatalf("%d MiB, gzip %v: status %d after %s, read error %v, body %.300s", size>>20, compressed, response.StatusCode, took, err, wire)
			}
			body := wire
			if gotGzip := response.Header.Get("Content-Encoding") == "gzip"; gotGzip != compressed {
				t.Fatalf("%d MiB, gzip %v: Content-Encoding %q", size>>20, compressed, response.Header.Get("Content-Encoding"))
			}
			if compressed {
				reader, err := gzip.NewReader(bytes.NewReader(wire))
				if err != nil {
					t.Fatal(err)
				}
				if body, err = io.ReadAll(reader); err != nil {
					t.Fatal(err)
				}
			}
			var page core.LogPageForTest[feedRow]
			if err := json.Unmarshal(body, &page); err != nil {
				t.Fatalf("%d MiB, gzip %v: decode %d bytes: %v", size>>20, compressed, len(body), err)
			}
			if len(page.Items) != 1 || page.Items[0].ID != feed || !sameJSON(t, page.Items[0].Payload, stored) {
				t.Fatalf("%d MiB, gzip %v: %d items, want the one feed %d with its %d stored bytes", size>>20, compressed, len(page.Items), feed, len(stored))
			}
			t.Logf("%d MiB of feed text (%d stored payload bytes), gzip %v: one answer of %d bytes on the wire, %d decoded, in %s (deadline %s)",
				size>>20, len(stored), compressed, len(wire), len(body), took, controllerFeedReadDeadline)
			if took > controllerFeedReadDeadline/4 {
				t.Errorf("%d MiB, gzip %v took %s, more than a quarter of the %s deadline", size>>20, compressed, took, controllerFeedReadDeadline)
			}
		}
	}
}
