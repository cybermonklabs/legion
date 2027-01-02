//go:build testhooks

package legion_test

import (
	"bytes"
	"context"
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
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/listenerwire/native"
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

func tmuxPlace(t *testing.T) *native.TmuxPlace {
	t.Helper()
	var place native.TmuxPlace
	if err := json.Unmarshal([]byte(tmuxPlaceWire), &place); err != nil {
		t.Fatal(err)
	}
	return &place
}

func millis(at time.Time) float64 { return float64(at.UnixMilli()) }

// The full agents list must keep each session's own fields and heartbeat ordering independently of the
// states read's smaller, heartbeat-stable representation.
func TestTheAgentsListStillAnswersAsBefore(t *testing.T) {
	t.Parallel()
	now := time.Now()
	ago := func(seconds int) time.Time { return now.Add(-time.Duration(seconds) * time.Second) }
	stalled, b := envoytest.Away("ses-stalled", "stalled", ago(600), "steer"), envoytest.Live("ses-b", "b").SeenAt(ago(10))
	a, c := envoytest.Live("ses-a", "a", "aside").SeenAt(ago(10)), envoytest.Live("ses-c", "c").SeenAt(ago(20))
	stalled.Dir, stalled.MachineID, stalled.Host, stalled.Roles = "/w/s", "box-s", "host-s", []string{"sre"}
	b.Dir, b.MachineID = "/w/b", "box-b"
	a.Dir, a.MachineID, a.Host, a.TmuxPlace = "/w/a", "box-a", "host-a", tmuxPlace(t)
	c.Dir, c.MachineID, c.Host = "/w/c", "box-c", "host-c"
	listener := envoytest.New(t, stalled, b, a, c)
	handler := testserver.AgentsHandler(t, listener.URL)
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
		{"ses-a", millis(ago(10)), envoy.StateLive, "host-a"},
		{"ses-b", millis(ago(10)), envoy.StateLive, "box-b"},
		{"ses-c", millis(ago(20)), envoy.StateLive, "host-c"},
		{"ses-stalled", millis(ago(600)), envoy.StateUnresponsive, "host-s"},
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
			t.Errorf("row %d is %+v, want %+v (newest heartbeat first, then by session id, last_seen the time of its record)", index, got, want[index])
		}
		wantFields := fields
		if got.id == "ses-a" {
			wantFields = slices.Sorted(slices.Values(append(slices.Clone(fields), "tmux_place")))
		}
		if keys := slices.Sorted(maps.Keys(row)); !slices.Equal(keys, wantFields) {
			t.Errorf("row %s carries %v, want %v", got.id, keys, wantFields)
		}
	}

	paged := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/agents?limit=200&sort=-last_seen", nil, "alice")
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
	listener *envoytest.Envoy
}

func newStatesRig(t *testing.T, sessions ...envoytest.Session) *statesRig {
	t.Helper()
	listener := envoytest.New(t, sessions...)
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
	return &statesRig{handler: handler, served: served, listener: listener}
}

func (rig *statesRig) change(t *testing.T, change func(*envoytest.Envoy)) {
	t.Helper()
	change(rig.listener)
	testserver.ExpireStoredRoster(t, rig.served)
}

func (rig *statesRig) Read(t *testing.T, target, ifNoneMatch string) *httptest.ResponseRecorder {
	t.Helper()
	return testserver.ListRead(t, rig.handler, target, apitest.ListReadOptions{Etag: ifNoneMatch})
}

const statesRole = "role-states-t"

func sessionsWith(sessions ...envoytest.Session) func(*envoytest.Envoy) {
	return func(listener *envoytest.Envoy) { listener.Set(sessions...) }
}

func sessionsWithout(ids ...string) func(*envoytest.Envoy) {
	return func(listener *envoytest.Envoy) { listener.Forget(ids...) }
}

func sessionChanged(session envoytest.Session, change func(*envoytest.Session)) func(*envoytest.Envoy) {
	change(&session)
	return sessionsWith(session)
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
// again 90 s on, well inside the live window of five minutes, so each stays live. Once
// the stored copy of the sessions has refreshed, a read naming the first read's tag is
// answered 304 with no body, and a plain read answers the first read's bytes. GET
// /api/v2/agents, which carries each session's last_seen, answers other bytes from the same copy,
// so the copy did refresh.
func TestTheStatesReadIsTheSameBytesAcrossAHeartbeat(t *testing.T) {
	t.Parallel()
	seen := time.Now().Add(-2 * time.Minute)
	beats := func(after time.Duration) []envoytest.Session {
		return []envoytest.Session{apitest.StatesSession("ses-heart-a").SeenAt(seen.Add(after)), apitest.StatesSession("ses-heart-b").SeenAt(seen.Add(after + 10*time.Second))}
	}
	rig := newStatesRig(t, beats(0)...)
	const target = "/api/v2/agents/states?id=ses-heart-a&id=ses-heart-b"
	first := rig.Read(t, target, "")
	tag := apitest.ListETagOf(t, first, "GET "+target)
	if ids := apitest.DecodeBody[statesAnswer](t, first).sessionIDs(); !slices.Equal(ids, []string{"ses-heart-a", "ses-heart-b"}) {
		t.Fatalf("UNKNOWN: GET %s lists %v, want both sessions, so the heartbeat reaches no item", target, ids)
	}
	listed := rig.Read(t, "/api/v2/agents", "")

	rig.change(t, sessionsWith(beats(90*time.Second)...))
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
	seen, silent := time.Now().Add(-time.Minute), time.Now().Add(-10*time.Minute)
	session := func(id string, roles ...string) envoytest.Session {
		return apitest.StatesSession(id, roles...).SeenAt(seen)
	}
	a, b, other := session("ses-named-a"), session("ses-named-b"), session("ses-other")
	holder := session("ses-holder-a", statesRole)
	seeds := func(sessions ...envoytest.Session) []envoytest.Session { return sessions }
	changes := func(change func(*envoytest.Session)) func(*envoytest.Envoy) { return sessionChanged(b, change) }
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
		seed   []envoytest.Session
		change func(*envoytest.Envoy)
		moves  bool
		shows  func(*testing.T, statesAnswer)
	}{
		{name: "a named session joins", target: named, seed: seeds(a),
			change: sessionsWith(b), moves: true, shows: lists("ses-named-a", "ses-named-b")},
		{name: "a named session leaves", target: named, seed: seeds(a, b),
			change: sessionsWithout("ses-named-b"), moves: true, shows: lists("ses-named-a")},
		{name: "a named session goes unresponsive", target: named, seed: seeds(a, b),
			change: sessionsWith(b.SeenAt(silent)), moves: true,
			shows: func(t *testing.T, answer statesAnswer) {
				t.Helper()
				holds("ses-named-b", "state", envoy.StateUnresponsive)(t, answer)
				holds("ses-named-b", "last_seen", millis(silent))(t, answer)
				holds("ses-named-a", "last_seen", nil)(t, answer)
			}},
		{name: "a named session changes its title", target: named, seed: seeds(a, b),
			change: changes(func(session *envoytest.Session) { session.Title = "a new title" }), moves: true, shows: holds("ses-named-b", "title", "a new title")},
		{name: "a named session changes its roles", target: named, seed: seeds(a, b),
			change: changes(func(session *envoytest.Session) { session.Roles = []string{"reviewer"} }), moves: true, shows: holds("ses-named-b", "roles", []any{"reviewer"})},
		{name: "a named session changes its capabilities", target: named, seed: seeds(a, b),
			change: changes(func(session *envoytest.Session) { session.Capabilities = []string{"aside", "steer"} }), moves: true,
			shows: holds("ses-named-b", "capabilities", []any{"aside", "steer"})},
		{name: "a named session changes its dir", target: named, seed: seeds(a, b),
			change: changes(func(session *envoytest.Session) { session.Dir = "/w/elsewhere" }), moves: true, shows: holds("ses-named-b", "dir", "/w/elsewhere")},
		{name: "a named session changes its host", target: named, seed: seeds(a, b),
			change: changes(func(session *envoytest.Session) { session.Host = "host-elsewhere" }), moves: true, shows: holds("ses-named-b", "host", "host-elsewhere")},
		{name: "a named session's registration names a machine label", target: named, seed: seeds(a, b),
			change: changes(func(session *envoytest.Session) { session.MachineLabel = "example-devpods" }), moves: true,
			shows: holds("ses-named-b", "machine_label", "example-devpods")},
		{name: "a named session is known by its record alone", target: named, seed: seeds(a, b),
			change: sessionsWith(envoytest.Unregistered(b.ID, b.Title, seen, b.Capabilities...)), moves: true,
			shows: holds("ses-named-b", "from_record", true)},
		{name: "a session takes up a named role", target: "/api/v2/agents/states?id=ses-named-a&role=" + statesRole, seed: seeds(a, other),
			change: sessionsWith(session(other.ID, statesRole)), moves: true, shows: lists("ses-named-a", "ses-other")},
		{name: "the holder of a role named alone is replaced", target: roleAlone,
			seed: seeds(holder),
			change: func(listener *envoytest.Envoy) {
				listener.Forget(holder.ID)
				listener.Set(session("ses-holder-b", statesRole))
			},
			moves: true, shows: lists("ses-holder-b")},
		{name: "the last holder of a role named alone leaves", target: roleAlone,
			seed:   seeds(holder, other),
			change: sessionsWithout("ses-holder-a"), moves: true, shows: lists()},
		{name: "a session the read does not name joins", target: named, seed: seeds(a, b), change: sessionsWith(other)},
		{name: "a session the read does not name leaves", target: named, seed: seeds(a, b, other), change: sessionsWithout("ses-other")},
		{name: "a session the read does not name goes unresponsive", target: named, seed: seeds(a, b, other),
			change: sessionsWith(other.SeenAt(silent))},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newStatesRig(t, row.seed...)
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
// open_asks, last_activity nor the tmux_place of the session's record reaches it; last_seen is null for
// a live session and the time of its record for an unresponsive one, and host is machine_id where
// the record names none.
func TestTheStatesReadOrdersBySessionID(t *testing.T) {
	t.Parallel()
	now := time.Now()
	silent := now.Add(-10 * time.Minute)
	one := apitest.StatesSession("ses-order-1").SeenAt(now.Add(-20 * time.Second))
	one.TmuxPlace = tmuxPlace(t)
	two := apitest.StatesSession("ses-order-2", statesRole).SeenAt(silent)
	three := apitest.StatesSession("ses-order-3").SeenAt(now.Add(-30 * time.Second))
	three.Host = ""
	unnamed := apitest.StatesSession("ses-order-0").SeenAt(now.Add(-10 * time.Second))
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
			{"ses-order-2", "last_seen", millis(silent)},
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
	rig := newStatesRig(t, apitest.StatesSession("ses-refused"))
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
// no Envoy configured, and 503 ENVOY_REFILLING with Envoy's Retry-After while Envoy refills its list.
func TestTheStatesReadAnswersTheListenersRefusals(t *testing.T) {
	t.Parallel()
	const target = "/api/v2/agents/states?id=ses-refused"
	unconfigured := apitest.DispatchRequest(t, testserver.AgentsHandler(t, ""), http.MethodGet, target, nil, "alice")
	if unconfigured.Code != http.StatusServiceUnavailable || !strings.Contains(unconfigured.Body.String(), `"code":"ENVOY_UNAVAILABLE"`) {
		t.Errorf("GET %s with no Envoy configured answered %d %s, want 503 ENVOY_UNAVAILABLE", target, unconfigured.Code, unconfigured.Body.String())
	}
	refilling := envoytest.New(t)
	refilling.Before(func(context.Context, envoytest.Call) error { return envoytest.Refilling(7 * time.Second) })
	testserver.RequireEnvoyRefilling(t, apptest.ReadOnlyTable(), target, apitest.DispatchRequest(t, testserver.AgentsHandler(t, refilling.URL), http.MethodGet, target, nil, "alice"), "7")
}
