//go:build testhooks

package sight_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

const (
	sightDecidedFile = "testdata/sight_decided.tsv"
	sightFormOfRun   = "DISPATCH_SIGHT_WALK"
)

type sightDecided struct{ kind, route, field string }

type sightDecision struct{ lets, link string }

const sightItemKind, sightOpenKind, sightCountedKind, sightSourceKind = "item", "open", "counted", "source"

const sightPriorityKind, sightPriorityWord = "priority", "planted127priority"

var sightTellingKinds = []string{sightOpenKind, sightCountedKind, sightSourceKind}

var sightDecisions = map[string]sightDecision{
	"agent": {"the id of a hidden agent that wrote, sent or got something visible, follows or claimed it, or changed or deleted it",
		"dispatch://INFRA-7181/comment/d4a2cffa-2334-4070-89b4-b82988372000, and for later routes dispatch://INFRA-7181/comment/f13eef0e-4e17-48ec-bb12-2dab73f4d730, and for a limited member dispatch://INFRA-7181/comment/f45b512e-b75b-4b03-a19c-7b63a12b8256"},
	"broadcast": {"the id of the hidden broadcast, on something visible that names it",
		"dispatch://INFRA-7181/comment/d4a2cffa-2334-4070-89b4-b82988372000"},
	"collaborator": {"the id of a hidden agent in the list of those who work on a visible issue",
		"dispatch://INFRA-7181/comment/2aa789d0-2bb7-4a13-ae61-555ff0ef2932"},
	"definition": {"the id of the hidden definition, on something visible that names it",
		"dispatch://INFRA-7181/comment/d4a2cffa-2334-4070-89b4-b82988372000"},
	sightItemKind: {"the id of something hidden other than an agent, where it is the whole value",
		"dispatch://INFRA-7181/comment/c15e2cec-628d-4c75-8cf3-a94a9aac2d16"},
	sightOpenKind: {"that something hidden is there, where the answer holds no word and no id of it, until the repair is on main",
		"dispatch://INFRA-7181/comment/7f7848dd-93d7-447e-99a8-cf6ca96e329d, and for a mark dispatch://INFRA-7181/comment/ccb48454-1910-43d1-b1bf-7f404560179b"},
	sightCountedKind: {"that something hidden from the reader still counts in what a write may do",
		"dispatch://INFRA-10018/spec@v8"},
	sightSourceKind: {"to a limited member, that a project has no architecture source, since what comes from a repository is open to none of them",
		"dispatch://INFRA-7181/comment/f45b512e-b75b-4b03-a19c-7b63a12b8256"},
	sightTypedAgentKind: {"to a limited member who typed the id of a hidden agent, a 403 that tells them that the agent exists",
		"dispatch://INFRA-7181/comment/f45b512e-b75b-4b03-a19c-7b63a12b8256"},
	"person": {"a person's name and address, until somebody from outside the company is on a private project's list",
		"dispatch://INFRA-7181/comment/d4a2cffa-2334-4070-89b4-b82988372000"},
	"repository": {"what a repository did: repository, program, commit and link of a deploy, and number, commit, batch, place, state and source of a pull request in the merge window",
		"dispatch://INFRA-7181/comment/bcc79ec8-158a-4612-9720-64601e844b45"},
	sightPriorityKind: {"the words of a strategic priority, which belongs to the whole deployment: whoever writes one, a hidden agent too, publishes it to every full member",
		"dispatch://INFRA-10021/comment/948601e6-f31a-49a6-8646-7324367a3553"},
}

func (d sightDecided) String() string { return d.kind + "\t" + d.route + "\t" + d.field }

func sightStrict(t *testing.T) bool {
	t.Helper()
	form := os.Getenv(sightFormOfRun)
	if form != "" && form != "strict" {
		t.Fatalf("%s is %q, want strict or nothing", sightFormOfRun, form)
	}
	return form == "strict"
}

func readSightDecided(t *testing.T, name string) []sightDecided {
	t.Helper()
	file, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("read what is decided: %v", err)
	}
	decided, problems := parseSightDecided(string(file))
	for _, problem := range problems {
		t.Errorf("%s: %s", name, problem)
	}
	return decided
}

func parseSightDecided(file string) (decided []sightDecided, problems []string) {
	before := ""
	for line := range strings.SplitSeq(strings.TrimSpace(file), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		cells := strings.Split(line, "\t")
		if len(cells) != 3 {
			problems = append(problems, fmt.Sprintf("%q holds %d cells, want kind, route and field", line, len(cells)))
			continue
		}
		one := sightDecided{cells[0], cells[1], cells[2]}
		tells := strings.Contains(one.field, "(tells)") || strings.Contains(one.field, "(status ")
		switch _, held := sightDecisions[one.kind]; {
		case !held:
			problems = append(problems, fmt.Sprintf("%q is of the kind %s, for which sightDecisions holds no decision", line, one.kind))
		case tells != slices.Contains(sightTellingKinds, one.kind):
			problems = append(problems, fmt.Sprintf("%q: the kinds %s are for what an answer as a whole tells, and for nothing else", line, strings.Join(sightTellingKinds, ", ")))
		case line <= before:
			problems = append(problems, fmt.Sprintf("%q stands behind %q, want each line once and in order", line, before))
		}
		before = line
		decided = append(decided, one)
	}
	return decided, problems
}

func (j *sightJudge) pastDecided(route core.ApiRouteForTest, reader string, call apitest.SightCall, body string) string {
	here := map[string][]sightDecided{}
	for _, one := range j.decided {
		if one.route == sightRouteName(route) {
			here[one.field] = append(here[one.field], one)
		}
	}
	if len(here) == 0 && len(j.forms) == 0 {
		return body
	}
	var answer any
	markers := apitest.HeldMarkers(j.markers, call, apitest.SightText(body))
	if len(markers) == 0 || json.Unmarshal([]byte(body), &answer) != nil {
		return body
	}
	values := map[string][]string{}
	clean := map[string]bool{}
	var walk func(path string, value any) any
	walk = func(path string, value any) any {
		switch value := value.(type) {
		case map[string]any:
			for name, inner := range value {
				value[name] = walk(strings.TrimPrefix(path+"."+name, "."), inner)
			}
		case []any:
			for at, inner := range value {
				value[at] = walk(path+"[]", inner)
			}
		case string:
			if !clean[value] {
				clean[value] = len(apitest.HeldMarkers(markers, call, value)) == 0
			}
			if clean[value] {
				return value
			}
			rest, field := value, j.place+sightStableField(path)
			entries := slices.Clip(here[field])
			for _, form := range j.forms {
				if sightForms[form].in.MatchString(field) {
					entries = append(entries, sightDecided{form, sightRouteName(route), field})
				}
			}
			for _, one := range entries {
				if values[one.kind] == nil {
					values[one.kind] = j.f.OfKind(one.kind)
				}
				for _, held := range values[one.kind] {
					without := apitest.WithoutEcho(rest, held)
					if without == rest || one.kind == sightItemKind && without != "" {
						continue
					}
					rest = without
					j.lets(one, reader)
				}
			}
			return rest
		}
		return value
	}
	rest, err := json.Marshal(walk("", answer))
	if err != nil {
		j.t.Fatalf("write the rest of %s: %v", body, err)
	}
	return string(rest)
}

func (j *sightJudge) lets(one sightDecided, reader string) {
	if j.let[one] == nil {
		j.let[one] = map[string]bool{}
	}
	j.let[one][reader] = true
}

func (j *sightJudge) open() (open int) {
	for one := range j.let {
		if one.kind == sightOpenKind {
			open++
		}
	}
	return open
}

func (j *sightJudge) passed(routes map[string]core.ApiRouteForTest, mine map[string]bool) {
	j.t.Helper()
	for _, one := range slices.SortedFunc(maps.Keys(j.let), func(a, b sightDecided) int { return strings.Compare(a.String(), b.String()) }) {
		_, form := sightForms[one.kind]
		switch readers := len(j.let[one]); {
		case one.kind == sightOpenKind:
			fmt.Printf("OPEN\t%s\t%s\t%d\n", one.route, one.field, readers)
		case form:
			fmt.Printf("KNOWN\t%s\t%d\n", one, readers)
		default:
			fmt.Printf("DECIDED\t%s\t%d\n", one, readers)
		}
	}
	for _, line := range j.unneeded(routes, mine) {
		if j.strict {
			j.t.Errorf("%s: it lets nothing through any more, so take it out", line)
		} else {
			fmt.Println("GONE\t" + line)
		}
	}
}

func (j *sightJudge) unneeded(routes map[string]core.ApiRouteForTest, mine map[string]bool) []string {
	var unneeded []string
	decided := j.decided
	if j.world == sightWhilePublic {
		decided = readSightDecided(j.t, limitedDecidedFile)
	}
	asked := func(route, place string) bool {
		_, mounted := routes[route]
		return !mounted || len(j.asked[place]) > 0
	}
	for _, one := range decided {
		if len(j.let[one]) == 0 && asked(one.route, sightLeak{route: one.route, field: one.field}.asked()) {
			unneeded = append(unneeded, one.route+"\t"+one.field+"\t(decided: "+one.kind+")")
		}
	}
	for route, rule := range sightEchoes {
		if j.world == sightWhilePrivate && !j.echoed[route] && (mine[route] || asked(route, route)) {
			unneeded = append(unneeded, route+"\t"+rule+"\t(an echo)")
		}
	}
	slices.Sort(unneeded)
	return unneeded
}

const (
	sightRefusedKey  = "the key or id in the request, in its refusal"
	sightRefusedList = "the project in the request, in the refusal of a new token"
	sightTokensList  = "the project in the reader's own token"
	sightAskedOf     = "the project in the reader's own question"
	sightLeftTopic   = "the topic of the reader's own session"
	sightPinnedAgent = "the agent in the reader's own mark"
	sightMarkEvent   = "the agent in the event of the reader's own mark"
)

var sightEchoes = map[string]string{
	"PUT /api/v1/issues/{key}/attestations/{generation}/{task}/{attester}/{place}":                                      sightRefusedKey,
	"PUT /api/v2/issues/{key}/attestations/{generation}/{task}/{attester}/{place}":                                      sightRefusedKey,
	"PUT /api/v1/issues/{key}/plans/{id}":                                                                               sightRefusedKey,
	"PUT /api/v2/issues/{key}/plans/{id}":                                                                               sightRefusedKey,
	"PUT /api/v2/issues/{key}/pull-request-attestations/{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}": sightRefusedKey,
	"POST /api/v2/issues/{key}/role-failures":                                                                           sightRefusedKey,
	"PUT /api/v2/issues/{key}/role-holder-session-set":                                                                  sightRefusedKey,
	"PUT /api/v2/issues/{key}/role-holder-set":                                                                          sightRefusedKey,
	"PUT /api/v1/issues/{key}/steps/{id}/experiment":                                                                    sightRefusedKey,
	"PUT /api/v2/issues/{key}/steps/{id}/experiment":                                                                    sightRefusedKey,
	"PUT /api/v1/issues/{key}/steps/{id}/rating":                                                                        sightRefusedKey,
	"PUT /api/v2/issues/{key}/steps/{id}/rating":                                                                        sightRefusedKey,
	"GET /api/v1/references":                                                                                            sightRefusedKey,
	"GET /api/v2/references":                                                                                            sightRefusedKey,
	"GET /api/v1/handoffs/{id}":                                                                                         sightRefusedKey,
	"GET /api/v2/handoffs/{id}":                                                                                         sightRefusedKey,
	"POST /api/v1/me/agent-tokens":                                                                                      sightRefusedList,
	"POST /api/v2/me/agent-tokens":                                                                                      sightRefusedList,
	"GET /api/v1/me/agent-tokens":                                                                                       sightTokensList,
	"GET /api/v2/me/agent-tokens":                                                                                       sightTokensList,
	"PATCH /api/v1/me/agent-tokens/{id}":                                                                                sightTokensList,
	"PATCH /api/v2/me/agent-tokens/{id}":                                                                                sightTokensList,
	"POST /api/v2/going-requests":                                                                                       sightAskedOf,
	"GET /api/v2/agents/{session_id}/unsubscribe-requests":                                                              sightLeftTopic,
	"GET /api/v1/me/agents/state":                                                                                       sightPinnedAgent,
	"GET /api/v2/me/marks":                                                                                              sightPinnedAgent,
	"GET /api/v1/events/log":                                                                                            sightMarkEvent,
	"GET /api/v2/events":                                                                                                sightMarkEvent,
}

const (
	sightOwnToken = "token "
	sightOwnTopic = "topic "
	sightOwnMark  = "mark "
	sightOwnLogin = "login "
)

func (j *sightJudge) pastEchoes(route core.ApiRouteForTest, reader string, call apitest.SightCall, response *httptest.ResponseRecorder, body string) string {
	name := sightRouteName(route)
	edit := j.pastOwnRow(sightEchoes[name], reader, call)
	if response.Code >= http.StatusBadRequest {
		edit = j.pastRefusedKeys(sightEchoes[name], call)
	}
	var answer any
	if edit == nil || json.Unmarshal([]byte(body), &answer) != nil {
		return body
	}
	written := func() string {
		text, err := json.Marshal(answer)
		if err != nil {
			j.t.Fatalf("write the rest of %s: %v", body, err)
		}
		return string(text)
	}
	whole := written()
	edit(answer)
	rest := written()
	if rest != whole {
		j.echoed[name] = true
	}
	return rest
}

var (
	sightNamedKey      = regexp.MustCompile(`^(?:dispatch://)?(` + apitest.SightHidden + `-\d+)(?:/|$)`)
	sightNamedDocument = regexp.MustCompile(`^dispatch://` + apitest.SightHidden + `/artifact/([\w.-]+)(?:#|$)`)
	sightSaid          = regexp.MustCompile(`(?:\bproject )?[\w:/.-]*\w`)
)

func (j *sightJudge) pastRefusedKeys(rule string, call apitest.SightCall) func(any) {
	var echoes, quoted []string
	switch rule {
	case sightRefusedKey:
		target, _, _ := strings.Cut(call.Target, " (")
		asked, err := url.Parse(target)
		if err != nil {
			return nil
		}
		named := strings.Split(asked.Path, "/")
		for _, values := range asked.Query() {
			named = append(named, values...)
		}
		for _, value := range named {
			if key := sightNamedKey.FindStringSubmatch(value); key != nil {
				echoes = append(echoes, key[1], "project "+core.LegionProjectOf(key[1]), core.LegionDaemonSessionOf(key[1]))
			}
			if document := sightNamedDocument.FindStringSubmatch(value); document != nil {
				echoes = append(echoes, apitest.SightHidden+"/"+document[1])
			}
			for _, id := range sightID.FindAllString(value, -1) {
				if slices.Contains(j.markers, id) {
					echoes = append(echoes, id)
				}
			}
		}
	case sightRefusedList:
		projects, _ := call.Body["projects"].([]string)
		for _, project := range projects {
			quoted = append(quoted, strconv.Quote(project))
		}
	default:
		return nil
	}
	return func(answer any) {
		refusal, _ := answer.(map[string]any)
		for _, field := range []string{"error", "detail"} {
			text, worded := refusal[field].(string)
			if !worded {
				continue
			}
			for _, project := range quoted {
				text = strings.ReplaceAll(text, project, "")
			}
			refusal[field] = sightSaid.ReplaceAllStringFunc(text, func(said string) string {
				if slices.Contains(echoes, said) {
					return ""
				}
				return said
			})
		}
	}
}

func (j *sightJudge) pastOwnRow(rule, reader string, call apitest.SightCall) func(any) {
	own := j.own[reader]
	switch rule {
	case sightTokensList:
		return func(answer any) {
			for _, token := range sightRows(answer) {
				if id, _ := token["id"].(string); own[sightOwnToken+id] {
					sightLeaveOut(token, "projects", func(project string) bool { return project == apitest.SightHidden })
				}
			}
		}
	case sightLeftTopic:
		return func(answer any) {
			for _, request := range sightRows(answer) {
				sightLeaveOut(request, "topics", func(topic string) bool { return own[sightOwnTopic+topic] })
			}
		}
	case sightPinnedAgent:
		return func(answer any) {
			for _, mark := range sightRows(answer) {
				if id, _ := mark["id"].(string); mark["kind"] == "agent" && own[sightOwnMark+id] {
					mark["id"] = ""
				}
			}
			states, _ := answer.(map[string]any)
			for at, session := range slices.Sorted(maps.Keys(states)) {
				if own[sightOwnMark+session] {
					states[fmt.Sprintf("session-own-%d", at)] = states[session]
					delete(states, session)
				}
			}
		}
	case sightMarkEvent:
		return func(answer any) {
			for _, event := range sightRows(answer) {
				kind, _ := cmp.Or(event["type"], event["kind"]).(string)
				mark, _ := event["payload"].(map[string]any)
				login, _ := mark["login"].(string)
				if session, _ := mark["session_id"].(string); strings.HasPrefix(kind, "user_") && own[sightOwnLogin+login] && own[sightOwnMark+session] {
					mark["session_id"] = ""
				}
			}
		}
	case sightAskedOf:
		return func(answer any) {
			question, _ := answer.(map[string]any)
			if asked, named := call.Body["project"].(string); named && question["project"] == asked {
				question["project"] = ""
			}
		}
	}
	return nil
}

func sightRows(answer any) []map[string]any {
	object, _ := answer.(map[string]any)
	list, listed := answer.([]any)
	if items, paged := object["items"].([]any); paged {
		list, listed = items, true
	}
	if !listed {
		return []map[string]any{object}
	}
	var rows []map[string]any
	for _, entry := range list {
		if row, held := entry.(map[string]any); held {
			rows = append(rows, row)
		}
	}
	return rows
}

func sightLeaveOut(row map[string]any, field string, own func(string) bool) {
	if entries, listed := row[field].([]any); listed {
		row[field] = slices.DeleteFunc(entries, func(entry any) bool {
			text, worded := entry.(string)
			return worded && own(text)
		})
	}
}

const (
	sightTestItem   = "4cab940b-914a-40b0-958f-6b6132bcbfd2"
	sightTestMarker = "5dbc051c-a25b-41c1-869a-7c7243cdc0e3"
)

func sightJudgeWithoutServer(t *testing.T) *sightJudge {
	t.Helper()
	f := &testserver.SightFixture{HiddenSession: apitest.SightHiddenSession, PlantedIDs: map[string][]string{"session": {testserver.SightHiddenAgentSession, sightUUIDSession}, "unmet": {sightUUIDSession}, "comment": {sightTestItem}}}
	for _, word := range []string{"planted58program", "planted58url", "planted59head", "planted59holder", "planted59source", "planted59queued", "planted59group"} {
		f.PlantOf("repository", word, "", "")
	}
	f.PlantOf("person", "planted55guest", "", "")
	f.PlantOf("person", "planted55name", "", "")
	f.Plant("planted06original", "", "")
	f.Plant("planted89claimed", "", "")
	f.WalkMarkers = append(f.WalkMarkers, sightTestMarker)
	return &sightJudge{t: t, f: f, found: map[sightLeak]string{}, own: map[string]map[string]bool{}, echoed: map[string]bool{}, let: map[sightDecided]map[string]bool{},
		asked: map[string]map[string]bool{}, known: map[sightLeak]bool{},
		markers: append([]string{apitest.SightHidden, "HIDDEN-1", "HIDDEN-2", "HIDDEN-12", apitest.SightHiddenSession, testserver.SightHiddenAgentSession, sightUUIDSession, sightTestItem}, f.WalkMarkers...)}
}

func sightAnswerOf(status int, body string) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	response.WriteHeader(status)
	_, _ = response.WriteString(body)
	return response
}

func (j *sightJudge) fieldsOf(method, pattern, reader string, call apitest.SightCall, response *httptest.ResponseRecorder) []string {
	j.t.Helper()
	clear(j.found)
	j.answer(core.ApiRouteForTest{RouteRow: core.RouteRowForTest{Method: method, Pattern: pattern}}, reader, call, response)
	var fields []string
	for leak := range j.found {
		fields = append(fields, leak.field)
	}
	slices.Sort(fields)
	return fields
}

// TestTheWalkPassesAKeyOnlyWhereTheRequestCarriedItOrTheReaderOwnsItsRow holds each echo that the
// sight walk passes to one that it does not: the same answer with another key of HIDDEN, for
// another request, or in a row of somebody else. One judge reads the whole table in its order, so a
// key that an earlier request of the same reader carried passes in no later answer.
func TestTheWalkPassesAKeyOnlyWhereTheRequestCarriedItOrTheReaderOwnsItsRow(t *testing.T) {
	t.Parallel()
	const get, post, put, patch, reader = http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, sightOutsiderReader
	const plan, references, tokens, questions, unsubscribe = "/api/v2/issues/{key}/plans/{id}", "/api/v2/references", "/api/v2/me/agent-tokens", "/api/v2/going-requests", "/api/v2/agents/{session_id}/unsubscribe-requests"
	const handoff = "/api/v2/handoffs/{id}"
	const askedDocument = "/api/v2/references?to=dispatch%3A%2F%2FHIDDEN%2Fartifact%2Fquoted-md%23b-1"
	const ok, created, refused, missing = http.StatusOK, http.StatusCreated, http.StatusForbidden, http.StatusNotFound
	topic := func(key string) string { return contracts.LegacyDispatchIssueSubject(key, ">") }
	j := sightJudgeWithoutServer(t)
	noteSight(j.own, reader, sightOwnToken+"own-token")
	noteSight(j.own, reader, sightOwnTopic+topic("HIDDEN-1"))
	noteSight(j.own, reader, sightOwnMark+apitest.SightHiddenSession)
	noteSight(j.own, reader, sightOwnLogin+apitest.SightOutsider)
	mark := func(kind, login, session string) string {
		return `{"items":[{"type":"` + kind + `","payload":{"login":"` + login + `","session_id":"` + session + `"}}]}`
	}
	refusal := func(text string) string {
		encoded, err := json.Marshal(map[string]any{"error": text, "detail": text, "code": "REFUSED"})
		if err != nil {
			t.Fatalf("encode %q: %v", text, err)
		}
		return string(encoded)
	}
	daemon := func(key string) string { return "only " + core.IssueDaemonText("a plan", key) }
	holders := func(key, project string) string {
		return "only a Legion daemon names the sessions that hold the roles of " + key + ": the daemon of project " + project + ", as session legion-daemon:" + project + " on a credential"
	}
	said := []string{"detail", "error"}
	for _, row := range []struct {
		name, method, pattern, target string
		body                          map[string]any
		status                        int
		answer                        string
		want                          []string
	}{
		{"the key in the path", put, plan, "/api/v2/issues/HIDDEN-1/plans/x", nil, refused, refusal(daemon("HIDDEN-1")), nil},
		{"the key in the path, with its project", put, plan, "/api/v2/issues/HIDDEN-1/plans/x", nil, refused, refusal(holders("HIDDEN-1", "HIDDEN")), nil},
		{"another key than the path's", put, plan, "/api/v2/issues/HIDDEN-1/plans/x", nil, refused, refusal(daemon("HIDDEN-2")), said},
		{"another key as the project", put, plan, "/api/v2/issues/HIDDEN-1/plans/x", nil, refused, refusal(holders("HIDDEN-1", "HIDDEN-2")), said},
		{"a longer key than the path's", put, plan, "/api/v2/issues/HIDDEN-1/plans/x", nil, refused, refusal("no plan of HIDDEN-12"), said},
		{"a hidden title beside the path's key", put, plan, "/api/v2/issues/HIDDEN-1/plans/x", nil, refused, refusal("HIDDEN-1 stands below A HIDDEN issue"), said},
		{"a hidden address beside the path's key", put, plan, "/api/v2/issues/HIDDEN-1/plans/x", nil, refused, refusal("HIDDEN-1 has dispatch://HIDDEN/artifact/notes"), said},
		{"a hidden session beside the path's key", put, plan, "/api/v2/issues/HIDDEN-1/plans/x", nil, refused, refusal("HIDDEN-1 is held by " + testserver.SightHiddenAgentSession), said},
		{"the same key in another field", put, plan, "/api/v2/issues/HIDDEN-1/plans/x", nil, refused, `{"error":"refused","holder":"legion-daemon:HIDDEN"}`, []string{"holder"}},
		{"the same words in an answer that is no refusal", put, plan, "/api/v2/issues/HIDDEN-1/plans/x", nil, ok, refusal(daemon("HIDDEN-1")), said},
		{"the key that an earlier request carried", put, plan, "/api/v2/issues/SEEN-1/plans/x", nil, refused, refusal(daemon("HIDDEN-1")), said},
		{"the project of what an id names", put, "/api/v2/comments/{id}/body", "/api/v2/comments/9391d206-e9f4-4ade-9c30-9bc1beb937bd/body", nil, refused, refusal("a comment of project HIDDEN"), said},

		{"the key in the query", get, references, "/api/v2/references?to=dispatch%3A%2F%2FHIDDEN-1&after=0", nil, missing, refusal("no issue at HIDDEN-1"), nil},
		{"another key than the query's", get, references, "/api/v2/references?to=dispatch%3A%2F%2FHIDDEN-1&after=0", nil, missing, refusal("no issue at HIDDEN-2"), said},
		{"the document in the query", get, references, askedDocument, nil, missing, refusal("no document at HIDDEN/quoted-md"), nil},
		{"another document than the query's", get, references, askedDocument, nil, missing, refusal("no document at HIDDEN/notes-md"), said},
		{"the project of the query's document", get, references, askedDocument, nil, missing, refusal("no project HIDDEN holds quoted-md"), said},
		{"a hidden agent on a visible issue", get, references, "/api/v2/references?to=dispatch%3A%2F%2FSEEN-4", nil, ok, `{"node":{"changed_by":[{"id":"` + testserver.SightHiddenAgentSession + `"}]}}`, []string{"node.changed_by[].id"}},
		{"the id in the path", get, handoff, "/api/v2/handoffs/" + sightTestItem, nil, missing, refusal("handoff " + sightTestItem + " not found"), nil},
		{"another id than the path's", get, handoff, "/api/v2/handoffs/9391d206-e9f4-4ade-9c30-9bc1beb937bd", nil, missing, refusal("handoff " + sightTestItem + " not found"), said},
		{"the path's id in an answer that is no refusal", get, handoff, "/api/v2/handoffs/" + sightTestItem, nil, ok, refusal("handoff " + sightTestItem + " not found"), said},
		{"a hidden title beside the path's id", get, handoff, "/api/v2/handoffs/" + sightTestItem, nil, missing, refusal("handoff " + sightTestItem + " of planted06original"), said},
		{"the id in the query's address", get, references, "/api/v2/references?to=dispatch%3A%2F%2FHIDDEN-1%2Fcomment%2F" + sightTestItem, nil, missing, refusal("no comment at " + sightTestItem), nil},
		{"another id than the query's", get, references, "/api/v2/references?to=dispatch%3A%2F%2FHIDDEN-1%2Fcomment%2F9391d206-e9f4-4ade-9c30-9bc1beb937bd", nil, missing, refusal("no comment at " + sightTestItem), said},
		{"the issues of the project in the query", get, "/api/v1/issues", "/api/v1/issues?limit=5&project=HIDDEN", nil, ok, `{"issues":[{"key":"HIDDEN-1"}]}`, []string{"issues[].key"}},

		{"the reader's own tokens", get, tokens, tokens, nil, ok, `{"items":[{"id":"own-token","projects":["HIDDEN"]}]}`, nil},
		{"the reader's own tokens, first version", get, "/api/v1/me/agent-tokens", "/api/v1/me/agent-tokens", nil, ok, `[{"id":"own-token","projects":["HIDDEN"]}]`, nil},
		{"the reader's own token, changed", patch, tokens + "/{id}", tokens + "/own-token", nil, ok, `{"id":"own-token","projects":["HIDDEN"]}`, nil},
		{"somebody else's token", get, tokens, tokens, nil, ok, `{"items":[{"id":"own-token","projects":["HIDDEN"]},{"id":"another","projects":["HIDDEN"]}]}`, []string{"items[].projects[]"}},
		{"another key in the reader's own token", get, tokens, tokens, nil, ok, `{"items":[{"id":"own-token","projects":["HIDDEN-2"]}]}`, []string{"items[].projects[]"}},
		{"another field of the reader's own token", get, tokens, tokens, nil, ok, `{"items":[{"id":"own-token","name":"HIDDEN","projects":["HIDDEN"]}]}`, []string{"items[].name"}},
		{"the project that a new token was to list", post, tokens, tokens, map[string]any{"projects": []string{"HIDDEN"}}, http.StatusBadRequest, refusal(`"HIDDEN" is no project this request's credential sees`), nil},
		{"another key than the new token was to list", post, tokens, tokens, map[string]any{"projects": []string{"HIDDEN"}}, http.StatusBadRequest, refusal(`"HIDDEN-2" is no project this request's credential sees`), said},
		{"a project that the new token was not to list", post, tokens, tokens, map[string]any{"projects": []string{"SEEN"}}, http.StatusBadRequest, refusal(`"HIDDEN" is no project this request's credential sees`), said},

		{"the reader's own topic", get, unsubscribe, "/api/v2/agents/own/unsubscribe-requests", nil, ok, `{"items":[{"topics":["` + topic("HIDDEN-1") + `"]}]}`, nil},
		{"another topic", get, unsubscribe, "/api/v2/agents/own/unsubscribe-requests", nil, ok, `{"items":[{"topics":["` + topic("HIDDEN-1") + `","` + topic("HIDDEN-2") + `"]}]}`, []string{"items[].topics[]"}},

		{"the reader's own mark", get, "/api/v1/me/agents/state", "/api/v1/me/agents/state", nil, ok, `{"` + apitest.SightHiddenSession + `":{"unread_replies":0}}`, nil},
		{"an agent that the reader did not mark", get, "/api/v1/me/agents/state", "/api/v1/me/agents/state", nil, ok, `{"` + apitest.SightHiddenSession + `":{},"` + testserver.SightHiddenAgentSession + `":{}}`, []string{"{}"}},
		{"a hidden title in the reader's own mark", get, "/api/v1/me/agents/state", "/api/v1/me/agents/state", nil, ok, `{"` + apitest.SightHiddenSession + `":{"title":"planted06original"}}`, []string{"*.title"}},

		{"the reader's own mark among all of theirs", get, "/api/v2/me/marks", "/api/v2/me/marks", nil, ok, `{"items":[{"kind":"agent","id":"` + apitest.SightHiddenSession + `","pinned":true}]}`, nil},
		{"a mark on another agent", get, "/api/v2/me/marks", "/api/v2/me/marks", nil, ok, `{"items":[{"kind":"agent","id":"` + testserver.SightHiddenAgentSession + `"}]}`, []string{"items[].id"}},
		{"a mark on a hidden issue", get, "/api/v2/me/marks", "/api/v2/me/marks", nil, ok, `{"items":[{"kind":"issue","id":"HIDDEN-1"}]}`, []string{"items[].id"}},
		{"the event of the reader's own mark", get, "/api/v2/events", "/api/v2/events", nil, ok, mark("user_agent_state.updated", apitest.SightOutsider, apitest.SightHiddenSession), nil},
		{"the event of somebody else's mark", get, "/api/v2/events", "/api/v2/events", nil, ok, mark("user_agent_state.updated", apitest.SightControl, apitest.SightHiddenSession), []string{"items[].payload.session_id"}},
		{"the event of the reader's own mark on another agent", get, "/api/v2/events", "/api/v2/events", nil, ok, mark("user_agent_state.updated", apitest.SightOutsider, testserver.SightHiddenAgentSession), []string{"items[].payload.session_id"}},
		{"another event with the same agent", get, "/api/v2/events", "/api/v2/events", nil, ok, mark("thread.follower_added", apitest.SightOutsider, apitest.SightHiddenSession), []string{"items[].payload.session_id"}},

		{"the project that the question asks of", post, questions, questions, map[string]any{"project": "HIDDEN"}, created, `{"project":"HIDDEN","words":"What stands there?"}`, nil},
		{"another key than the question asks of", post, questions, questions, map[string]any{"project": "HIDDEN"}, created, `{"project":"HIDDEN-2"}`, []string{"project"}},
		{"a project that the question does not ask of", post, questions, questions, map[string]any{"project": "SEEN"}, created, `{"project":"HIDDEN"}`, []string{"project"}},
	} {
		call := apitest.SightCall{Target: row.target + " (a step)", Body: row.body}
		if got := j.fieldsOf(row.method, row.pattern, reader, call, sightAnswerOf(row.status, row.answer)); !slices.Equal(got, row.want) {
			t.Errorf("%s: %s %s answers %d %s, and the walk names %q, want %q", row.name, row.method, row.target, row.status, row.answer, got, row.want)
		}
	}
	for _, row := range []struct{ name, pattern, answer, want string }{
		{"the outsider's token", tokens, `{"items":[{"id":"own-token","projects":["HIDDEN"]}]}`, "items[].projects[]"},
		{"the outsider's marks", "/api/v1/me/agents/state", `{"` + apitest.SightHiddenSession + `":{}}`, "{}"},
		{"the outsider's marks, second version", "/api/v2/me/marks", `{"items":[{"kind":"agent","id":"` + apitest.SightHiddenSession + `"}]}`, "items[].id"},
		{"the event of the outsider's mark", "/api/v2/events", mark("user_agent_state.updated", apitest.SightOutsider, apitest.SightHiddenSession), "items[].payload.session_id"},
	} {
		if got := j.fieldsOf(get, row.pattern, sightUnseeingReader, apitest.SightCall{Target: row.pattern}, sightAnswerOf(ok, row.answer)); !slices.Equal(got, []string{row.want}) {
			t.Errorf("the outsider's own agent is shown %s, and the walk names %q, want %s", row.name, got, row.want)
		}
	}
}

// TestADecidedFieldLetsThroughItsKindAlone holds the entries of sight_decided.tsv to their kinds: a value
// of the entry's kind passes in the entry's field, and a title, a key, a value of another kind or the
// same value in any other field or place is a leak.
func TestADecidedFieldLetsThroughItsKindAlone(t *testing.T) {
	t.Parallel()
	const tail, decisions, comment, claim = "/api/v1/merge-window/repos/{owner}/{name}/tail", "/api/v2/merge-window/decisions", "/api/v2/comments/{id}", "/api/v1/issues/{key}/claim"
	const collaborators, events = "/api/v2/issues/{key}/collaborators", "/api/v2/issues/{key}/events"
	const agent, member = apitest.SightHiddenSession, testserver.SightHiddenAgentSession
	j := sightJudgeWithoutServer(t)
	j.decided = []sightDecided{
		{"agent", "GET " + comment, "author.id"},
		{"agent", "GET " + comment, "replies[].author.act.session"},
		{"agent", "GET " + comment, "target"},
		{"agent", "GET " + claim, sightKeptSaid + "claim.actor.id"},
		{"collaborator", "GET " + collaborators, "items[].session_id"},
		{sightItemKind, "GET " + events, "items[].payload.result_id"},
		{"person", "GET /api/v1/people", "[].email"},
		{"person", "GET /api/v1/people", "[].name"},
		{"repository", "GET " + decisions, "events[].head"},
		{"repository", "GET " + decisions, "events[].source_id"},
		{"repository", "GET " + tail, "building[].head"},
		{"repository", "GET /api/v2/deploys", "items[].program"},
		{"repository", "GET /api/v2/deploys", "items[].url"},
	}
	for _, row := range []struct {
		name, pattern, place, answer string
		want                         []string
	}{
		{"an agent as the author", comment, "", `{"author":{"kind":"session","id":"` + agent + `"}}`, nil},
		{"an agent that acts for a person", comment, "", `{"replies":[{"author":{"act":{"session":"` + member + `"}}}]}`, nil},
		{"an agent as the recipient", comment, "", `{"target":"session:` + agent + `"}`, nil},
		{"an agent that did nothing visible", comment, "", `{"author":{"id":"` + sightUUIDSession + `"}}`, []string{"author.id"}},
		{"an agent as something hidden", events, "", `{"items":[{"payload":{"result_id":"` + sightUUIDSession + `"}}]}`, []string{"items[].payload.result_id"}},
		{"an agent that nobody planted", comment, "", `{"author":{"id":"legion-daemon:HIDDEN"}}`, []string{"author.id"}},
		{"a title as the author", comment, "", `{"author":{"id":"planted06original"}}`, []string{"author.id"}},
		{"a title behind an agent", comment, "", `{"author":{"id":"` + agent + ` planted06original"}}`, []string{"author.id"}},
		{"an issue's key as the author", comment, "", `{"author":{"id":"HIDDEN-2"}}`, []string{"author.id"}},
		{"a session's title beside its id", comment, "", `{"author":{"id":"` + agent + `","origin":{"session_title":"planted89claimed"}}}`, []string{"author.origin.session_title"}},
		{"an agent in another field", comment, "", `{"resolved_by":{"id":"` + agent + `"}}`, []string{"resolved_by.id"}},
		{"an agent on another row", "/api/v2/agents", "", `{"author":{"id":"` + agent + `"}}`, []string{"author.id"}},
		{"an agent in its place", claim, sightKeptSaid, `{"claim":{"actor":{"id":"` + agent + `"}}}`, nil},
		{"an agent in another place", claim, "", `{"claim":{"actor":{"id":"` + agent + `"}}}`, []string{"claim.actor.id"}},
		{"an agent that works on a visible issue", collaborators, "", `{"items":[{"kind":"session","session_id":"` + agent + `"}]}`, nil},
		{"the title and project of that agent", collaborators, "", `{"items":[{"session_id":"` + agent + `","title":"planted89claimed","project":"HIDDEN"}]}`, []string{"items[].project", "items[].title"}},
		{"the bare id of something hidden", events, "", `{"items":[{"payload":{"result_id":"` + sightTestItem + `"}}]}`, nil},
		{"the id of something known only as a marker", events, "", `{"items":[{"payload":{"result_id":"` + sightTestMarker + `"}}]}`, nil},
		{"a hidden title in its place", events, "", `{"items":[{"payload":{"result_id":"planted06original"}}]}`, []string{"items[].payload.result_id"}},
		{"a hidden title behind the id", events, "", `{"items":[{"payload":{"result_id":"` + sightTestItem + ` planted06original"}}]}`, []string{"items[].payload.result_id"}},
		{"the id in a sentence", events, "", `{"items":[{"payload":{"result_id":"See ` + sightTestItem + `."}}]}`, []string{"items[].payload.result_id"}},
		{"an agent in its place", events, "", `{"items":[{"payload":{"result_id":"` + agent + `"}}]}`, []string{"items[].payload.result_id"}},
		{"a person's name and address", "/api/v1/people", "", `[{"name":"Hidden words planted55name","email":"planted55guest@example.com"}]`, nil},
		{"a key in a person's name", "/api/v1/people", "", `[{"name":"planted55name of HIDDEN-2"}]`, []string{"[].name"}},
		{"an agent as a person", "/api/v1/people", "", `[{"name":"` + agent + `"}]`, []string{"[].name"}},
		{"what a deploy did", "/api/v2/deploys", "", `{"items":[{"program":"planted58program","url":"https://deploys.example/planted58url"}]}`, nil},
		{"a title as the program of a deploy", "/api/v2/deploys", "", `{"items":[{"program":"planted06original"}]}`, []string{"items[].program"}},
		{"an issue in the link of a deploy", "/api/v2/deploys", "", `{"items":[{"url":"https://deploys.example/planted58url?issue=HIDDEN-2"}]}`, []string{"items[].url"}},
		{"a decision of the merge window", decisions, "", `{"events":[{"head":"planted59head","source_id":"planted59source"}]}`, nil},
		{"a title in a decision", decisions, "", `{"events":[{"head":"planted59head","title":"planted06original"}]}`, []string{"events[].title"}},
		{"the name of a check in the tail", tail, "", `{"building":[{"head":"planted59queued","check":"planted06original"}]}`, []string{"building[].check"}},
	} {
		j.place = row.place
		var want []string
		for _, field := range row.want {
			want = append(want, row.place+field)
		}
		if got := j.fieldsOf(http.MethodGet, row.pattern, sightOutsiderReader, apitest.SightCall{Target: row.pattern}, sightAnswerOf(http.StatusOK, row.answer)); !slices.Equal(got, want) {
			t.Errorf("%s: %s answers %s, and the walk names %q, want %q", row.name, row.pattern, row.answer, got, want)
		}
	}
}

// An excuse was judged for one form of an answer. Under the name of a case's old route it does not
// pass what the new form shows, and under the name of the new form it does.
func TestAnExcuseOfTheOldRouteDoesNotPassWhatTheNewFormShows(t *testing.T) {
	t.Parallel()
	const old, titled = testserver.MadeUpReadingOfATitle, testserver.MadeUpReadingOfMine + " (titled)"
	answers := map[string]string{old: `{"reading":"titled"}`, titled: `{"reading":"titled","heading":"` + apitest.SightHiddenSession + `"}`}
	table := testserver.MadeUpRoutes()
	for _, row := range []struct {
		name    string
		decided []sightDecided
		want    []string
	}{
		{"no excuse", nil, []string{titled + "\theading"}},
		{"an excuse under the old name", []sightDecided{{"agent", old, "heading"}}, []string{titled + "\theading"}},
		{"an excuse under the name of the new form", []sightDecided{{"agent", titled, "heading"}}, nil},
	} {
		j := sightJudgeWithoutServer(t)
		j.decided = row.decided
		for _, route := range core.RoutesAndEntries(table) {
			answer, held := answers[sightRouteName(route)]
			if !held {
				continue
			}
			asked := testserver.AtPublicAddress(t, table, route, "/api/v2/_test/issues/SEEN-1/made-up-titles", nil)
			j.answer(route, sightOutsiderReader, apitest.SightCall{Target: asked.Target, Sent: []string{"SEEN-1"}}, sightAnswerOf(http.StatusOK, answer))
		}
		var found []string
		for leak := range j.found {
			found = append(found, leak.route+"\t"+leak.field)
		}
		if !slices.Equal(found, row.want) {
			t.Errorf("%s: the walk names %q, want %q", row.name, found, row.want)
		}
	}
}

func TestTheWalkSkipsAnAnswerItReadOnceOnlyWhereItHoldsNothingHidden(t *testing.T) {
	t.Parallel()
	const comment, agents = "/api/v2/comments/{id}", "/api/v2/agents"
	const author, key, open = `{"author":{"id":"` + apitest.SightHiddenSession + `"}}`, `{"title":"HIDDEN-2"}`, `{"title":"a visible issue"}`
	for _, row := range []struct {
		name, first, second, answer string
		sent                        []string
		skips                       bool
		want                        []string
	}{
		{"nothing hidden", comment, agents, open, nil, true, nil},
		{"what the first request sent", comment, comment, key, []string{"HIDDEN-2"}, false, []string{"title"}},
		{"what the first route may show", comment, agents, author, nil, false, []string{"author.id"}},
	} {
		j := sightJudgeWithoutServer(t)
		j.decided = []sightDecided{{"agent", "GET " + comment, "author.id"}}
		if got := j.fieldsOf(http.MethodGet, row.first, "bob", apitest.SightCall{Target: row.first, Sent: row.sent}, sightAnswerOf(http.StatusOK, row.answer)); len(got) > 0 {
			t.Errorf("%s: the first answer %s names %q, want none", row.name, row.answer, got)
		}
		if skips := j.unmarked == row.answer; skips != row.skips {
			t.Errorf("%s: the walk skips %s from now on: %t, want %t", row.name, row.answer, skips, row.skips)
		}
		if got := j.fieldsOf(http.MethodGet, row.second, "bob", apitest.SightCall{Target: row.second}, sightAnswerOf(http.StatusOK, row.answer)); !slices.Equal(got, row.want) {
			t.Errorf("%s: the same answer to a request that may not get it names %q, want %q", row.name, got, row.want)
		}
	}
}

// TestWhatALimitedMemberMayGetPassesByItsValueAlone holds the passes of the world where no project is
// private to what stands beside them: another hidden word in the field of an agent's title or id, the
// 403 at something hidden that is no agent, and the same answers in the private world.
func TestWhatALimitedMemberMayGetPassesByItsValueAlone(t *testing.T) {
	t.Parallel()
	const events, claim, comments, comment = "/api/v2/issues/{key}/events", "/api/v2/issues/{key}/claim", "/api/v2/issues/{key}/comments", "/api/v2/comments/{id}"
	const agent, title = apitest.SightHiddenSession, "An agent at work planted70commented"
	judge := func(t *testing.T, world sightWorld) *sightJudge {
		t.Helper()
		j := sightJudgeWithoutServer(t)
		j.f.IsOf(sightAgentWordKind, "planted70commented")
		j.f.IsOf(sightAgentReasonKind, agent)
		j.markers = append(j.markers, "planted70commented")
		j.world, j.decided = world, world.decided(t)
		if world == sightWhilePublic {
			j.forms = slices.Sorted(maps.Keys(sightForms))
		}
		return j
	}
	event := func(payloads ...string) string {
		return `{"items":[{"payload":` + strings.Join(payloads, `},{"payload":`) + `}]}`
	}
	reported := func(j *sightJudge) []string {
		var fields []string
		for _, leak := range j.leaks() {
			fields = append(fields, strings.Split(leak, "\t")[2])
		}
		return fields
	}
	for _, row := range []struct {
		name, method, pattern, answer string
		limited, private              []string
	}{
		{"an agent's title", http.MethodGet, events, event(`{"title":"` + title + `"}`), nil, []string{"items[].payload.title"}},
		{"a hidden issue's title", http.MethodGet, events, event(`{"title":"planted06original"}`), []string{"items[].payload.title"}, []string{"items[].payload.title"}},
		{"an agent's title and a hidden issue's", http.MethodGet, events, event(`{"title":"`+title+`"}`, `{"title":"planted06original"}`), []string{"items[].payload.title"}, []string{"items[].payload.title"}},
		{"a hidden issue's key and an agent's title", http.MethodGet, events, event(`{"title":"HIDDEN-2"}`, `{"title":"`+title+`"}`), []string{"items[].payload.title"}, []string{"items[].payload.title"}},
		{"a refused claim that names the agent", http.MethodPut, claim, `{"error":"session ` + agent + ` (` + title + `) claimed it"}`, nil, []string{"error"}},
		{"a refused claim that names a hidden issue too", http.MethodPut, claim, `{"error":"session ` + agent + ` (` + title + `) claimed it with HIDDEN-2"}`, []string{"error"}, []string{"error"}},
		{"an agent's title in an origin", http.MethodGet, comments, `{"items":[{"author":{"origin":{"session_title":"` + title + `"}}}]}`, nil, []string{"items[].author.origin.session_title"}},
		{"a hidden title in an origin", http.MethodGet, comments, `{"items":[{"author":{"origin":{"session_title":"planted06original"}}}]}`, []string{"items[].author.origin.session_title"}, []string{"items[].author.origin.session_title"}},
		{"an agent whom a question waits for", http.MethodGet, events, event(`{"ask_sessions":["` + agent + `"]}`), nil, []string{"items[].payload.ask_sessions[]"}},
		{"a hidden issue in place of that agent", http.MethodGet, events, event(`{"ask_sessions":["HIDDEN-2"]}`), []string{"items[].payload.ask_sessions[]"}, []string{"items[].payload.ask_sessions[]"}},
		{"why a delivery to the agent failed", http.MethodGet, comment, `{"deliveries":[{"error":"session ` + agent + ` (` + title + `) does not advertise btw"}]}`, nil, []string{"deliveries[].error"}},
		{"the agent in another field of a delivery", http.MethodGet, comment, `{"deliveries":[{"attempt":"session ` + agent + `"}]}`, []string{"deliveries[].attempt"}, []string{"deliveries[].attempt"}},
		{"a hidden issue in why a delivery failed", http.MethodGet, comment, `{"deliveries":[{"error":"session ` + agent + ` (` + title + `) works on HIDDEN-2"}]}`, []string{"deliveries[].error"}, []string{"deliveries[].error"}},
	} {
		for world, want := range map[sightWorld][]string{sightWhilePublic: row.limited, sightWhilePrivate: row.private} {
			j := judge(t, world)
			j.fieldsOf(row.method, row.pattern, sightLimitedReader, apitest.SightCall{Target: row.pattern}, sightAnswerOf(http.StatusOK, row.answer))
			if got := reported(j); !slices.Equal(got, want) {
				t.Errorf("%s, in world %d: %s answers %s, and the walk names %q, want %q", row.name, world, row.pattern, row.answer, got, want)
			}
		}
	}

	const told, source = "(tells) status 403, not 404", "(status 404 SOURCE_NOT_FOUND)"
	for _, row := range []struct {
		name, target     string
		limited, private []string
	}{
		{"a hidden agent", "/api/v2/agents/" + agent + "/messages", nil, []string{told}},
		{"a hidden agent with a UUID", "/api/v2/agents/" + sightUUIDSession + "/messages", nil, []string{told}},
		{"a hidden comment", "/api/v2/comments/" + sightTestItem, []string{told}, []string{told}},
		{"a hidden document", "/api/v2/artifacts/" + sightTestMarker, []string{told}, []string{told}},
		{"a hidden agent on a hidden issue", "/api/v2/issues/HIDDEN-2/agents/" + agent, []string{told}, []string{told}},
		{"an agent that HIDDEN does not hold", "/api/v2/agents/session-of-control-in-SEEN", []string{told}, []string{told}},
	} {
		for world, want := range map[sightWorld][]string{sightWhilePublic: row.limited, sightWhilePrivate: row.private} {
			j := judge(t, world)
			j.tells(core.ApiRouteForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: "/api/v2/a-row"}}, sightLimitedReader,
				apitest.SightCall{Target: row.target + " (a step)"}, sightAnswerOf(http.StatusForbidden, `{}`), sightAnswerOf(http.StatusNotFound, `{}`))
			passed := j.let[sightDecided{sightTypedAgentKind, "GET /api/v2/a-row", told}][sightLimitedReader]
			if got := reported(j); !slices.Equal(got, want) || passed == (len(want) > 0) {
				t.Errorf("a 403 at %s, in world %d: the walk names %q and counts it as passed: %t; want %q", row.name, world, got, passed, want)
			}
		}
	}

	for _, row := range []struct {
		name, pattern, code string
		limited, private    []string
	}{
		{"an architecture source", "/api/v2/projects/{key}/architecture-syncs", "SOURCE_NOT_FOUND", nil, []string{source}},
		{"a source on another row", "/api/v2/projects/{key}/documents", "SOURCE_NOT_FOUND", []string{source}, []string{source}},
		{"another refusal there", "/api/v2/projects/{key}/architecture-syncs", "PROJECT_NOT_FOUND", []string{"(status 404 PROJECT_NOT_FOUND)"}, []string{"(status 404 PROJECT_NOT_FOUND)"}},
	} {
		for world, want := range map[sightWorld][]string{sightWhilePublic: row.limited, sightWhilePrivate: row.private} {
			j := judge(t, world)
			j.leak(core.ApiRouteForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPost, Pattern: row.pattern}}, "(status 404 "+row.code+")", sightLimitedReader, "the member gets 200\t"+row.pattern)
			if got := reported(j); !slices.Equal(got, want) {
				t.Errorf("%s, in world %d: the walk names %q, want %q", row.name, world, got, want)
			}
		}
	}
}

// TestTheStrictFormOfTheWalkFailsOnWhatTheOrdinaryOnePrints holds the two forms of a run: a known leak
// fails the strict form alone, and an entry or an echo that lets nothing through is named only by the
// part that asked for it.
func TestTheStrictFormOfTheWalkFailsOnWhatTheOrdinaryOnePrints(t *testing.T) {
	t.Parallel()
	const comment, people, tokens = "GET /api/v2/comments/{id}", "GET /api/v1/people", "GET /api/v2/me/agent-tokens"
	j := sightJudgeWithoutServer(t)
	j.decided = []sightDecided{{"agent", comment, "author.id"}, {"agent", comment, "resolved_by.id"}, {"person", people, "[].name"}}
	noteSight(j.asked, comment, sightOutsiderReader)
	j.known[sightLeak{comment, "body", sightOutsiderReader}] = true
	got := j.fieldsOf(http.MethodGet, "/api/v2/comments/{id}", sightOutsiderReader, apitest.SightCall{Target: "/api/v2/comments/x"},
		sightAnswerOf(http.StatusOK, `{"author":{"id":"`+apitest.SightHiddenSession+`"},"body":"planted06original"}`))
	if !slices.Equal(got, []string{"body"}) {
		t.Fatalf("the walk names %q, want the body alone", got)
	}
	if leaks := j.leaks(); len(leaks) != 0 {
		t.Errorf("the ordinary form fails on %q, which is a known leak", leaks)
	}
	j.strict = true
	if leaks := j.leaks(); len(leaks) != 1 || !strings.HasPrefix(leaks[0], "LEAK\t"+comment+"\tbody\t"+sightOutsiderReader+"\tplanted06original\t") {
		t.Errorf("the strict form fails on %q, want the known leak", leaks)
	}
	routes := map[string]core.ApiRouteForTest{people: {}}
	for route := range sightEchoes {
		routes[route] = core.ApiRouteForTest{}
	}
	want := []string{comment + "\tresolved_by.id\t(decided: agent)", tokens + "\t" + sightTokensList + "\t(an echo)"}
	routes[comment] = core.ApiRouteForTest{}
	if unneeded := j.unneeded(routes, map[string]bool{comment: true, tokens: true}); !slices.Equal(unneeded, want) {
		t.Errorf("what lets nothing through in this part is %q, want %q", unneeded, want)
	}
	delete(routes, people)
	if unneeded := j.unneeded(routes, map[string]bool{comment: true}); !slices.Contains(unneeded, people+"\t[].name\t(decided: person)") {
		t.Errorf("what lets nothing through is %q, want the entry of a row that the server does not mount, too", unneeded)
	}
}

// TestWhatOnlyTellsThatSomethingIsHiddenPassesByItsEntryAlone holds the kind open: it lets through
// the one thing that its entry names, is counted, and is named once no answer needs it.
func TestWhatOnlyTellsThatSomethingIsHiddenPassesByItsEntryAlone(t *testing.T) {
	t.Parallel()
	const marks = "GET /api/v2/me/marks/{kind}/{id}"
	route := core.ApiRouteForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: "/api/v2/me/marks/{kind}/{id}"}}
	j := sightJudgeWithoutServer(t)
	j.strict = true
	j.decided = []sightDecided{{sightOpenKind, marks, "(status 404 NOT_FOUND)"}, {sightOpenKind, marks, "(tells) pinned"}}
	noteSight(j.asked, marks, sightOutsiderReader)
	j.leak(route, "(tells) pinned", sightOutsiderReader, "true, and false at a made-up name")
	j.leak(route, "(tells) pinned_at", sightOutsiderReader, "a time, and none at a made-up name")
	if leaks := j.leaks(); len(leaks) != 1 || !strings.HasPrefix(leaks[0], "LEAK\t"+marks+"\t(tells) pinned_at\t") {
		t.Errorf("the strict form fails on %q, want what no entry names", leaks)
	}
	if open := j.open(); open != 1 {
		t.Errorf("%d entries are open, want the one that an answer needed", open)
	}
	if unneeded := j.unneeded(map[string]core.ApiRouteForTest{marks: route}, nil); !slices.Contains(unneeded, marks+"\t(status 404 NOT_FOUND)\t(decided: open)") || slices.Contains(unneeded, marks+"\t(tells) pinned\t(decided: open)") {
		t.Errorf("what lets nothing through is %q, want the status and not what an answer told", unneeded)
	}
}

// TestATypedAddressPassesInASnippetAndAsAName holds the address of HIDDEN that somebody typed into a
// visible text to its two other forms: in a snippet, where the search marks a word inside it, and as
// the name of a reference's target, on that row alone. An address that nobody typed, and a hidden
// title beside the typed one, are leaks in both.
func TestATypedAddressPassesInASnippetAndAsAName(t *testing.T) {
	t.Parallel()
	const results, targets = "/api/v2/search-results", "/api/v2/reference-targets"
	const rest = "/comment/" + sightTestItem + ") before."
	j := sightJudgeWithoutServer(t)
	j.f.Typed = []string{"dispatch://HIDDEN-1/comment/" + sightTestItem}
	for _, row := range []struct {
		name, pattern, field, text string
		leaks                      bool
	}{
		{"the typed address in a snippet", results, "snippet", "As [said](dispatch://<mark>HIDDEN</mark>-1" + rest, false},
		{"a hidden title beside it", results, "snippet", "As [said](dispatch://<mark>HIDDEN</mark>-1" + rest + " planted06original", true},
		{"a hidden title with a mark inside beside it", results, "snippet", "As [said](dispatch://HIDDEN-1" + rest + " planted06<mark>original</mark>", true},
		{"an address that nobody typed in a snippet", results, "snippet", "As [said](dispatch://<mark>HIDDEN</mark>-2" + rest, true},
		{"a longer key than the typed one in a snippet", results, "snippet", "As [said](dispatch://<mark>HIDDEN</mark>-12" + rest, true},
		{"the typed address as a name", targets, "name", "As [said](dispatch://HIDDEN-1" + rest, false},
		{"a hidden title beside the name's address", targets, "name", "As [said](dispatch://HIDDEN-1" + rest + " planted06original", true},
		{"an address that nobody typed in a name", targets, "name", "As [said](dispatch://HIDDEN-2" + rest, true},
		{"an address that nobody typed in a name, with a mark inside", targets, "name", "As [said](dispatch://<mark>HIDDEN</mark>-2" + rest, true},
		{"the typed address in what a result observed", "/api/v2/issues/{key}/checks", "observed", "carried from 1111111: As [said](dispatch://HIDDEN-1" + rest, false},
		{"a hidden title beside the result's address", "/api/v2/issues/{key}/checks", "observed", "carried from 1111111: As [said](dispatch://HIDDEN-1" + rest + " planted06original", true},
		{"an address that nobody typed in what a result observed", "/api/v2/issues/{key}/checks", "observed", "As [said](dispatch://HIDDEN-2" + rest, true},
		{"the typed address as a name on another row", "/api/v2/agents", "name", "As [said](dispatch://HIDDEN-1" + rest, true},
	} {
		var want []string
		if row.leaks {
			want = []string{"items[]." + row.field}
		}
		answer := `{"items":[{"` + row.field + `":"` + row.text + `"}]}`
		if got := j.fieldsOf(http.MethodGet, row.pattern, sightOutsiderReader, apitest.SightCall{Target: row.pattern}, sightAnswerOf(http.StatusOK, answer)); !slices.Equal(got, want) {
			t.Errorf("%s: %s answers %s, and the walk names %q, want %q", row.name, row.pattern, answer, got, want)
		}
	}
}

// TestAPinThatTheReaderSetTellsThemNothing holds the reader's own pin of a hidden agent to somebody
// else's, to the pin of another agent and to the other members of the mark.
func TestAPinThatTheReaderSetTellsThemNothing(t *testing.T) {
	t.Parallel()
	route := core.ApiRouteForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: "/api/v2/me/marks/{kind}/{id}"}}
	j := sightJudgeWithoutServer(t)
	noteSight(j.own, sightOutsiderReader, sightOwnMark+apitest.SightHiddenSession)
	const pinned = `,"pinned":true,"pinned_at":"2026-12-31T12:00:00Z"`
	for _, row := range []struct {
		name, reader, session, more string
		want                        []string
	}{
		{"the reader's own pin", sightOutsiderReader, apitest.SightHiddenSession, pinned, nil},
		{"the pin of the person, seen by an agent", sightAgentReader, apitest.SightHiddenSession, pinned, []string{"(tells) pinned", "(tells) pinned_at"}},
		{"a pin of another hidden agent", sightOutsiderReader, testserver.SightHiddenAgentSession, pinned, []string{"(tells) pinned", "(tells) pinned_at"}},
		{"another member of the own mark", sightOutsiderReader, apitest.SightHiddenSession, pinned + `,"unread_replies":2`, []string{"(tells) unread_replies"}},
	} {
		clear(j.found)
		j.tells(route, row.reader, apitest.SightCall{Target: "/api/v2/me/marks/agent/" + row.session},
			sightAnswerOf(http.StatusOK, `{"kind":"agent"`+row.more+`}`), sightAnswerOf(http.StatusOK, `{"kind":"agent","pinned":false}`))
		var got []string
		for leak := range j.found {
			got = append(got, leak.field)
		}
		slices.Sort(got)
		if !slices.Equal(got, row.want) {
			t.Errorf("%s: the walk names %q, want %q", row.name, got, row.want)
		}
	}
}

// TestAPartThatIsCutOffNamesWhatItDidNotReach holds the report of a part that ended early: its first
// line says so, every row and write that it did not reach has a line, and what it found is no LEAK.
func TestAPartThatIsCutOffNamesWhatItDidNotReach(t *testing.T) {
	t.Parallel()
	const agents, asks, comment = "GET /api/v2/agents", "GET /api/v2/asks", "GET /api/v2/comments/{id}"
	j := sightJudgeWithoutServer(t)
	j.leak(core.ApiRouteForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: "/api/v2/asks"}}, "title", sightOutsiderReader, "planted06original\t/api/v2/asks")
	reading := &sightWalk{t: t, judge: j, dealt: []string{agents, asks, comment}, walked: 1, last: asks}
	want := []string{"NOT COMPLETE: " + sightPartName(6) + ", 1 of 3 rows: it ended at " + asks, "NOT REACHED\t" + asks, "NOT REACHED\t" + comment,
		"SEEN\t" + asks + "\ttitle\t" + sightOutsiderReader + "\tplanted06original\t/api/v2/asks"}
	if lines := reading.cutOff(6); !slices.Equal(lines, want) {
		t.Errorf("a part that ended among its reads says %q, want %q", lines, want)
	}
	writing := &sightWalk{t: t, judge: j, dealt: []string{agents}, walked: 1, last: "its writes"}
	if lines := writing.cutOff(sightOwnPart); slices.Contains(lines, "NOT REACHED\t"+agents) || !slices.Contains(lines, "NOT REACHED\tPOST /api/v2/going-runs") {
		t.Errorf("a part that ended among its writes says %q, want the writes that it did not send", lines)
	}
	seeding := &sightWalk{t: t}
	if lines := seeding.cutOff(6); !strings.HasPrefix(lines[0], "NOT COMPLETE: "+sightPartName(6)+", 0 of 0 rows: it ended at its seeds") {
		t.Errorf("a part that ended among its seeds says %q", lines)
	}
}

func TestTheDecidedFieldsAreReadWithTheirDecisions(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, file, want string }{
		{"two entries", "# kind\nagent\tGET /api/v2/asks\tauthor.id\nperson\tGET /api/v1/people\t[].name\n", ""},
		{"a kind without a decision", "title\tGET /api/v2/asks\ttitle\n", "sightDecisions holds no decision"},
		{"what an answer tells", "open\tGET /api/v2/asks\t(status 404 NOT_FOUND)\nopen\tGET /api/v2/asks\t(tells) total\n", ""},
		{"a conflict that counts", "counted\tPOST /api/v1/issues\t(status 409 PARENT_STATUS_CONFLICT)\n", ""},
		{"what an answer tells, as an agent", "agent\tGET /api/v2/asks\t(tells) total\n", "the kinds open, counted, source are for"},
		{"a status, as an agent", "agent\tGET /api/v2/asks\t(status 404 NOT_FOUND)\n", "the kinds open, counted, source are for"},
		{"a field that is open", "open\tGET /api/v2/asks\ttitle\n", "the kinds open, counted, source are for"},
		{"a reader", "agent\tGET /api/v2/asks\tauthor.id\toutsider\n", "holds 4 cells"},
		{"an entry twice", "agent\tGET /api/v2/asks\tauthor.id\nagent\tGET /api/v2/asks\tauthor.id\n", "want each line once and in order"},
	} {
		_, problems := parseSightDecided(row.file)
		if row.want == "" && len(problems) != 0 || row.want != "" && (len(problems) != 1 || !strings.Contains(problems[0], row.want)) {
			t.Errorf("%s: the file has the problems %q, want one with %q", row.name, problems, row.want)
		}
	}
	for kind, decision := range sightDecisions {
		if decision.lets == "" || !strings.HasPrefix(decision.link, "dispatch://") {
			t.Errorf("the kind %s names %+v, want what it lets through and the address of its decision", kind, decision)
		}
	}
}
