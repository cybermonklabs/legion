//go:build testhooks

package sight_test

import (
	"cmp"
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
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const sightNobodysKey = apitest.SightSeen + "-9999"

var (
	sightSeenKey = regexp.MustCompile(`^` + apitest.SightSeen + `(-[0-9]+)?$`)
	sightTypedIn = []string{"body", "markdown", "snippet", "text"}
)

type sightInside struct {
	reader   sightCaller
	address  string
	person   string
	agents   []string
	searches []string
	seen     []string
	shown    map[string]string
}

func (w *sightWalk) compareInside() {
	w.t.Helper()
	w.judge.inside = map[string]*sightGets{}
	testserver.AwaitBackgroundWrites(w.t, w.tour.Served)
	hiddenAgent := w.getsInside(sightInside{reader: w.hiddenAgent, agents: []string{w.hiddenAgent.agent.Token}})
	if len(hiddenAgent.inside.searches) == 0 {
		w.t.Fatalf("%s has no search of its own to look for", w.hiddenAgent.who)
	}
	w.judge.inside[w.hiddenAgent.who] = hiddenAgent
	var full *sightFull
	for _, reader := range w.inside {
		gets := w.getsInside(sightInside{reader: reader, person: sightInsidePerson, agents: []string{sightInsideSession}, seen: w.openWords()})
		if full != nil && slices.Equal(full.words, gets.full.words) {
			gets.full = full
		}
		full, w.judge.inside[reader.who] = gets.full, gets
	}
}

func (w *sightWalk) getsInside(inside sightInside) *sightGets {
	w.t.Helper()
	inside.shown, inside.address = map[string]string{}, "user:"+inside.reader.login
	if inside.reader.agent != nil {
		inside.address = "session:" + inside.reader.agent.Token
	}
	words := slices.Concat(w.hiddenNames(), inside.agents)
	if inside.person != "" {
		words = append(words, inside.person)
	}
	slices.Sort(words)
	_, caller, _ := strings.Cut(inside.address, ":")
	rows, err := w.tour.Database.Pool.Query(context.Background(), `select id::text from search_records where coalesce(acting_session, caller_id) = $1`, caller)
	if err == nil {
		inside.searches, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil {
		w.t.Fatalf("list the searches of %s: %v", inside.reader.who, err)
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
		union all select id::text from comments where $2 and direct_session_id is not null
			and author->>'id' <> $3 and author->>'id' <> all($4) and coalesce(answer_target, 'session:' || direct_session_id) <> all($5)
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

func (in *sightInside) ofAnother(target string, row any) bool {
	fields, _ := row.(map[string]any)
	if in == nil || fields == nil {
		return false
	}
	if replies, talk := fields["replies"].([]any); talk && in.reader.limited && in.anothers(target) {
		root, wrapped := fields["message"].(map[string]any)
		if !wrapped {
			root = fields
		}
		return !slices.ContainsFunc(append([]any{root}, replies...), in.wrote)
	}
	if recipient, _ := fields["recipient"].(string); recipient != "" && fields["owed_at"] != nil {
		return recipient != in.address
	}
	if id, _ := fields["id"].(string); fields["searched_at"] != nil {
		return !slices.Contains(in.searches, id) && len(sightListed(fields["filters"], "projects")) == 0 && sightText(fields["filters"], "number_project") == ""
	}
	follower, _ := fields["session_id"].(string)
	holder, _ := fields["session"].(string)
	of := func(agent, by string) bool {
		return agent != "" && fields[by] != nil && !slices.Contains(in.agents, agent)
	}
	reasons, _ := fields["reasons"].([]any)
	ofAThread := of(follower, "how") || len(fields) == 2 && of(follower, "since")
	return in.reader.limited && (ofAThread || of(follower, "topics") || of(holder, "recorded_at") || of(follower, "legion") && len(reasons) == 0)
}

func (in *sightInside) wrote(message any) bool {
	fields, _ := message.(map[string]any)
	writer := sightText(fields["author"], "id")
	return writer == in.person || slices.Contains(in.agents, writer)
}

func (in *sightInside) pastOthers(row map[string]any) map[string]any {
	if in == nil || !in.reader.limited {
		return row
	}
	past := maps.Clone(row)
	if people, listed := row["people"].([]any); listed && row["visibility"] != nil {
		past["people"] = slices.DeleteFunc(slices.Clone(people), func(one any) bool { return one != in.person && one != row["owner"] })
	}
	if agent, _ := row["session_id"].(string); (row["kind"] == "session" || row["writes"] != nil) && !slices.Contains(in.agents, agent) {
		delete(past, "title")
		delete(past, "legion")
	}
	return past
}

func (in *sightInside) anothers(target string) bool {
	return in != nil && strings.Contains(target, "/agents/") && !slices.ContainsFunc(in.agents, func(own string) bool { return strings.Contains(target, own) })
}

func (in *sightInside) pastUnseen(answer any) any {
	fields, _ := answer.(map[string]any)
	if in == nil || fields == nil {
		return answer
	}
	past := maps.Clone(fields)
	if timeline, read := fields["timeline"].(map[string]any); read {
		past["timeline"] = in.pastUnseenParents(timeline)
	}
	if _, mapped := fields["lanes"].([]any); mapped {
		in.pastUnseenLanes(past)
	}
	return past
}

func sightListed(row any, list string) []any {
	fields, _ := row.(map[string]any)
	rows, _ := fields[list].([]any)
	return slices.Clone(rows)
}

func sightText(row any, field string) string {
	fields, _ := row.(map[string]any)
	text, _ := fields[field].(string)
	return text
}

func (in *sightInside) pastUnseenParents(timeline map[string]any) map[string]any {
	cut, children, past := slices.Clone(in.seen), sightListed(timeline, "child_issues"), maps.Clone(timeline)
	left := len(children) + 1
	for len(children) < left {
		left = len(children)
		children = slices.DeleteFunc(children, func(child any) bool {
			under := slices.Contains(cut, sightText(child, "parent"))
			if under {
				cut = append(cut, sightText(child, "key"))
			}
			return under
		})
	}
	past["child_issues"] = children
	if slices.ContainsFunc(sightListed(timeline, "child_issues"), func(child any) bool { return slices.Contains(cut, sightText(child, "key")) }) {
		delete(past, "folded_outside_writes")
	}
	past["tasks"] = slices.DeleteFunc(sightListed(timeline, "tasks"), func(task any) bool { return slices.Contains(cut, sightText(task, "issue_key")) })
	return past
}

func (in *sightInside) pastUnseenLanes(mapped map[string]any) {
	cut := slices.Clone(in.seen)
	mapped["lanes"] = slices.DeleteFunc(sightListed(mapped, "lanes"), func(row any) bool {
		lane, _ := row.(map[string]any)
		if !slices.Contains(in.seen, sightText(lane["head"], "key")) {
			return false
		}
		for _, card := range sightListed(lane, "cards") {
			cut = append(cut, sightText(card, "key"))
		}
		return true
	})
	mapped["outside"] = slices.DeleteFunc(sightListed(mapped, "outside"), func(issue any) bool {
		waiting := slices.Concat(sightListed(issue, "waited_on_by"), sightListed(issue, "plan_needed_by"))
		return len(waiting) > 0 && !slices.ContainsFunc(waiting, func(key any) bool { return !slices.Contains(cut, fmt.Sprint(key)) })
	})
}

func (in *sightInside) shows(name string, call apitest.SightCall, response *httptest.ResponseRecorder) {
	show := func(word, field string) {
		in.shown[fmt.Sprintf("%s as %s, %s", name, in.reader.who, field)] = fmt.Sprintf("%q at %s", word, call.Target)
	}
	for header, values := range response.Header() {
		for _, word := range sightHeld(in.seen, call, strings.Join(values, "\n")) {
			if !strings.Contains(call.Target, word) {
				show(word, "(header "+header+")")
			}
		}
	}
	body := response.Body.String()
	for _, word := range sightHeld(in.seen, call, body) {
		for _, field := range sightFieldsShowing("", sightDecoded(body), word) {
			show(word, field)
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
	readers := slices.Sorted(maps.Keys(j.inside))
	for _, who := range readers {
		gets := j.inside[who]
		for _, key := range slices.Sorted(maps.Keys(gets.lacks)) {
			one := gets.lacks[key]
			t.Errorf("%s, lacks what the full member gets of HIDDEN at %d calls, such as %s: %v", key, one.calls, one.call, one.fields)
		}
		for _, key := range slices.Sorted(maps.Keys(gets.inside.shown)) {
			t.Errorf("%s: shows %s, and the reader sees HIDDEN alone", key, gets.inside.shown[key])
		}
	}
	for _, name := range slices.Sorted(maps.Keys(mine)) {
		if route, mounted := j.gets.routes[name]; !mounted || route.Method != http.MethodGet {
			continue
		}
		without := slices.DeleteFunc(slices.Clone(readers), func(who string) bool { return j.inside[who].telling[name] || j.inside[who].own[name] })
		if len(without) > 0 {
			fmt.Printf("NOTHING OF HIDDEN TO COMPARE\t%s\t%s\n", name, strings.Join(without, " "))
		}
	}
}

// TestAReaderOfHiddenLacksOnlyWhatIsSomebodyElses judges made-up answers about HIDDEN. A reader who sees HIDDEN gets what the
// full member gets of it, but for these: a row that belongs to somebody else, a search of somebody else that names no project,
// a conversation that others alone had with somebody else's agent, a row of an issue's map or its timeline that hangs on it
// only through an issue they do not see, a part whose own route is closed to limited members, and the history of somebody
// else's agent. The same row of their own has to come.
func TestAReaderOfHiddenLacksOnlyWhatIsSomebodyElses(t *testing.T) {
	t.Parallel()
	const own, others = "own-session", "hidden-session"
	page := func(rows ...string) string { return `{"items":[` + strings.Join(rows, ",") + `]}` }
	guest := &sightInside{reader: sightCaller{who: "guest", login: "guest", limited: true}, address: "user:guest", person: "guest", agents: []string{own}, searches: []string{"comment-1"}, seen: []string{"SEEN-1"}}
	agent := &sightInside{reader: sightCaller{who: "agent"}, address: "session:" + others, agents: []string{others}, searches: []string{"comment-1"}}
	notice := func(recipient string) string {
		return `{"id":"comment-1","recipient":"` + recipient + `","owed_at":"now"}`
	}
	follows := func(agent string) string { return `{"session_id":"` + agent + `","topics":["HIDDEN-1"]}` }
	reached := func(agent string) string {
		return `{"followers":[{"session_id":"` + agent + `","title":"","how":"explicit"}]}`
	}
	asked := func(agent string) string {
		return page(`{"id":"comment-1","thread":{"followers":[` + agent + `]}}`)
	}
	followsAsk := func(agent string) string { return `{"session_id":"` + agent + `","since":"now"}` }
	holds := func(agent string) string { return `{"role":"planner","session":"` + agent + `","recorded_at":"now"}` }
	titled := func(agent, title string) string {
		return `{"kind":"session","session_id":"` + agent + `","title":` + title + `}`
	}
	wrote := func(agent, title string) string {
		return `{"key":"HIDDEN-2","timeline":{"outside_writes":[{"session_id":"` + agent + `","title":` + title + `,"writes":2}]}}`
	}
	access := func(people string) string { return `{"owner":"owner","visibility":"public","people":[` + people + `]}` }
	lane := func(head, card string) string {
		return `{"head":{"key":"` + head + `"},"cards":[{"key":"` + card + `"}]}`
	}
	outside := func(key string, waiting ...string) string {
		return `{"key":"` + key + `","waited_on_by":["` + strings.Join(waiting, `","`) + `"]}`
	}
	mapped := func(lanes, outside string) string { return `{"lanes":[` + lanes + `],"outside":[` + outside + `]}` }
	timeline := func(children, tasks string) string {
		return `{"key":"HIDDEN-2","timeline":{"child_issues":[` + children + `],"tasks":[` + tasks + `]}}`
	}
	child := func(key, parent string) string { return `{"key":"` + key + `","parent":"` + parent + `"}` }
	folded := func(children, writes string) string {
		return `{"key":"HIDDEN-2","timeline":{"child_issues":[` + children + `],"folded_outside_writes":[` + writes + `]}}`
	}
	const joined = `{"session_id":"` + others + `","from":"now","to":"now"}`
	task := func(issue string) string { return `{"key":"build","issue_key":"` + issue + `","label":"planted"}` }
	works := func(agent, reasons, legion string) string {
		return `{"kind":"session","session_id":"` + agent + `","reasons":[` + reasons + `],"legion":` + legion + `}`
	}
	holding := func(holder string) string { return `{"runs":[],"holders":[` + holder + `]}` }
	attested := func(field string) string { return `{"runs":[],"` + field + `":[{"id":"comment-1"}]}` }
	routes := map[string]core.ApiRouteForTest{}
	for part, fullMembersOnly := range map[string]bool{"attestations": true, "constraints": false} {
		row := core.RouteRowForTest{Method: http.MethodGet, Pattern: "/api/v2/issues/HIDDEN-1/" + part, Sight: routing.SightPath, FullMembersOnly: fullMembersOnly}
		row.Resource = part
		routes[part] = core.ApiRouteForTest{RouteRow: row}
	}
	routes["role-holders"] = core.ApiRouteForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: "/api/v1/issues/HIDDEN-1/role-holders", Sight: routing.SightPath, FullMembersOnly: true}}
	searched := func(id, projects string) string {
		return page(`{"id":"` + id + `","searched_at":"now","caller_id":"member","words":"planted","filters":{"projects":[` + projects + `]}}`)
	}
	talk := func(author, answerer string) string {
		return `[{"message":{"id":"comment-1","author":{"id":"` + author + `"}},"replies":[{"author":{"id":"` + answerer + `"}}]}]`
	}
	const scope, missing, unanswered = `{"code":"SESSION_SCOPE"}`, `{"code":"NOT_FOUND"}`, `{"code":"AGENT_HISTORY_NO_ANSWER"}`
	const unsupported, role, history = `{"frames":[],"supported":false}`, `{"role":"planner","role_token":"planted"}`, `{"frames":[{"text":"planted"}]}`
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
		{"the reader's own search", "/api/v2/search-records", searched("comment-1", ``), guest, 200, page(), []string{"comment-1", "planted"}},
		{"the agent's own search", "/api/v2/search-records", searched("comment-1", ``), agent, 200, page(), []string{"comment-1", "planted"}},
		{"somebody else's search that names no project", "/api/v2/search-records", searched("others-search", ``), agent, 200, page(), nil},
		{"somebody else's search of HIDDEN", "/api/v2/search-records", searched("others-search", `"HIDDEN-1"`), agent, 200, page(), []string{"HIDDEN-1", "others-search", "planted"}},
		{"a thread of others at somebody else's agent", "/api/v2/agents/" + others + "/messages", page(`{"id":"others-message","body":"planted"}`), guest, 200, page(), nil},
		{"a thread at somebody else's agent that is not theirs alone", "/api/v2/agents/" + others + "/messages", page(`{"id":"comment-1","body":"planted"}`), guest, 200, page(),
			[]string{"comment-1", "planted"}},
		{"a conversation of others with somebody else's agent", "/api/v1/agents/" + others + "/messages", talk("member", others), guest, 200, `[]`, nil},
		{"the same in the newer form", "/api/v2/agents/" + others + "/messages", page(`{"id":"comment-1","author":{"id":"member"},"replies":[]}`), guest, 200, page(), nil},
		{"a conversation with somebody else's agent that the reader wrote in", "/api/v1/agents/" + others + "/messages", talk("member", "guest"), guest, 200, `[]`, []string{"comment-1", "guest"}},
		{"a conversation with somebody else's agent that the reader's agent began", "/api/v1/agents/" + others + "/messages", talk(own, "member"), guest, 200, `[]`, []string{"comment-1", own}},
		{"a conversation of others with the reader's agent", "/api/v1/agents/" + own + "/messages", talk("member", "member"), guest, 200, `[]`, []string{"comment-1"}},
		{"a conversation of others, to an agent that is no limited member's", "/api/v1/agents/" + own + "/messages", talk("member", "member"), agent, 200, `[]`, []string{"comment-1"}},
		{"a conversation of others, on its issue", "/api/v1/issues/HIDDEN-1/messages", talk("member", "member"), guest, 200, `[]`, []string{"comment-1"}},
		{"somebody else's agent that follows an issue", "/api/v2/issues/HIDDEN-1/subscribers", page(follows(others)), guest, 200, page(), nil},
		{"the reader's agent that follows an issue", "/api/v2/issues/HIDDEN-1/subscribers", page(follows(own)), guest, 200, page(), []string{"HIDDEN-1", own, "session_id " + own}},
		{"the same less to an agent that is no limited member's", "/api/v2/issues/HIDDEN-1/subscribers", page(follows(own)), agent, 200, page(), []string{"HIDDEN-1", own, "session_id " + own}},
		{"somebody else's agent that follows a comment's thread", "/api/v2/comments/comment-1/followers", reached(others), guest, 200, `{"followers":[]}`, nil},
		{"the reader's agent that follows a comment's thread", "/api/v2/comments/comment-1/followers", reached(own), guest, 200, `{"followers":[]}`, []string{own, "session_id " + own}},
		{"another agent that follows a comment's thread, to an agent that is no limited member's", "/api/v2/comments/comment-1/followers", reached(own), agent, 200, `{"followers":[]}`,
			[]string{own, "session_id " + own}},
		{"somebody else's agent that follows a question", "/api/v2/issues/HIDDEN-1/ask-threads", asked(followsAsk(others)), guest, 200, asked(``), nil},
		{"the reader's agent that follows a question", "/api/v2/issues/HIDDEN-1/ask-threads", asked(followsAsk(own)), guest, 200, asked(``), []string{own, "session_id " + own}},
		{"somebody else's agent in a row that says more than since when", "/api/v2/agents", page(`{"session_id":"` + others + `","since":"now","state":"planted"}`), guest, 200, page(),
			[]string{others, "planted", "session_id " + others}},
		{"somebody else's agent that holds a role", "/api/v2/issues/HIDDEN-1/events", page(holds(others)), guest, 200, page(), nil},
		{"the reader's agent that holds a role", "/api/v2/issues/HIDDEN-1/events", page(holds(own)), guest, 200, page(), []string{own}},
		{"the title of somebody else's agent", "/api/v2/issues/HIDDEN-1/collaborators", page(titled(others, `"planted"`)), guest, 200, page(titled(others, `null`)), nil},
		{"somebody else's agent that works on an issue", "/api/v2/issues/HIDDEN-1/collaborators", page(titled(others, `"planted"`)), guest, 200, page(), []string{others, "session_id " + others}},
		{"the title of the reader's agent", "/api/v2/issues/HIDDEN-1/collaborators", page(titled(own, `"planted"`)), guest, 200, page(titled(own, `null`)), []string{"planted"}},
		{"the title of somebody else's agent that wrote to an issue", "/api/v2/issues/HIDDEN-2", wrote(others, `"planted"`), guest, 200, wrote(others, `null`), nil},
		{"the title of the reader's agent that wrote to an issue", "/api/v2/issues/HIDDEN-2", wrote(own, `"planted"`), guest, 200, wrote(own, `null`), []string{"planted"}},
		{"the joined writes to children of which one is of SEEN", "/api/v2/issues/HIDDEN-2",
			folded(child("HIDDEN-1", "HIDDEN-2")+","+child("SEEN-1", "HIDDEN-2"), joined), guest, 200, folded(child("HIDDEN-1", "HIDDEN-2"), ``), nil},
		{"the joined writes to children of HIDDEN alone", "/api/v2/issues/HIDDEN-2",
			folded(child("HIDDEN-1", "HIDDEN-2"), joined), guest, 200, folded(child("HIDDEN-1", "HIDDEN-2"), ``), []string{others, "session_id " + others}},
		{"somebody else's agent that only holds a role", "/api/v2/issues/HIDDEN-1/collaborators", page(works(others, ``, role)), guest, 200, page(), nil},
		{"somebody else's agent that holds a role and has posted", "/api/v2/issues/HIDDEN-1/collaborators", page(works(others, `"posted"`, role)), guest, 200, page(),
			[]string{others, "session_id " + others}},
		{"the role of somebody else's agent that has posted", "/api/v2/issues/HIDDEN-1/collaborators", page(works(others, `"posted"`, role)), guest, 200,
			page(works(others, `"posted"`, `null`)), nil},
		{"the reader's agent that only holds a role", "/api/v2/issues/HIDDEN-1/collaborators", page(works(own, ``, role)), guest, 200, page(),
			[]string{own, "planted", "session_id " + own}},
		{"the role of the reader's agent", "/api/v2/issues/HIDDEN-1/collaborators", page(works(own, ``, role)), guest, 200, page(works(own, ``, `null`)), []string{"planted"}},
		{"another agent that only holds a role, to an agent that is no limited member's", "/api/v2/issues/HIDDEN-1/collaborators", page(works(own, ``, role)), agent, 200,
			page(), []string{own, "planted", "session_id " + own}},
		{"somebody else's agent among the holders of a run", "/api/v2/issues/HIDDEN-1/runs", holding(holds(others)), guest, 200, holding(``), nil},
		{"the reader's agent among the holders of a run", "/api/v2/issues/HIDDEN-1/runs", holding(holds(own)), guest, 200, holding(``), []string{own}},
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
		{"a child of an issue of SEEN", "/api/v2/issues/HIDDEN-2", timeline(child("HIDDEN-1", "SEEN-1"), task("HIDDEN-1")), guest, 200, timeline("", ""), nil},
		{"a child under a child of an issue of SEEN", "/api/v2/issues/HIDDEN-2", timeline(child("HIDDEN-1", "HIDDEN-3")+","+child("HIDDEN-3", "SEEN-1"), task("HIDDEN-1")),
			guest, 200, timeline("", ""), nil},
		{"a child of an issue of HIDDEN", "/api/v2/issues/HIDDEN-2", timeline(child("HIDDEN-1", "HIDDEN-3"), task("HIDDEN-1")), guest, 200, timeline("", ""),
			[]string{"HIDDEN-1", "build", "planted"}},
		{"a task of a child of an issue of HIDDEN", "/api/v2/issues/HIDDEN-2", timeline(child("HIDDEN-1", "HIDDEN-3"), task("HIDDEN-1")), guest, 200,
			timeline(child("HIDDEN-1", "HIDDEN-3"), ""), []string{"build", "planted"}},
		{"a child of an issue of SEEN, to an agent that sees both", "/api/v2/issues/HIDDEN-2", timeline(child("HIDDEN-1", "SEEN-1"), ""), agent, 200, timeline("", ""),
			[]string{"HIDDEN-1"}},
		{"a part whose own route is closed to limited members", "/api/v2/issues/HIDDEN-1/runs", attested("attestations"), guest, 200, `{"runs":[]}`, nil},
		{"a part whose own route is open to them", "/api/v2/issues/HIDDEN-1/runs", attested("constraints"), guest, 200, `{"runs":[]}`, []string{"comment-1"}},
		{"a row of a bare list beside a closed route", "/api/v1/issues/HIDDEN-1/comments", `[{"id":"comment-1"}]`, guest, 200, `[]`, []string{"comment-1"}},
		{"a closed part less to an agent that is no limited member's", "/api/v2/issues/HIDDEN-1/runs", attested("attestations"), agent, 200, `{"runs":[]}`, []string{"comment-1"}},
		{"the check-ins of somebody else's agent", "/api/v2/agents/" + others + "/check-ins", page(`{"id":"comment-1"}`), guest, 403, scope, nil},
		{"the refusal of a session's read at an issue", "/api/v2/issues/HIDDEN-1", `{"key":"HIDDEN-1"}`, guest, 403, scope, []string{"HIDDEN-1"}},
		{"the check-ins of the reader's agent", "/api/v2/agents/" + own + "/check-ins", page(`{"id":"comment-1"}`), guest, 403, scope, []string{"comment-1"}},
		{"the history of somebody else's agent", "/api/v2/agents/" + others + "/stream/history", history, guest, 409, unanswered, nil},
		{"the history of the reader's agent", "/api/v2/agents/" + own + "/stream/history", history, guest, 409, unanswered, []string{"planted"}},
		{"another agent's history, to an agent that is no limited member's", "/api/v2/agents/" + own + "/stream/history", history, agent, 409, unanswered, []string{"planted"}},
		{"a probe of somebody else's agent", "/api/v2/agents/" + others + "/stream/history", history, guest, 200, unsupported, nil},
		{"a probe of the reader's agent", "/api/v2/agents/" + own + "/stream/history", history, guest, 200, unsupported, []string{"planted"}},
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
// stays in the text, and in the link made from it only if a key that nobody has gives the same link. A header and a refusal count too.
func TestAReaderOfHiddenIsShownOnlyATypedKeyOfSeen(t *testing.T) {
	t.Parallel()
	const link, nobodys = `{"kind":"issue","to_id":"SEEN-1"}`, `{"kind":"issue","to_id":"` + sightNobodysKey + `"}`
	for _, row := range []struct {
		name, body string
		shown      []string
		code       int
		header     string
	}{
		{name: "a header", body: `{}`, header: "SEEN-1", shown: []string{"(header X-Shown)"}},
		{name: "a refusal", body: `{"error":"SEEN-1 is closed"}`, code: http.StatusConflict, shown: []string{"error"}},
		{name: "a key in a text", body: `{"body":"See SEEN-1.","body_tree":{"content":[{"text":"See SEEN-1."}]}}`},
		{name: "a key in the excerpt of a search", body: `{"results":[{"snippet":"See SEEN-1."}]}`},
		{name: "a title in a text", body: `{"body":"See SEEN-1, shown."}`, shown: []string{"body"}},
		{name: "a title in the excerpt of a search", body: `{"results":[{"snippet":"See SEEN-1, shown."}]}`, shown: []string{"results[].snippet"}},
		{name: "a key in a title", body: `{"title":"After SEEN-1"}`, shown: []string{"title"}},
		{name: "a key in a field of its own", body: `{"parent":"SEEN-1"}`, shown: []string{"parent"}},
		{name: "a link as to a key that nobody has", body: `{"items":[` + link + `,` + nobodys + `]}`},
		{name: "a link alone", body: `{"items":[` + link + `]}`, shown: []string{"items[].to_id"}},
		{name: "a link that says more than one to a key that nobody has", body: `{"items":[{"kind":"issue","to_id":"SEEN-1","state":"done"},` + nobodys + `]}`, shown: []string{"items[].to_id"}},
	} {
		inside := &sightInside{reader: sightCaller{who: "guest"}, seen: []string{apitest.SightSeen, "SEEN-1", "shown"}, shown: map[string]string{}}
		response := sightAnswerOf(cmp.Or(row.code, http.StatusOK), row.body)
		if row.header != "" {
			response.Header().Set("X-Shown", row.header)
		}
		inside.shows("GET /api/v2/a-row", apitest.SightCall{}, response)
		var want []string
		for _, field := range row.shown {
			want = append(want, "GET /api/v2/a-row as guest, "+field)
		}
		if shown := slices.Sorted(maps.Keys(inside.shown)); !slices.Equal(shown, want) {
			t.Errorf("%s: %s shows SEEN at %q, want %q", row.name, row.body, shown, want)
		}
	}
}
