//go:build testhooks

package sight_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var (
	tourKeyWord     = regexp.MustCompile(`(TOUR|Tour|tour)([0-9]+|ROSTER)\b`)
	absentKeyWord   = regexp.MustCompile(`(NONE|None|none)([0-9]+|ROSTER)\b`)
	rowID           = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	sentWord        = regexp.MustCompile(`[\w:.+-]+`)
	heldID          = regexp.MustCompile(rowID.String() + `|[0-9]+`)
	ownOfEachAnswer = regexp.MustCompile(`"(?:took_ms|search_id)":(?:"[^"]*"|[0-9]+)|\d{4}-\d\d-\d\d[T ]\d\d:\d\d(?::\d\d)?(?:\.\d+)?(?:Z|[+-]\d\d(?::?\d\d)?)?|[0-9a-f]{40,64}|X-Dispatch-Snippet-Validity-Ms:\[\d+\]|127\.0\.0\.1:\d+`)
	itsReadersPage  = regexp.MustCompile(`page_token=[\w-]+`)
)

const (
	hiddenTourWord = "Zanzibar"
	nobodysAnswer  = "9000000"
)

var leftOut = []string{
	"GET /api/v2/events/pages",
	"GET /api/internal/agents/{session_id}/task",
	"PUT /api/v2/going-runs/{id}/plan-review",
	"PUT /api/v2/going-runs/{id}/reversal",
	"GET /api/v2/agents/{session_id}/artifacts",
	"GET /api/v2/agents/{session_id}/artifacts: one file by its slug",
	"POST /api/v2/agents/{session_id}/artifacts",
	"GET /api/v2/artifacts/{id}: a file of an agent's conversation",
	"GET /api/v2/broadcasts",
	"GET /api/v2/broadcasts/{id}",
	"GET /api/v2/messages/{id}: a direct conversation read as its session, with the blocks",
	"PUT /api/v2/messages/{id}/deliveries/{attempt}/state",
	"PUT /api/v2/comments/{id}/deliveries/{attempt}/state",
	"POST /api/v2/comments/{id}/direct-replies",
}

type absentTwin map[string]string

func absentTwinOf(request testserver.TourRequest) absentTwin {
	twin := absentTwin{}
	if request.AnswerID != "" {
		twin[nobodysAnswer+request.AnswerID] = request.AnswerID
	}
	return twin
}

func otherHexDigit(digit rune) rune {
	const digits = "0123456789abcdef"
	return rune(digits[15-strings.IndexRune(digits, digit)])
}

func (twin absentTwin) of(text string) string {
	words := map[string]string{"TOUR": "NONE", "Tour": "None", "tour": "none"}
	text = tourKeyWord.ReplaceAllStringFunc(text, func(key string) string { return words[key[:4]] + key[4:] })
	text = sentWord.ReplaceAllStringFunc(text, func(word string) string {
		if twin[nobodysAnswer+word] == word {
			return nobodysAnswer + word
		}
		return word
	})
	return rowID.ReplaceAllStringFunc(text, func(id string) string {
		absent := id[:24] + strings.Map(otherHexDigit, id[24:28]) + id[28:]
		twin[absent] = id
		return absent
	})
}

func (twin absentTwin) back(text string) string {
	words := map[string]string{"NONE": "TOUR", "None": "Tour", "none": "tour"}
	text = absentKeyWord.ReplaceAllStringFunc(text, func(key string) string { return words[key[:4]] + key[4:] })
	return heldID.ReplaceAllStringFunc(text, func(id string) string {
		if held, known := twin[id]; known {
			return held
		}
		return id
	})
}

func (twin absentTwin) body(t *testing.T, body any) any {
	t.Helper()
	switch body := body.(type) {
	case nil:
		return nil
	case apitest.TourUpload:
		body.Fields = maps.Clone(body.Fields)
		for name, value := range body.Fields {
			body.Fields[name] = twin.of(value)
		}
		return body
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the step's body: %v", err)
	}
	var absent any
	if err := json.Unmarshal([]byte(twin.of(string(encoded))), &absent); err != nil {
		t.Fatalf("decode the step's body: %v", err)
	}
	return absent
}

func (twin absentTwin) request(t *testing.T, request testserver.TourRequest) testserver.TourRequest {
	t.Helper()
	path, query, header := map[string]string{}, url.Values{}, http.Header{}
	for name, value := range request.Path {
		path[name] = twin.of(value)
	}
	for name, values := range request.Query {
		for _, value := range values {
			query.Add(name, twin.of(value))
		}
	}
	for name, values := range request.Header {
		for _, value := range values {
			header.Add(name, twin.of(value))
		}
	}
	request.Path, request.Query, request.Header, request.Body = path, query, header, twin.body(t, request.Body)
	return request
}

func sentWords(t *testing.T, request testserver.TourRequest) string {
	t.Helper()
	body := request.Body
	if upload, isUpload := body.(apitest.TourUpload); isUpload {
		body = upload.Fields
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the step's body: %v", err)
	}
	return fmt.Sprint(request.Path, request.Query, request.Header, string(encoded))
}

func wholeAnswer(answer *httptest.ResponseRecorder, back func(string) string) string {
	header := answer.Header().Clone()
	header.Del("Date")
	return ownOfEachAnswer.ReplaceAllString(back(fmt.Sprintf("%d %v %s", answer.Code, header, answer.Body)), "...")
}

func withoutActor(request testserver.TourRequest) testserver.TourRequest {
	if body, ok := request.Body.(map[string]any); ok && body["actor"] != nil {
		body = maps.Clone(body)
		delete(body, "actor")
		request.Body = body
	}
	return request
}

func malformed(method string, request testserver.TourRequest) testserver.TourRequest {
	if method != http.MethodGet && request.Body != nil {
		request.Body = map[string]any{"no_such_field": true}
		return request
	}
	query := url.Values{"no_such_parameter": {"1"}}
	maps.Copy(query, request.Query)
	request.Query = query
	return request
}

type hiddenTourCaller struct {
	name             string
	hidden, absent   testserver.TourCaller
	signedIn, itsKey bool
}

type hiddenTour struct {
	*testserver.RouteTour
	broker  *testserver.BrokerCaller
	open    string
	keys    []string
	session string
	number  int
}

func (tour *hiddenTour) seed(t *testing.T) {
	t.Helper()
	deps := *api.ServerDepsForTest(tour.Served)
	testserver.SeedMember(t, tour.Database, deps, apitest.UnlistedPerson, "full", "")
	testserver.SeedMember(t, tour.Database, deps, apitest.ListedPerson, "full", "")
	apitest.RequireTaken(t, "create the public project", apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": tour.open, "name": "A public project"}, "alice"), http.StatusCreated)
	testserver.SeedMember(t, tour.Database, deps, apitest.AccessRestricted, "restricted", tour.open)
}

func (tour *hiddenTour) hide(t *testing.T, first int32, named string) {
	t.Helper()
	rows, err := tour.Database.Pool.Query(t.Context(), `select key from projects
		where case when key ~ '^TOUR[0-9]+$' then substr(key, 5)::int between $1 and $2 else key = $3 end order by key`, first, tour.Keys.Load(), named)
	if err != nil {
		t.Fatal(err)
	}
	if tour.keys, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		t.Fatal(err)
	}
	testserver.AwaitBackgroundWrites(t, tour.Served)
	apitest.SeedExec(t, tour.Database, "name the step's projects", `update projects set name = $2 where key = any($1)`, tour.keys, hiddenTourWord+" project")
	apitest.SeedExec(t, tour.Database, "title the step's issues", `update issues set title = $2 where project_key = any($1)`, tour.keys, hiddenTourWord+" issue")
	for _, key := range tour.keys {
		testserver.MakeProjectPrivate(t, tour.Database, *api.ServerDepsForTest(tour.Served), key)
		testserver.SeedMember(t, tour.Database, *api.ServerDepsForTest(tour.Served), apitest.ListedPerson, "full", key)
	}
}

func (tour *hiddenTour) agent(name, person string, scope string, projects []string, session string) testserver.TourCaller {
	token := fmt.Sprintf("hidden-target-%d-%s", tour.number, name)
	answer := apitest.LiveNamedToken(tour.broker.Jkt)
	answer.Person, answer.ProjectScope, answer.Projects = person, scope, projects
	if session != "" {
		answer.Session = session
	}
	tour.BrokerSays(token, answer)
	return testserver.TourCaller{Token: token, Broker: tour.broker}
}

func (tour *hiddenTour) stepsOwn(name, person string, as testserver.TourCaller, change func(string) string) (testserver.TourCaller, bool) {
	answer, told := tour.BrokerAnswer(as.Token)
	actsForItsProject := answer.ProjectScope == cipheroauth.ProjectScopeResults || strings.Contains(answer.Scope, cipheroauth.ScopeLegionStatus)
	if !told || as.Broker == nil || actsForItsProject {
		return testserver.TourCaller{}, false
	}
	answer.Person, answer.Session, answer.Projects = person, change(answer.Session), slices.Clone(answer.Projects)
	for at := range answer.Projects {
		answer.Projects[at] = change(answer.Projects[at])
	}
	token := fmt.Sprintf("hidden-target-%d-%s", tour.number, name)
	tour.BrokerSays(token, answer)
	return testserver.TourCaller{Token: token, Broker: as.Broker}, true
}

func (tour *hiddenTour) outsiders(as testserver.TourCaller, twin absentTwin, ownSessionPath bool) []hiddenTourCaller {
	person, limited := testserver.TourPerson(apitest.UnlistedPerson), testserver.TourPerson(apitest.AccessRestricted)
	other := tour.agent("other", apitest.UnlistedPerson, cipheroauth.ProjectScopeNamed, []string{tour.open}, tour.session)
	agent := tour.agent("agent", apitest.UnlistedPerson, cipheroauth.ProjectScopePerson, nil, tour.session)
	otherAbsent, agentAbsent := other, agent
	if ownSessionPath {
		missingSession := twin.of(tour.session)
		otherAbsent = tour.agent("other-absent", apitest.UnlistedPerson, cipheroauth.ProjectScopeNamed, []string{tour.open}, missingSession)
		agentAbsent = tour.agent("agent-absent", apitest.UnlistedPerson, cipheroauth.ProjectScopePerson, nil, missingSession)
	}
	var absent []string
	for _, key := range tour.keys {
		absent = append(absent, twin.of(key))
	}
	callers := []hiddenTourCaller{
		{name: "a signed-in person", hidden: person, absent: person, signedIn: true},
		{name: "a limited member", hidden: limited, absent: limited, signedIn: true},
		{name: "a token that names another project", hidden: other, absent: otherAbsent},
		{name: "a token that names the project", itsKey: true,
			hidden: tour.agent("names", apitest.UnlistedPerson, cipheroauth.ProjectScopeNamed, tour.keys, tour.session),
			absent: tour.agent("names-absent", apitest.UnlistedPerson, cipheroauth.ProjectScopeNamed, absent, twin.of(tour.session))},
		{name: "an agent of the person", hidden: agent, absent: agentAbsent},
	}
	if own, held := tour.stepsOwn("own", apitest.UnlistedPerson, as, func(text string) string { return text }); held {
		of, _ := tour.stepsOwn("own-absent", apitest.UnlistedPerson, as, twin.of)
		callers = append(callers, hiddenTourCaller{name: "the step's own agent", hidden: own, absent: of, itsKey: true})
	}
	return callers
}

func (tour *hiddenTour) unsentNames(answer *httptest.ResponseRecorder, sent string, itsKey bool) []string {
	told := answer.Body.String() + fmt.Sprint(answer.Header())
	var names []string
	if strings.Contains(told, hiddenTourWord) {
		names = append(names, hiddenTourWord)
	}
	for _, key := range tour.keys {
		word := regexp.MustCompile(`(?i)\b` + key + `\b`)
		if !itsKey && word.MatchString(told) && !word.MatchString(sent) {
			names = append(names, key)
		}
	}
	for _, id := range rowID.FindAllString(ownOfEachAnswer.ReplaceAllString(told, ""), -1) {
		if !strings.Contains(sent, id) {
			names = append(names, id)
		}
	}
	return names
}

func (tour *hiddenTour) answersToItsDaemon(t *testing.T, route core.ApiRouteForTest, request testserver.TourRequest) (answered *httptest.ResponseRecorder, ofAMember, ofAnOutsider string) {
	t.Helper()
	read := func(person string) (*httptest.ResponseRecorder, string) {
		token, answer := fmt.Sprintf("hidden-target-%d-daemon-of-%s", tour.number, person), testserver.LiveDaemonTokenOf(tour.broker.Jkt, tour.keys[0])
		answer.Person = person
		tour.BrokerSays(token, answer)
		asked := request
		asked.As = testserver.TourCaller{Token: token, Broker: tour.broker}
		answered := tour.Send(t, route, asked, "")
		return answered, wholeAnswer(answered, func(text string) string {
			return itsReadersPage.ReplaceAllString(strings.ReplaceAll(text, person, "<its person>"), "page_token=...")
		})
	}
	answered, ofAMember = read(apitest.ListedPerson)
	_, ofAnOutsider = read(apitest.UnlistedPerson)
	return answered, ofAMember, ofAnOutsider
}

func (tour *hiddenTour) tellsAReaderOfIt(t *testing.T, step testserver.TourStep, route core.ApiRouteForTest, request testserver.TourRequest, twin absentTwin) bool {
	t.Helper()
	daemon := fmt.Sprintf("hidden-target-%d-daemon", tour.number)
	tour.BrokerSays(daemon, testserver.LiveDaemonTokenOf(tour.broker.Jkt, tour.keys[0]))
	requests := []testserver.TourRequest{withoutActor(request), request, request, request}
	requests[0].As = testserver.TourPerson("alice")
	requests[2].As = tour.agent("member", "alice", cipheroauth.ProjectScopePerson, tour.keys, tour.session)
	requests[3].As = testserver.TourCaller{Token: daemon, Broker: tour.broker}
	if answer, told := tour.BrokerAnswer(request.As.Token); told && request.As.Broker != nil {
		answer.Person, answer.Projects = "alice", tour.keys
		token := fmt.Sprintf("hidden-target-%d-own-member", tour.number)
		tour.BrokerSays(token, answer)
		own := request
		own.As = testserver.TourCaller{Token: token, Broker: request.As.Broker}
		requests = append(requests, own)
	}
	return slices.ContainsFunc(requests, func(asked testserver.TourRequest) bool {
		absent := twin.request(t, asked)
		answer, want := tour.Send(t, route, asked, ""), tour.Send(t, route, absent, "")
		return (answer.Code < http.StatusBadRequest || answer.Code == step.Status) &&
			wholeAnswer(answer, func(text string) string { return text }) != wholeAnswer(want, twin.back)
	})
}

const (
	issueReads     = "reads of issues"
	otherReads     = "other reads"
	issueWrites    = "writes of issues"
	documentWrites = "writes of documents, comments, asks and messages"
	otherWrites    = "other writes"
)

func hiddenTargetsWalk(step testserver.TourStep) string {
	resource, _, _ := strings.Cut(strings.TrimPrefix(step.Pattern, "/"), "/")
	switch {
	case step.Method == http.MethodGet && resource == "issues":
		return issueReads
	case step.Method == http.MethodGet:
		return otherReads
	case resource == "issues":
		return issueWrites
	case slices.Contains([]string{"artifacts", "comments", "asks", "messages"}, resource):
		return documentWrites
	}
	return otherWrites
}

var tellsNoReader = []string{
	"POST /api/internal/access/logins",
	"GET /api/v2/issues: across projects, every filter",
	"GET /api/v2/asks: a source's question map",
	"GET /api/v2/priorities",
	"GET /api/v2/related-check-stats",
	"GET /api/v2/search-records: the newest page below a position",
	"PUT /api/v2/projects/{key}/privacy-state/acks/{store}",
}

var sendsARow, sendsNothing = []string{}, []string{}

var refusesEveryDaemon = []string{
	"GET /api/v2/access/projects/{key}/repositories",
	"GET /api/v2/agents/{session_id}/check-ins",
	"GET /api/v2/agents/{session_id}/unsubscribe-requests",
	"GET /api/v2/issues/{key}/runs/{run}/launches/{number}",
	"GET /api/v2/issues: a later page by its page_token",
	"GET /api/v2/legion/admission-blocks",
	"GET /api/v2/projects/{key}/exclusion-roster",
	"GET /api/v2/projects/{key}/issues: a later page by its page_token",
	"GET /api/v2/projects/{key}/membership",
	"GET /api/v2/projects/{key}/privacy-state",
}

func hiddenTargetTests() map[string][]func(*testing.T) {
	return map[string][]func(*testing.T){
		issueReads: {
			TestEveryV2ReadOfAnIssueAnswersAHiddenTargetAsOneThatNobodyHasPart1,
			TestEveryV2ReadOfAnIssueAnswersAHiddenTargetAsOneThatNobodyHasPart2,
			TestEveryV2ReadOfAnIssueAnswersAHiddenTargetAsOneThatNobodyHasPart3,
		},
		otherReads: {
			TestEveryOtherV2ReadAnswersAHiddenTargetAsOneThatNobodyHasPart1,
			TestEveryOtherV2ReadAnswersAHiddenTargetAsOneThatNobodyHasPart2,
			TestEveryOtherV2ReadAnswersAHiddenTargetAsOneThatNobodyHasPart3,
			TestEveryOtherV2ReadAnswersAHiddenTargetAsOneThatNobodyHasPart4,
		},
		issueWrites: {
			TestEveryV2WriteOfAnIssueAnswersAHiddenTargetAsOneThatNobodyHasPart1,
			TestEveryV2WriteOfAnIssueAnswersAHiddenTargetAsOneThatNobodyHasPart2,
			TestEveryV2WriteOfAnIssueAnswersAHiddenTargetAsOneThatNobodyHasPart3,
		},
		documentWrites: {
			TestEveryV2WriteOfADocumentOrAThreadAnswersAHiddenTargetAsOneThatNobodyHasPart1,
			TestEveryV2WriteOfADocumentOrAThreadAnswersAHiddenTargetAsOneThatNobodyHasPart2,
			TestEveryV2WriteOfADocumentOrAThreadAnswersAHiddenTargetAsOneThatNobodyHasPart3,
		},
		otherWrites: {
			TestEveryOtherV2WriteAnswersAHiddenTargetAsOneThatNobodyHasPart1,
			TestEveryOtherV2WriteAnswersAHiddenTargetAsOneThatNobodyHasPart2,
		},
	}
}

type hiddenTargetRow struct {
	testserver.TourStep
	number int
}

func hiddenTargetRows(walk string, part, parts int) []hiddenTargetRow {
	var rows []hiddenTargetRow
	at := 0
	for number, step := range testserver.TourSteps() {
		if hiddenTargetsWalk(step) != walk || slices.Contains(leftOut, step.NameMethod()) {
			continue
		}
		if at%parts == part {
			rows = append(rows, hiddenTargetRow{step, number})
		}
		at++
	}
	return rows
}

func TestEachStepIsARowOfOneWalkOverHiddenTargets(t *testing.T) {
	t.Parallel()
	rows := map[string]int{}
	for walk, tests := range hiddenTargetTests() {
		for part := range tests {
			for _, row := range hiddenTargetRows(walk, part, len(tests)) {
				rows[row.NameMethod()]++
			}
		}
	}
	for _, step := range testserver.TourSteps() {
		want := 1
		if slices.Contains(leftOut, step.NameMethod()) {
			want = 0
		}
		if got := rows[step.NameMethod()]; got != want {
			t.Errorf("%s is %d rows of the walks over hidden targets, want %d", step.NameMethod(), got, want)
		}
	}
	for list, names := range map[string][]string{"tellsNoReader": tellsNoReader, "sendsARow": sendsARow, "sendsNothing": sendsNothing} {
		for _, name := range names {
			if rows[name] == 0 {
				t.Errorf("%s names %s, which is no row of a walk over hidden targets", list, name)
			}
		}
	}
	for _, name := range refusesEveryDaemon {
		if rows[name] == 0 || !strings.HasPrefix(name, http.MethodGet+" ") {
			t.Errorf("refusesEveryDaemon names %s, which is no read of a walk over hidden targets", name)
		}
	}
}

// TestTheWalkOverHiddenTargetsKnowsWhatEachStepSends holds the lists of that walk to the steps without a database. The
// sight class of most routes says what a step's request names: a row of a project, or none. Where a route's answer is
// filtered, or its caller's own, or for those who see every project, only the step itself says it, so it is in one of two lists.
func TestTheWalkOverHiddenTargetsKnowsWhatEachStepSends(t *testing.T) {
	t.Parallel()
	sights := map[string]routing.SightClass{}
	for _, composed := range apptest.New(t, apptest.WithoutTestHooks()).Composed {
		route := composed.Route.Route
		sights[route.Method+" "+route.Pattern] = route.Sight
	}
	for _, step := range testserver.TourSteps() {
		name := step.NameMethod()
		if slices.Contains(leftOut, name) {
			continue
		}
		sight, served := sights[step.Route()]
		sends, nothing := slices.Contains(sendsARow, name), slices.Contains(sendsNothing, name)
		switch {
		case !served:
			t.Errorf("%s: %s is no route of the server", declaredAt(step), name)
		case sightSaysWhatIsSent(sight) && (sends || nothing):
			t.Errorf("%s: %s needs no entry in sendsARow or sendsNothing, since its route is %s: take it out", declaredAt(step), name, sight)
		case !sightSaysWhatIsSent(sight) && sends && nothing:
			t.Errorf("%s: %s is in sendsARow and in sendsNothing: take it out of one", declaredAt(step), name)
		case !sightSaysWhatIsSent(sight) && !sends && !nothing:
			t.Errorf("%s: the walk over hidden targets doesn't know %s (%s). Put it in sendsARow if its request names a row of a project that the step makes, in its path, its query or its body, and in sendsNothing if it names none. Both lists are in the file of the route's subject, tests/sight/module_<subject>_test.go",
				declaredAt(step), name, sight)
		}
	}
}

func sightSaysWhatIsSent(sight routing.SightClass) bool {
	return sight == routing.SightPath || sight == routing.SightProjectSettings || sight == routing.SightDeployment
}

func sendsARowOfAProject(step testserver.TourStep, sight routing.SightClass) bool {
	if sightSaysWhatIsSent(sight) {
		return sight != routing.SightDeployment
	}
	return slices.Contains(sendsARow, step.NameMethod())
}

func declaredAt(step testserver.TourStep) string {
	setup := reflect.ValueOf(step.Setup)
	if step.SetupIsolated != nil {
		setup = reflect.ValueOf(step.SetupIsolated)
	}
	file, line := runtime.FuncForPC(setup.Pointer()).FileLine(setup.Pointer())
	return fmt.Sprintf("%s:%d", filepath.Base(file), line)
}

func TestEveryV2ReadOfAnIssueAnswersAHiddenTargetAsOneThatNobodyHasPart1(t *testing.T) {
	t.Parallel()
	compareHiddenTargets(t, issueReads)
}

func TestEveryV2ReadOfAnIssueAnswersAHiddenTargetAsOneThatNobodyHasPart2(t *testing.T) {
	t.Parallel()
	compareHiddenTargets(t, issueReads)
}

func TestEveryV2ReadOfAnIssueAnswersAHiddenTargetAsOneThatNobodyHasPart3(t *testing.T) {
	t.Parallel()
	compareHiddenTargets(t, issueReads)
}

func TestEveryOtherV2ReadAnswersAHiddenTargetAsOneThatNobodyHasPart1(t *testing.T) {
	t.Parallel()
	compareHiddenTargets(t, otherReads)
}

func TestEveryOtherV2ReadAnswersAHiddenTargetAsOneThatNobodyHasPart2(t *testing.T) {
	t.Parallel()
	compareHiddenTargets(t, otherReads)
}

func TestEveryOtherV2ReadAnswersAHiddenTargetAsOneThatNobodyHasPart3(t *testing.T) {
	t.Parallel()
	compareHiddenTargets(t, otherReads)
}

func TestEveryOtherV2ReadAnswersAHiddenTargetAsOneThatNobodyHasPart4(t *testing.T) {
	t.Parallel()
	compareHiddenTargets(t, otherReads)
}

func TestEveryV2WriteOfAnIssueAnswersAHiddenTargetAsOneThatNobodyHasPart1(t *testing.T) {
	t.Parallel()
	compareHiddenTargets(t, issueWrites)
}

func TestEveryV2WriteOfAnIssueAnswersAHiddenTargetAsOneThatNobodyHasPart2(t *testing.T) {
	t.Parallel()
	compareHiddenTargets(t, issueWrites)
}

func TestEveryV2WriteOfAnIssueAnswersAHiddenTargetAsOneThatNobodyHasPart3(t *testing.T) {
	t.Parallel()
	compareHiddenTargets(t, issueWrites)
}

func TestEveryV2WriteOfADocumentOrAThreadAnswersAHiddenTargetAsOneThatNobodyHasPart1(t *testing.T) {
	t.Parallel()
	compareHiddenTargets(t, documentWrites)
}

func TestEveryV2WriteOfADocumentOrAThreadAnswersAHiddenTargetAsOneThatNobodyHasPart2(t *testing.T) {
	t.Parallel()
	compareHiddenTargets(t, documentWrites)
}

func TestEveryV2WriteOfADocumentOrAThreadAnswersAHiddenTargetAsOneThatNobodyHasPart3(t *testing.T) {
	t.Parallel()
	compareHiddenTargets(t, documentWrites)
}

func TestEveryOtherV2WriteAnswersAHiddenTargetAsOneThatNobodyHasPart1(t *testing.T) {
	t.Parallel()
	compareHiddenTargets(t, otherWrites)
}

func TestEveryOtherV2WriteAnswersAHiddenTargetAsOneThatNobodyHasPart2(t *testing.T) {
	t.Parallel()
	compareHiddenTargets(t, otherWrites)
}

func compareHiddenTargets(t *testing.T, walk string) {
	t.Helper()
	tests := hiddenTargetTests()[walk]
	part := testPartOf(t, len(tests), tests)
	broker := testserver.NewBrokerCaller(t)
	const open = "OPENTARGET"
	shared := &hiddenTour{RouteTour: testserver.NewRouteTour(t), broker: broker, open: open}
	shared.seed(t)
	var unproven, silent []string
	compared := 0
	for _, row := range hiddenTargetRows(walk, part, len(tests)) {
		step, number := row.TourStep, row.number
		if slices.Contains(tellsNoReader, step.NameMethod()) {
			silent = append(silent, step.NameMethod())
		}
		t.Run(step.NameMethod(), func(t *testing.T) {
			route, first := shared.StepRoute(t, step), shared.Keys.Load()+1
			served, request := step.SetupMethod(t, shared.RouteTour)
			tour := &hiddenTour{RouteTour: served, broker: broker, open: open, number: number, session: served.WriterSession(request)}
			if served != shared.RouteTour {
				first = 1
				tour.seed(t)
			}
			tour.hide(t, first, request.Path["key"])
			if step.Method == http.MethodGet && len(tour.keys) > 0 {
				answered, want, got := tour.answersToItsDaemon(t, route, request)
				if got != want {
					t.Errorf("the project's daemon reads for a person off its list:\n%.700s\nand for a member:\n%.700s", got, want)
				}
				answers := answered.Code >= http.StatusOK && answered.Code < http.StatusMultipleChoices ||
					answered.Code == http.StatusForbidden && strings.Contains(answered.Body.String(), apicode.OAuthScopeRequired.Name())
				if answers == slices.Contains(refusesEveryDaemon, step.NameMethod()) {
					t.Errorf("the project's daemon is refused for a member too: %t, want %t, as refusesEveryDaemon says: %.700s", !answers, answers, want)
				}
			}
			twin, sent := absentTwinOf(request), sentWords(t, request)
			unsent := twin.of(sent) == sent || len(tour.keys) == 0
			if sends := sendsARowOfAProject(step, route.Sight); sends && unsent {
				t.Errorf("the walk sends nothing for this step, since its request names no row of a project that it makes: give it one, or move it from sendsARow to sendsNothing, where its route is %s: %s", route.Sight, sent)
			} else if !sends && !unsent {
				t.Errorf("the walk sends this step's request, since it names a row of a project: move it from sendsNothing to sendsARow, where its route is %s: %s", route.Sight, sent)
			}
			if unsent {
				return
			}
			compared++
			sent += " " + tour.session
			ownSessionPath := route.Pattern == "/api/v2/agents/{session_id}/check-ins"
			for _, caller := range tour.outsiders(request.As, twin, ownSessionPath) {
				asked := request
				if caller.signedIn {
					asked = withoutActor(asked)
				}
				for form, asked := range map[string]testserver.TourRequest{"the step's request": asked, "a malformed request": malformed(step.Method, asked)} {
					absent := twin.request(t, asked)
					asked.As, absent.As = caller.hidden, caller.absent
					answer, want := tour.Send(t, route, asked, ""), tour.Send(t, route, absent, "")
					if answer.Code >= http.StatusInternalServerError {
						t.Errorf("%s by %s: %d %s", form, caller.name, answer.Code, answer.Body)
					}
					if got, want := wholeAnswer(answer, func(text string) string { return text }), wholeAnswer(want, twin.back); got != want {
						t.Errorf("%s by %s at the hidden target:\n%.700s\nat one that nobody has:\n%.700s", form, caller.name, got, want)
					}
					if names := tour.unsentNames(answer, sent, caller.itsKey); len(names) > 0 {
						t.Errorf("%s by %s is answered with %q of the hidden project: %d %.500s", form, caller.name, names, answer.Code, answer.Body)
					}
				}
			}
			if !tour.tellsAReaderOfIt(t, step, route, request, twin) {
				unproven = append(unproven, step.NameMethod())
			}
		})
	}
	if !slices.Equal(unproven, silent) {
		t.Errorf("of the %d %s, nobody who may read the target is told of it by %q, want %q", compared, walk, unproven, silent)
	}
}
