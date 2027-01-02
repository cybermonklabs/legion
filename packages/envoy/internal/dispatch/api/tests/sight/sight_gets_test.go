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
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type sightLeftOut struct {
	route, field, why string
	limitedOnly       bool
}

var sightUnshown = []sightLeftOut{
	{"GET /api/v2/search-records", "items[]", "a record that names no project goes, once a project is private, to its maker and to a caller who sees every project; a limited member reads their own records alone", false},
	{"GET /api/v1/agents/{session_id}/messages", "[]", "of an agent that somebody else works with, a limited member reads the threads that they wrote in", true},
	{"GET /api/v2/agents/{session_id}/comments", "items[]", "of an agent that somebody else works with, a limited member reads the threads that they wrote in", true},
	{"GET /api/v2/agents/{session_id}/messages", "items[]", "of an agent that somebody else works with, a limited member reads the threads that they wrote in", true},
}

type sightGets struct {
	full     *sightFull
	hidden   []string
	routes   map[string]core.ApiRouteForTest
	single   *http.ServeMux
	own      map[string]bool
	needed   map[sightLeftOut]bool
	compared map[string]map[string]bool
	telling  map[string]bool
	lacks    map[string]*sightLack
	inside   *sightInside
}

type sightFull struct {
	words []string
	last  *sightWhole
}

type sightWhole struct {
	body          string
	sent          []string
	present, held []string
	answer        any
	within        map[string][]string
}

type sightLack struct {
	calls  int
	fields map[string][]string
	call   string
}

func newSightGets(words, hidden []string, routes map[string]core.ApiRouteForTest) *sightGets {
	single := http.NewServeMux()
	names := slices.Clone(graph.ReferenceReadRoutes)
	for _, read := range graph.ReferenceReadRoutesV2 {
		names = append(names, read.Route)
	}
	for _, name := range names {
		single.Handle(name, http.NotFoundHandler())
	}
	return &sightGets{full: &sightFull{words: words}, hidden: hidden, routes: routes, single: single, own: map[string]bool{}, needed: map[sightLeftOut]bool{},
		compared: map[string]map[string]bool{}, telling: map[string]bool{}, lacks: map[string]*sightLack{}}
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
	text, longestFirst := apitest.SightText(body), slices.Clone(call.Sent)
	slices.SortFunc(longestFirst, func(a, b string) int { return len(b) - len(a) })
	for _, sent := range longestFirst {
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
		if held, _ := value.(map[string]any); name == "payload" {
			held = maps.Clone(held)
			delete(held, "session_id")
			value = held
		}
		if slices.Contains(sightRowIsOf, name) && slices.Contains(g.hidden, text) || slices.Contains(sightRowHolds, name) && g.ofHidden(value) {
			return true
		}
	}
	return false
}

func sightHolds(text, word string) bool {
	return strings.Contains(text, word) && apitest.WithoutEcho(text, word) != text
}

func (f *sightFull) read(call apitest.SightCall, body string) *sightWhole {
	if f.last != nil && f.last.body == body && slices.Equal(f.last.sent, call.Sent) {
		return f.last
	}
	text := apitest.SightText(body)
	present := slices.DeleteFunc(slices.Clone(f.words), func(word string) bool { return !sightHolds(text, word) })
	f.last = &sightWhole{body: body, sent: call.Sent, present: present, within: map[string][]string{}}
	if len(present) > 0 {
		f.last.held, f.last.answer = sightHeld(present, call, body), sightDecoded(body)
	}
	return f.last
}

func (w *sightWhole) wordsIn(value string) []string {
	words, read := w.within[value]
	if !read {
		words = slices.DeleteFunc(slices.Clone(w.present), func(word string) bool { return !sightHolds(value, word) })
		w.within[value] = words
	}
	return words
}

func (g *sightGets) missing(call apitest.SightCall, body, got string, seesHidden bool) (held bool, lacks map[string][]string) {
	whole := g.full.read(call, body)
	if len(whole.present) == 0 {
		return false, nil
	}
	text, given, shown := apitest.SightText(got), sightRowsByList(got), map[string]bool{}
	shows := func(word string) bool {
		holds, read := shown[word]
		if !read {
			holds = sightHolds(text, word)
			shown[word] = holds
		}
		return holds
	}
	lacks = map[string][]string{}
	lack := func(word, path string) {
		if field := sightStableField(path); !slices.Contains(lacks[word], field) {
			lacks[word] = append(lacks[word], field)
		}
	}
	row := func(path string, value any) {
		name := sightRowName(value)
		if text, plain := value.(string); name == "" || plain && !slices.Contains(whole.present, text) {
			return
		}
		held = true
		if !given[path][name] {
			lack(name, path)
		}
	}
	var walk func(path string, value any) bool
	walk = func(path string, value any) (tells bool) {
		switch value := value.(type) {
		case map[string]any:
			for name, inner := range g.inside.pastOthers(value) {
				if walk(path+"{}", name) {
					row(path+"{}", name)
					tells = true
				}
				tells = walk(strings.TrimPrefix(path+"."+name, "."), inner) || tells
			}
		case []any:
			for _, inner := range value {
				if !seesHidden && g.ofHidden(inner) || g.inside.ofAnother(call.Target, inner) || !walk(path+"[]", inner) {
					continue
				}
				row(path+"[]", inner)
				tells = true
			}
		case string:
			for _, word := range whole.wordsIn(value) {
				tells = true
				if !slices.Contains(whole.held, word) {
					continue
				}
				held = true
				if !shows(word) {
					lack(word, path)
				}
			}
		}
		return tells
	}
	walk("", g.inside.pastUnseen(whole.answer))
	return held, lacks
}

func sightDecoded(body string) any {
	var decoded any
	if json.Unmarshal([]byte(body), &decoded) != nil {
		return body
	}
	return decoded
}

func sightRowName(row any) string {
	switch row := row.(type) {
	case string:
		return row
	case float64:
		return fmt.Sprintf("%.0f", row)
	case map[string]any:
		for _, own := range []string{"id", "key"} {
			if name := sightRowName(row[own]); name != "" {
				return name
			}
		}
		var names []string
		for _, held := range slices.Concat(sightRowIsOf, sightRowHolds) {
			if name := sightRowName(row[held]); name != "" {
				names = append(names, held+" "+name)
			}
		}
		return strings.Join(names, ", ")
	}
	return ""
}

func sightRowsByList(body string) map[string]map[string]bool {
	rows := map[string]map[string]bool{}
	var walk func(path string, value any)
	walk = func(path string, value any) {
		switch value := value.(type) {
		case map[string]any:
			for name, inner := range value {
				noteSight(rows, path+"{}", name)
				walk(strings.TrimPrefix(path+"."+name, "."), inner)
			}
		case []any:
			for _, inner := range value {
				noteSight(rows, path+"[]", sightRowName(inner))
				walk(path+"[]", inner)
			}
		}
	}
	walk("", sightDecoded(body))
	return rows
}

func sightCallersOwn(call apitest.SightCall) bool {
	path, query, _ := strings.Cut(call.Target, "?")
	return strings.Contains(path, "/me/") || strings.HasSuffix(path, "/inbox") || strings.Contains(query, "pinned=true")
}

func (g *sightGets) pastClosedReads(reader sightCaller, whole, got string) (string, string) {
	type page struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	var all, given page
	if json.Unmarshal([]byte(whole), &all) != nil || json.Unmarshal([]byte(got), &given) != nil || len(all.Items) != len(given.Items) {
		return whole, got
	}
	var open, answered page
	for at, item := range given.Items {
		var read string
		if string(item["status"]) == fmt.Sprint(http.StatusForbidden) && json.Unmarshal(item["read"], &read) == nil {
			_, name := g.single.Handler(httptest.NewRequest(http.MethodGet, read, nil))
			if g.mayRefuse(g.routes[name], reader, read, sightAnswerOf(http.StatusForbidden, string(item["body"]))) {
				continue
			}
		}
		delete(item, "read")
		delete(all.Items[at], "read")
		open.Items, answered.Items = append(open.Items, all.Items[at]), append(answered.Items, item)
	}
	kept, err := json.Marshal(open)
	left, unread := json.Marshal(answered)
	if err != nil || unread != nil {
		return whole, got
	}
	return string(kept), string(left)
}

func (g *sightGets) mayRefuse(route core.ApiRouteForTest, reader sightCaller, target string, response *httptest.ResponseRecorder) bool {
	if sightIsADaemon(reader.who) && sightRefusedByItsRule(route, apitest.SightCall{Target: target}, response) {
		return true
	}
	code := apitest.GateRefusalOf(response).Code
	switch {
	case response.Code == http.StatusForbidden && code == apicode.RestrictedMember.V1Name():
		policy := core.ApiRoutePolicyForTest(route)
		return reader.limited && (policy.Sight == routing.SightOpenOnly || policy.FullMembersOnly)
	case response.Code == http.StatusForbidden && code == apicode.ActorSessionMismatch.V1Name():
		_, query, _ := strings.Cut(target, "?")
		return reader.agent != nil && (core.CallerKindFactsOwnSessionOfForTest(core.CallerKindFactsOfForTest(route.Caller.Kind)) || strings.Contains(query, "session"))
	case response.Code == http.StatusForbidden && code == apicode.OAuthScopeRequired.V1Name():
		return reader.refusedElsewhere
	case response.Code == http.StatusForbidden && code == apicode.SessionScope.V1Name():
		return g.inside.anothers(target)
	case response.Code == http.StatusConflict && code == apicode.AgentHistoryNoAnswer.V1Name():
		return reader.limited && g.inside.anothers(target)
	}
	return false
}

func (g *sightGets) unanswered(reader sightCaller, target string, response *httptest.ResponseRecorder) bool {
	answer, _ := sightDecoded(response.Body.String()).(map[string]any)
	return reader.limited && g.inside.anothers(target) && answer["supported"] == false
}

func (g *sightGets) mayLack(route, field string, reader sightCaller) bool {
	if g.inside != nil {
		return false
	}
	for _, one := range sightUnshown {
		if one.route == route && strings.HasPrefix(field, one.field) && (reader.limited || !one.limitedOnly) {
			g.needed[one] = true
			return true
		}
	}
	return false
}

func (g *sightGets) closedPart(route core.ApiRouteForTest, reader sightCaller, field string) bool {
	part := field[:strings.IndexAny(field+"[", ".[{")]
	return part != "" && g.inside != nil && reader.limited && slices.ContainsFunc(slices.Collect(maps.Values(g.routes)), func(other core.ApiRouteForTest) bool {
		return other.Method == http.MethodGet && other.Resource == part && path.Dir(other.Pattern) == path.Dir(route.Pattern) &&
			core.ApiRoutePolicyForTest(other).FullMembersOnly
	})
}

func sightCut(body string) string {
	var page struct {
		Results  []json.RawMessage `json:"results"`
		Items    []json.RawMessage `json:"items"`
		Total    int               `json:"total"`
		Limit    int               `json:"limit"`
		Degraded string            `json:"degraded"`
	}
	if err := json.Unmarshal([]byte(body), &page); err != nil {
		return fmt.Sprintf("cannot be read: %v", err)
	}
	rows := len(page.Results) + len(page.Items)
	switch {
	case page.Total > page.Limit:
		return fmt.Sprintf("is cut: total %d, limit %d", page.Total, page.Limit)
	case rows != page.Total:
		return fmt.Sprintf("holds %d rows, not all it counts: total %d, limit %d", rows, page.Total, page.Limit)
	case page.Degraded != "":
		return fmt.Sprintf("is degraded, %s: total %d, limit %d", page.Degraded, page.Total, page.Limit)
	}
	return ""
}

func (g *sightGets) gives(route core.ApiRouteForTest, reader sightCaller, call apitest.SightCall, member, response *httptest.ResponseRecorder) {
	name := sightRouteName(route)
	if sightCallersOwn(call) {
		g.own[name] = true
		return
	}
	if !taken(member) || reader.who == sightLimitedUnseeingReader {
		return
	}
	seesHidden := g.inside == nil && reader.seesHidden()
	if !seesHidden && slices.ContainsFunc(g.hidden, func(name string) bool { return strings.Contains(call.Target, name) }) {
		return
	}
	if routedrives.SightSearch(route) && taken(response) {
		byKind := sightSentQuery(call).Get("kind") != ""
		for _, page := range []struct{ of, body string }{{sightMember, member.Body.String()}, {reader.who, response.Body.String()}} {
			if cut := sightCut(page.body); cut != "" && !byKind {
				return
			} else if cut != "" {
				key := fmt.Sprintf("%s as %s: no row is compared at %s, since the page of %s %s", name, reader.who, call.Target, page.of, cut)
				g.lacks[key] = &sightLack{calls: 1, call: call.Target}
				return
			}
		}
	}
	whole, got := member.Body.String(), ""
	if taken(response) {
		got = response.Body.String()
	}
	if strings.HasSuffix(route.Pattern, "/reference-reads") {
		whole, got = g.pastClosedReads(reader, whole, got)
	}
	held, lacks := g.missing(call, whole, got, seesHidden)
	g.telling[name] = g.telling[name] || held
	if g.compared[name] == nil {
		g.compared[name] = map[string]bool{}
	}
	g.compared[name][reader.who] = true
	if len(lacks) == 0 || !taken(response) && g.mayRefuse(route, reader, call.Target, response) || g.unanswered(reader, call.Target, response) {
		return
	}
	maps.DeleteFunc(lacks, func(_ string, fields []string) bool {
		return taken(response) && !slices.ContainsFunc(fields, func(field string) bool { return !g.mayLack(name, field, reader) && !g.closedPart(route, reader, field) })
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

func (g *sightGets) report(t *testing.T, world sightWorld, mine map[string]bool, strict bool) {
	t.Helper()
	for _, key := range slices.Sorted(maps.Keys(g.lacks)) {
		one := g.lacks[key]
		if one.fields == nil {
			t.Error(key)
			continue
		}
		t.Errorf("%s, lacks what the full member gets of SEEN at %d calls, such as %s: %v", key, one.calls, one.call, one.fields)
	}
	for _, name := range slices.Sorted(maps.Keys(mine)) {
		if route, mounted := g.routes[name]; !mounted || route.Method != http.MethodGet {
			continue
		}
		if !g.telling[name] && g.own[name] {
			fmt.Println("ABOUT THE CALLER\t" + name)
			continue
		}
		if !g.telling[name] {
			fmt.Println("NOTHING OF SEEN TO COMPARE\t" + name)
			continue
		}
		missed := slices.DeleteFunc(world.readers(), func(who string) bool {
			return who == sightMember || who == sightLimitedUnseeingReader || sightIsADaemon(who) || g.compared[name][who]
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
// list about the caller and what sightUnshown names. The walk compares no limited-agent-for-HIDDEN: its person has SEEN alone and
// its token names HIDDEN alone, so it may read nothing of either.
func TestAReaderWhoLacksAVisibleRowFailsTheWalk(t *testing.T) {
	t.Parallel()
	const file, closed, refused = "/api/v2/issues", `{"code":"RESTRICTED_MEMBER"}`, `{"code":"ACTOR_SESSION_MISMATCH"}`
	const seen, blocked, child = `{"key":"SEEN-1","title":"shown"}`, `{"key":"SEEN-2","blocked_by":["HIDDEN-1"]}`, `{"key":"SEEN-3","parent":"HIDDEN-1"}`
	const quoted, hidden = `{"id":"comment-1","body":"See HIDDEN-1","author":{"id":"hidden-session"}}`, `{"key":"HIDDEN-1","blocked_by":["SEEN-1"]}`
	person, limited := sightCaller{who: "person", login: "person"}, sightCaller{who: "limited", login: "limited", limited: true}
	agent, shared := sightCaller{who: "agent", agent: &testserver.TourCaller{}}, sightCaller{who: "shared", refusedElsewhere: true}
	filtered, openOnly := core.RouteRowForTest{Sight: routing.SightFiltered}, core.RouteRowForTest{Sight: routing.SightOpenOnly}
	byPath, fullOnly := core.RouteRowForTest{Sight: routing.SightPath}, core.RouteRowForTest{Sight: routing.SightFiltered, FullMembersOnly: true}
	ownSession := core.RouteRowForTest{Sight: routing.SightFiltered, Caller: core.CallerRuleForTest{Kind: core.CallerOwnSessionForTest}}
	const event7, event8 = `{"id":7,"payload":{"id":"comment-1"}}`, `{"id":8,"payload":{"comment_id":"comment-1"}}`
	const toHidden = `{"id":9,"payload":{"comment_id":"comment-1","session_id":"hidden-session"}}`
	const reply = `{"id":"comment-2","reply_to":"comment-1"}`
	const run1, run2 = `{"issue_key":"SEEN-1","session_id":"agent-1"}`, `{"issue_key":"SEEN-1","session_id":"agent-2"}`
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
		{"a route closed to limited members", file, page(seen), limited, openOnly, 403, closed, nil},
		{"a route for full members alone", file, page(seen), limited, fullOnly, 403, closed, nil},
		{"another refusal at a route for full members alone", file, page(seen), limited, fullOnly, 403, `{"code":"FORBIDDEN"}`, []string{"SEEN-1", "shown"}},
		{"the refusal of a limited member to a full one", file, page(seen), person, openOnly, 403, closed, []string{"SEEN-1", "shown"}},
		{"an event less whose words another one holds", file, page(event7, event8), person, filtered, 200, page(event7), []string{"8"}},
		{"a comment less, which its reply still names", file, page(quoted, reply), person, filtered, 200, page(reply), []string{"comment-1"}},
		{"a comment less in one list, which another list still holds", file, `{"items":[` + quoted + `],"pinned":[` + quoted + `]}`, person, filtered, 200, `{"items":[],"pinned":[` + quoted + `]}`, []string{"comment-1"}},
		{"a row less that has no name of its own", file, page(run1, run2), person, filtered, 200, page(run1), []string{"issue_key SEEN-1, session_id agent-2"}},
		{"a count less in a map, whose issue a row still names", file, `{"items":[` + seen + `],"open":{"SEEN-1":2}}`, person, filtered, 200, `{"items":[` + seen + `],"open":{}}`, []string{"SEEN-1"}},
		{"a visible event less, about a message to a hidden agent", file, page(toHidden), person, filtered, 200, page(), []string{"9", "comment-1"}},
		{"a hidden agent less, which works on a visible issue", file, page(`{"session_id":"hidden-session","working_on":"SEEN-1"}`), person, filtered, 200, page(), nil},
		{"the same refusal at an open route", file, page(seen), limited, filtered, 403, closed, []string{"SEEN-1", "shown"}},
		{"another refusal at a closed route", file, page(seen), limited, openOnly, 403, `{"code":"FORBIDDEN"}`, []string{"SEEN-1", "shown"}},
		{"another session's route, as an agent", file, page(seen), agent, ownSession, 403, refused, nil},
		{"the same refusal to an agent at a plain list", file, page(seen), agent, filtered, 403, refused, []string{"SEEN-1", "shown"}},
		{"the same refusal to a person", file, page(seen), person, filtered, 403, refused, []string{"SEEN-1", "shown"}},
		{"a scope that the shared token lacks", file, page(seen), shared, filtered, 403, `{"code":"OAUTH_SCOPE_REQUIRED"}`, nil},
		{"the same refusal to an agent", file, page(seen), agent, filtered, 403, `{"code":"OAUTH_SCOPE_REQUIRED"}`, []string{"SEEN-1", "shown"}},
		{"a list about the caller", "/api/v2/me/inbox", page(seen), person, filtered, 200, page(), nil},
		{"a visible thing that is not found", "/api/v2/issues/{key}", seen, person, byPath, 404, `{"code":"ISSUE_NOT_FOUND"}`, []string{"SEEN-1", "shown"}},
		{"a field that sightUnshown names, and one that it does not", "/api/v2/search-records", `{"title":"shown","items":[{"id":"comment-1"}]}`, person, byPath, 200, `{}`, []string{"shown"}},
		{"a refusal of everything at a route that sightUnshown names", "/api/v2/search-records", page(`{"id":"comment-1"}`), person, byPath, 404, `{}`, []string{"comment-1"}},
		{"a closed read among several, an open one that is refused alike and one that is not found", "/api/v2/reference-reads",
			page(`{"status":200,"body":`+seen+`}`, `{"status":200,"body":`+blocked+`}`, `{"status":200,"body":`+child+`}`), limited, filtered, 200,
			page(`{"read":"/api/v2/references?to=dispatch://SEEN-1","status":403,"body":`+closed+`}`,
				`{"read":"/api/v2/issues/SEEN-2","status":403,"body":`+closed+`}`, `{"read":"/api/v2/issues/SEEN-3","status":404,"body":{}}`), []string{"SEEN-2", "SEEN-3"}},
	} {
		gets := newSightGets([]string{"SEEN-1", "SEEN-2", "SEEN-3", "shown", "comment-1"}, []string{"HIDDEN", "HIDDEN-1", "hidden-session"},
			map[string]core.ApiRouteForTest{"GET /api/v2/references": {RouteRow: openOnly}, "GET /api/v2/issues/{key}": {RouteRow: byPath}})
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

// TestASearchIsComparedKindByKindOnWholePages judges made-up answers to the calls that the walk makes of each search. A cut page over
// every kind shows no row missing, since a row that one reader alone may see moves another to a later page; a whole one does. On the
// page of one kind a row or a key less fails, and so does a page, the full member's or the reader's, that holds less than it counts or
// is degraded.
func TestASearchIsComparedKindByKindOnWholePages(t *testing.T) {
	t.Parallel()
	const found, keyed = `{"id":"message-1","snippet":""}`, `{"id":"message-1","snippet":"See HIDDEN-50"}`
	type asks struct {
		Q            string `query:"q"`
		KeywordsOnly bool   `query:"keywords_only"`
	}
	reader := sightCaller{who: "limited", login: "limited", limited: true}
	for _, search := range []struct {
		pattern, list, broad string
		query                any
		modes                []string
	}{
		{"/api/v1/search", "results", "?limit=50&q=Hidden", nil, []string{""}},
		{"/api/v1/search/results", "results", "?limit=50&q=Hidden", asks{}, []string{"", "&keywords_only=true"}},
		{"/api/v2/search-results", "items", "?q=Hidden", asks{}, []string{"", "&keywords_only=true"}},
	} {
		route := core.ApiRouteForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: search.pattern, Sight: routing.SightFiltered, Query: search.query}}
		calls := (&routedrives.SightFixture{}).Calls(route, apitest.ProjectFixture{Key: apitest.SightHidden})
		targets := []string{search.pattern + search.broad}
		for _, kind := range []string{"issue", "document", "ask", "comment", "message"} {
			for _, mode := range search.modes {
				targets = append(targets, search.pattern+"?kind="+kind+"&limit=50&q=Hidden"+mode)
			}
		}
		for _, target := range targets {
			if !slices.ContainsFunc(calls, func(call apitest.SightCall) bool { return call.Target == target }) {
				t.Errorf("the walk does not ask %s", target)
			}
		}
		page := func(total int, rows ...string) string {
			return fmt.Sprintf(`{%q:[%s],"total":%d,"limit":50}`, search.list, strings.Join(rows, ","), total)
		}
		degraded := strings.TrimSuffix(page(1, found), "}") + `,"degraded":"embedder_unavailable"}`
		for _, judged := range []struct {
			name, member, got string
			want              []string
		}{
			{"the same row", page(1, found), page(1, found), nil},
			{"a row less", page(1, found), page(0), []string{"as limited", "message-1"}},
			{"a key less in a row", page(1, keyed), page(1, found), []string{"as limited", "HIDDEN-50"}},
			{"a page of the full member that is cut", page(51, found), page(1, found), []string{"as limited", "kind=message", "page of member", "total 51", "limit 50"}},
			{"a page of the reader that is cut", page(1, found), page(51, found), []string{"as limited", "kind=message", "page of limited", "total 51", "limit 50"}},
			{"a page of the full member with fewer rows than it counts", page(2, found), page(1, found), []string{"as limited", "kind=message", "page of member", "1 rows", "total 2"}},
			{"a page of the reader with fewer rows than it counts", page(1, found), page(2, found), []string{"as limited", "kind=message", "page of limited", "1 rows", "total 2"}},
			{"a page of the full member that is degraded", degraded, page(1, found), []string{"as limited", "kind=message", "page of member", "embedder_unavailable", "total 1", "limit 50"}},
			{"a page of the reader that is degraded", page(1, found), degraded, []string{"as limited", "kind=message", "page of limited", "embedder_unavailable", "total 1", "limit 50"}},
		} {
			gets := newSightGets([]string{"message-1", "HIDDEN-50"}, nil, nil)
			for _, call := range calls {
				member, got := page(0), page(0)
				switch sightSentQuery(call).Get("kind") {
				case "":
					member = page(51, found)
				case "message":
					member, got = judged.member, judged.got
				}
				gets.gives(route, reader, call, sightAnswerOf(http.StatusOK, member), sightAnswerOf(http.StatusOK, got))
			}
			failed, want := 0, 0
			if judged.want != nil {
				want = len(search.modes)
			}
			for said, one := range gets.lacks {
				failed += one.calls
				if one.fields != nil {
					said = fmt.Sprint(said, one.fields)
				}
				if slices.ContainsFunc(judged.want, func(part string) bool { return !strings.Contains(said, part) }) {
					t.Errorf("%s, %s: the walk says %q, want each of %q in it", search.pattern, judged.name, said, judged.want)
				}
			}
			if failed != want {
				t.Errorf("%s, %s: %d calls fail, want %d: %v", search.pattern, judged.name, failed, want, slices.Sorted(maps.Keys(gets.lacks)))
			}
		}
		broad := apitest.SightCall{Target: search.pattern + search.broad, Sent: []string{"Hidden"}}
		for got, fails := range map[string]bool{page(1, found): false, page(0): true} {
			gets := newSightGets([]string{"message-1", "HIDDEN-50"}, nil, nil)
			gets.gives(route, reader, broad, sightAnswerOf(http.StatusOK, page(1, found)), sightAnswerOf(http.StatusOK, got))
			if failed := len(gets.lacks) != 0; failed != fails {
				t.Errorf("%s: a whole page over every kind against %s fails %t, want %t: %v", search.pattern, got, failed, fails, slices.Sorted(maps.Keys(gets.lacks)))
			}
		}
	}
}
