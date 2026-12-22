package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/listseed"
	"github.com/sjawhar/envoy/listenerwire"
)

// TestTheRosterFrontPadsTheListenersAnswerAndPassesTheRest stands the front before a listener
// stand-in that answers the captured fixture (testdata/rosterfront/sessions.json, the stack's own
// listener's answer). Through the front, GET /v1/sessions answers the listener's three sessions as
// the listener wrote them, then synthetic ones named as the list seed names its sessions
// (listseed.SessionID, from 0 onward) up to the pad: each a copy of a fixture row under its own id
// (its directory, title, topics and tmux window renamed with it) and a last_seen of its own, within
// one heartbeat cycle of as far behind now as its row was behind the newest, so an unresponsive
// row stays unresponsive. The listener got the request's query and bearer. Every other request -
// a registration, with its body - passes through, and so does a listener's refusal, a refill's
// 503 with its Retry-After. A pad at or below the listener's own count adds nothing.
//
//nolint:paralleltest // it runs a server (httptest.NewServer) that stands for the listener.
func TestTheRosterFrontPadsTheListenersAnswerAndPassesTheRest(t *testing.T) {
	var fixture []listenerwire.SessionInfo
	if err := json.Unmarshal(rosterFrontFixture, &fixture); err != nil {
		t.Fatal(err)
	}
	states := map[listenerwire.SessionState]bool{}
	tmux := false
	for _, row := range fixture {
		states[row.State] = true
		tmux = tmux || row.TmuxPlace != nil
	}
	if len(fixture) != 3 || !states["live"] || !states["unresponsive"] || !tmux {
		t.Fatalf("the fixture holds %d sessions, states %v, a tmux place %t; want three, one unresponsive and one in a pane", len(fixture), states, tmux)
	}

	var refilling atomic.Bool
	var gotQuery, gotBearer, gotBody string
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/sessions" && refilling.Load():
			w.Header().Set("Retry-After", "3")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":"refilling"}`)
		case r.URL.Path == "/v1/sessions":
			gotQuery, gotBearer = r.URL.RawQuery, r.Header.Get("Authorization")
			_, _ = w.Write(rosterFrontFixture)
		case r.URL.Path == "/v1/interests/subscribe" && r.Method == http.MethodPost:
			b, _ := io.ReadAll(r.Body)
			gotBody, gotBearer = string(b), r.Header.Get("Authorization")
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, `{"session_id":"ses-lg-0009"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer listener.Close()
	upstream, _ := url.Parse(listener.URL)
	now := time.Date(2026, 12, 19, 10, 0, 0, 123_000_000, time.UTC)
	const pad = 22890
	front, err := newRosterFront(upstream, pad, fixture, clocktest.New(now))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(front)
	defer srv.Close()

	get := func(path string) (*http.Response, []byte) {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+path, nil)
		req.Header.Set("Authorization", "Bearer listener-token")
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp, b
	}
	resp, body := get("/v1/sessions?include=unresponsive")
	if resp.StatusCode != http.StatusOK || gotQuery != "include=unresponsive" || gotBearer != "Bearer listener-token" {
		t.Fatalf("GET /v1/sessions answered %d, the listener got query %q and bearer %q", resp.StatusCode, gotQuery, gotBearer)
	}
	rows := requireRosterAnswer(t, body, fixture, pad)
	var newest int64
	for _, row := range fixture {
		newest = max(newest, row.LastSeen)
	}
	for k, row := range rows[len(fixture):] {
		src := fixture[k%len(fixture)]
		behind := now.UnixMilli() - row.LastSeen
		if lo, hi := newest-src.LastSeen, newest-src.LastSeen+rosterFrontSpreadMs; behind < lo || behind >= hi {
			t.Fatalf("synthetic session %s was last seen %d ms ago, want %d to %d", row.SessionID, behind, lo, hi)
		}
	}

	// Every other request passes through, its body and bearer and the listener's answer with it.
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/interests/subscribe", strings.NewReader(`{"session_id":"ses-lg-0009"}`))
	req.Header.Set("Authorization", "Bearer listener-token")
	sub, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	subBody, _ := io.ReadAll(sub.Body)
	_ = sub.Body.Close()
	if sub.StatusCode != http.StatusAccepted || string(subBody) != `{"session_id":"ses-lg-0009"}` ||
		gotBody != `{"session_id":"ses-lg-0009"}` || gotBearer != "Bearer listener-token" {
		t.Fatalf("a registration through the front answered %d %s, the listener got %q with %q", sub.StatusCode, subBody, gotBody, gotBearer)
	}
	if resp, _ := get("/v1/nothing"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("an unknown route answered %d through the front, want the listener's 404", resp.StatusCode)
	}

	// A refill passes through as the listener answered it, with no synthetic session.
	refilling.Store(true)
	resp, body = get("/v1/sessions?include=unresponsive")
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "3" || string(body) != `{"error":"refilling"}` {
		t.Fatalf("the listener's refill came through as %d %q Retry-After %q", resp.StatusCode, body, resp.Header.Get("Retry-After"))
	}
	refilling.Store(false)

	// A pad no larger than the listener's own count adds nothing.
	small, err := newRosterFront(upstream, 2, fixture, clocktest.New(now))
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	small.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/sessions?include=unresponsive", nil))
	if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil || len(rows) != len(fixture) {
		t.Fatalf("a pad of 2 answered %d sessions (%v), want the listener's %d", len(rows), err, len(fixture))
	}
}

// TestTheRosterFrontsSyntheticSessionsHeartbeatOnceEachCycle answers GET /v1/sessions at times
// the front's clock is set to. Each synthetic session heartbeats once in each 90 s cycle at a
// phase of its own, as the listener's sessions do, so an answer gives it the last_seen of its
// latest heartbeat less the lag its fixture row had behind the newest: a heartbeat under one cycle
// old. Between two answers 90 s apart every synthetic session's last_seen and updated_at move by
// exactly 90 s; between two answers 5 s apart only the sessions whose next heartbeat fell in those
// 5 s move, by 90 s each, and the rest keep theirs. Every answer is the listener's rows as it wrote
// them, then synthetic ones that decode as the fixture's copies, with a Content-Length that is its
// length.
//
//nolint:paralleltest // it runs a server (httptest.NewServer) that stands for the listener.
func TestTheRosterFrontsSyntheticSessionsHeartbeatOnceEachCycle(t *testing.T) {
	var fixture []listenerwire.SessionInfo
	if err := json.Unmarshal(rosterFrontFixture, &fixture); err != nil {
		t.Fatal(err)
	}
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(rosterFrontFixture)
	}))
	defer listener.Close()
	upstream, _ := url.Parse(listener.URL)
	clk := clocktest.New(time.Date(2026, 12, 19, 10, 0, 0, 123_000_000, time.UTC))
	const pad = 22890
	front, err := newRosterFront(upstream, pad, fixture, clk)
	if err != nil {
		t.Fatal(err)
	}
	var newest int64
	for _, row := range fixture {
		newest = max(newest, row.LastSeen)
	}
	answer := func(at time.Time) []listenerwire.SessionInfo {
		t.Helper()
		clk.Set(at)
		rec := httptest.NewRecorder()
		front.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/sessions?include=unresponsive", nil))
		if length := rec.Header().Get("Content-Length"); rec.Code != http.StatusOK || length != strconv.Itoa(rec.Body.Len()) {
			t.Fatalf("GET /v1/sessions at %s answered %d with Content-Length %q for %d bytes", at, rec.Code, length, rec.Body.Len())
		}
		rows := requireRosterAnswer(t, rec.Body.Bytes(), fixture, pad)
		return rows[len(fixture):]
	}
	// sinceBeat is how long before at the k'th synthetic session of an answer at at last
	// heartbeat: its last_seen plus its row's lag behind the fixture's newest.
	sinceBeat := func(at time.Time, k int, row listenerwire.SessionInfo) int64 {
		return at.UnixMilli() - (row.LastSeen + newest - fixture[k%len(fixture)].LastSeen)
	}

	first := clk.Now().Add(time.Hour + 2*time.Minute + 3456*time.Millisecond)
	before := answer(first)
	for k, row := range before {
		if since := sinceBeat(first, k, row); since < 0 || since >= rosterFrontSpreadMs {
			t.Fatalf("an hour after the front started, synthetic session %s last heartbeat %d ms before the answer, want under one cycle of %d ms", row.SessionID, since, rosterFrontSpreadMs)
		}
	}

	const shortly = 5000
	moved := 0
	for k, row := range answer(first.Add(shortly * time.Millisecond)) {
		want := int64(0)
		if sinceBeat(first, k, before[k]) >= rosterFrontSpreadMs-shortly {
			want = rosterFrontSpreadMs
			moved++
		}
		if got := row.LastSeen - before[k].LastSeen; got != want || row.UpdatedAt-before[k].UpdatedAt != want {
			t.Fatalf("5 s on, synthetic session %s last heartbeat %d ms before the first answer moved its last_seen by %d ms and its updated_at by %d ms, want %d",
				row.SessionID, sinceBeat(first, k, before[k]), got, row.UpdatedAt-before[k].UpdatedAt, want)
		}
	}
	if synthetic := pad - len(fixture); moved < synthetic/20 || moved > synthetic/16 {
		t.Fatalf("5 s on, %d of %d synthetic sessions heartbeat, want about 1 in 18", moved, synthetic)
	}

	for k, row := range answer(first.Add(rosterFrontSpreadMs * time.Millisecond)) {
		if row.LastSeen-before[k].LastSeen != rosterFrontSpreadMs || row.UpdatedAt-before[k].UpdatedAt != rosterFrontSpreadMs {
			t.Fatalf("one cycle on, synthetic session %s moved its last_seen by %d ms and its updated_at by %d ms, want %d each",
				row.SessionID, row.LastSeen-before[k].LastSeen, row.UpdatedAt-before[k].UpdatedAt, rosterFrontSpreadMs)
		}
	}
}

// requireRosterAnswer decodes body, the front's answer of pad sessions, and fails t unless it is
// the fixture's rows byte for byte as the listener wrote them, then synthetic ones named as the
// list seed names its sessions (listseed.SessionID, from 0 onward), each a copy of fixture row k
// mod its length under its own id: its directory, title, topics and tmux window renamed with it,
// and its updated_at as far from its last_seen as the row's.
func requireRosterAnswer(t *testing.T, body []byte, fixture []listenerwire.SessionInfo, pad int) []listenerwire.SessionInfo {
	t.Helper()
	var rows []listenerwire.SessionInfo
	if err := json.Unmarshal(body, &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != pad {
		t.Fatalf("the front answered %d sessions, want the pad's %d", len(rows), pad)
	}
	for i, row := range fixture {
		want, _ := json.Marshal(row)
		got, _ := json.Marshal(rows[i])
		if !bytes.Equal(got, want) {
			t.Fatalf("the listener's session %d came through as %s, want %s", i, got, want)
		}
	}
	var wrote []json.RawMessage
	if err := json.Unmarshal(rosterFrontFixture, &wrote); err != nil {
		t.Fatal(err)
	}
	prefix := []byte("[")
	for i, row := range wrote {
		if i > 0 {
			prefix = append(prefix, ',')
		}
		prefix = append(prefix, row...)
	}
	if !bytes.HasPrefix(body, append(prefix, ',')) {
		t.Fatalf("the front's answer begins %.200s, want the listener's rows byte for byte as it wrote them, then the synthetic ones", body)
	}
	seen := map[string]bool{}
	for k, row := range rows[len(fixture):] {
		src := fixture[k%len(fixture)]
		id := listseed.SessionID(k)
		if row.SessionID != id || seen[id] {
			t.Fatalf("synthetic session %d is %q, want %q once", k, row.SessionID, id)
		}
		seen[id] = true
		if row.State != src.State || row.MachineID != src.MachineID || row.Host != src.Host || row.Delivery != src.Delivery ||
			row.Dir != strings.ReplaceAll(src.Dir, src.SessionID, id) || row.Title != strings.ReplaceAll(src.Title, src.SessionID, id) ||
			len(row.Topics) != len(src.Topics) || !strings.Contains(row.Topics[0], id) || (row.TmuxPlace == nil) != (src.TmuxPlace == nil) ||
			row.UpdatedAt-row.LastSeen != src.UpdatedAt-src.LastSeen {
			t.Fatalf("synthetic session %s is %+v, want a copy of %+v under its own id", id, row, src)
		}
		if row.TmuxPlace != nil && row.TmuxPlace.WindowName != id {
			t.Fatalf("synthetic session %s sits in tmux window %q, want its own id", id, row.TmuxPlace.WindowName)
		}
	}
	return rows
}
