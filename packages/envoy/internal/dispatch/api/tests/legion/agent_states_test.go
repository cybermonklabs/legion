//go:build testhooks

package legion_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apptest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/envoy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

const tmuxPlaceWire = `{` +
	`"socket":"/tmp/tmux-1000/default",` +
	`"server_pid":"4242",` +
	`"session_name":"legion",` +
	`"window_id":"@7",` +
	`"window_index":3,` +
	`"window_name":"infra-883",` +
	`"pane_id":"%12",` +
	`"pane_index":1,` +
	`"layout":"a1b2,180x44,0,0,7",` +
	`"zoomed":true` +
	`}`

// The full agents list must keep listener fields and heartbeat ordering independently of the
// states read's smaller, heartbeat-stable representation.
func TestTheAgentsListStillAnswersAsBefore(t *testing.T) {
	t.Parallel()
	listenerURL, _ := apitest.SessionsListener(t, `[
		{"session_id":"ses-stalled","title":"stalled","dir":"/w/s","machine_id":"box-s","host":"host-s","roles":["sre"],"capabilities":["steer"],"state":"unresponsive","last_seen":100},
		{"session_id":"ses-b","title":"b","dir":"/w/b","machine_id":"box-b","roles":[],"capabilities":[],"state":"live","last_seen":300},
		{"session_id":"ses-a","title":"a","dir":"/w/a","machine_id":"box-a","host":"host-a","roles":[],"capabilities":["aside"],"state":"live","last_seen":300,"tmux_place":`+tmuxPlaceWire+`},
		{"session_id":"ses-c","title":"c","dir":"/w/c","machine_id":"box-c","host":"host-c","roles":[],"capabilities":[],"state":"live","last_seen":200}
	]`)
	handler := testserver.AgentsHandler(t, listenerURL)
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/agents", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/agents: status %d: %s", response.Code, response.Body.String())
	}
	rows := apitest.DecodeBody[[]map[string]any](t, response)
	type listed struct {
		id       string
		lastSeen float64
		state    string
		host     string
	}
	want := []listed{
		{"ses-a", 300, envoy.StateLive, "host-a"},
		{"ses-b", 300, envoy.StateLive, "box-b"},
		{"ses-c", 200, envoy.StateLive, "host-c"},
		{"ses-stalled", 100, envoy.StateUnresponsive, "host-s"},
	}
	fields := []string{"capabilities", "dir", "host", "last_activity", "last_seen", "machine_id", "open_asks", "roles", "session_id", "state", "title"}
	if len(rows) != len(want) {
		t.Fatalf("GET /api/v1/agents lists %d rows, want %d: %s", len(rows), len(want), response.Body.String())
	}
	for index, row := range rows {
		got := listed{}
		got.id, _ = row["session_id"].(string)
		got.lastSeen, _ = row["last_seen"].(float64)
		got.state, _ = row["state"].(string)
		got.host, _ = row["host"].(string)
		if got != want[index] {
			t.Errorf("row %d is %+v, want %+v (newest heartbeat first, then by session id, last_seen the listener's number)", index, got, want[index])
		}
		wantFields := fields
		if got.id == "ses-a" {
			wantFields = slices.Sorted(slices.Values(append(slices.Clone(fields), "tmux_place")))
		}
		if keys := slices.Sorted(maps.Keys(row)); !slices.Equal(keys, wantFields) {
			t.Errorf("row %s carries %v, want %v", got.id, keys, wantFields)
		}
	}

	paged := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/agents?limit=200", nil, "alice")
	if paged.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/agents: status %d: %s", paged.Code, paged.Body.String())
	}
	if page := apitest.DecodeBody[statesAnswer](t, paged); page.Total != len(rows) || !reflect.DeepEqual(page.Items, rows) {
		t.Errorf("GET /api/v2/agents answers %+v, want the %d rows GET /api/v1/agents answers", page, len(rows))
	}
}

type statesRig struct {
	handler  http.Handler
	served   *api.ServerForTest
	listener *apitest.FakeListener
}

func newStatesRig(t *testing.T, sessions ...map[string]any) *statesRig {
	t.Helper()
	listenerURL, listener := testserver.NewFakeListener(t, nil, sessions)
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listenerURL})
	return &statesRig{handler: handler, served: served, listener: listener}
}

func (rig *statesRig) change(t *testing.T, change func([]map[string]any) []map[string]any) {
	t.Helper()
	rig.listener.Mu.Lock()
	rig.listener.Sessions = change(rig.listener.Sessions)
	rig.listener.Mu.Unlock()
	testserver.ExpireStoredRoster(t, rig.served)
}

func (rig *statesRig) Read(t *testing.T, target, ifNoneMatch string) *httptest.ResponseRecorder {
	t.Helper()
	return testserver.ListRead(t, rig.handler, target, apitest.ListReadOptions{Etag: ifNoneMatch})
}

const statesRole = "role-states-t"

func sessionsWithout(id string) func([]map[string]any) []map[string]any {
	return func(sessions []map[string]any) []map[string]any {
		return slices.DeleteFunc(sessions, func(session map[string]any) bool { return session["session_id"] == id })
	}
}

type statesAnswer struct {
	Items  []map[string]any `json:"items"`
	Total  int              `json:"total"`
	Limit  int              `json:"limit"`
	Offset int              `json:"offset"`
}

func (answer statesAnswer) sessionIDs() []string {
	ids := make([]string, len(answer.Items))
	for index, item := range answer.Items {
		ids[index], _ = item["session_id"].(string)
	}
	return ids
}

func (answer statesAnswer) item(id string) (map[string]any, bool) {
	index := slices.IndexFunc(answer.Items, func(item map[string]any) bool { return item["session_id"] == id })
	if index < 0 {
		return nil, false
	}
	return answer.Items[index], true
}

// TestTheStatesReadIsTheSameBytesAcrossAHeartbeat: two live sessions a page names by id register
// again 90 s on, well inside the listener's live window of five minutes, so each stays live. Once
// the stored copy of the listener's sessions has refreshed, a read naming the first read's tag is
// answered 304 with no body, and a plain read answers the first read's bytes. GET
// /api/v2/agents, which carries each session's last_seen, answers other bytes from the same copy,
// so the copy did refresh.
func TestTheStatesReadIsTheSameBytesAcrossAHeartbeat(t *testing.T) {
	t.Parallel()
	rig := newStatesRig(t, apitest.StatesSession("ses-heart-a", apitest.StatesSeen), apitest.StatesSession("ses-heart-b", apitest.StatesSeen+10_000))
	const target = "/api/v2/agents/states?id=ses-heart-a&id=ses-heart-b"
	first := rig.Read(t, target, "")
	tag := apitest.ListETagOf(t, first, "GET "+target)
	if ids := apitest.DecodeBody[statesAnswer](t, first).sessionIDs(); !slices.Equal(ids, []string{"ses-heart-a", "ses-heart-b"}) {
		t.Fatalf("UNKNOWN: GET %s lists %v, want both sessions, so the heartbeat reaches no item", target, ids)
	}
	listed := rig.Read(t, "/api/v2/agents", "")

	rig.change(t, func(sessions []map[string]any) []map[string]any {
		for _, session := range sessions {
			session["last_seen"] = session["last_seen"].(int64) + 90_000
		}
		return sessions
	})
	apitest.RequireNotModified(t, rig.Read(t, target, tag), tag, "GET "+target+" naming its tag after the heartbeat")
	if plain := rig.Read(t, target, ""); !bytes.Equal(plain.Body.Bytes(), first.Body.Bytes()) {
		t.Errorf("GET %s answers other bytes after the heartbeat: %s", target, apitest.WhereTheAnswerMoved(first.Body.Bytes(), plain.Body.Bytes()))
	}
	if relisted := rig.Read(t, "/api/v2/agents", ""); bytes.Equal(relisted.Body.Bytes(), listed.Body.Bytes()) {
		t.Fatalf("UNKNOWN: GET /api/v2/agents answers the bytes it answered before the heartbeat, %s, so the stored copy "+
			"of the sessions did not refresh and the reads prove nothing", relisted.Body.String())
	}
}

// TestTheStatesReadChangesOnlyWithItsSessions: a change to a session the read names by id, or to
// the holder of a role it names, gives other bytes, so a read naming the tag of the answer before
// the change is answered 200 with the new answer under another tag; a change to a session the read
// does not name and that holds no named role gives the same bytes, so that read is answered 304.
// Every row's change shows in GET /api/v2/agents, read from the same stored copy, so a row whose
// copy did not refresh fails as UNKNOWN rather than passing on the old copy.
func TestTheStatesReadChangesOnlyWithItsSessions(t *testing.T) {
	t.Parallel()
	const (
		named     = "/api/v2/agents/states?id=ses-named-a&id=ses-named-b"
		roleAlone = "/api/v2/agents/states?role=" + statesRole
	)
	a := func() map[string]any { return apitest.StatesSession("ses-named-a", apitest.StatesSeen) }
	b := func() map[string]any { return apitest.StatesSession("ses-named-b", apitest.StatesSeen) }
	other := func() map[string]any { return apitest.StatesSession("ses-other", apitest.StatesSeen) }
	holder := func(id string) map[string]any { return apitest.StatesSession(id, apitest.StatesSeen, statesRole) }
	seeds := func(sessions ...func() map[string]any) func() []map[string]any {
		return func() []map[string]any {
			seeded := make([]map[string]any, len(sessions))
			for index, session := range sessions {
				seeded[index] = session()
			}
			return seeded
		}
	}
	lists := func(ids ...string) func(*testing.T, statesAnswer) {
		return func(t *testing.T, answer statesAnswer) {
			t.Helper()
			if got := answer.sessionIDs(); !slices.Equal(got, ids) {
				t.Errorf("the new answer lists %v, want %v", got, ids)
			}
		}
	}
	holds := func(id, key string, value any) func(*testing.T, statesAnswer) {
		return func(t *testing.T, answer statesAnswer) {
			t.Helper()
			if item, listed := answer.item(id); !listed || !reflect.DeepEqual(item[key], value) {
				t.Errorf("the new answer's item of %s is %v, want %s %v", id, item, key, value)
			}
		}
	}
	rows := []struct {
		name   string
		target string
		seed   func() []map[string]any
		change func([]map[string]any) []map[string]any
		moves  bool
		shows  func(*testing.T, statesAnswer)
	}{
		{name: "a named session joins", target: named, seed: seeds(a),
			change: apitest.SessionsWith(b()), moves: true, shows: lists("ses-named-a", "ses-named-b")},
		{name: "a named session leaves", target: named, seed: seeds(a, b),
			change: sessionsWithout("ses-named-b"), moves: true, shows: lists("ses-named-a")},
		{name: "a named session goes unresponsive", target: named, seed: seeds(a, b),
			change: apitest.SessionSet("ses-named-b", "state", envoy.StateUnresponsive), moves: true,
			shows: func(t *testing.T, answer statesAnswer) {
				t.Helper()
				holds("ses-named-b", "state", envoy.StateUnresponsive)(t, answer)
				holds("ses-named-b", "last_seen", float64(apitest.StatesSeen))(t, answer)
				holds("ses-named-a", "last_seen", nil)(t, answer)
			}},
		{name: "a named session changes its title", target: named, seed: seeds(a, b),
			change: apitest.SessionSet("ses-named-b", "title", "a new title"), moves: true, shows: holds("ses-named-b", "title", "a new title")},
		{name: "a named session changes its roles", target: named, seed: seeds(a, b),
			change: apitest.SessionSet("ses-named-b", "roles", []string{"reviewer"}), moves: true, shows: holds("ses-named-b", "roles", []any{"reviewer"})},
		{name: "a named session changes its capabilities", target: named, seed: seeds(a, b),
			change: apitest.SessionSet("ses-named-b", "capabilities", []string{"aside", "steer"}), moves: true,
			shows: holds("ses-named-b", "capabilities", []any{"aside", "steer"})},
		{name: "a named session changes its dir", target: named, seed: seeds(a, b),
			change: apitest.SessionSet("ses-named-b", "dir", "/w/elsewhere"), moves: true, shows: holds("ses-named-b", "dir", "/w/elsewhere")},
		{name: "a named session changes its host", target: named, seed: seeds(a, b),
			change: apitest.SessionSet("ses-named-b", "host", "host-elsewhere"), moves: true, shows: holds("ses-named-b", "host", "host-elsewhere")},
		{name: "a named session's registration names a machine label", target: named, seed: seeds(a, b),
			change: apitest.SessionSet("ses-named-b", "machine_label", "example-devpods"), moves: true,
			shows: holds("ses-named-b", "machine_label", "example-devpods")},
		{name: "a named session is known by its record alone", target: named, seed: seeds(a, b),
			change: apitest.SessionSet("ses-named-b", "from_record", true), moves: true,
			shows: holds("ses-named-b", "from_record", true)},
		{name: "a session takes up a named role", target: "/api/v2/agents/states?id=ses-named-a&role=" + statesRole, seed: seeds(a, other),
			change: apitest.SessionSet("ses-other", "roles", []string{statesRole}), moves: true, shows: lists("ses-named-a", "ses-other")},
		{name: "the holder of a role named alone is replaced", target: roleAlone,
			seed: seeds(func() map[string]any { return holder("ses-holder-a") }),
			change: func(sessions []map[string]any) []map[string]any {
				return apitest.SessionsWith(holder("ses-holder-b"))(sessionsWithout("ses-holder-a")(sessions))
			},
			moves: true, shows: lists("ses-holder-b")},
		{name: "the last holder of a role named alone leaves", target: roleAlone,
			seed:   seeds(func() map[string]any { return holder("ses-holder-a") }, other),
			change: sessionsWithout("ses-holder-a"), moves: true, shows: lists()},
		{name: "a session the read does not name joins", target: named, seed: seeds(a, b), change: apitest.SessionsWith(other())},
		{name: "a session the read does not name leaves", target: named, seed: seeds(a, b, other), change: sessionsWithout("ses-other")},
		{name: "a session the read does not name goes unresponsive", target: named, seed: seeds(a, b, other),
			change: apitest.SessionSet("ses-other", "state", envoy.StateUnresponsive)},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newStatesRig(t, row.seed()...)
			first := rig.Read(t, row.target, "")
			tag := apitest.ListETagOf(t, first, "GET "+row.target)
			listed := rig.Read(t, "/api/v2/agents", "")

			rig.change(t, row.change)
			after := rig.Read(t, row.target, tag)
			if relisted := rig.Read(t, "/api/v2/agents", ""); bytes.Equal(relisted.Body.Bytes(), listed.Body.Bytes()) {
				t.Fatalf("UNKNOWN: GET /api/v2/agents answers the bytes it answered before the change, %s, so the stored copy "+
					"of the sessions did not refresh and the row proves nothing", relisted.Body.String())
			}
			if !row.moves {
				apitest.RequireNotModified(t, after, tag, "GET "+row.target+" naming the tag it had before the change")
				return
			}
			if after.Code != http.StatusOK || bytes.Equal(after.Body.Bytes(), first.Body.Bytes()) {
				t.Fatalf("GET %s naming the tag %s it had before the change answered %d %s, want 200 and other bytes than %s",
					row.target, tag, after.Code, after.Body.String(), first.Body.String())
			}
			if moved := after.Header().Get("ETag"); moved == tag || moved != apitest.BodyETag(after.Body.Bytes()) {
				t.Errorf("GET %s after the change carries ETag %q, want %s, the SHA-256 of the bytes it sent, and not the %s it had before",
					row.target, moved, apitest.BodyETag(after.Body.Bytes()), tag)
			}
			if row.shows != nil {
				row.shows(t, apitest.DecodeBody[statesAnswer](t, after))
			}
		})
	}
}

// TestTheStatesReadOrdersBySessionID: three sessions whose last_seen order is not their id order
// answer in id order, at /api/v1 and at /api/v2 alike, with the same bytes; a session named by id
// that also holds a named role is listed once, and a session neither named nor holding a named role
// is not listed. Each item carries the nine fields of a state row and no other, so neither
// open_asks, last_activity nor the tmux_place the listener named reaches it; last_seen is null for
// a live session and the listener's number for an unresponsive one, and host is machine_id where
// the listener names none.
func TestTheStatesReadOrdersBySessionID(t *testing.T) {
	t.Parallel()
	one := apitest.StatesSession("ses-order-1", apitest.StatesSeen+300_000)
	one["tmux_place"] = json.RawMessage(tmuxPlaceWire)
	two := apitest.StatesSession("ses-order-2", apitest.StatesSeen+100_000, statesRole)
	two["state"] = envoy.StateUnresponsive
	three := apitest.StatesSession("ses-order-3", apitest.StatesSeen+200_000)
	delete(three, "host")
	unnamed := apitest.StatesSession("ses-order-0", apitest.StatesSeen+400_000)
	rig := newStatesRig(t, three, one, unnamed, two)

	query := url.Values{"id": {"ses-order-3", "ses-order-1", "ses-order-2"}, "role": {statesRole}}.Encode()
	fields := []string{"capabilities", "dir", "host", "last_seen", "machine_id", "roles", "session_id", "state", "title"}
	var answered []byte
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		target := prefix + "/agents/states?" + query
		response := rig.Read(t, target, "")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status %d: %s", target, response.Code, response.Body.String())
		}
		answer := apitest.DecodeBody[statesAnswer](t, response)
		if ids := answer.sessionIDs(); !slices.Equal(ids, []string{"ses-order-1", "ses-order-2", "ses-order-3"}) || answer.Total != 3 {
			t.Errorf("GET %s lists %v (total %d), want ses-order-1, ses-order-2, ses-order-3 once each (total 3)", target, ids, answer.Total)
		}
		if answer.Limit != 100 || answer.Offset != 0 {
			t.Errorf("GET %s answers limit %d and offset %d, want 100 and 0", target, answer.Limit, answer.Offset)
		}
		for _, item := range answer.Items {
			if keys := slices.Sorted(maps.Keys(item)); !slices.Equal(keys, fields) {
				t.Errorf("GET %s answers the item %v, want the fields %v alone", target, item, fields)
			}
		}
		for _, want := range []struct {
			id, key string
			value   any
		}{
			{"ses-order-1", "last_seen", nil},
			{"ses-order-1", "state", envoy.StateLive},
			{"ses-order-2", "last_seen", float64(apitest.StatesSeen + 100_000)},
			{"ses-order-2", "state", envoy.StateUnresponsive},
			{"ses-order-2", "roles", []any{statesRole}},
			{"ses-order-3", "host", "listener-a"},
			{"ses-order-1", "host", "host-ses-order-1"},
		} {
			if item, listed := answer.item(want.id); !listed || !reflect.DeepEqual(item[want.key], want.value) {
				t.Errorf("GET %s answers the item %v for %s, want %s %v", target, item, want.id, want.key, want.value)
			}
		}
		if answered != nil && !bytes.Equal(answered, response.Body.Bytes()) {
			t.Errorf("GET %s answers %s, and /api/v1 answered %s", target, response.Body.String(), answered)
		}
		answered = response.Body.Bytes()
	}
}

// TestTheStatesReadRefusesABadQuery: at /api/v1 and at /api/v2, a read that names no value, more
// than 100 values in all, an empty value, or a value longer than knownSessionIDMax is 400
// INVALID_QUERY, its text opening with the parameter it names.
func TestTheStatesReadRefusesABadQuery(t *testing.T) {
	t.Parallel()
	rig := newStatesRig(t, apitest.StatesSession("ses-refused", apitest.StatesSeen))
	tooMany := url.Values{}
	for index := range 51 {
		tooMany.Add("id", fmt.Sprintf("ses-%d", index))
	}
	for index := range 50 {
		tooMany.Add("role", fmt.Sprintf("role-%d", index))
	}
	long := strings.Repeat("s", core.KnownSessionIDMaxForTest+1)
	cases := []struct {
		name, query, names string
	}{
		{"no value", "", "id or role "},
		{"101 values", tooMany.Encode(), "id and role "},
		{"an empty id", "id=ses-refused&id=", "id "},
		{"an empty role", "id=ses-refused&role=", "role "},
		{"an id too long", "id=" + long, "id "},
		{"a role too long", "role=" + long, "role "},
	}
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		for _, refused := range cases {
			target := prefix + "/agents/states"
			if refused.query != "" {
				target += "?" + refused.query
			}
			response := rig.Read(t, target, "")
			if response.Code != http.StatusBadRequest {
				t.Errorf("%s: GET %s answered %d %s, want 400 INVALID_QUERY", refused.name, prefix+"/agents/states", response.Code, response.Body.String())
				continue
			}
			if code, text := testserver.RefusalOf(t, response); code != apicode.InvalidQuery.Name() || !strings.HasPrefix(text, refused.names) {
				t.Errorf("%s: GET %s answered %s %q, want INVALID_QUERY naming %q", refused.name, prefix+"/agents/states", code, text, strings.TrimSpace(refused.names))
			}
		}
	}
}

// TestTheStatesReadAnswersTheListenersRefusals: the states read reads the copy GET
// /api/v2/agents lists, so it answers the same refusals: 503 ENVOY_UNAVAILABLE where Dispatch has
// no listener configured, and 503 ENVOY_REFILLING with the listener's Retry-After while the
// listener refills its list.
func TestTheStatesReadAnswersTheListenersRefusals(t *testing.T) {
	t.Parallel()
	const target = "/api/v2/agents/states?id=ses-refused"
	unconfigured := apitest.DispatchRequest(t, testserver.AgentsHandler(t, ""), http.MethodGet, target, nil, "alice")
	if unconfigured.Code != http.StatusServiceUnavailable || !strings.Contains(unconfigured.Body.String(), `"code":"ENVOY_UNAVAILABLE"`) {
		t.Errorf("GET %s with no listener configured answered %d %s, want 503 ENVOY_UNAVAILABLE", target, unconfigured.Code, unconfigured.Body.String())
	}
	refilling := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { testserver.AnswerListRefilling(w, "7") }))
	testcleanup.Add(t, refilling.Close)
	testserver.RequireEnvoyRefilling(t, apptest.ReadOnlyTable(), target, apitest.DispatchRequest(t, testserver.AgentsHandler(t, refilling.URL), http.MethodGet, target, nil, "alice"), "7")
}
