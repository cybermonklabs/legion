//go:build testhooks

package sight_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const sightNobodysKey = apitest.SightSeen + "-9999"

var (
	sightSeenKey = regexp.MustCompile(`^` + apitest.SightSeen + `(-[0-9]+)?$`)
	sightTypedIn = []string{"body", "markdown", "text"}
)

type sightInside struct {
	reader  sightCaller
	address string
	person  string
	agents  []string
	seen    []string
	shown   map[string]string
}

func (w *sightWalk) compareInside() {
	w.t.Helper()
	w.judge.inside = map[string]*sightGets{}
	w.judge.inside[w.hiddenAgent.who] = w.getsInside(sightInside{reader: w.hiddenAgent, address: "session:" + apitest.SightHiddenSession, agents: []string{apitest.SightHiddenSession}})
	var full *sightFull
	for _, reader := range w.inside {
		address := "session:" + sightInsideSession
		if reader.login != "" {
			address = "user:" + reader.login
		}
		gets := w.getsInside(sightInside{reader: reader, address: address, person: sightInsidePerson, agents: []string{sightInsideSession}, seen: w.openWords()})
		if full != nil && slices.Equal(full.words, gets.full.words) {
			gets.full = full
		}
		full, w.judge.inside[reader.who] = gets.full, gets
	}
}

func (w *sightWalk) getsInside(inside sightInside) *sightGets {
	w.t.Helper()
	inside.shown = map[string]string{}
	words := slices.Concat(w.hiddenNames(), inside.agents)
	if inside.person != "" {
		words = append(words, inside.person)
	}
	gets := newSightGets(words, slices.Concat(inside.seen, w.ofOthers(inside)), w.routes)
	gets.inside = &inside
	return gets
}

func (w *sightWalk) ofOthers(inside sightInside) []string {
	w.t.Helper()
	_, caller, _ := strings.Cut(inside.address, ":")
	addresses := []string{inside.address}
	for _, agent := range inside.agents {
		addresses = append(addresses, "session:"+agent)
	}
	rows, err := w.tour.Database.Pool.Query(context.Background(), `
		select id::text from going_requests where author->>'id' <> $1
		union all select id::text from going_runs where author_login <> $1
		union all select id::text from definitions where $2 and person <> $3
		union all select id::text from messages where $2 and issue_key is null
			and author->>'id' <> $3 and author->>'id' <> all($4) and coalesce(target, '') <> all($5)
		union all select id::text from artifacts where $2 and issue_key is null and session_id <> all($4)`,
		caller, inside.reader.limited, inside.person, inside.agents, addresses)
	if err != nil {
		w.t.Fatalf("list what is somebody else's than %s: %v", inside.reader.who, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(ids) == 0 {
		w.t.Fatalf("list what is somebody else's than %s: %d rows, %v", inside.reader.who, len(ids), err)
	}
	return ids
}

func (in *sightInside) ofAnother(row any) bool {
	fields, _ := row.(map[string]any)
	if in == nil || fields == nil {
		return false
	}
	if recipient, _ := fields["recipient"].(string); recipient != "" && fields["owed_at"] != nil {
		return recipient != in.address
	}
	follower, _ := fields["session_id"].(string)
	holder, _ := fields["session"].(string)
	of := func(agent, by string) bool {
		return agent != "" && fields[by] != nil && !slices.Contains(in.agents, agent)
	}
	return in.reader.limited && (of(follower, "topics") || of(holder, "recorded_at"))
}

func (in *sightInside) pastOthers(row map[string]any) map[string]any {
	if in == nil || !in.reader.limited {
		return row
	}
	past := maps.Clone(row)
	if people, listed := row["people"].([]any); listed && row["visibility"] != nil {
		past["people"] = slices.DeleteFunc(slices.Clone(people), func(one any) bool { return one != in.person && one != row["owner"] })
	}
	if agent, _ := row["session_id"].(string); row["kind"] == "session" && !slices.Contains(in.agents, agent) {
		delete(past, "title")
	}
	return past
}

func (in *sightInside) pastUnseen(answer any) any {
	fields, _ := answer.(map[string]any)
	lanes, mapped := fields["lanes"].([]any)
	if in == nil || !mapped {
		return answer
	}
	cut := slices.Clone(in.seen)
	keys := func(row map[string]any, field string) []any {
		list, _ := row[field].([]any)
		return list
	}
	past := maps.Clone(fields)
	past["lanes"] = slices.DeleteFunc(slices.Clone(lanes), func(row any) bool {
		lane, _ := row.(map[string]any)
		head, _ := lane["head"].(map[string]any)
		if key, _ := head["key"].(string); !slices.Contains(in.seen, key) {
			return false
		}
		for _, row := range keys(lane, "cards") {
			card, _ := row.(map[string]any)
			key, _ := card["key"].(string)
			cut = append(cut, key)
		}
		return true
	})
	past["outside"] = slices.DeleteFunc(slices.Clone(keys(fields, "outside")), func(row any) bool {
		issue, _ := row.(map[string]any)
		waiting := slices.Concat(keys(issue, "waited_on_by"), keys(issue, "plan_needed_by"))
		return len(waiting) > 0 && !slices.ContainsFunc(waiting, func(key any) bool { return !slices.Contains(cut, fmt.Sprint(key)) })
	})
	return past
}

func (in *sightInside) shows(name string, call apitest.SightCall, response *httptest.ResponseRecorder) {
	if !taken(response) {
		return
	}
	body := response.Body.String()
	for _, word := range sightHeld(in.seen, call, body) {
		for _, field := range sightFieldsShowing("", sightDecoded(body), word) {
			in.shown[fmt.Sprintf("%s as %s, %s", name, in.reader.who, field)] = fmt.Sprintf("%q at %s", word, call.Target)
		}
	}
}

func sightFieldsShowing(path string, value any, word string) (fields []string) {
	switch value := value.(type) {
	case map[string]any:
		for name, inner := range value {
			if _, plain := inner.(string); plain && slices.Contains(sightTypedIn, name) && sightSeenKey.MatchString(word) {
				continue
			}
			if sightHolds(name, word) {
				fields = append(fields, sightStableField(path+"{}"))
			}
			fields = append(fields, sightFieldsShowing(strings.TrimPrefix(path+"."+name, "."), inner, word)...)
		}
	case []any:
		for _, inner := range value {
			if sightSeenKey.MatchString(word) && sightLinksAsToNobodys(value, inner) {
				continue
			}
			fields = append(fields, sightFieldsShowing(path+"[]", inner, word)...)
		}
	case string:
		if sightHolds(value, word) {
			fields = append(fields, sightStableField(path))
		}
	}
	slices.Sort(fields)
	return slices.Compact(fields)
}

func sightLinksAsToNobodys(links []any, link any) bool {
	to := func(key any) any {
		row, _ := link.(map[string]any)
		if row["to_id"] == nil {
			return nil
		}
		row = maps.Clone(row)
		row["to_id"] = key
		return row
	}
	nobodys := to(sightNobodysKey)
	return nobodys != nil && slices.ContainsFunc(links, func(other any) bool { return reflect.DeepEqual(other, nobodys) })
}

func (j *sightJudge) reportInside(t *testing.T, mine map[string]bool) {
	t.Helper()
	telling := map[string]bool{}
	for _, who := range slices.Sorted(maps.Keys(j.inside)) {
		gets := j.inside[who]
		for _, key := range slices.Sorted(maps.Keys(gets.lacks)) {
			one := gets.lacks[key]
			t.Errorf("%s, lacks what the full member gets of HIDDEN at %d calls, such as %s: %v", key, one.calls, one.call, one.fields)
		}
		for _, key := range slices.Sorted(maps.Keys(gets.inside.shown)) {
			t.Errorf("%s: shows %s, and the reader sees HIDDEN alone", key, gets.inside.shown[key])
		}
		for name := range mine {
			telling[name] = telling[name] || gets.telling[name] || gets.own[name]
		}
	}
	for _, name := range slices.Sorted(maps.Keys(mine)) {
		if route, mounted := j.gets.routes[name]; mounted && route.Method == http.MethodGet && !telling[name] {
			fmt.Println("NOTHING OF HIDDEN TO COMPARE\t" + name)
		}
	}
}

// TestAReaderOfHiddenLacksOnlyWhatIsSomebodyElses judges made-up answers about HIDDEN. A reader who sees HIDDEN gets what the full
// member gets of it, but for a row that belongs to somebody else, a row of an issue's map that hangs on it only through an issue they
// do not see, and a part whose own route is closed to limited members. The same row of their own has to come.
func TestAReaderOfHiddenLacksOnlyWhatIsSomebodyElses(t *testing.T) {
	t.Parallel()
	const own, others = "own-session", "hidden-session"
	page := func(rows ...string) string { return `{"items":[` + strings.Join(rows, ",") + `]}` }
	guest := &sightInside{reader: sightCaller{who: "guest", login: "guest", limited: true}, address: "user:guest", person: "guest", agents: []string{own}, seen: []string{"SEEN-1"}}
	agent := &sightInside{reader: sightCaller{who: "agent"}, address: "session:" + others, agents: []string{others}}
	notice := func(recipient string) string {
		return `{"id":"comment-1","recipient":"` + recipient + `","owed_at":"now"}`
	}
	follows := func(agent string) string { return `{"session_id":"` + agent + `","topics":["HIDDEN-1"]}` }
	holds := func(agent string) string { return `{"role":"planner","session":"` + agent + `","recorded_at":"now"}` }
	titled := func(agent, title string) string {
		return `{"kind":"session","session_id":"` + agent + `","title":` + title + `}`
	}
	access := func(people string) string { return `{"owner":"owner","visibility":"public","people":[` + people + `]}` }
	lane := func(head, card string) string {
		return `{"head":{"key":"` + head + `"},"cards":[{"key":"` + card + `"}]}`
	}
	outside := func(key string, waiting ...string) string {
		return `{"key":"` + key + `","waited_on_by":["` + strings.Join(waiting, `","`) + `"]}`
	}
	mapped := func(lanes, outside string) string { return `{"lanes":[` + lanes + `],"outside":[` + outside + `]}` }
	attested := func(field string) string { return `{"runs":[],"` + field + `":[{"id":"comment-1"}]}` }
	routes := map[string]core.ApiRouteForTest{}
	for part, fullMembersOnly := range map[string]bool{"attestations": true, "constraints": false} {
		row := core.RouteRowForTest{Method: http.MethodGet, Pattern: "/api/v2/issues/HIDDEN-1/" + part, Sight: routing.SightPath, FullMembersOnly: fullMembersOnly}
		row.Resource = part
		routes[part] = core.ApiRouteForTest{RouteRow: row}
	}
	const scope, missing = `{"code":"SESSION_SCOPE"}`, `{"code":"NOT_FOUND"}`
	for _, row := range []struct {
		name, target, whole string
		inside              *sightInside
		code                int
		got                 string
		lacks               []string
	}{
		{"an issue less", "/api/v2/issues", page(`{"key":"HIDDEN-1"}`), guest, 200, page(), []string{"HIDDEN-1"}},
		{"an issue of SEEN less", "/api/v2/issues", page(`{"key":"SEEN-1","parent":"HIDDEN-1"}`), guest, 200, page(), nil},
		{"somebody else's thing that is not found", "/api/v2/messages/others-message", `{"body":"planted"}`, guest, 404, missing, nil},
		{"an own thing that is not found", "/api/v2/messages/own-message", `{"body":"planted"}`, guest, 404, missing, []string{"planted"}},
		{"somebody else's thing less in a list", "/api/v2/definitions", page(`{"id":"others-message","meaning":"planted"}`), guest, 200, page(), nil},
		{"a notice to somebody else", "/api/v2/issues/HIDDEN-1/workflow", page(notice("user:member")), guest, 200, page(), nil},
		{"a notice to the reader", "/api/v2/issues/HIDDEN-1/workflow", page(notice("user:guest")), guest, 200, page(), []string{"comment-1", "guest"}},
		{"a notice to another agent", "/api/v2/issues/HIDDEN-1/workflow", page(notice("session:" + own)), agent, 200, page(), nil},
		{"a notice to the agent", "/api/v2/issues/HIDDEN-1/workflow", page(notice("session:" + others)), agent, 200, page(), []string{"comment-1", others}},
		{"somebody else's agent that follows an issue", "/api/v2/issues/HIDDEN-1/subscribers", page(follows(others)), guest, 200, page(), nil},
		{"the reader's agent that follows an issue", "/api/v2/issues/HIDDEN-1/subscribers", page(follows(own)), guest, 200, page(), []string{"HIDDEN-1", own, "session_id " + own}},
		{"the same less to an agent that is no limited member's", "/api/v2/issues/HIDDEN-1/subscribers", page(follows(own)), agent, 200, page(), []string{"HIDDEN-1", own, "session_id " + own}},
		{"somebody else's agent that holds a role", "/api/v2/issues/HIDDEN-1/events", page(holds(others)), guest, 200, page(), nil},
		{"the reader's agent that holds a role", "/api/v2/issues/HIDDEN-1/events", page(holds(own)), guest, 200, page(), []string{own}},
		{"the title of somebody else's agent", "/api/v2/issues/HIDDEN-1/collaborators", page(titled(others, `"planted"`)), guest, 200, page(titled(others, `null`)), nil},
		{"somebody else's agent that works on an issue", "/api/v2/issues/HIDDEN-1/collaborators", page(titled(others, `"planted"`)), guest, 200, page(), []string{others, "session_id " + others}},
		{"the title of the reader's agent", "/api/v2/issues/HIDDEN-1/collaborators", page(titled(own, `"planted"`)), guest, 200, page(titled(own, `null`)), []string{"planted"}},
		{"somebody else's agent as an author", "/api/v2/issues/HIDDEN-1/comments", page(`{"id":"comment-1","author":{"id":"` + others + `"}}`), guest, 200, page(`{"id":"comment-1"}`), []string{others}},
		{"another person of the access list", "/api/v2/projects/HIDDEN/access", access(`"owner","guest","planted"`), guest, 200, access(`"owner","guest"`), nil},
		{"the reader on the access list", "/api/v2/projects/HIDDEN/access", access(`"owner","guest"`), guest, 200, access(`"owner"`), []string{"guest"}},
		{"a card under an issue of SEEN", "/api/v2/issues/HIDDEN-2/map", mapped(lane("SEEN-1", "HIDDEN-1"), ""), guest, 200, mapped("", ""), nil},
		{"a card under an issue of HIDDEN", "/api/v2/issues/HIDDEN-2/map", mapped(lane("HIDDEN-3", "HIDDEN-1"), ""), guest, 200, mapped("", ""), []string{"HIDDEN-1"}},
		{"an issue that only an issue of SEEN waits on", "/api/v2/issues/HIDDEN-2/map", mapped("", outside("HIDDEN-1", "SEEN-1")), guest, 200, mapped("", ""), nil},
		{"an issue that only a card under an issue of SEEN waits on", "/api/v2/issues/HIDDEN-2/map",
			mapped(lane("SEEN-1", "HIDDEN-3"), outside("HIDDEN-1", "HIDDEN-3")), guest, 200, mapped("", ""), nil},
		{"an issue that an issue of HIDDEN waits on too", "/api/v2/issues/HIDDEN-2/map", mapped("", outside("HIDDEN-1", "SEEN-1", "HIDDEN-3")), guest, 200,
			mapped("", ""), []string{"HIDDEN-1"}},
		{"a card under an issue of SEEN, to an agent that sees both", "/api/v2/issues/HIDDEN-2/map", mapped(lane("SEEN-1", "HIDDEN-1"), ""), agent, 200,
			mapped("", ""), []string{"HIDDEN-1"}},
		{"a part whose own route is closed to limited members", "/api/v2/issues/HIDDEN-1/runs", attested("attestations"), guest, 200, `{"runs":[]}`, nil},
		{"a part whose own route is open to them", "/api/v2/issues/HIDDEN-1/runs", attested("constraints"), guest, 200, `{"runs":[]}`, []string{"comment-1"}},
		{"a closed part less to an agent that is no limited member's", "/api/v2/issues/HIDDEN-1/runs", attested("attestations"), agent, 200, `{"runs":[]}`, []string{"comment-1"}},
		{"the check-ins of somebody else's agent", "/api/v2/agents/" + others + "/check-ins", page(`{"id":"comment-1"}`), guest, 403, scope, nil},
		{"the check-ins of the reader's agent", "/api/v2/agents/" + own + "/check-ins", page(`{"id":"comment-1"}`), guest, 403, scope, []string{"comment-1"}},
	} {
		gets := newSightGets([]string{"HIDDEN-1", "planted", "comment-1", "guest", own, others}, []string{"SEEN-1", "others-message"}, routes)
		gets.inside = row.inside
		route := core.ApiRouteForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: row.target, Sight: routing.SightFiltered}}
		gets.gives(route, row.inside.reader, apitest.SightCall{Target: row.target}, sightAnswerOf(http.StatusOK, row.whole), sightAnswerOf(row.code, row.got))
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

// TestAReaderOfHiddenIsShownOnlyATypedKeyOfSeen judges what a reader who sees HIDDEN alone gets of SEEN. A key that somebody typed
// stays in the text, and in the link made from it only if a key that nobody has gives the same link.
func TestAReaderOfHiddenIsShownOnlyATypedKeyOfSeen(t *testing.T) {
	t.Parallel()
	const link, nobodys = `{"kind":"issue","to_id":"SEEN-1"}`, `{"kind":"issue","to_id":"` + sightNobodysKey + `"}`
	for _, row := range []struct {
		name, body string
		shown      []string
	}{
		{"a key in a text", `{"body":"See SEEN-1.","body_tree":{"content":[{"text":"See SEEN-1."}]}}`, nil},
		{"a title in a text", `{"body":"See SEEN-1, shown."}`, []string{"body"}},
		{"a key in a title", `{"title":"After SEEN-1"}`, []string{"title"}},
		{"a key in a field of its own", `{"parent":"SEEN-1"}`, []string{"parent"}},
		{"a link as to a key that nobody has", `{"items":[` + link + `,` + nobodys + `]}`, nil},
		{"a link alone", `{"items":[` + link + `]}`, []string{"items[].to_id"}},
		{"a link that says more than one to a key that nobody has", `{"items":[{"kind":"issue","to_id":"SEEN-1","state":"done"},` + nobodys + `]}`, []string{"items[].to_id"}},
	} {
		inside := &sightInside{reader: sightCaller{who: "guest"}, seen: []string{apitest.SightSeen, "SEEN-1", "shown"}, shown: map[string]string{}}
		inside.shows("GET /api/v2/a-row", apitest.SightCall{}, sightAnswerOf(http.StatusOK, row.body))
		var want []string
		for _, field := range row.shown {
			want = append(want, "GET /api/v2/a-row as guest, "+field)
		}
		if shown := slices.Sorted(maps.Keys(inside.shown)); !slices.Equal(shown, want) {
			t.Errorf("%s: %s shows SEEN at %q, want %q", row.name, row.body, shown, want)
		}
	}
}
