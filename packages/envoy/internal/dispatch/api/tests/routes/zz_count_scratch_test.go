//go:build testhooks

package routes_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestZZCountAgentSets(t *testing.T) { zzSets(t, 0) }

func TestZZTimeAgentSets(t *testing.T) {
	agents := 650000
	if n, err := strconv.Atoi(os.Getenv("ZZ_AGENTS")); err == nil {
		agents = n
	}
	zzSets(t, agents)
}

func zzSets(t *testing.T, agents int) {
	ctx := context.Background()
	var mu sync.Mutex
	var seen []string
	open := func(tb testing.TB, database *store.Store) *store.Store {
		own := storetest.Reopened(t, database, func(config *pgxpool.Config) {
			config.ConnConfig.OnNotice = func(_ *pgconn.PgConn, n *pgconn.Notice) {
				if rest, ok := strings.CutPrefix(n.Message, "AGENTSET "); ok {
					mu.Lock()
					seen = append(seen, strings.Join(strings.Fields(rest), " "))
					mu.Unlock()
				}
			}
		})
		return storetest.Request(t, own)
	}
	roles := &storetest.RequestRoles{}
	world := routedrives.NewDriveRigServing(t, testserver.BesideRequests(t, func() *storetest.RequestRoles { return roles }, open, apptest.RegisterModules))
	world.Seed(t)
	world.SeedReportReads(t)
	world.SeedWorkflowReads(t)
	world.SeedOutsideGrantRead(t)
	testserver.AwaitSettledDocuments(t, world.Raw)
	world.As(t, "alice", http.MethodPost, "/api/v1/artifacts/_test/quiesce", nil, http.StatusOK)
	testserver.AwaitSettledDocuments(t, world.Raw)
	apitest.DrainSearchItems(t, ctx, world.Raw)
	world.As(t, "alice", http.MethodPost, "/api/v1/projects", map[string]any{"key": "HID", "name": "Hidden"}, http.StatusCreated)
	if _, err := world.Raw.Pool.Exec(ctx, `update projects set visibility = 'private', owner = 'bob' where key = 'HID'`); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"dispatch_agents_hidden", "dispatch_agents_own"} {
		var body string
		if err := world.Raw.Pool.QueryRow(ctx, "select pg_get_functiondef(oid) from pg_proc where proname = $1", name).Scan(&body); err != nil {
			t.Fatal(err)
		}
		changed := strings.Replace(body, "\nbegin\n", "\nbegin\n  raise notice 'AGENTSET %', current_query();\n", 1)
		if changed == body {
			t.Fatal("no begin in " + body)
		}
		conn, err := pgx.ConnectConfig(ctx, world.Raw.Pool.Config().ConnConfig.Copy())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(ctx, changed); err != nil {
			t.Fatal(err)
		}
		_ = conn.Close(ctx)
	}
	rows, drives, _ := drivenRows(t, core.ReadWritesNothingForTest)
	threads := drives["GET /api/v2/me/threads"]
	threads.Target = "/api/v2/me/threads?kind=agent"
	drives["GET /api/v2/me/threads"] = threads
	where := os.Getenv("COUNT_OUT")
	if where == "" {
		where = t.TempDir() + "/count"
	}
	out, err := os.Create(where)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	for _, seed := range []string{
		"update agent_sessions set held_count = 1, held_reason = 'x'",
		"insert into session_titles (session_id, title, titled_at) select id, 'title ' || id, now() from agent_sessions on conflict do nothing",
	} {
		tag, err := world.Raw.Pool.Exec(store.WithSystemWork(ctx), seed)
		if err != nil {
			t.Fatalf("%s: %v", seed, err)
		}
		out.WriteString(fmt.Sprintf("    SEED %d rows: %s\n", tag.RowsAffected(), seed))
	}
	writer := testserver.PersonalSend("P", world.PersonalWriter)
	reqs := world.Rig.Served.Deps.Requests
	for _, open := range []bool{true, false} {
		vctx := store.WithViewer(ctx, store.Viewer{Person: "ada@example.com", Open: open})
		var role, all string
		var n int
		err := reqs.Pool.QueryRow(vctx, "select current_user::text, coalesce(public.dispatch_privacy_active()::text, chr(63)), (select count(*) from session_titles)").Scan(&role, &all, &n)
		out.WriteString(fmt.Sprintf("    PROBE open=%t isRequest=%t role=%s all_public=%s titles=%d err=%v notices=%d\n", open, reqs.Pool.IsRequest(), role, all, n, err, len(seen)))
	}
	noticed := storetest.Reopened(t, world.Raw, func(config *pgxpool.Config) {
		config.ConnConfig.OnNotice = func(_ *pgconn.PgConn, n *pgconn.Notice) {
			if rest, ok := strings.CutPrefix(n.Message, "AGENTSET "); ok {
				mu.Lock()
				seen = append(seen, strings.Join(strings.Fields(rest), " "))
				mu.Unlock()
			}
		}
	})
	entries := map[string]int{}
	for _, route := range api.ServerRoutesForTest(testserver.DirectServer(world.Rig.Served.Deps)) {
		entries[route.Method+" "+route.Pattern] = len(route.Entries) + 1
	}
	var known []string
	for _, route := range api.ServerRoutesForTest(world.Rig.Served) {
		name := route.Method + " " + route.Pattern
		if _, driven := drives[name]; driven && entries[name] == len(route.Entries)+1 {
			known = append(known, name)
		}
	}
	out.WriteString(fmt.Sprintf("    PROBE %d of %d rows known\n", len(known), len(rows)))
	deps := world.Rig.Served.Deps
	deps.Store = storetest.Request(t, noticed)
	deps.Requests = deps.Store
	answering, full := testserver.DirectServer(deps), world.Rig.Served
	*api.ServerQuestionBlocksCacheForTest(answering) = *api.ServerQuestionBlocksCacheForTest(full)
	*api.ServerCommentListsForTest(answering) = *api.ServerCommentListsForTest(full)
	*api.ServerListAnswersForTest(answering) = *api.ServerListAnswersForTest(full)
	api.ServerHorizonOnceForTest(answering).Do(func() {})
	*api.ServerEventHorizonForTest(answering) = full.Horizon()
	*api.ServerEventRelayForTest(answering) = *api.ServerEventRelayForTest(full)
	for _, bound := range []func(*api.ServerForTest) *time.Duration{
		api.ServerClaimWalkBoundForTest, api.ServerCrossProjectWaitForTest, api.ServerCutStatementBoundForTest, api.ServerDuplicateBoundForTest,
		api.ServerInboxStatementBoundForTest, api.ServerMeaningBoundForTest, api.ServerReferencesBoundForTest, api.ServerSearchBoundForTest,
		api.ServerSearchFallbackBudgetForTest, api.ServerSlotWaitForTest, api.ServerSuggestionTimeoutForTest,
	} {
		*bound(answering) = *bound(full)
	}
	*api.ServerIssueMapWalkLimitForTest(answering) = *api.ServerIssueMapWalkLimitForTest(full)
	requests := testserver.RoutesUnderViewer(t, full, answering, known...)
	ask := func(name string) (int, []string, time.Duration) {
		mu.Lock()
		seen = nil
		mu.Unlock()
		request, answer := writer.Request(t, world.Fill(t, drives[name].Target)), httptest.NewRecorder()
		begun := time.Now()
		func() {
			defer func() {
				if said := recover(); said != nil {
					answer.Code = 599
				}
			}()
			requests.ServeHTTP(answer, request)
		}()
		took := time.Since(begun)
		zzBody = answer.Body.String()
		_ = world.WaitReadWork(ctx)
		mu.Lock()
		defer mu.Unlock()
		return answer.Code, seen, took
	}
	if agents > 0 {
		zzTime(t, world, agents, rows, ask)
		return
	}
	for _, name := range rows {
		drive := drives[name]
		mu.Lock()
		seen = nil
		mu.Unlock()
		target := world.Fill(t, drive.Target)
		answer := httptest.NewRecorder()
		func() {
			defer func() {
				if said := recover(); said != nil {
					out.WriteString(fmt.Sprintf("    PANIC %v\n", said))
				}
			}()
			requests.ServeHTTP(answer, writer.Request(t, target))
		}()
		_ = world.WaitReadWork(ctx)
		mu.Lock()
		got := seen
		mu.Unlock()
		line := name + "\t" + http.StatusText(answer.Code) + "\t"
		out.WriteString(line + strings.Repeat("#", len(got)) + "\n")
		if answer.Code >= 400 {
			out.WriteString("    = " + strings.ReplaceAll(answer.Body.String()[:min(answer.Body.Len(), 200)], "\n", " ") + "\n")
		}
		for _, sql := range got {
			out.WriteString("    " + sql[:min(len(sql), 260)] + "\n")
		}
	}
}

var zzBody string

func zzTime(t *testing.T, world *routedrives.DriveWorld, agents int, rows []string, ask func(string) (int, []string, time.Duration)) {
	ctx := store.WithSystemWork(context.Background())
	run := func(sql string) {
		t.Helper()
		if _, err := world.Raw.Pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	const person = "ada@example.com"
	n := fmt.Sprint(agents)
	begun := time.Now()
	run("set statement_timeout = 0; set session_replication_role = replica;" + strings.NewReplacer("@N", n, "@P", person).Replace(`
insert into projects (key, name, default_assignee) select 'P' || n, 'Project ' || n, 'bob' from generate_series(1, 60) n;
insert into agent_sessions (id, person, project_key, target_project_keys, owner, parties) select 's-' || md5(n::text), case when n % 200 = 0 then '@P' else 'p' || n % 50 || '@d.example' end, case when n % 3 = 0 then 'P' || 1 + n % 39 end, case when n % 4 = 0 then array['P' || 1 + n % 37] else '{}' end, 'session:s-' || md5(n::text), array['session:s-' || md5(n::text)] from generate_series(1, @N) n;
insert into session_projects (session_id, project_key) select 's-' || md5(n::text), 'P' || 1 + (n + k) % 39 from generate_series(1, @N) n, generate_series(0, 1) k where n % 5 <> 0 on conflict do nothing;
insert into session_reached_projects (session_id, project_key) select 's-' || md5(n::text), 'P' || 1 + (n * 7 + k) % 39 from generate_series(1, @N) n, generate_series(0, 1) k where n % 2 = 0 on conflict do nothing;
insert into session_projects (session_id, project_key) select 's-' || md5(n::text), 'P40' from generate_series(1, @N, 100) n on conflict do nothing;
insert into session_projects (session_id, project_key) select 's-' || md5(n::text), 'P' || 41 + n % 9 from generate_series(1, @N, 11) n on conflict do nothing;
insert into session_owners (session_id, login, project_key, owner, parties) select id, person, project_key, owner, parties from agent_sessions where id like 's-%' on conflict do nothing;
insert into session_titles (session_id, title, titled_at, project_key, owner, parties) select id, 'Title of ' || id, now(), project_key, owner, parties from agent_sessions on conflict do nothing;
insert into session_projects_filled (filled_at) select now() where not exists (select from session_projects_filled);
set session_replication_role = origin; reset statement_timeout;`))
	run(strings.ReplaceAll(`with asked as (
		insert into comments (direct_session_id, author, body) select id, jsonb_build_object('kind', 'user', 'id', '@P'), 'Is it dry?' from (select id from agent_sessions where person = '@P' and id like 's-%' order by id limit 20) own returning id, direct_session_id)
		select count(*) from asked`, "@P", person))
	run(strings.ReplaceAll(`insert into comments (direct_session_id, reply_to, answers, author, body) select direct_session_id, id, id, jsonb_build_object('kind', 'session', 'id', direct_session_id), 'It is dry.' from comments where direct_session_id like 's-%' and reply_to is null and author->>'id' = '@P'`, "@P", person))
	for _, table := range []string{"agent_sessions", "comments", "session_projects", "session_reached_projects", "session_owners", "session_titles", "projects"} {
		run("vacuum analyze " + table)
	}
	t.Logf("TIMES filled with %d agents in %s", agents, time.Since(begun))
	building := []string{"GET /api/v1/agents", "GET /api/v2/agents", "GET /api/v2/issues/{key}/collaborators", "GET /api/v2/agents/{session_id}/check-ins", "GET /api/v2/agents/{session_id}/unsubscribe-requests", "GET /api/v2/issues/{key}", "GET /api/v2/me/inbox", "GET /api/v2/me/threads"}
	var fresh string
	if err := world.Raw.Pool.QueryRow(ctx, `select string_agg(format('alter policy dispatch_row_security on public.%I using (%s) with check (%s);', tablename, qual, with_check), chr(10))
		from pg_policies where policyname = 'dispatch_row_security' and tablename in ('agent_sessions','session_owners','session_titles')`).Scan(&fresh); err != nil {
		t.Fatal(err)
	}
	measure := func(state string) {
		took, codes, counts := map[string][]time.Duration{}, map[string]int{}, map[string]int{}
		for range 4 {
			for _, rules := range []string{"new", "old"} {
				run(map[string]string{"new": fresh, "old": zzOld}[rules])
				for _, name := range building {
					for range 5 {
						_, _, _ = ask(name)
					}
					for range 50 {
						code, sets, one := ask(name)
						key := rules + name
						took[key], codes[key], counts[key] = append(took[key], one), code, len(sets)
					}
				}
			}
		}
		run(fresh)
		for _, name := range building {
			line := "TIMES " + state + "\t" + name
			for _, rules := range []string{"old", "new"} {
				key := rules + name
				slices.Sort(took[key])
				ms := func(at int) float64 { return float64(took[key][at].Microseconds()) / 1000 }
				line += fmt.Sprintf("\t%s %d sets %d median %.2f p95 %.2f", rules, codes[key], counts[key], ms(100), ms(190))
			}
			_, _, _ = ask(name)
			t.Log(line + fmt.Sprintf("\ttitles %d", strings.Count(zzBody, "Title of ")))
		}
	}
	run("update projects set owner = 'bob' where key like 'P%'")
	for _, name := range rows {
		if _, sets, took := ask(name); len(sets) > 0 && !slices.Contains(building, name) {
			building = append(building, name)
			t.Logf("TIMES found %s with %d in %s", name, len(sets), took)
		}
	}
	run("update projects set visibility = 'public' where key = 'HID'")
	measure("full member, all public")
	run("update projects set visibility = 'private' where key = 'P40'")
	measure("full member, one private (1%)")
	run("update projects set visibility = 'private' where key like 'P4_'; analyze projects")
	measure("full member, ten private (10%)")
	run(`insert into people (email, member_kind) values ('ada@example.com', 'restricted') on conflict (email) do update set member_kind = 'restricted'`)
	run(`insert into project_access (project_key, principal_kind, principal, added_by) values ('DRV', 'person', 'ada@example.com', '{"kind":"user","id":"bob"}') on conflict do nothing`)
	measure("limited person, ten private")
	run("update projects set visibility = 'public'")
	measure("limited person, all public")
}

const zzOld = `
alter policy dispatch_row_security on public.agent_sessions using ((((project_key IS NOT NULL) AND ( SELECT (dispatch_viewer_open() AND (NOT COALESCE(dispatch_privacy_active(), true))))) OR (project_key IN ( SELECT unnest(( SELECT dispatch_viewer_projects() AS dispatch_viewer_projects)) AS unnest)) OR ((project_key IS NULL) AND (( SELECT dispatch_viewer_open() AS dispatch_viewer_open) OR ((owner IS NOT NULL) AND (parties && ( SELECT dispatch_viewer_parties() AS dispatch_viewer_parties))))))) with check ((((project_key IS NOT NULL) AND ( SELECT (dispatch_viewer_open() AND (NOT COALESCE(dispatch_privacy_active(), true))))) OR (project_key IN ( SELECT unnest(( SELECT dispatch_viewer_projects() AS dispatch_viewer_projects)) AS unnest)) OR ((project_key IS NULL) AND (( SELECT dispatch_viewer_open() AS dispatch_viewer_open) OR ((owner IS NOT NULL) AND (parties && ( SELECT dispatch_viewer_parties() AS dispatch_viewer_parties)))))));
alter policy dispatch_row_security on public.session_owners using ((((project_key IS NOT NULL) AND ( SELECT (dispatch_viewer_open() AND (NOT COALESCE(dispatch_privacy_active(), true))))) OR (project_key IN ( SELECT unnest(( SELECT dispatch_viewer_projects() AS dispatch_viewer_projects)) AS unnest)) OR ((project_key IS NULL) AND (( SELECT dispatch_viewer_open() AS dispatch_viewer_open) OR ((owner IS NOT NULL) AND (parties && ( SELECT dispatch_viewer_parties() AS dispatch_viewer_parties))))))) with check ((((project_key IS NOT NULL) AND ( SELECT (dispatch_viewer_open() AND (NOT COALESCE(dispatch_privacy_active(), true))))) OR (project_key IN ( SELECT unnest(( SELECT dispatch_viewer_projects() AS dispatch_viewer_projects)) AS unnest)) OR ((project_key IS NULL) AND (( SELECT dispatch_viewer_open() AS dispatch_viewer_open) OR ((owner IS NOT NULL) AND (parties && ( SELECT dispatch_viewer_parties() AS dispatch_viewer_parties)))))));
alter policy dispatch_row_security on public.session_titles using ((((project_key IS NOT NULL) AND ( SELECT (dispatch_viewer_open() AND (NOT COALESCE(dispatch_privacy_active(), true))))) OR (project_key IN ( SELECT unnest(( SELECT dispatch_viewer_projects() AS dispatch_viewer_projects)) AS unnest)) OR ((project_key IS NULL) AND (( SELECT dispatch_viewer_open() AS dispatch_viewer_open) OR ((owner IS NOT NULL) AND (parties && ( SELECT dispatch_viewer_parties() AS dispatch_viewer_parties))))))) with check ((((project_key IS NOT NULL) AND ( SELECT (dispatch_viewer_open() AND (NOT COALESCE(dispatch_privacy_active(), true))))) OR (project_key IN ( SELECT unnest(( SELECT dispatch_viewer_projects() AS dispatch_viewer_projects)) AS unnest)) OR ((project_key IS NULL) AND (( SELECT dispatch_viewer_open() AS dispatch_viewer_open) OR ((owner IS NOT NULL) AND (parties && ( SELECT dispatch_viewer_parties() AS dispatch_viewer_parties)))))));
`
