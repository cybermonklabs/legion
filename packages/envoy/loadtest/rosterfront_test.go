package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/listseed"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestRosterFrontListsOnlyAskedSessionsAndResolvesThem(t *testing.T) {
	t.Parallel()
	var refused atomic.Bool
	real := rosterFrontSession("real", time.Now().UnixMilli())
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer listener-token" {
			t.Errorf("the upstream got Authorization %q", r.Header.Get("Authorization"))
		}
		w.Header().Set("X-Listener", "kept")
		if refused.Load() {
			w.Header().Set("Retry-After", "3")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":"refilling"}`)
			return
		}
		switch {
		case r.URL.Path == "/v1/sessions":
			rows := []listenerwire.SessionInfo{}
			if !r.URL.Query().Has("ids") || slices.Contains(strings.Split(r.URL.Query().Get("ids"), ","), "real") {
				rows = append(rows, real)
			}
			_ = json.NewEncoder(w).Encode(rows)
		case r.URL.Path == "/v1/registry/real":
			_ = json.NewEncoder(w).Encode(real)
		case strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":"no live session","state":"gone"}`)
		default:
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.Copy(w, r.Body)
		}
	}))
	defer upstream.Close()
	up, _ := url.Parse(upstream.URL)
	front := newRosterFront(up, rosterFrontPadIDs(4), 4, newLogger("test", io.Discard))
	server := httptest.NewServer(front)
	defer server.Close()
	client := dispatchenvoy.New(server.URL, dispatchenvoy.WithToken("listener-token"))
	rows, err := client.Sessions(context.Background())
	if err != nil || len(rows) != 4 {
		t.Fatalf("Dispatch's client listed %d sessions: %v", len(rows), err)
	}
	for _, id := range []string{"real", "ses-list-00000", "unknown"} {
		row, err := client.Session(context.Background(), id)
		if id == "unknown" {
			if !errors.Is(err, dispatchenvoy.ErrNotFound) {
				t.Fatalf("unknown session: %v", err)
			}
		} else if err != nil || row.SessionID != id || row.State != "live" {
			t.Fatalf("Dispatch's client read %s as %+v: %v", id, row, err)
		}
	}
	request := func(method, path, body string) (int, http.Header, []byte) {
		t.Helper()
		req, _ := http.NewRequest(method, server.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer listener-token")
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, resp.Header, b
	}
	for _, query := range []string{"ids=real,ses-list-00000,unknown&include=unresponsive", "ids=real,ses-list-00000,ses-list-00000,unknown&dir=work&title=load"} {
		status, _, body := request(http.MethodGet, "/v1/sessions?"+query, "")
		var picked []dispatchenvoy.Session
		if err := json.Unmarshal(body, &picked); err != nil || status != 200 || len(picked) != 2 {
			t.Fatalf("ids= answered %d %s: %v", status, body, err)
		}
		for _, row := range picked {
			if row.SessionID != "real" && row.SessionID != "ses-list-00000" {
				t.Fatalf("ids= answered an unasked session: %+v", row)
			}
		}
	}
	status, headers, body := request(http.MethodPatch, "/unrelated?x=1&x=2", "streamed body")
	if status != 202 || string(body) != "streamed body" || headers.Get("X-Listener") != "kept" {
		t.Fatalf("unrelated route: %d %s %v", status, body, headers)
	}
	refused.Store(true)
	for _, path := range []string{"/v1/sessions", "/v1/sessions?ids=ses-list-00000", "/v1/registry/ses-list-00000"} {
		status, headers, body := request(http.MethodGet, path, "")
		if status != 503 || headers.Get("Retry-After") != "3" || string(body) != `{"error":"refilling"}` {
			t.Fatalf("refusal at %s: %d %s %v", path, status, body, headers)
		}
	}
}

func TestRosterFrontAddsNoSessionThatTheListenerLists(t *testing.T) {
	t.Parallel()
	gone := rosterFrontSession("copy-b", 1)
	gone.State = "unresponsive"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]listenerwire.SessionInfo{rosterFrontSession("registered", 1), gone})
	}))
	defer upstream.Close()
	up, _ := url.Parse(upstream.URL)
	front := newRosterFront(up, []string{"copy-a", "copy-b", "copy-c"}, rosterFrontAll, newLogger("test", io.Discard))
	for _, path := range []string{"/v1/sessions?include=unresponsive", "/v1/sessions?title=load", "/v1/sessions?ids=registered,copy-a,copy-b,copy-c"} {
		rec := httptest.NewRecorder()
		front.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		var rows []listenerwire.SessionInfo
		if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil {
			t.Fatalf("%s answered %s: %v", path, rec.Body.Bytes(), err)
		}
		var ids []string
		for _, row := range rows {
			ids = append(ids, row.SessionID)
		}
		if !slices.Equal(ids, []string{"registered", "copy-b", "copy-a", "copy-c"}) || rows[1].State != "unresponsive" {
			t.Errorf("%s lists %v, copy-b %s; want each session once and copy-b as the listener lists it", path, ids, rows[1].State)
		}
	}
}

func TestRosterFrontRefreshesLastSeenAfterAMinute(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, `[]`) }))
	defer upstream.Close()
	up, _ := url.Parse(upstream.URL)
	front := newRosterFront(up, rosterFrontPadIDs(4), rosterFrontAll, newLogger("test", io.Discard))
	now := time.Unix(1_800_000_000, 0)
	front.now = func() time.Time { return now }
	read := func() []dispatchenvoy.Session {
		t.Helper()
		rec := httptest.NewRecorder()
		front.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/sessions", nil))
		var rows []dispatchenvoy.Session
		if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil || len(rows) != 4 {
			t.Fatalf("list: %s: %v", rec.Body.Bytes(), err)
		}
		return rows
	}
	before := read()
	encoded := front.encoded
	_ = read()
	if &encoded[0] != &front.encoded[0] {
		t.Fatal("the added list was encoded twice in one second")
	}
	now = now.Add(2 * time.Minute)
	for k, row := range read() {
		if age := now.UnixMilli() - row.LastSeen; age < 0 || age >= 90_000 || row.LastSeen <= before[k].LastSeen {
			t.Fatalf("last_seen is %d ms old, before %d and now %d", age, before[k].LastSeen, row.LastSeen)
		}
	}
}

func TestRosterFrontRefusesBadOptions(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{}, {"-listen", ":8783", "-upstream", "file:///tmp/listener"}, {"-listen", ":8783", "-upstream", "http://listener:9020", "-pad", "-1"}, {"-listen", ":8783", "-upstream", "http://listener:9020", "-sessions", "missing", "-pad", "3"}} {
		if _, err := rosterFrontArgs(args); err == nil {
			t.Errorf("took invalid options %v", args)
		}
	}
}

// TestTheRosterFrontPadsTheListenersAnswerAndPassesTheRest stands the front before a listener
// stand-in that answers the captured fixture (testdata/rosterfront/sessions.json, the stack's own
// listener's answer). Through the front, GET /v1/sessions answers the listener's three sessions as
// the listener wrote them, then synthetic ones named as the list seed names its sessions
// (listseed.SessionID, from 0 onward) up to the pad: each a copy of
// a fixture row under its own id (its directory, title, topics and tmux window renamed with it) and
// a last_seen of its own as far behind now as its row was behind the newest, so an unresponsive
// row stays unresponsive. The listener got the request's query and bearer. Every other request -
// a registration, with its body - passes through, and so does a listener's refusal, a refill's
// 503 with its Retry-After. A pad at or below the listener's own count adds nothing.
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
	now := time.Now()
	atNow := func() time.Time { return now }
	const pad = 22890
	front, err := newRosterPadFront(upstream, pad, fixture, atNow, newLogger("test", io.Discard))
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
	var newest int64
	for _, row := range fixture {
		newest = max(newest, row.LastSeen)
	}
	seen := map[string]bool{}
	unresponsive, wantUnresponsive := 0, 0
	for k, row := range rows[len(fixture):] {
		src := fixture[k%len(fixture)]
		id := listseed.SessionID(k)
		if row.SessionID != id || seen[id] {
			t.Fatalf("synthetic session %d is %q, want %q once", k, row.SessionID, id)
		}
		seen[id] = true
		if row.State != src.State || row.MachineID != src.MachineID || row.Host != src.Host || row.Delivery != src.Delivery ||
			row.Dir != strings.ReplaceAll(src.Dir, src.SessionID, id) || row.Title != strings.ReplaceAll(src.Title, src.SessionID, id) ||
			len(row.Topics) != len(src.Topics) || !strings.Contains(row.Topics[0], id) || (row.TmuxPlace == nil) != (src.TmuxPlace == nil) {
			t.Fatalf("synthetic session %s is %+v, want a copy of %+v under its own id", id, row, src)
		}
		if row.TmuxPlace != nil && row.TmuxPlace.WindowName != id {
			t.Fatalf("synthetic session %s sits in tmux window %q, want its own id", id, row.TmuxPlace.WindowName)
		}
		behind := now.UnixMilli() - row.LastSeen
		if lo, hi := newest-src.LastSeen, newest-src.LastSeen+rosterFrontSpreadMs; behind < lo || behind >= hi {
			t.Fatalf("synthetic session %s was last seen %d ms ago, want %d to %d", id, behind, lo, hi)
		}
		if row.State == "unresponsive" {
			unresponsive++
		}
		if src.State == "unresponsive" {
			wantUnresponsive++
		}
	}
	if unresponsive != wantUnresponsive || unresponsive == 0 {
		t.Fatalf("%d synthetic sessions are unresponsive, want the %d copies of the unresponsive row", unresponsive, wantUnresponsive)
	}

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

	refilling.Store(true)
	resp, body = get("/v1/sessions?include=unresponsive")
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "3" || string(body) != `{"error":"refilling"}` {
		t.Fatalf("the listener's refill came through as %d %q Retry-After %q", resp.StatusCode, body, resp.Header.Get("Retry-After"))
	}
	refilling.Store(false)

	small, err := newRosterPadFront(upstream, 2, fixture, atNow, newLogger("test", io.Discard))
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	small.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/sessions?include=unresponsive", nil))
	if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil || len(rows) != len(fixture) {
		t.Fatalf("a pad of 2 answered %d sessions (%v), want the listener's %d", len(rows), err, len(fixture))
	}
}

func TestTheRosterFrontsSyntheticSessionsHeartbeatOnceEachCycle(t *testing.T) {
	t.Parallel()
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
	front, err := newRosterPadFront(upstream, pad, fixture, clk.Now, newLogger("test", io.Discard))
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

func TestTheListsMixPagesTheAgentsAtFullPagesOfTheRosterFront(t *testing.T) {
	t.Parallel()
	mix, err := loadRouteMix(listsMixName)
	if err != nil {
		t.Fatal(err)
	}
	const registered = 1000
	synthetic := make([]string, listSeedSizes().Sessions-registered)
	for i := range synthetic {
		synthetic[i] = listseed.SessionID(i)
	}
	pages := 0
	for _, rt := range mix.Routes {
		target, err := url.Parse(rt.render(seedIssue{}, "", nil, ""))
		if err != nil {
			t.Fatal(err)
		}
		query := target.Query()
		if target.Path != "/api/v2/agents" || !query.Has("after") {
			continue
		}
		pages++
		limit, err := strconv.Atoi(query.Get("limit"))
		if err != nil {
			t.Fatal(err)
		}
		at := slices.Index(synthetic, query.Get("after"))
		if query.Get("sort") != "session_id" || at < 0 || len(synthetic)-at-1 < limit {
			t.Errorf("%s does not read a full page after a session of the roster front in the order of session_id", rt.Name)
		}
	}
	if pages != 2 {
		t.Errorf("the mix reads %d pages of the agents after the first, want 2", pages)
	}
}
