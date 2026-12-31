//go:build testhooks

package conversations_test

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/listenerwire"
)

// GET /api/v1/agents writes its body from the roster's listing (agentsListing), and that body is,
// byte for byte, the one WriteJSON wrote for the []agentResponse the list built before the
// listing: the roster's sessions sorted stably newest heartbeat first, then by session id, each
// agentAnswerRow of its session and its kept counts. It holds for the listener's own answer, for
// rosters a listener's JSON cannot carry (nil lists, bytes that are not UTF-8), for a roster whose
// body is many times the list's 64 KiB writer, for each built as a literal with no listing, and
// for the empty roster. Each roster is listed twice with other counts held between the two, so
// the second list, served by the listing the first built, answers the counts agent_activity holds
// by then.
func TestAgentsListWritesWhatWriteJSONWroteForItsRowsOnEveryRoster(t *testing.T) {
	t.Parallel()
	everyCase, bulk := agentsListEveryCase(), agentsListBulk()
	first, second := agentsListActivity(everyCase, bulk)
	listenerURL, _ := apitest.SessionsListener(t, apitest.ListenerAnswer(t, everyCase))
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listenerURL})
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))) = apitest.PastTheRun
	list := func() *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/agents", nil, "alice")
	}

	holdAgentActivity(t, database, first)
	listed := list()
	fetched := builtRouteRoster(served)
	if len(core.RouteRosterSessionsForTest(&fetched)) != len(everyCase) {
		t.Fatalf("the roster the listener's answer built holds %d sessions, want the %d it sent", len(core.RouteRosterSessionsForTest(&fetched)), len(everyCase))
	}
	requireAgentsListAnswered(t, listed, agentsListBeforeTheListing(core.RouteRosterSessionsForTest(&fetched), first), "the listener's answer")
	holdAgentActivity(t, database, second)
	requireAgentsListAnswered(t, list(), agentsListBeforeTheListing(core.RouteRosterSessionsForTest(&fetched), second), "the listener's answer, listed again")

	sent := fetched.SentAt()
	for _, row := range []struct {
		what       string
		sessions   []envoy.Session
		holds      []string
		longerThan int
	}{
		{
			what: "a roster of every case of a row", sessions: everyCase,
			holds: []string{`\u003c`, `\u003e`, `\u0026`, `\u2028`, `\u2029`, "\ufffd", `\"`, `\\`, `\t`, `\u0001`, "\x7f",
				`"roles":null`, `"capabilities":[]`, `"layout"`, `"host":""`, `"last_activity":null`},
		},
		{what: "a roster of many times the list's 64 KiB writer", sessions: bulk, longerThan: 8 * 64 << 10},
		{what: "the empty roster", sessions: nil},
	} {
		for _, literal := range []bool{false, true} {
			what, roster := row.what, core.BuildRouteRosterForTest(row.sessions)
			if literal {
				what, roster = row.what+" built as a literal", core.RouteRoster{Answered: true, Sessions: row.sessions}
			}
			sent = sent.Add(time.Second)
			core.ServerStoreRouteRosterForTest(served.Server, t.Context(), sent, roster)
			if kept := builtRouteRoster(served); !kept.SentAt().Equal(sent) {
				t.Fatalf("%s: the server holds the roster sent at %s, want the one stored at %s", what, kept.SentAt(), sent)
			}
			fractions := map[int]bool{}
			for index, kept := range []map[string]access.AgentActivityForTest{first, second} {
				holdAgentActivity(t, database, kept)
				want := agentsListBeforeTheListing(row.sessions, kept)
				for _, text := range row.holds {
					if !strings.Contains(want.Body.String(), text) {
						t.Fatalf("%s: the list WriteJSON wrote holds no %q", what, text)
					}
				}
				if want.Body.Len() <= row.longerThan {
					t.Fatalf("%s: the list WriteJSON wrote is %d bytes, want more than %d", what, want.Body.Len(), row.longerThan)
				}
				for _, match := range agentsListTimes.FindAllStringSubmatch(want.Body.String(), -1) {
					fractions[len(match[1])] = true
				}
				requireAgentsListAnswered(t, list(), want, fmt.Sprintf("%s, list %d", what, index+1))
			}
			for length := range 7 {
				if len(row.sessions) > 0 && !fractions[length] {
					t.Fatalf("%s: the two lists WriteJSON wrote hold no time with a fraction of %d digits (0 for a whole second), want one of each length from 0 to 6: agentsListActivity's times no longer cover them", what, length)
				}
			}
		}
	}
}

// Two callers read the agents of one stored roster, the one who sees less first: each gets their own
// roles, and the shared bytes of GET /api/v1/agents stay whole. A role that names a hidden project
// selects no session of /agents/states, alone or beside another. The projects of the roles are read
// once a request while a project is private, and not at all when none is.
func TestTwoCallersReadTheirOwnRolesFromOneStoredRoster(t *testing.T) {
	t.Parallel()
	const held, other, hiddenRole, nobodysRole = "session-of-SEEN-0001", "session-of-SEEN-0002", "legion-hidden-tester", "legion-hidden-planner"
	seenRoles, everyRole := []string{"legion-seen-tester"}, []string{hiddenRole, "legion-seen-tester"}
	f := testserver.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{}), func(f *testserver.SightFixture) {
		apitest.SeedExec(t, f.Rig.Database, "place both sessions in SEEN",
			`insert into session_projects (session_id, project_key) values ($1, $3), ($2, $3)`, held, other, apitest.SightSeen)
	})
	listenerURL, calls := apitest.SessionsListener(t, apitest.ListenerAnswer(t, []envoy.Session{
		{SessionID: held, Title: "<held> & shown", MachineID: "box", Roles: everyRole, Capabilities: []string{}, LastSeen: 200, State: envoy.StateLive},
		{SessionID: other, Title: "beside it", MachineID: "box", Roles: []string{"planner"}, Capabilities: []string{}, LastSeen: 100, State: envoy.StateLive},
	}))
	sent := &storetest.SentStatements{}
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: storetest.SentStore(t, f.Rig.Database, sent), EnvoyURL: listenerURL})
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))) = apitest.PastTheRun
	rig := apitest.RecordedRig{Handler: handler, Database: f.Rig.Database, Sent: sent}
	private := true
	read := func(path, login string) *httptest.ResponseRecorder {
		t.Helper()
		response, statements := rig.Serve(t, apitest.NewDispatchRequest(t, http.MethodGet, path, nil, login))
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s as %s: %d %s", path, login, response.Code, response.Body)
		}
		reads, want := 0, 0
		for _, statement := range statements {
			if strings.Contains(statement.SQL, "named(key)") {
				reads++
			}
		}
		if private {
			want = 1
		}
		if reads != want {
			t.Errorf("GET %s as %s read the projects of the roles %d times, want %d", path, login, reads, want)
		}
		return response
	}

	for _, login := range []string{apitest.SightOutsider, apitest.SightControl, apitest.SightOutsider, apitest.SightControl} {
		got := read("/api/v1/agents", login)
		sessions := slices.Clone(builtRouteRoster(served).Sessions)
		for index := range sessions {
			if login == apitest.SightOutsider && sessions[index].SessionID == held {
				sessions[index].Roles = seenRoles
			}
		}
		requireAgentsListAnswered(t, got, agentsListBeforeTheListing(sessions, nil), "the stored roster as "+login)
	}
	if asked := calls.Load(); asked != 1 {
		t.Errorf("the lists asked the listener %d times, want one stored roster for all", asked)
	}

	type agent struct {
		SessionID string   `json:"session_id"`
		Roles     []string `json:"roles"`
	}
	requireAgents := func(path, login string, want ...agent) {
		t.Helper()
		got := apitest.DecodeBody[core.PageForTest[agent]](t, read(path, login)).Items
		if !slices.EqualFunc(got, want, func(a, b agent) bool { return a.SessionID == b.SessionID && slices.Equal(a.Roles, b.Roles) }) {
			t.Errorf("GET %s as %s lists %+v, want %+v", path, login, got, want)
		}
	}
	whole, shorter, beside := agent{held, everyRole}, agent{held, seenRoles}, agent{other, []string{"planner"}}
	requireAgents("/api/v2/agents", apitest.SightOutsider, shorter, beside)
	requireAgents("/api/v2/agents", apitest.SightControl, whole, beside)
	for _, version := range []string{"/api/v1", "/api/v2"} {
		states := version + "/agents/states?"
		requireAgents(states+"id="+held, apitest.SightOutsider, shorter)
		requireAgents(states+"id="+held, apitest.SightControl, whole)
		requireAgents(states+"role=legion-seen-tester", apitest.SightOutsider, shorter)
		requireAgents(states+"role="+hiddenRole, apitest.SightOutsider)
		requireAgents(states+"role="+nobodysRole, apitest.SightOutsider)
		requireAgents(states+"role="+hiddenRole, apitest.SightControl, whole)
		requireAgents(states+"role="+hiddenRole+"&role=planner", apitest.SightOutsider, beside)
	}

	f.HiddenNoLonger(t)
	private = false
	requireAgentsListAnswered(t, read("/api/v1/agents", apitest.SightOutsider),
		agentsListBeforeTheListing(builtRouteRoster(served).Sessions, nil), "the stored roster once no project is private")
	requireAgents("/api/v2/agents", apitest.SightOutsider, whole, beside)
	requireAgents("/api/v2/agents/states?role="+hiddenRole, apitest.SightOutsider, whole)
}

// TestTheAgentsListsCountLiveForAReaderWhoDoesNotSeeEveryRow holds a kept row that is wrong on purpose. While a project is
// private, both readers get what asks and events hold, and once none is, the kept row.
func TestTheAgentsListsCountLiveForAReaderWhoDoesNotSeeEveryRow(t *testing.T) {
	t.Parallel()
	const session = "session-of-SEEN-0001"
	newest, wrong := time.Date(2026, 12, 4, 11, 0, 0, 0, time.UTC), time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	f := testserver.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{}), func(f *testserver.SightFixture) {
		apitest.SeedExec(t, f.Rig.Database, "place the session in SEEN",
			`insert into session_projects (session_id, project_key) values ($1, $2)`, session, apitest.SightSeen)
		apitest.SeedExec(t, f.Rig.Database, "open one ask of the session on each project's issue", `
			insert into asks (issue_key, author, question, state)
			select key, jsonb_build_object('kind', 'session', 'id', $2::text), 'A question', 'open' from unnest($1::text[]) key`,
			[]string{f.Seen.Issue, f.Hidden.Issue}, session)
		apitest.SeedExec(t, f.Rig.Database, "write the session's newest event", `
			insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			select $1::text, max(seq) + 1, 'message.created', jsonb_build_object('kind', 'session', 'id', $2::text), '{}', false, $3::timestamptz
			from events where issue_key = $1::text`, f.Seen.Issue, session, newest)
	})
	holdAgentActivity(t, f.Rig.Database, map[string]access.AgentActivityForTest{
		session: *access.NewAgentActivityForTest(access.AgentActivityFieldsForTest{OpenAsks: 7, LastActivity: &wrong}),
	})
	listenerURL, _ := apitest.SessionsListener(t, apitest.ListenerAnswer(t, []envoy.Session{
		{SessionID: session, MachineID: "box", Roles: []string{}, Capabilities: []string{}, LastSeen: 100, State: envoy.StateLive},
	}))
	handler, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: f.Rig.Database, EnvoyURL: listenerURL})

	type agent struct {
		OpenAsks     int       `json:"open_asks"`
		LastActivity time.Time `json:"last_activity"`
	}
	requireLists := func(when string, want agent) {
		t.Helper()
		for _, login := range []string{apitest.SightControl, apitest.SightOutsider} {
			first := apitest.DecodeBody[[]agent](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/agents", nil, login))
			second := apitest.DecodeBody[core.PageForTest[agent]](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/agents", nil, login)).Items
			for version, listed := range map[string][]agent{"v1": first, "v2": second} {
				if len(listed) != 1 || listed[0].OpenAsks != want.OpenAsks || !listed[0].LastActivity.Equal(want.LastActivity) {
					t.Errorf("%s: %s of the agents as %s lists %+v, want the one session with %+v", when, version, login, listed, want)
				}
			}
		}
	}
	requireLists("while a project is private", agent{2, newest})
	f.HiddenNoLonger(t)
	requireLists("once no project is private", agent{7, wrong})
}

var agentsListTimes = regexp.MustCompile(`"last_activity":"[^".]*(?:\.([0-9]+))?Z"`)

func agentsListBeforeTheListing(sessions []envoy.Session, kept map[string]access.AgentActivityForTest) *httptest.ResponseRecorder {
	sorted := slices.Clone(sessions)
	sort.SliceStable(sorted, func(left, right int) bool {
		if sorted[left].LastSeen != sorted[right].LastSeen {
			return sorted[left].LastSeen > sorted[right].LastSeen
		}
		return sorted[left].SessionID < sorted[right].SessionID
	})
	rows := make([]core.AgentResponseForTest, 0, len(sorted))
	for _, session := range sorted {
		rows = append(rows, access.AgentAnswerRowForTest(session, kept[session.SessionID]))
	}
	answer := httptest.NewRecorder()
	core.WriteJSON(answer, http.StatusOK, rows)
	return answer
}

func requireAgentsListAnswered(t *testing.T, got, want *httptest.ResponseRecorder, what string) {
	t.Helper()
	if got.Code != want.Code || got.Header().Get("Content-Type") != want.Header().Get("Content-Type") {
		t.Fatalf("%s: GET /api/v1/agents answered %d %q: %.500s, want %d %q", what,
			got.Code, got.Header().Get("Content-Type"), got.Body.String(), want.Code, want.Header().Get("Content-Type"))
	}
	answered, wrote := got.Body.Bytes(), want.Body.Bytes()
	if bytes.Equal(answered, wrote) {
		return
	}
	at := 0
	for at < min(len(answered), len(wrote)) && answered[at] == wrote[at] {
		at++
	}
	from := max(at-80, 0)
	t.Fatalf("%s: GET /api/v1/agents answered %d bytes and WriteJSON wrote %d, which differ from byte %d:\nanswered %q\n   wrote %q",
		what, len(answered), len(wrote), at, answered[from:min(at+80, len(answered))], wrote[from:min(at+80, len(wrote))])
}

func builtRouteRoster(served *api.ServerForTest) core.RouteRosterForTest {
	core.RosterCacheMuForTest(api.ServerRostersForTest(served)).Lock()
	defer core.RosterCacheMuForTest(api.ServerRostersForTest(served)).Unlock()
	return (*core.RosterCacheBuiltForTest(api.ServerRostersForTest(served)))
}

func holdAgentActivity(t *testing.T, database *store.Store, kept map[string]access.AgentActivityForTest) {
	t.Helper()
	ids := make([]string, 0, len(kept))
	asks := make([]int, 0, len(kept))
	times := make([]*time.Time, 0, len(kept))
	for id, activity := range kept {
		ids = append(ids, id)
		asks = append(asks, access.AgentActivityOpenAsksForTest(&activity))
		times = append(times, access.AgentActivityLastActivityForTest(&activity))
	}
	if _, err := database.Pool.Exec(t.Context(), `delete from agent_activity`); err != nil {
		t.Fatalf("empty agent_activity: %v", err)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		insert into agent_activity (session_id, open_asks, last_activity)
		select * from unnest($1::text[], $2::integer[], $3::timestamptz[])`, ids, asks, times); err != nil {
		t.Fatalf("hold %d rows of agent_activity: %v", len(kept), err)
	}
}

func agentsListActivity(rosters ...[]envoy.Session) (first, second map[string]access.AgentActivityForTest) {
	ids := []string{"ses-listed-nowhere"}
	for _, roster := range rosters {
		for _, session := range roster {
			ids = append(ids, session.SessionID)
		}
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	zone := time.FixedZone("UTC+2", 2*60*60)
	fractions := [...]time.Duration{0, 100_000, 120_000, 123_000, 123_400, 123_450, 123_456}
	step := 0
	at := func() *time.Time {
		at := time.Date(2026, 12, 4, 11, 0, 0, 0, zone).
			Add(time.Duration(step)*time.Second + fractions[step%len(fractions)]*time.Microsecond)
		step++
		return &at
	}
	first, second = map[string]access.AgentActivityForTest{}, map[string]access.AgentActivityForTest{}
	for index, id := range ids {
		switch index % 3 {
		case 0:
			second[id] = *access.NewAgentActivityForTest(access.AgentActivityFieldsForTest{OpenAsks: index%5 + 1})
		case 1:
			first[id] = *access.NewAgentActivityForTest(access.AgentActivityFieldsForTest{OpenAsks: index%5 + 1})
			second[id] = *access.NewAgentActivityForTest(access.AgentActivityFieldsForTest{OpenAsks: index % 4, LastActivity: at()})
		default:
			first[id] = *access.NewAgentActivityForTest(access.AgentActivityFieldsForTest{OpenAsks: index % 4, LastActivity: at()})
		}
	}
	return first, second
}

func agentsListEveryCase() []envoy.Session {
	place := &listenerwire.TmuxPlace{
		Socket: "/tmp/tmux-1000/<default>", ServerPID: "4242", SessionName: `work "&" play`, WindowID: "@3",
		WindowIndex: 2, WindowName: "edit\u2028view", PaneID: "%7", PaneIndex: 1, Layout: "b25d,80x24,0,0{40x24,0,0,7}", Zoomed: true,
	}
	unlaid := &listenerwire.TmuxPlace{Socket: `C:\tmux\`, ServerPID: "17", SessionName: "half \xc3 rune", WindowID: "@0", PaneID: "%0"}
	return []envoy.Session{
		{
			SessionID: "ses-controls", Title: "tab\tline\nfeed\rreturn\x01\x1f\x7f", Dir: "/w/é 🚀", MachineID: "box-c", Host: "host-c",
			Roles: []string{}, Capabilities: []string{}, LastSeen: 0, State: envoy.StateStopped,
		},
		{
			SessionID: "ses-tie-c", Title: "third of the tie by id", MachineID: "box-t", Host: "host-t",
			Roles: []string{"sre"}, Capabilities: []string{}, LastSeen: 100, State: envoy.StateLive,
		},
		{
			SessionID: "ses-dup", Title: "the listener's first entry", MachineID: "box-d", Host: "host-d1",
			Roles: []string{}, Capabilities: []string{}, LastSeen: 100, State: envoy.StateLive,
		},
		{
			SessionID: "ses-html", Title: "<b>bold</b> & <script>x</script>", Dir: "/w/a&b", MachineID: "box-a", Host: "host-<a>",
			TmuxPlace: place, Roles: []string{"planner", "<sre>"}, Capabilities: []string{"btw", "a&b"}, LastSeen: 300, State: envoy.StateLive,
		},
		{
			SessionID: "ses-tie-a", Title: "second of the tie by id", MachineID: "box-t", Host: "",
			Roles: []string{}, Capabilities: []string{"btw"}, LastSeen: 100, State: envoy.StateUnresponsive,
		},
		{
			SessionID: "ses-separators", Title: "line\u2028paragraph\u2029end", Dir: "/w/\u2029", MachineID: "box-s",
			LastSeen: 300, State: envoy.StateUnresponsive,
		},
		{
			SessionID: "ses-dup", Title: "the listener's second entry", MachineID: "box-d", Host: "host-d2",
			Roles: []string{"reviewer"}, Capabilities: []string{}, LastSeen: 100, State: envoy.StateLive,
		},
		{
			SessionID: "ses-invalid", Title: "not \xff\xfe UTF-8", Dir: "/w/\xed\xa0\x80", MachineID: "box-\xff",
			TmuxPlace: unlaid, Roles: []string{"\xffrole"}, Capabilities: []string{}, LastSeen: 200, State: "live\xff",
		},
		{
			SessionID: `ses-"quoted"\path`, Title: `say "hi" \n is no newline\`, Dir: `C:\work\"dir"\`,
			Roles: []string{}, Capabilities: []string{`"cap"`, `\`}, LastSeen: 200, State: envoy.StateLive,
		},
		{
			SessionID: "ses-tie-B", Title: "first of the tie by id, byte for byte", MachineID: "box-t", Host: "host-t",
			Capabilities: []string{}, LastSeen: 100, State: envoy.StateLive,
		},
		{
			SessionID: "ses-dup", Title: "a newer entry", MachineID: "box-d",
			Roles: []string{}, Capabilities: []string{}, LastSeen: 400, State: envoy.StateLive,
		},
		{
			SessionID: "ses-before-the-epoch", Title: "a heartbeat before 1970", MachineID: "box-n", Host: "host-n",
			LastSeen: -5, State: envoy.StateLive,
		},
	}
}

func agentsListBulk() []envoy.Session {
	place := &listenerwire.TmuxPlace{
		Socket: "/tmp/tmux-1000/default", ServerPID: "99", SessionName: "bulk", WindowID: "@1",
		WindowIndex: 1, WindowName: "w", PaneID: "%1", Layout: "c0de,80x24,0,0,1",
	}
	sessions := make([]envoy.Session, 0, 1500)
	for index := range 1500 {
		id := index
		if index%50 == 49 {
			id = index - 1
		}
		session := envoy.Session{
			SessionID: fmt.Sprintf("ses-bulk-%04d", id), Title: fmt.Sprintf(`bulk <%d> & "%d" `, index, index) + strings.Repeat("x", index%200),
			Dir: "/work/bulk", MachineID: fmt.Sprintf("box-%d", index%9), Host: fmt.Sprintf("host-%d", index%7),
			Roles: []string{"worker"}, Capabilities: []string{"btw"}, LastSeen: int64(index % 37), State: envoy.StateLive,
		}
		if index%3 == 0 {
			session.TmuxPlace = place
		}
		if index%4 == 0 {
			session.Roles = nil
		}
		if index%5 == 0 {
			session.Host = ""
		}
		sessions = append(sessions, session)
	}
	return sessions
}
