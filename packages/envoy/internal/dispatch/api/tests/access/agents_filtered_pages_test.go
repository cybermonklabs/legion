//go:build testhooks

package access_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/podview"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/listseed"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func storeFilteredAgentsRoster(t *testing.T, database *store.Store, roster []envoy.Session, projects map[string][]string) {
	t.Helper()
	listed := make([]struct {
		envoy.Session
		Projects *[]string `json:"projects,omitempty"`
	}, len(roster))
	for index, session := range roster {
		listed[index].Session = session
		if scope, present := projects[session.SessionID]; present {
			listed[index].Projects = &scope
		}
	}
	encoded, err := json.Marshal(listed)
	if err != nil {
		t.Fatalf("encode the filtered roster: %v", err)
	}
	if err := storetest.WithoutStatementTimeout(context.Background(), database.Pool, func(tx pgx.Tx) error {
		var sentAt time.Time
		if err := tx.QueryRow(context.Background(),
			`select greatest(now(), coalesce((select sent_at + interval '1 millisecond' from route_roster where id = true), now()))`,
		).Scan(&sentAt); err != nil {
			return err
		}
		var stored bool
		if err := tx.QueryRow(context.Background(), listseed.StoreRosterStatement, true, encoded, sentAt,
			(10 * 365 * 24 * time.Hour).Seconds(), core.RouteRosterSilenceTTL.Seconds(), "", "").Scan(&stored); err != nil {
			return err
		}
		if !stored {
			return fmt.Errorf("the database did not accept the filtered roster")
		}
		return nil
	}); err != nil {
		t.Fatalf("store the filtered roster: %v", err)
	}
}

func filteredSessionIDs(roster []envoy.Session) []string {
	ids := make([]string, len(roster))
	for index, session := range roster {
		ids[index] = session.SessionID
	}
	return ids
}

func filteredRosterByID(roster []envoy.Session) map[string]envoy.Session {
	byID := make(map[string]envoy.Session, len(roster))
	for _, session := range roster {
		byID[session.SessionID] = session
	}
	return byID
}

func filteredPosition(byID map[string]envoy.Session, id string) string {
	session, ok := byID[id]
	if !ok {
		panic("session absent from the filtered roster: " + id)
	}
	return (apitest.RosterRow{LastSeen: session.LastSeen, SessionID: id}).Position()
}

func filteredFollows(session, mark envoy.Session) bool {
	return session.LastSeen < mark.LastSeen || (session.LastSeen == mark.LastSeen && session.SessionID > mark.SessionID)
}

func filteredPrecedes(session, mark envoy.Session) bool {
	return session.LastSeen > mark.LastSeen || (session.LastSeen == mark.LastSeen && session.SessionID < mark.SessionID)
}

func filteredRange(order []string, byID map[string]envoy.Session, after, before *envoy.Session) []string {
	var out []string
	for _, id := range order {
		session := byID[id]
		if after != nil && !filteredFollows(session, *after) {
			continue
		}
		if before != nil && !filteredPrecedes(session, *before) {
			continue
		}
		out = append(out, id)
	}
	return out
}

func requireFilteredAgentsPage(t *testing.T, rig apitest.RecordedRig, request *http.Request, want []string, total, limit int) []storetest.SentStatement {
	t.Helper()
	response, statements := rig.Serve(t, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status %d: %s", request.URL, response.Code, response.Body.String())
	}
	page := apitest.DecodeBody[apitest.AgentsPage](t, response)
	got := apitest.SessionIDsOf(apitest.AgentRowsOf(t, page.Items))
	if !slices.Equal(got, want) || page.Total != total || page.Limit != limit || page.Offset != 0 {
		t.Fatalf("GET %s answered %v, total %d, limit %d, offset %d; want %v, total %d, limit %d, offset 0",
			request.URL, got, page.Total, page.Limit, page.Offset, want, total, limit)
	}
	return statements
}

func requireSingleRosterSnapshot(t *testing.T, reads apitest.RequestReads, what string, limit int) {
	t.Helper()
	pageStatements := 0
	for _, statement := range reads.Statements {
		if statement.Skipped != "" {
			continue
		}
		if statement.Custom[agentRosterTable] != nil || statement.Generic[agentRosterTable] != nil || strings.Contains(statement.Sql, "agent_roster_state") {
			pageStatements++
			if statement.Answered > float64(limit) {
				t.Errorf("%s: the page statement answered %.0f SQL rows, more than its limit %d", what, statement.Answered, limit)
			}
		}
	}
	if pageStatements != 1 {
		t.Errorf("%s: the page and total used %d roster read statements, want one snapshot", what, pageStatements)
	}
}

func requireBoundedRosterRead(t *testing.T, reads apitest.RequestReads, what string, heapBound, entryBound, activityBound int) {
	t.Helper()
	requireHeapAtMost(t, reads, what, agentRosterTable, heapBound)
	requireHeapAtMost(t, reads, what, apitest.AgentActivityTable, activityBound)
	for _, plan := range reads.Plans() {
		roster := plan.Reads[agentRosterTable]
		if roster == nil {
			continue
		}
		if roster.Entries > float64(entryBound) {
			t.Errorf("%s read %.0f index entries of %s on its %s, more than its bound of %d",
				what, roster.Entries, agentRosterTable, plan.Name, entryBound)
		}
	}
}

func querySessionList(t *testing.T, database *store.Store, what, sql string, args ...any) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), sql, args...)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return ids
}

func podSlices(bindings map[string]podview.Binding) (ids, owners []string) {
	ids = make([]string, 0, len(bindings))
	owners = make([]string, 0, len(bindings))
	for id, binding := range bindings {
		ids = append(ids, id)
		owners = append(owners, binding.Owner)
	}
	return ids, owners
}

func TestTheV2FilteredAgentsPagesPreserveRosterVisibility(t *testing.T) {
	t.Parallel()
	database, _ := apitest.RosterTemplate.Open(t)
	apitest.SeedPeople(t, database, "alice", "bob", "carol", "filtered-restricted")
	apitest.SeedExec(t, database, "the filtered roster's private project and restricted member", `
		update projects set owner = 'bob', visibility = 'private' where key = 'LT';
		update people set member_kind = 'restricted' where email = 'filtered-restricted';
		delete from session_projects;
		delete from session_reached_projects;
		delete from session_owners;
		delete from session_projects_filled;
		insert into session_projects_filled default values;
		insert into session_projects (session_id, project_key) values
			('01-mixed', 'LS'), ('01-mixed', 'LT'),
			('02-missing-project', 'LS'), ('02-missing-project', 'MISSING'),
			('03-written-public', 'LS'), ('04-written-private', 'LT'),
			('10-own-alice', 'MISSING'), ('11-own-bob', 'MISSING'),
			('18-pod-written', 'LS'), ('18-pod-written', 'MISSING');
		insert into session_reached_projects (session_id, project_key) values ('16-pod-reached', 'LT');
		insert into session_owners (session_id, login) values
			('14-stored-alice', 'alice'), ('15-stored-bob', 'bob'),
			('20-shared-owners', 'alice'), ('20-shared-owners', 'bob')`)
	ids := []string{
		"01-mixed", "02-missing-project", "03-written-public", "04-written-private",
		"05-listener-empty", "06-listener-missing", "07-listener-public", "08-listener-private",
		"09-listener-mixed", "10-own-alice", "11-own-bob", "12-pod-alice", "13-pod-bob",
		"14-stored-alice", "15-stored-bob", "16-pod-reached", "17-pod-listed", "18-pod-written",
		"19-overlap", "20-shared-owners",
	}
	roster := make([]envoy.Session, len(ids))
	for index, id := range ids {
		roster[index] = envoy.Session{
			SessionID: id, LastSeen: listseed.Epoch.UnixMilli() - int64(index/2)*1000,
			Roles: []string{}, Capabilities: []string{}, State: envoy.StateLive,
		}
	}
	byID := filteredRosterByID(roster)
	projects := map[string][]string{
		"01-mixed": {"LS"}, "02-missing-project": {},
		"03-written-public": {"LT"}, "04-written-private": {"LS"},
		"05-listener-empty": {}, "07-listener-public": {"LS"},
		"08-listener-private": {"LT"}, "09-listener-mixed": {"LS", "LT"},
		"10-own-alice": {}, "11-own-bob": {}, "17-pod-listed": {"LT"}, "19-overlap": {},
	}
	pods := &apitest.FakePodReader{BindingsField: map[string]podview.Binding{
		"12-pod-alice": {Owner: "alice"}, "13-pod-bob": {Owner: "bob"},
		"14-stored-alice": {Owner: "bob"}, "15-stored-bob": {Owner: "alice"},
		"16-pod-reached": {Owner: "alice"}, "17-pod-listed": {Owner: "alice"},
		"18-pod-written": {Owner: "alice"}, "19-overlap": {Owner: "alice"},
		"20-shared-owners":     {Owner: "alice"},
		"21-pod-not-on-roster": {Owner: "alice"},
	}}
	storeFilteredAgentsRoster(t, database, roster, projects)
	broker := ciphertokentest.NewStubBroker(t)
	rig := newRecordedRig(t, database, testserver.TestServerOptions{PodView: pods, BrokerTokens: apitest.StubBrokerTokens(t, broker)}, roster)

	t.Run("restricted member refused before page query", func(t *testing.T) {
		response, statements := rig.Serve(t, apitest.NewDispatchRequest(t, http.MethodGet, "/api/v2/agents?limit=3", nil, "filtered-restricted"))
		apitest.WantAccess(t, "a restricted member's agent list", response, http.StatusForbidden, apicode.RestrictedMember)
		for _, statement := range statements {
			if strings.Contains(statement.SQL, agentRosterTable) {
				t.Errorf("the restricted member reached the roster page query: %s", apitest.OneLine(statement.SQL))
			}
		}
	})

	readers := []struct {
		name, login, session string
		filled, unfinished   []string
	}{
		{"alice's browser", "alice", "", []string{
			"03-written-public", "05-listener-empty", "07-listener-public", "12-pod-alice", "14-stored-alice", "19-overlap",
		}, []string{"12-pod-alice", "14-stored-alice", "19-overlap"}},
		{"bob's browser", "bob", "", []string{
			"01-mixed", "03-written-public", "04-written-private", "05-listener-empty", "07-listener-public",
			"08-listener-private", "09-listener-mixed", "13-pod-bob", "15-stored-bob", "17-pod-listed", "19-overlap",
		}, []string{"13-pod-bob", "15-stored-bob"}},
		{"alice's own session", "alice", "10-own-alice", []string{
			"03-written-public", "05-listener-empty", "07-listener-public", "10-own-alice", "19-overlap",
		}, []string{"10-own-alice"}},
		{"bob's own session", "bob", "11-own-bob", []string{
			"01-mixed", "03-written-public", "04-written-private", "05-listener-empty", "07-listener-public",
			"08-listener-private", "09-listener-mixed", "11-own-bob", "17-pod-listed", "19-overlap",
		}, []string{"11-own-bob"}},
	}
	for index, reader := range readers {
		t.Run(reader.name, func(t *testing.T) {
			request := func(target string) *http.Request {
				return apitest.NewDispatchRequest(t, http.MethodGet, target, nil, reader.login)
			}
			if reader.session != "" {
				caller := testserver.NewBrokerCaller(t)
				token := "filtered-roster-" + strconv.Itoa(index)
				named := apitest.LiveNamedToken(caller.Jkt)
				named.Person, named.Session = reader.login, reader.session
				named.Projects = []string{listseed.SecondProject}
				broker.Says(token, named)
				request = func(target string) *http.Request {
					return caller.Presenting(t, http.MethodGet, target, token, nil)
				}
			}
			for _, state := range []struct {
				name, marker string
				want         []string
			}{
				{"filled", `insert into session_projects_filled select now() where not exists (select from session_projects_filled)`, reader.filled},
				{"unfinished", `delete from session_projects_filled`, reader.unfinished},
			} {
				t.Run(state.name, func(t *testing.T) {
					apitest.SeedExec(t, database, state.name+" session projects", state.marker)
					const limit = 2
					var after string
					for from := 0; ; from += limit {
						query := url.Values{"limit": {strconv.Itoa(limit)}}
						if after != "" {
							query.Set("after", after)
						}
						to := min(from+limit, len(state.want))
						statements := requireFilteredAgentsPage(t, rig, request("/api/v2/agents?"+query.Encode()), state.want[from:to], len(state.want), limit)
						requireSingleRosterSnapshot(t, apitest.MeasureRequest(t, database, statements), reader.name+" "+state.name+" forward", limit)
						if to == len(state.want) {
							break
						}
						after = filteredPosition(byID, state.want[to-1])
					}
					before := (apitest.RosterRow{LastSeen: roster[len(roster)-1].LastSeen - 1000, SessionID: ""}).Position()
					for to := len(state.want); to > 0; {
						from := max(0, to-limit)
						query := url.Values{"limit": {strconv.Itoa(limit)}, "before": {before}}
						statements := requireFilteredAgentsPage(t, rig, request("/api/v2/agents?"+query.Encode()), state.want[from:to], len(state.want), limit)
						requireSingleRosterSnapshot(t, apitest.MeasureRequest(t, database, statements), reader.name+" "+state.name+" backward", limit)
						before = filteredPosition(byID, state.want[from])
						to = from
					}
					afterMark, beforeMark := byID[ids[3]], byID[ids[17]]
					between := filteredRange(state.want, byID, &afterMark, &beforeMark)
					query := url.Values{
						"limit":  {strconv.Itoa(limit)},
						"after":  {filteredPosition(byID, ids[3])},
						"before": {filteredPosition(byID, ids[17])},
					}
					statements := requireFilteredAgentsPage(t, rig, request("/api/v2/agents?"+query.Encode()), between[:min(limit, len(between))], len(state.want), limit)
					requireSingleRosterSnapshot(t, apitest.MeasureRequest(t, database, statements), reader.name+" "+state.name+" between", limit)
				})
			}
		})
	}

	t.Run("unfilled state matches whole-roster rule and requires pod arm", func(t *testing.T) {
		apitest.SeedExec(t, database, "clear session_projects_filled", `delete from session_projects_filled`)
		mainRule := `
			select r.session_id
			from agent_roster r
			where r.session_id in (select visible.id from (` + access.RosterSessions("array(select session_id from agent_roster)", "$1") + `) visible)
				or r.session_id in (` + api.OwnedPodSessionsSelectForTest("$2", "$3", "$4") + `)
			order by r.last_seen desc, r.session_id collate "C"`
		shortWithoutPods := `
			select r.session_id
			from agent_roster r
			where r.session_id in (select visible.id from (` +
			access.RosterSessions("case when ($1::jsonb->>'session') is null then '{}'::text[] else array[$1::jsonb->>'session'] end", "$1") +
			`) visible)
			order by r.last_seen desc, r.session_id collate "C"`
		allPodIDs, allPodOwners := podSlices(pods.BindingsField)
		sessionCaller := testserver.NewBrokerCaller(t)
		const sessionToken = "filtered-roster-unfilled-session"
		named := apitest.LiveNamedToken(sessionCaller.Jkt)
		named.Person, named.Session = "alice", "10-own-alice"
		named.Projects = []string{listseed.SecondProject}
		broker.Says(sessionToken, named)

		for _, subject := range []struct {
			name        string
			viewer      model.Viewer
			withPods    bool
			controlFail bool
			request     func(target string) *http.Request
		}{
			{
				name:   "session of the roster",
				viewer: model.Viewer{Person: "alice", Session: "10-own-alice", Open: true, Sees: []string{"LS"}, AnyPrivate: true, Lists: []string{listseed.SecondProject}},
				request: func(target string) *http.Request {
					return sessionCaller.Presenting(t, http.MethodGet, target, sessionToken, nil)
				},
			},
			{
				name:        "viewer with pods",
				viewer:      model.Viewer{Person: "alice", Open: true, Sees: []string{"LS"}, AnyPrivate: true},
				withPods:    true,
				controlFail: true,
				request: func(target string) *http.Request {
					return apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "alice")
				},
			},
			{
				name:     "viewer with neither",
				viewer:   model.Viewer{Person: "carol", Open: true, Sees: []string{"LS"}, AnyPrivate: true},
				withPods: true,
				request: func(target string) *http.Request {
					return apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "carol")
				},
			},
		} {
			t.Run(subject.name, func(t *testing.T) {
				podIDs, podOwners, person := []string{}, []string{}, ""
				if subject.withPods {
					podIDs, podOwners, person = allPodIDs, allPodOwners, subject.viewer.Person
				}
				viewerArg := access.VisibilityArgument(subject.viewer)
				want := querySessionList(t, database, "main whole-roster rule for "+subject.name, mainRule, viewerArg, podIDs, podOwners, person)
				requireFilteredAgentsPage(t, rig, subject.request("/api/v2/agents?limit=200"), want, len(want), 200)
				if len(want) > 1 {
					requireFilteredAgentsPage(t, rig, subject.request("/api/v2/agents?limit=2"), want[:2], len(want), 2)
					requireFilteredAgentsPage(t, rig, subject.request("/api/v2/agents?limit=2&after="+url.QueryEscape(filteredPosition(byID, want[1]))), want[2:], len(want), 2)
				}
				control := querySessionList(t, database, "short form without pods for "+subject.name, shortWithoutPods, viewerArg)
				if subject.controlFail {
					if slices.Equal(control, want) {
						t.Fatalf("the control omitting pods matched main's rule (%v); it must fail for %s", control, subject.name)
					}
				} else if !slices.Equal(control, want) {
					t.Errorf("the short form without pods answered %v, want %v for %s", control, want, subject.name)
				}
			})
		}
	})

	t.Run("unfiltered when no private project exists", func(t *testing.T) {
		apitest.SeedExec(t, database, "make LT public", `update projects set visibility = 'public' where key = 'LT'`)
		for _, login := range []string{"alice", "bob"} {
			statements := requireFilteredAgentsPage(t, rig, apitest.NewDispatchRequest(t, http.MethodGet, "/api/v2/agents?limit=200", nil, login), ids, len(ids), 200)
			requireSingleRosterSnapshot(t, apitest.MeasureRequest(t, database, statements), "public "+login, 200)
		}
	})
}

func TestTheV2FilteredAgentsPagesReadOnlyTheirPageAfterAFullRosterStore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, corpus := apitest.ListPagesTemplate.Open(t)
	if len(corpus.Sessions) != 22890 {
		t.Fatalf("the filtered page fixture holds %d sessions, want 22890", len(corpus.Sessions))
	}
	apitest.SeedPeople(t, database, "alice", "bob", "carol")
	apitest.SeedExec(t, database, "disable autovacuum on agent_roster", `
		alter table agent_roster set (autovacuum_enabled = false, toast.autovacuum_enabled = false);
		delete from session_projects;
		delete from session_reached_projects;
		delete from session_owners;
		delete from session_projects_filled`)
	roster := slices.Clone(corpus.Sessions)
	for index := range roster {
		roster[index].LastSeen += 90000
	}
	podFirst, podSecond, sessionSelf := roster[0], roster[11445], roster[1]
	apitest.SeedExec(t, database, "seed session_projects pairs", `
		insert into session_projects (session_id, project_key)
		select listed.id, case when (listed.position - 1) % 2 = 0 then 'LT' else 'LS' end
		from unnest($1::text[]) with ordinality as listed(id, position)
		where listed.id <> $2 and listed.id <> $3`,
		filteredSessionIDs(roster), podFirst.SessionID, podSecond.SessionID)
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `analyze session_projects`); err != nil {
		t.Fatalf("analyze session_projects: %v", err)
	}

	snapshot, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin the snapshot before the full roster store: %v", err)
	}
	defer func() { _ = snapshot.Rollback(ctx) }()
	var held int
	if err := snapshot.QueryRow(ctx, `select count(*) from agent_roster`).Scan(&held); err != nil || held != 22890 {
		t.Fatalf("hold the pre-store roster: %d sessions, %v; want 22890", held, err)
	}
	storeFilteredAgentsRoster(t, database, roster, nil)

	pods := &apitest.FakePodReader{BindingsField: map[string]podview.Binding{
		podFirst.SessionID:  {Owner: "alice"},
		podSecond.SessionID: {Owner: "alice"},
	}}
	broker := ciphertokentest.NewStubBroker(t)
	sessionCaller := testserver.NewBrokerCaller(t)
	const sessionToken = "filtered-scale-bob-session"
	named := apitest.LiveNamedToken(sessionCaller.Jkt)
	named.Person, named.Session = "bob", sessionSelf.SessionID
	named.Projects = []string{listseed.ListsProject}
	broker.Says(sessionToken, named)
	rig := newRecordedRig(t, database, testserver.TestServerOptions{PodView: pods, BrokerTokens: apitest.StubBrokerTokens(t, broker)}, roster)

	byID := filteredRosterByID(roster)
	fullOrder := rosterOrder(roster)
	oldestSeen := rosterOldestSeen(roster)
	const limit = 200

	t.Run("no private project", func(t *testing.T) {
		middle, end := len(fullOrder)/2, len(fullOrder)-90
		for _, page := range []struct {
			name     string
			query    url.Values
			from, to int
		}{
			{"first", url.Values{}, 0, limit},
			{"middle", url.Values{"after": {filteredPosition(byID, fullOrder[middle-1])}}, middle, middle + limit},
			{"last", url.Values{"after": {filteredPosition(byID, fullOrder[end-1])}}, end, len(fullOrder)},
			{"backwards first", url.Values{"before": {filteredPosition(byID, fullOrder[limit])}}, 0, limit},
			{"backwards middle", url.Values{"before": {filteredPosition(byID, fullOrder[middle])}}, middle - limit, middle},
			{"backwards last", url.Values{"before": {(apitest.RosterRow{LastSeen: oldestSeen - 1000, SessionID: ""}).Position()}}, len(fullOrder) - limit, len(fullOrder)},
			{"between", url.Values{"after": {filteredPosition(byID, fullOrder[middle-1])}, "before": {filteredPosition(byID, fullOrder[middle+100])}}, middle, middle + 100},
			{"past last", url.Values{"after": {filteredPosition(byID, fullOrder[len(fullOrder)-1])}}, len(fullOrder), len(fullOrder)},
		} {
			t.Run(page.name, func(t *testing.T) {
				page.query.Set("limit", strconv.Itoa(limit))
				target := "/api/v2/agents?" + page.query.Encode()
				statements := requireFilteredAgentsPage(t, rig, apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "alice"), fullOrder[page.from:page.to], len(fullOrder), limit)
				reads := apitest.MeasureRequest(t, database, statements)
				reads.Log(t, "public "+page.name)
				requireBoundedRosterRead(t, reads, target, agentsPageHeapBound(limit, 1), agentsPageHeapBound(limit, 1), limit)
				requireSingleRosterSnapshot(t, reads, target, limit)
			})
		}
	})

	apitest.SeedExec(t, database, "make LS private for bob", `update projects set owner = 'bob', visibility = 'private' where key = 'LS'`)

	t.Run("private project without marker", func(t *testing.T) {
		apitest.SeedExec(t, database, "ensure session_projects_filled absent", `delete from session_projects_filled`)
		middleMark := byID[fullOrder[len(fullOrder)/2]]
		endMark := byID[fullOrder[len(fullOrder)-90]]
		nearStartMark := byID[fullOrder[limit]]
		nearEndMark := byID[fullOrder[len(fullOrder)-limit]]
		alicePods := rosterOrder([]envoy.Session{podFirst, podSecond})
		for _, reader := range []struct {
			name    string
			want    []string
			request func(target string) *http.Request
		}{
			{"alice with pods", alicePods, func(target string) *http.Request {
				return apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "alice")
			}},
			{"bob's own session", []string{sessionSelf.SessionID}, func(target string) *http.Request {
				return sessionCaller.Presenting(t, http.MethodGet, target, sessionToken, nil)
			}},
			{"carol with neither", nil, func(target string) *http.Request {
				return apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "carol")
			}},
		} {
			t.Run(reader.name, func(t *testing.T) {
				rosterBound := max(len(reader.want), 1)*4 + 4
				for _, page := range []struct {
					name          string
					query         url.Values
					after, before *envoy.Session
				}{
					{"first", url.Values{}, nil, nil},
					{"middle", url.Values{"after": {filteredPosition(byID, middleMark.SessionID)}}, &middleMark, nil},
					{"last", url.Values{"after": {filteredPosition(byID, endMark.SessionID)}}, &endMark, nil},
					{"backwards middle", url.Values{"before": {filteredPosition(byID, middleMark.SessionID)}}, nil, &middleMark},
					{"backwards last", url.Values{"before": {(apitest.RosterRow{LastSeen: oldestSeen - 1000, SessionID: ""}).Position()}}, nil, nil},
					{"between", url.Values{"after": {filteredPosition(byID, nearStartMark.SessionID)}, "before": {filteredPosition(byID, nearEndMark.SessionID)}}, &nearStartMark, &nearEndMark},
				} {
					t.Run(page.name, func(t *testing.T) {
						page.query.Set("limit", strconv.Itoa(limit))
						target := "/api/v2/agents?" + page.query.Encode()
						want := filteredRange(reader.want, byID, page.after, page.before)
						statements := requireFilteredAgentsPage(t, rig, reader.request(target), want, len(reader.want), limit)
						reads := apitest.MeasureRequest(t, database, statements)
						reads.Log(t, "unfilled "+reader.name+" "+page.name)
						requireBoundedRosterRead(t, reads, target, rosterBound, rosterBound, max(len(reader.want), 1))
						requireSingleRosterSnapshot(t, reads, target, limit)
					})
				}
			})
		}
	})

	t.Run("private project with filled marker", func(t *testing.T) {
		apitest.SeedExec(t, database, "mark session_projects_filled", `insert into session_projects_filled default values`)
		var aliceVisible, bobVisible []envoy.Session
		for index, session := range roster {
			if session.SessionID == podFirst.SessionID || session.SessionID == podSecond.SessionID {
				aliceVisible = append(aliceVisible, session)
				continue
			}
			bobVisible = append(bobVisible, session)
			if index%2 == 0 {
				aliceVisible = append(aliceVisible, session)
			}
		}
		for _, reader := range []struct {
			login string
			order []string
		}{
			{"alice", rosterOrder(aliceVisible)},
			{"bob", rosterOrder(bobVisible)},
		} {
			t.Run(reader.login, func(t *testing.T) {
				middle, end := len(reader.order)/2, len(reader.order)-90
				for _, page := range []struct {
					name     string
					query    url.Values
					from, to int
				}{
					{"first", url.Values{}, 0, limit},
					{"middle", url.Values{"after": {filteredPosition(byID, reader.order[middle-1])}}, middle, middle + limit},
					{"last", url.Values{"after": {filteredPosition(byID, reader.order[end-1])}}, end, len(reader.order)},
					{"backwards middle", url.Values{"before": {filteredPosition(byID, reader.order[middle])}}, middle - limit, middle},
					{"backwards last", url.Values{"before": {(apitest.RosterRow{LastSeen: oldestSeen - 1000, SessionID: ""}).Position()}}, len(reader.order) - limit, len(reader.order)},
					{"between", url.Values{"after": {filteredPosition(byID, reader.order[middle-1])}, "before": {filteredPosition(byID, reader.order[middle+100])}}, middle, middle + 100},
				} {
					t.Run(page.name, func(t *testing.T) {
						page.query.Set("limit", strconv.Itoa(limit))
						target := "/api/v2/agents?" + page.query.Encode()
						statements := requireFilteredAgentsPage(t, rig, apitest.NewDispatchRequest(t, http.MethodGet, target, nil, reader.login), reader.order[page.from:page.to], len(reader.order), limit)
						reads := apitest.MeasureRequest(t, database, statements)
						reads.Log(t, "filled "+reader.login+" "+page.name)
						requireSingleRosterSnapshot(t, reads, target, limit)
					})
				}
			})
		}
	})
}

func TestOwnedPodSessionsReadsTheListenerProjectsOnceAcrossThreeHundredBindings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, corpus := apitest.ListPagesTemplate.Open(t)
	if len(corpus.Sessions) != 22890 {
		t.Fatalf("the pod buffer fixture holds %d sessions, want 22890", len(corpus.Sessions))
	}
	apitest.SeedPeople(t, database, "alice", "bob")
	apitest.SeedExec(t, database, "private project and empty session-project state", `
		insert into projects (key, name, default_assignee) values
			('PUBONE', 'Public One', 'alice'),
			('PUBTWO', 'Public Two', 'alice')
		on conflict (key) do nothing;
		update projects set owner = 'bob', visibility = 'private' where key = 'LS';
		delete from session_projects;
		delete from session_reached_projects;
		delete from session_owners;
		delete from session_projects_filled`)

	projects := make(map[string][]string, len(corpus.Sessions))
	for index, session := range corpus.Sessions {
		if index%2 == 0 {
			projects[session.SessionID] = []string{}
		} else {
			projects[session.SessionID] = []string{"PUBONE", "PUBTWO", fmt.Sprintf("PROJECT-%05d", index)}
		}
	}
	storeFilteredAgentsRoster(t, database, corpus.Sessions, projects)
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `vacuum analyze route_roster_session_projects`); err != nil {
		t.Fatalf("vacuum analyze route_roster_session_projects: %v", err)
	}
	var toastPages int64
	if err := database.Pool.QueryRow(ctx, `
		select pg_relation_size(c.reltoastrelid) / 8192
		from pg_class c
		where c.relname = 'route_roster_session_projects' and c.relnamespace = 'public'::regnamespace`,
	).Scan(&toastPages); err != nil {
		t.Fatalf("measure route_roster_session_projects toast size: %v", err)
	}
	if toastPages < 16 {
		t.Fatalf("route_roster_session_projects uses %d TOAST pages, want at least 16 so repeated detoasting is visible", toastPages)
	}

	const (
		totalBindings = 300
		ownedEmpty    = 200
		ownedListed   = 50
		otherOwner    = 50
		bufferBound   = 2000
	)
	podIDs := make([]string, 0, totalBindings)
	podOwners := make([]string, 0, totalBindings)
	bindings := make(map[string]podview.Binding, totalBindings)
	wantSessions := make([]envoy.Session, 0, ownedEmpty)
	for i := range ownedEmpty {
		session := corpus.Sessions[2*i]
		podIDs = append(podIDs, session.SessionID)
		podOwners = append(podOwners, "alice")
		bindings[session.SessionID] = podview.Binding{Owner: "alice"}
		wantSessions = append(wantSessions, session)
	}
	for i := range ownedListed {
		session := corpus.Sessions[2*i+1]
		podIDs = append(podIDs, session.SessionID)
		podOwners = append(podOwners, "alice")
		bindings[session.SessionID] = podview.Binding{Owner: "alice"}
	}
	for i := range otherOwner {
		session := corpus.Sessions[2*(ownedEmpty+i)]
		podIDs = append(podIDs, session.SessionID)
		podOwners = append(podOwners, "bob")
		bindings[session.SessionID] = podview.Binding{Owner: "bob"}
	}

	got := querySessionList(t, database, "warm ownedPodSessionsStatement", api.OwnedPodSessionsStatementForTest, podIDs, podOwners, "alice")
	wantSorted := filteredSessionIDs(wantSessions)
	slices.Sort(got)
	slices.Sort(wantSorted)
	if !slices.Equal(got, wantSorted) {
		t.Fatalf("ownedPodSessionsStatement answered %d sessions, want %d unprojected alice pods", len(got), len(wantSorted))
	}

	plan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, api.OwnedPodSessionsStatementForTest, []string{"set local jit = off"}, podIDs, podOwners, "alice")
	top := explaintest.Nodes(t, plan)[0]
	shared := top.SharedHitBlocks + top.SharedReadBlocks
	t.Logf("ownedPodSessionsStatement over %d bindings (%d TOAST pages): %.0f shared buffers (%.0f hit, %.0f read)",
		totalBindings, toastPages, shared, top.SharedHitBlocks, top.SharedReadBlocks)
	if shared > bufferBound {
		t.Errorf("ownedPodSessionsStatement touched %.0f shared buffers (%.0f hit, %.0f read), more than the bound of %d",
			shared, top.SharedHitBlocks, top.SharedReadBlocks, bufferBound)
	}

	rig := newRecordedRig(t, database, testserver.TestServerOptions{PodView: &apitest.FakePodReader{BindingsField: bindings}}, corpus.Sessions)
	wantOrder := rosterOrder(wantSessions)
	requireFilteredAgentsPage(t, rig, apitest.NewDispatchRequest(t, http.MethodGet, "/api/v2/agents?limit=200", nil, "alice"), wantOrder, len(wantOrder), 200)
}

func rosterOldestSeen(roster []envoy.Session) int64 {
	oldest := roster[0].LastSeen
	for _, session := range roster[1:] {
		oldest = min(oldest, session.LastSeen)
	}
	return oldest
}
