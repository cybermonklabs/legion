//go:build testhooks

package sight_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type sightLeftOut struct{ route, field, why string }

var sightUnshown = []sightLeftOut{
	{"GET /api/v2/search-records", "items[]", "a record that names no project goes, once a project is private, to its maker and to a caller who sees every project; a limited member reads their own records alone"},
}

type sightGets struct {
	words, hidden []string
	needed        map[sightLeftOut]bool
	compared      map[string]map[string]bool
	telling       map[string]bool
	lacks         map[string]*sightLack
}

type sightLack struct {
	calls  int
	fields map[string][]string
	call   string
}

func newSightGets(words, hidden []string) *sightGets {
	return &sightGets{words: words, hidden: hidden, needed: map[sightLeftOut]bool{}, compared: map[string]map[string]bool{},
		telling: map[string]bool{}, lacks: map[string]*sightLack{}}
}

func (w *sightWalk) openWords() []string {
	w.t.Helper()
	ids, counts := w.idsOf(apitest.SightSeen)
	if len(w.f.Shown) == 0 || counts["issues"] == 0 || counts["comments"] == 0 {
		w.t.Fatalf("%d planted words and the rows %v of SEEN to look for, want its issues and comments too", len(w.f.Shown), counts)
	}
	return slices.DeleteFunc(slices.Concat([]string{apitest.SightSeen}, w.f.Shown, ids, w.agentsOf(apitest.SightSeen, apitest.SightHidden)), func(word string) bool { return slices.Contains(w.judge.markers, word) })
}

func (w *sightWalk) hiddenNames() []string {
	w.t.Helper()
	ids, _ := w.idsOf(apitest.SightHidden)
	return slices.Concat(w.f.HiddenMarkers(), ids, w.agentsOf(apitest.SightHidden, apitest.SightSeen))
}

func (w *sightWalk) agentsOf(project, notOf string) []string {
	w.t.Helper()
	rows, err := w.tour.Database.Pool.Query(context.Background(), `select session_id from session_projects group by 1
		having bool_or(project_key = $1) and not bool_or(project_key = $2)`, project, notOf)
	if err != nil {
		w.t.Fatalf("list the agents of %s: %v", project, err)
	}
	agents, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		w.t.Fatalf("list the agents of %s: %v", project, err)
	}
	return agents
}

func (w *sightWalk) idsOf(project string) (ids []string, counts map[string]int) {
	w.t.Helper()
	ctx, pool := context.Background(), w.tour.Database.Pool
	rows, err := pool.Query(ctx, `
		with tables as (
			select c.table_name as name, c.column_name as id,
				exists (select from information_schema.columns i where i.table_schema = 'public' and i.table_name = c.table_name and i.column_name = 'issue_key') as of_issue,
				exists (select from information_schema.columns i where i.table_schema = 'public' and i.table_name = c.table_name and i.column_name = 'project_key') as of_project
			from information_schema.columns c
			join information_schema.tables b on b.table_schema = c.table_schema and b.table_name = c.table_name and b.table_type = 'BASE TABLE'
			where c.table_schema = 'public' and (c.column_name = 'id' and c.data_type = 'uuid' or c.table_name = 'issues' and c.column_name = 'key')
		)
		select format('select %L::text, %I::text from %I where %s', name, id, name,
			concat_ws(' or ', case when of_issue then format('issue_key like %L', $1 || '-%') end, case when of_project then format('project_key = %L', $1) end))
		from tables where of_issue or of_project`, project)
	if err != nil {
		w.t.Fatalf("list the tables: %v", err)
	}
	queries, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		w.t.Fatalf("list the tables: %v", err)
	}
	counts = map[string]int{}
	for _, query := range queries {
		rows, err := pool.Query(ctx, query)
		if err != nil {
			w.t.Fatalf("%s: %v", query, err)
		}
		var table, id string
		if _, err := pgx.ForEachRow(rows, []any{&table, &id}, func() error {
			ids, counts[table] = append(ids, id), counts[table]+1
			return nil
		}); err != nil {
			w.t.Fatalf("%s: %v", query, err)
		}
	}
	return ids, counts
}

func sightHeld(words []string, call apitest.SightCall, body string) []string {
	text := apitest.SightText(body)
	for _, sent := range call.Sent {
		if sent != "" && sent != "x" && sent != apitest.SightSeen && sent != apitest.SightHidden {
			text = apitest.WithoutEcho(apitest.WithoutEcho(text, sent), url.QueryEscape(sent))
		}
	}
	return slices.DeleteFunc(slices.Clone(words), func(word string) bool {
		return slices.Contains(call.Sent, word) || !strings.Contains(text, word) || apitest.WithoutEcho(text, word) == text
	})
}

var (
	sightRowIsOf  = strings.Fields("id key issue issue_key project project_key artifact_id session_id broadcast_id check_in_id handoff_id message_id question_document thread_id")
	sightRowHolds = strings.Fields("payload issue artifact block_artifact node owner row source item")
)

func (g *sightGets) ofHidden(row any) bool {
	fields, _ := row.(map[string]any)
	for name, value := range fields {
		text, _ := value.(string)
		if slices.Contains(sightRowIsOf, name) && slices.Contains(g.hidden, text) || slices.Contains(sightRowHolds, name) && g.ofHidden(value) {
			return true
		}
	}
	return false
}

func (g *sightGets) missing(call apitest.SightCall, whole, got string, seesHidden bool) (held bool, lacks map[string][]string) {
	words, text := sightHeld(g.words, call, whole), apitest.SightText(got)
	if len(words) == 0 {
		return false, nil
	}
	lacks = map[string][]string{}
	var walk func(path string, value any)
	walk = func(path string, value any) {
		switch value := value.(type) {
		case map[string]any:
			for name, inner := range value {
				walk(path+"{}", name)
				walk(strings.TrimPrefix(path+"."+name, "."), inner)
			}
		case []any:
			for _, inner := range value {
				if seesHidden || !g.ofHidden(inner) {
					walk(path+"[]", inner)
				}
			}
		case string:
			for _, word := range words {
				if !strings.Contains(value, word) || apitest.WithoutEcho(value, word) == value {
					continue
				}
				held = true
				if field := sightStableField(path); apitest.WithoutEcho(text, word) == text && !slices.Contains(lacks[word], field) {
					lacks[word] = append(lacks[word], field)
				}
			}
		}
	}
	var decoded any
	if json.Unmarshal([]byte(whole), &decoded) != nil {
		decoded = whole
	}
	walk("", decoded)
	return held, lacks
}

func sightCallersOwn(call apitest.SightCall) bool {
	path, query, _ := strings.Cut(call.Target, "?")
	return strings.Contains(path, "/me/") || strings.HasSuffix(path, "/inbox") || strings.Contains(query, "pinned=true")
}

func sightReadsClosed(whole, got string) string {
	type page struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	var all, given page
	if json.Unmarshal([]byte(whole), &all) != nil || json.Unmarshal([]byte(got), &given) != nil || len(all.Items) != len(given.Items) {
		return whole
	}
	open := page{Items: []map[string]json.RawMessage{}}
	for at, item := range given.Items {
		if string(item["status"]) != fmt.Sprint(http.StatusForbidden) || !strings.Contains(string(item["body"]), apicode.RestrictedMember.V1Name()) {
			open.Items = append(open.Items, all.Items[at])
		}
	}
	kept, err := json.Marshal(open)
	if err != nil {
		return whole
	}
	return string(kept)
}

func (g *sightGets) mayRefuse(route core.ApiRouteForTest, reader sightCaller, response *httptest.ResponseRecorder) bool {
	code := apitest.GateRefusalOf(response).Code
	switch {
	case response.Code == http.StatusForbidden && code == apicode.RestrictedMember.V1Name():
		policy := core.ApiRoutePolicyForTest(route)
		return policy.Sight == routing.SightOpenOnly || policy.FullMembersOnly
	case response.Code == http.StatusForbidden && code == apicode.ActorSessionMismatch.V1Name():
		return reader.agent != nil
	case response.Code == http.StatusForbidden && code == apicode.OAuthScopeRequired.V1Name():
		return reader.refusedElsewhere
	}
	return false
}

func (g *sightGets) mayLack(route, field string) bool {
	for _, one := range sightUnshown {
		if one.route == route && strings.HasPrefix(field, one.field) {
			g.needed[one] = true
			return true
		}
	}
	return false
}

func (g *sightGets) gives(route core.ApiRouteForTest, reader sightCaller, call apitest.SightCall, member, response *httptest.ResponseRecorder) {
	if g == nil || !taken(member) || response == nil || reader.who == sightLimitedUnseeingReader || sightCallersOwn(call) {
		return
	}
	if !reader.seesHidden() && slices.ContainsFunc(g.hidden, func(name string) bool { return strings.Contains(call.Target, name) }) {
		return
	}
	name, whole, got := sightRouteName(route), member.Body.String(), ""
	if taken(response) {
		got = response.Body.String()
	}
	if strings.HasSuffix(route.Pattern, "/reference-reads") {
		whole = sightReadsClosed(whole, got)
	}
	held, lacks := g.missing(call, whole, got, reader.seesHidden())
	g.telling[name] = g.telling[name] || held
	if g.compared[name] == nil {
		g.compared[name] = map[string]bool{}
	}
	g.compared[name][reader.who] = true
	if len(lacks) == 0 || !taken(response) && g.mayRefuse(route, reader, response) {
		return
	}
	maps.DeleteFunc(lacks, func(_ string, fields []string) bool {
		return !slices.ContainsFunc(fields, func(field string) bool { return !g.mayLack(name, field) })
	})
	if len(lacks) == 0 {
		return
	}
	key := fmt.Sprintf("%s as %s, answered %d %s", name, reader.who, response.Code, apitest.GateRefusalOf(response).Code)
	if g.lacks[key] == nil {
		g.lacks[key] = &sightLack{call: call.Target, fields: lacks}
	}
	g.lacks[key].calls++
}

func (g *sightGets) report(t *testing.T, world sightWorld, routes map[string]core.ApiRouteForTest, mine map[string]bool, strict bool) {
	t.Helper()
	for _, key := range slices.Sorted(maps.Keys(g.lacks)) {
		one := g.lacks[key]
		t.Errorf("%s, lacks what the full member gets of SEEN at %d calls, such as %s: %v", key, one.calls, one.call, one.fields)
	}
	for _, name := range slices.Sorted(maps.Keys(mine)) {
		if route, mounted := routes[name]; !mounted || route.Method != http.MethodGet {
			continue
		}
		if !g.telling[name] {
			fmt.Println("NOTHING OF SEEN TO COMPARE\t" + name)
			continue
		}
		missed := slices.DeleteFunc(world.readers(), func(who string) bool {
			return who == sightMember || who == sightLimitedUnseeingReader || g.compared[name][who]
		})
		if len(missed) > 0 {
			fmt.Printf("NOT COMPARED\t%s\t%s\n", name, strings.Join(missed, " "))
		}
	}
	for _, one := range sightUnshown {
		if world != sightWhilePrivate || !mine[one.route] || g.needed[one] {
			continue
		}
		if line := one.route + "\t" + one.field + "\t(sightUnshown)"; strict {
			t.Errorf("%s: no answer needs it any more, so take it out", line)
		} else {
			fmt.Println("GONE\t" + line)
		}
	}
}

// TestAReaderWhoLacksAVisibleRowFailsTheWalk judges made-up answers: what the full member gets of SEEN, the reader gets too,
// but for a row of a hidden thing, a refusal by the class of the route, its FullMembersOnly or the kind of the credential, a
// list about the caller and what sightUnshown names.
func TestAReaderWhoLacksAVisibleRowFailsTheWalk(t *testing.T) {
	t.Parallel()
	const file, closed, refused = "/api/v2/issues", `{"code":"RESTRICTED_MEMBER"}`, `{"code":"ACTOR_SESSION_MISMATCH"}`
	const seen, blocked, child = `{"key":"SEEN-1","title":"shown"}`, `{"key":"SEEN-2","blocked_by":["HIDDEN-1"]}`, `{"key":"SEEN-3","parent":"HIDDEN-1"}`
	const quoted, hidden = `{"id":"comment-1","body":"See HIDDEN-1","author":{"id":"hidden-session"}}`, `{"key":"HIDDEN-1","blocked_by":["SEEN-1"]}`
	person, agent, shared := sightCaller{who: "person", login: "person"}, sightCaller{who: "agent", agent: &testserver.TourCaller{}}, sightCaller{who: "shared", refusedElsewhere: true}
	filtered, openOnly := core.RouteRowForTest{Sight: routing.SightFiltered}, core.RouteRowForTest{Sight: routing.SightOpenOnly}
	byPath, fullOnly := core.RouteRowForTest{Sight: routing.SightPath}, core.RouteRowForTest{Sight: routing.SightFiltered, FullMembersOnly: true}
	page := func(rows ...string) string { return `{"items":[` + strings.Join(rows, ",") + `]}` }
	for _, row := range []struct {
		name, pattern, whole string
		reader               sightCaller
		declared             core.RouteRowForTest
		code                 int
		got                  string
		lacks                []string
	}{
		{"the same rows", file, page(seen, blocked), person, filtered, 200, page(blocked, seen), nil},
		{"a visible row less", file, page(seen, blocked), person, filtered, 200, page(blocked), []string{"SEEN-1", "shown"}},
		{"a field of a visible row less", file, page(seen), person, filtered, 200, page(`{"key":"SEEN-1"}`), []string{"shown"}},
		{"a hidden row less, which names a visible one", file, page(hidden, blocked), person, filtered, 200, page(blocked), nil},
		{"a visible row less, with a hidden blocker", file, page(seen, blocked), person, filtered, 200, page(seen), []string{"SEEN-2"}},
		{"a visible row less, with a hidden parent", file, page(seen, child), person, filtered, 200, page(seen), []string{"SEEN-3"}},
		{"a visible row less, by a hidden agent and with a hidden key in its text", file, page(quoted), person, filtered, 200, page(), []string{"comment-1"}},
		{"another issue whose key begins alike", file, page(seen), person, filtered, 200, page(`{"key":"SEEN-12","title":"shown"}`), []string{"SEEN-1"}},
		{"a route closed to limited members", file, page(seen), person, openOnly, 403, closed, nil},
		{"a route for full members alone", file, page(seen), person, fullOnly, 403, closed, nil},
		{"another refusal at a route for full members alone", file, page(seen), person, fullOnly, 403, `{"code":"FORBIDDEN"}`, []string{"SEEN-1", "shown"}},
		{"the same refusal at an open route", file, page(seen), person, filtered, 403, closed, []string{"SEEN-1", "shown"}},
		{"another refusal at a closed route", file, page(seen), person, openOnly, 403, `{"code":"FORBIDDEN"}`, []string{"SEEN-1", "shown"}},
		{"a person's own route, as an agent", file, page(seen), agent, filtered, 403, refused, nil},
		{"the same refusal to a person", file, page(seen), person, filtered, 403, refused, []string{"SEEN-1", "shown"}},
		{"a scope that the shared token lacks", file, page(seen), shared, filtered, 403, `{"code":"OAUTH_SCOPE_REQUIRED"}`, nil},
		{"the same refusal to an agent", file, page(seen), agent, filtered, 403, `{"code":"OAUTH_SCOPE_REQUIRED"}`, []string{"SEEN-1", "shown"}},
		{"a list about the caller", "/api/v2/me/inbox", page(seen), person, filtered, 200, page(), nil},
		{"a visible thing that is not found", "/api/v2/issues/{key}", seen, person, byPath, 404, `{"code":"ISSUE_NOT_FOUND"}`, []string{"SEEN-1", "shown"}},
		{"a field that sightUnshown names, and one that it does not", "/api/v2/search-records", `{"title":"shown","items":[{"id":"comment-1"}]}`, person, byPath, 200, `{}`, []string{"shown"}},
		{"a closed read among several", "/api/v2/reference-reads", page(`{"status":200,"body":`+seen+`}`, `{"status":200,"body":`+blocked+`}`), person, filtered, 200,
			page(`{"status":403,"body":`+closed+`}`, `{"status":404,"body":{}}`), []string{"SEEN-2"}},
	} {
		gets := newSightGets([]string{"SEEN-1", "SEEN-2", "SEEN-3", "shown", "comment-1"}, []string{"HIDDEN", "HIDDEN-1", "hidden-session"})
		row.declared.Method, row.declared.Pattern = http.MethodGet, row.pattern
		route := core.ApiRouteForTest{RouteRow: row.declared}
		gets.gives(route, row.reader, apitest.SightCall{Target: row.pattern}, sightAnswerOf(http.StatusOK, row.whole), sightAnswerOf(row.code, row.got))
		var lacks []string
		for _, one := range gets.lacks {
			lacks = slices.AppendSeq(lacks, maps.Keys(one.fields))
		}
		slices.Sort(lacks)
		if !slices.Equal(lacks, row.lacks) {
			t.Errorf("%s: the full member gets %s and the reader %d %s, and the walk misses %q, want %q", row.name, row.whole, row.code, row.got, lacks, row.lacks)
		}
	}
}
