//go:build testhooks

package routes_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var requestWords = regexp.MustCompile(`[A-Za-z0-9][A-Za-z0-9_-]*`)

const namedRows = `with documents as (
		select a.id, coalesce(a.project_key, i.project_key) as project from artifacts a left join issues i on i.key = a.issue_key
	), named(name, project) as (
		select p.key, p.key from projects p
		union all select i.key, i.project_key from issues i
		union all select i.title, i.project_key from issues i
		union all select d.id::text, d.project from documents d
		union all select k.id::text, coalesce(i.project_key, d.project) from asks k
			left join issues i on i.key = k.issue_key left join documents d on d.id = k.artifact_id
		union all select c.id::text, coalesce(i.project_key, d.project) from comments c
			left join issues i on i.key = c.issue_key left join documents d on d.id = c.artifact_id
		union all select c.body, coalesce(i.project_key, d.project) from comments c
			left join issues i on i.key = c.issue_key left join documents d on d.id = c.artifact_id
		union all select m.id::text, i.project_key from messages m join issues i on i.key = m.issue_key
		union all select r.id::text, i.project_key from check_results r join issues i on i.key = r.issue_key
	)`

func projectsNamedIn(t *testing.T, database *store.Store, sent string) (projects []string) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), namedRows+`
		select coalesce(array_agg(distinct project order by project), '{}') from named
		where project is not null and name = any($1::text[])`, requestWords.FindAllString(sent, -1)).Scan(&projects); err != nil {
		t.Fatalf("read the projects that the request names: %v", err)
	}
	return projects
}

func namesOnlyOutside(t *testing.T, database *store.Store, keep []string) (names []string) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), namedRows+`
		select coalesce(array_agg(name), '{}') from (
			select name from named where length(name) > 3 group by name
			having bool_and(project is not null and project <> all($1::text[]))
		) outside`, keep).Scan(&names); err != nil {
		t.Fatalf("read the names of the rows of the other projects: %v", err)
	}
	return names
}

func holdsName(body []byte, name string) bool {
	return bytes.Contains(body, []byte(name)) &&
		regexp.MustCompile(`(^|[^A-Za-z0-9])`+regexp.QuoteMeta(name)+`($|[^A-Za-z0-9])`).Match(body)
}

func membersNaming(body []byte, name string) (members []string) {
	var object map[string]json.RawMessage
	if json.Unmarshal(body, &object) != nil {
		if holdsName(body, name) {
			return []string{""}
		}
		return nil
	}
	for member, value := range object {
		if holdsName(value, name) {
			members = append(members, member)
		}
	}
	slices.Sort(members)
	return members
}

func repeatSeeingOnly(t *testing.T, database *store.Store, keep []string, sent string,
	repeat func() *httptest.ResponseRecorder, fresh func() []byte,
) *httptest.ResponseRecorder {
	t.Helper()
	names, written := namesOnlyOutside(t, database, keep), countWritten(t, database)
	var before []byte
	if err := database.Pool.QueryRow(t.Context(),
		`select jsonb_object_agg(key, jsonb_build_array(owner, visibility)) from projects`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	apitest.SeedExec(t, database, "every other project a stranger's", `update projects
		set owner = 'stranger@example.com', visibility = 'private' where key <> all($1::text[])`, keep)
	defer apitest.SeedExec(t, database, "every project as it was", `update projects p
		set owner = held.value->>0, visibility = held.value->>1 from jsonb_each($1::jsonb) held where held.key = p.key`, string(before))
	again := repeat()
	if after := countWritten(t, database); after != written {
		t.Errorf("the repeat wrote: %s, before it %s", after, written)
	}
	var shown []byte
	if fresh != nil {
		shown = fresh()
	}
	for _, name := range names {
		for _, member := range membersNaming(again.Body.Bytes(), name) {
			if fresh == nil && holdsName([]byte(sent), name) || fresh != nil && slices.Contains(membersNaming(shown, name), member) {
				continue
			}
			t.Errorf("the repeat names %q of a project that its caller no longer sees in %q: %d %s\nwhile a fresh read answers %s",
				name, member, again.Code, again.Body.String(), shown)
		}
	}
	return again
}

func requestText(t *testing.T, tour *testserver.RouteTour, route core.ApiRouteForTest, request testserver.TourRequest, key string) string {
	t.Helper()
	sending := tour.Request(t, route, request, key)
	sent := sending.URL.String()
	if sending.Body != nil {
		var body bytes.Buffer
		if _, err := body.ReadFrom(sending.Body); err != nil {
			t.Fatal(err)
		}
		sent += body.String()
	}
	return sent
}

const otherProjectWalkParts = 4

var otherProjectWalkChecks = []string{"POST /api/v2/issues", "POST /api/v2/issues/{key}/comments"}

func walkWithOtherProjectsHidden(t *testing.T, part int) {
	tour := witnessedTour(t)
	sentByALogin, walking, walked := map[string]bool{}, map[string]bool{}, map[string]bool{}
	at := 0
	for _, step := range testserver.TourSteps() {
		route := tour.StepRoute(t, step)
		if !core.KeyedMethodForTest(route) {
			continue
		}
		at++
		write := route.Method + " " + route.Pattern
		if at%otherProjectWalkParts != part%otherProjectWalkParts {
			if slices.Contains(otherProjectWalkChecks, write) && !sentByALogin[write] {
				_, request := step.SetupMethod(t, tour)
				sentByALogin[write] = request.As.Login != ""
			}
			continue
		}
		t.Run(step.NameMethod(), func(t *testing.T) {
			tour, request := step.SetupMethod(t, tour)
			if request.As.Login == "" {
				return
			}
			sentByALogin[write], walking[write] = true, true
			key := uuid.NewString()
			requireWritten(t, "the first send", tour.Send(t, route, request, key), step.Status)
			settleWrites(t, tour.Served)
			sent := requestText(t, tour, route, request, key)
			own := projectsNamedIn(t, tour.Database, sent)
			if len(own) == 0 {
				return
			}
			walked[write] = true
			repeatSeeingOnly(t, tour.Database, own, sent, func() *httptest.ResponseRecorder { return tour.Send(t, route, request, key) }, nil)
		})
	}
	for _, write := range otherProjectWalkChecks {
		if !sentByALogin[write] {
			t.Errorf("the tour sends no keyed %s with a login: the walk doesn't hold it", write)
		}
		if walking[write] && !walked[write] {
			t.Errorf("the walk kept no project of %s in sight", write)
		}
	}
}

func memberOrder(t *testing.T, body []byte) (names []string) {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(body))
	if _, err := decoder.Token(); err != nil {
		t.Fatalf("read an answer's members: %v\n%s", err, body)
	}
	for decoder.More() {
		name, err := decoder.Token()
		if err != nil {
			t.Fatalf("read an answer's members: %v\n%s", err, body)
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			t.Fatalf("read an answer's members: %v\n%s", err, body)
		}
		names = append(names, name.(string))
	}
	return names
}

func firstRowOrder(t *testing.T, body []byte) []string {
	t.Helper()
	var plan struct{ Rows []json.RawMessage }
	if err := json.Unmarshal(body, &plan); err != nil || len(plan.Rows) == 0 {
		t.Fatalf("the answer holds no row (%v): %s", err, body)
	}
	return memberOrder(t, plan.Rows[0])
}

// TestARepeatNamesNoOtherProjectThatItsCallerNoLongerSees1 and the three tests after it each walk a quarter of the
// tour's keyed writes as TestARepeatAnswersAsAFreshWriteOnceItsProjectIsHidden does, but hide only the projects that a
// request does not name. Its own project stays in its caller's sight, so the repeat passes every check of that project,
// and it must still name no row of the others that the request does not send.
func TestARepeatNamesNoOtherProjectThatItsCallerNoLongerSees1(t *testing.T) {
	t.Parallel()
	walkWithOtherProjectsHidden(t, 1)
}

func TestARepeatNamesNoOtherProjectThatItsCallerNoLongerSees2(t *testing.T) {
	t.Parallel()
	walkWithOtherProjectsHidden(t, 2)
}

func TestARepeatNamesNoOtherProjectThatItsCallerNoLongerSees3(t *testing.T) {
	t.Parallel()
	walkWithOtherProjectsHidden(t, 3)
}

func TestARepeatNamesNoOtherProjectThatItsCallerNoLongerSees4(t *testing.T) {
	t.Parallel()
	walkWithOtherProjectsHidden(t, 4)
}

func TestARepeatedReviewNamesNoIssueThatItsPersonNoLongerSees(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original chart")
	other := testserver.CreateTestIssue(t, w.Bob, "VAULT", "Private chart")
	path, _ := w.Propose(t, "Rename the chart", apitest.E4Rename(t, issue, "Renamed chart"))
	plan := w.ReadPlan(t, path)
	review, key := map[string]any{"decision": "reject", "plan": plan.Number, "version": plan.Version}, uuid.NewString()
	send := func() *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, w.Alice, http.MethodPut, path+"/plan-review", review, "", key)
	}
	first := send()
	requireWritten(t, "reject the plan", first, http.StatusOK)
	whole, needs := first.Body.String(), `"needs":[]`
	if !strings.Contains(whole, `"write_recipients"`) || !strings.Contains(whole, `"titles":{`) || !strings.Contains(whole, needs) {
		t.Fatalf("the review answers no recipients, titles or row needs: %s", whole)
	}
	held := strings.Replace(strings.Replace(whole, `"titles":{`, fmt.Sprintf(`"titles":{%q:"Private chart",`, other), 1),
		needs, needs+`,"reason":"would create a cycle: `+issue+`, `+other+`, `+issue+`"`, 1)
	apitest.SeedExec(t, w.Db, "the kept review names an issue of another project and its title",
		`update request_keys set response = convert_to($2, 'UTF8') where idempotency_key like '%' || $1`, key, held)
	if again := send(); !isKeptAnswer(again, http.StatusOK) || !apitest.JsonEqual(t, again.Body.Bytes(), held) {
		t.Fatalf("while the other project is public, the repeat answers %d %s, want the kept review %s", again.Code, again.Body.String(), held)
	}
	again := repeatSeeingOnly(t, w.Db, []string{apitest.CommandWitnessProject}, "", send, func() []byte {
		return apitest.DispatchRequest(t, w.Alice, http.MethodGet, path+"/plan", nil, "").Body.Bytes()
	})
	want := strings.Replace(whole, needs, needs+`,"reason":"Dispatch refused this change."`, 1)
	if !isKeptAnswer(again, http.StatusOK) || again.Body.String() != want {
		t.Errorf("the repeat answers %d %s\nwant the kept review without the other project's issue, in the kept answer's order: %s", again.Code, again.Body.String(), want)
	}
}

// TestARepeatedReviewAnswersAsAFreshReadOnceAShownParentIsHidden reviews a change of an issue's parent away from an
// issue of another project, which the row shows as its value before. Once that project is a stranger's, a fresh read
// of the plan shows the row without it, and so must the repeat, not answer that the plan is missing.
func TestARepeatedReviewAnswersAsAFreshReadOnceAShownParentIsHidden(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry route")
	hidden := testserver.CreateTestIssue(t, w.Bob, "VAULT", "Private route")
	apitest.RequireCommandStatus(t, "put the ferry route under the private one", apitest.DispatchRequest(t, w.Alice, http.MethodPatch,
		"/api/v2/issues/"+issue, map[string]string{"parent": hidden}, ""), http.StatusOK)
	harbour := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v2/issues", map[string]string{
		"project": apitest.CommandWitnessProject, "title": "Harbour route",
	}, "")
	apitest.RequireCommandStatus(t, "file the harbour route", harbour, http.StatusCreated)
	change := agentwire.PlanChange{Tool: "dispatch_issue_update", Arguments: apitest.CommandJSON(t, map[string]string{
		"issue": issue, "parent": apitest.DecodeBody[struct{ Key string }](t, harbour).Key,
	})}
	path, _ := w.Propose(t, "Move the ferry route under the harbour route", change)
	plan := w.ReadPlan(t, path)
	review, key := map[string]any{"decision": "reject", "plan": plan.Number, "version": plan.Version}, uuid.NewString()
	send := func() *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, w.Alice, http.MethodPut, path+"/plan-review", review, "", key)
	}
	first := send()
	requireWritten(t, "reject the plan", first, http.StatusOK)
	if !strings.Contains(first.Body.String(), `"parent":"`+hidden+`"`) {
		t.Fatalf("the review shows no parent %s before the change: %s", hidden, first.Body.String())
	}
	if again := send(); !isKeptAnswer(again, http.StatusOK) || !apitest.JsonEqual(t, again.Body.Bytes(), first.Body.String()) {
		t.Fatalf("while the other project is public, the repeat answers %d %s, want the kept review %s", again.Code, again.Body.String(), first.Body.String())
	}
	var shown []byte
	again := repeatSeeingOnly(t, w.Db, []string{apitest.CommandWitnessProject}, "", send, func() []byte {
		shown = apitest.DispatchRequest(t, w.Alice, http.MethodGet, path+"/plan", nil, "").Body.Bytes()
		return shown
	})
	differing := slices.DeleteFunc(membersThatDiffer(t, shown, again.Body.Bytes()), func(member string) bool { return member == "write_recipients" })
	if !isKeptAnswer(again, http.StatusOK) || len(differing) != 0 {
		t.Errorf("the repeat answers %d %s, want what a fresh read of the plan answers then: %s", again.Code, again.Body.String(), shown)
	}
	if got, want := memberOrder(t, again.Body.Bytes()), memberOrder(t, first.Body.Bytes()); !slices.Equal(got, want) {
		t.Errorf("the repeat's members stand in the order %q, want the kept answer's %q", got, want)
	}
	if got, want := firstRowOrder(t, again.Body.Bytes()), firstRowOrder(t, first.Body.Bytes()); !slices.Equal(got, want) {
		t.Errorf("the repeat's row members stand in the order %q, want the kept answer's %q", got, want)
	}
}

// TestARepeatedDefinitionAnswersAsAFreshReadOnceItsAskIsHidden repeats a definition of an ask's words after the ask's
// project became a stranger's: the kept definition names that ask's issue in its inputs and its side question, and the
// repeat must answer as a fresh read of the definition does.
func TestARepeatedDefinitionAnswersAsAFreshReadOnceItsAskIsHidden(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	steps := testserver.TourSteps()
	at := slices.IndexFunc(steps, func(step testserver.TourStep) bool { return step.NameMethod() == "POST /api/v2/definitions" })
	if at < 0 {
		t.Fatal("the tour defines no words")
	}
	route := tour.StepRoute(t, steps[at])
	tour, request := steps[at].SetupMethod(t, tour)
	key := uuid.NewString()
	first := tour.Send(t, route, request, key)
	requireWritten(t, "a definition", first, http.StatusCreated)
	defined := apitest.DecodeBody[struct {
		ID     string   `json:"id"`
		Inputs []string `json:"inputs"`
	}](t, first)
	named := slices.IndexFunc(defined.Inputs, func(input string) bool { return strings.HasPrefix(input, "issue:") })
	if named < 0 {
		t.Fatalf("the definition names no issue: %s", first.Body.String())
	}
	issue := strings.TrimPrefix(defined.Inputs[named], "issue:")
	if again := tour.Send(t, route, request, key); !isKeptAnswer(again, http.StatusCreated) || !apitest.JsonEqual(t,
		apitest.WithoutMembers(t, again.Body.Bytes(), steps[at].ReplayMoves), string(apitest.WithoutMembers(t, first.Body.Bytes(), steps[at].ReplayMoves))) {
		t.Fatalf("while the ask's project is public, the repeat answers %d %s, want the kept definition %s", again.Code, again.Body.String(), first.Body.String())
	}
	apitest.SeedExec(t, tour.Database, "the ask's project is a stranger's", `update projects set owner = 'stranger@example.com', visibility = 'private'
		where key = split_part($1, '-', 1)`, issue)
	again := tour.Send(t, route, request, key)
	fresh := apitest.DispatchRequest(t, tour.Handler, http.MethodGet, "/api/v2/definitions/"+defined.ID, nil, request.As.Login)
	repeated, _ := testserver.RefusalOf(t, again)
	read, _ := testserver.RefusalOf(t, fresh)
	if fresh.Code != http.StatusNotFound || again.Code != fresh.Code || repeated != read || strings.Contains(again.Body.String(), issue) {
		t.Errorf("the repeat answers %d %s, want what a fresh read of the definition answers: %d %s", again.Code, again.Body.String(), fresh.Code, fresh.Body.String())
	}
}

// TestARepeatedIssueWriteNamesNoHiddenBlockerThatAFreshReadLeavesOut creates an issue of the open project that waits
// on an issue of another, and writes the status of one, then makes the other project a stranger's: the repeat of each
// write names the blocker only where a fresh read of the issue does.
func TestARepeatedIssueWriteNamesNoHiddenBlockerThatAFreshReadLeavesOut(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.BrokerTestPerson, "full", "")
	blocker := testserver.SeedProject(t, rig, repeatsHidden, "Hidden").Issue
	testserver.SeedProject(t, rig, repeatsOpen, "Open")
	blocked := func(title string) map[string]any {
		return map[string]any{"project": repeatsOpen, "title": title, "force": true, "blocked_by": []string{blocker}}
	}
	keyOf := func(answer *httptest.ResponseRecorder) string {
		return apitest.DecodeBody[struct {
			Key string `json:"key"`
		}](t, answer).Key
	}
	type write struct {
		name, path, issue string
		body              map[string]any
		status            int
	}
	var writes []write
	for _, version := range []string{"/api/v1", "/api/v2"} {
		writes = append(writes, write{name: "an issue on " + version, path: version + "/issues", body: blocked("Blocked work on " + version), status: http.StatusCreated})
		issue := apitest.CreatedIssue(t, "an issue whose status is written",
			apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues", blocked("Blocked status on "+version), apitest.BrokerTestPerson)).Key
		writes = append(writes, write{name: "a status write on " + version, path: version + "/issues/" + issue + "/status-writes", issue: issue, body: map[string]any{
			"status": "todo", "expected_sequence": apitest.ReadMarkedIssueState(t, rig.Database, issue).LastSeq, "write_id": uuid.NewString(),
		}, status: http.StatusOK})
	}
	for _, write := range writes {
		t.Run(write.name, func(t *testing.T) {
			key := uuid.NewString()
			send := func() *httptest.ResponseRecorder {
				return apitest.KeyedRequest(t, rig.Handler, http.MethodPost, write.path, write.body, apitest.BrokerTestPerson, key)
			}
			first := send()
			requireWritten(t, write.name, first, write.status)
			if !holdsName(first.Body.Bytes(), blocker) {
				t.Fatalf("the first answer names no blocker %s: %s", blocker, first.Body.String())
			}
			if again := send(); !isKeptAnswer(again, write.status) || !holdsName(again.Body.Bytes(), blocker) {
				t.Fatalf("while the blocker's project is public, the repeat answers %d %s, want the kept answer that names %s", again.Code, again.Body.String(), blocker)
			}
			issue := cmp.Or(write.issue, keyOf(first))
			again := repeatSeeingOnly(t, rig.Database, []string{repeatsOpen}, "", send, func() []byte {
				return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/issues/"+issue, nil, apitest.BrokerTestPerson).Body.Bytes()
			})
			if !isKeptAnswer(again, write.status) {
				t.Errorf("the repeat answers %d %s, want the kept answer", again.Code, again.Body.String())
			}
		})
	}
}
