//go:build testhooks

package issues_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The addresses at which the web page and the dispatch command list a limited member's projects and issues and create issues.
var (
	limitedProjectLists      = []string{"/api/v2/projects", "/api/v2/projects?include=default_assignee"}
	limitedIssueLists        = []string{"/api/v2/issues", "/api/v2/issues?open=true", "/api/v2/issues?status=todo"}
	limitedProjectIssueLists = []string{"/api/v2/issues?project=%s", "/api/v2/projects/%s/issues", "/api/v2/projects/%s/issues?status=todo"}
	limitedIssueCreates      = []string{"/api/v1/issues", "/api/v2/issues"}
)

type limitedWork struct {
	limitedCreates
	workers       []limitedWorker
	goaled, below string
}

type limitedWorker struct {
	name   string
	sees   []string
	unseen []string
	token  string
}

func newLimitedWork(t *testing.T, private bool) limitedWork {
	t.Helper()
	const seen, other, unseen = apitest.BrokerTestProject, limitedCreatorsOther, apitest.PrivateTestProject
	w := limitedWork{limitedCreates: newLimitedCreates(t, private)}
	w.goaled = w.Issue(t, seen, "Work under a strategic priority", map[string]any{"advances": []string{creatorsGoal}})
	w.below = w.Issue(t, seen, "Work below it", map[string]any{"parent": w.goaled})
	w.Issue(t, unseen, "Work of the unseen project below it", map[string]any{"parent": w.goaled})
	for _, key := range []string{w.goaled, w.waitsUnseen, w.urgentByUnseen, w.unseen} {
		apitest.RequireTaken(t, "start "+key, w.AsPerson(t, http.MethodPatch, "/api/v2/issues/"+key, map[string]any{"status": "todo"}), http.StatusOK)
	}
	if under := apitest.ListIssues(t, w.Handler, "advances="+creatorsGoal, apitest.BrokerTestPerson); len(under) != 3 {
		t.Fatalf("%d issues are under the strategic priority, want 3", len(under))
	}

	testserver.SeedMember(t, w.Database, w.Deps, limitedCreator, "restricted", unseen)
	tokenForUnseen := apitest.DecodeBody[apitest.AgentTokenResponse](t, apitest.WantStatus(t, "a token that lists the unseen project", apitest.DispatchRequest(t, w.Handler, http.MethodPost,
		"/api/v2/me/agent-tokens", map[string]any{"name": "another agent", "scopes": []string{model.ScopePerson}, "projects": []string{seen, unseen}}, limitedCreator), http.StatusCreated)).Token
	w.stopNaming(t, unseen)

	w.workers = []limitedWorker{
		{name: "at their sign-in", sees: []string{seen, other}, unseen: []string{w.unseen}},
		{name: "with a token that lists one of their projects", sees: []string{seen}, unseen: []string{w.unseen, w.others}, token: w.token},
		{name: "with a token that lists an unseen project too", sees: []string{seen}, unseen: []string{w.unseen, w.others}, token: tokenForUnseen},
	}
	return w
}

func (w limitedWork) stopNaming(t *testing.T, project string) {
	t.Helper()
	apitest.AccessWrite(t, w.Database, "take the limited member off the list of "+project, func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, w.Deps.Events, project, access.PrincipalPerson, limitedCreator, model.Actor{Kind: "user", ID: apitest.BrokerTestPerson})
		return err
	})
}

func (w limitedWork) send(t *testing.T, as limitedWorker, method, path string, body map[string]any, key string) *httptest.ResponseRecorder {
	t.Helper()
	if as.token == "" {
		return apitest.KeyedRequest(t, w.Handler, method, path, body, limitedCreator, key)
	}
	if body != nil {
		body = maps.Clone(body)
		body["actor"] = map[string]any{"kind": "session", "id": "0f1e2d3c4b5a6978"}
	}
	request := apitest.NewAgentRequest(t, method, path, body, as.token)
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	return w.Serve(request)
}

func (w limitedWork) creates(t *testing.T, as limitedWorker, path string) limitedCreatorCall {
	return limitedCreatorCall{T: t, limitedCreates: w.limitedCreates, unseen: as.unseen, send: func(body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		whole := map[string]any{"project": apitest.BrokerTestProject, "title": "A new issue", "force": true}
		maps.Copy(whole, body)
		return w.send(t, as, http.MethodPost, path, whole, "")
	}}
}

// TestALimitedMemberWorksInTheProjectsThatNameThemWhileEveryProjectIsPublic works as a limited member whom BRK and SIDE name
// and PRIV doesn't: at their sign-in, with a token that lists BRK alone, and with one that lists BRK and PRIV, made while PRIV
// named them too. They list their projects and issues and create issues, with the row rules off and then on, and no answer
// holds, counts or names anything of a project that they don't see.
func TestALimitedMemberWorksInTheProjectsThatNameThemWhileEveryProjectIsPublic(t *testing.T) {
	t.Parallel()
	newLimitedWork(t, false).withTheRowRulesOffAndOn(t)
}

func TestALimitedMemberWorksInTheProjectsThatNameThemWhileEveryProjectIsPrivate(t *testing.T) {
	t.Parallel()
	newLimitedWork(t, true).withTheRowRulesOffAndOn(t)
}

func (w limitedWork) withTheRowRulesOffAndOn(t *testing.T) {
	t.Run("with the row rules off", w.check)
	storetest.TurnRowSecurityOn(t, w.Database)
	t.Run("with the row rules on", w.check)
}

func (w limitedWork) check(t *testing.T) {
	for _, as := range w.workers {
		t.Run(as.name, func(t *testing.T) {
			for _, path := range limitedIssueCreates {
				for _, sentence := range []struct {
					name  string
					check func(call limitedCreatorCall)
				}{
					{"they create an issue in their project", createsInTheirProject},
					{"what they name of an unseen project is refused as what does not exist", namesOfAnUnseenProjectAreRefusedAsMissing},
					{"a strategic priority is neither looked up nor stored", createNamingAStrategicPriority},
					{"they assign whom the project names", createAssignedToSomebody},
					{"an unseen key in a text is text", createTypingAnUnseenKey},
					{"an import that an unseen issue holds is refused without its name", importThatAnUnseenIssueHolds},
				} {
					t.Run("POST "+path+"/"+sentence.name, func(t *testing.T) { sentence.check(w.creates(t, as, path)) })
				}
			}
			t.Run("they list their projects", func(t *testing.T) { w.listsTheirProjects(t, as) })
			t.Run("they list their issues", func(t *testing.T) { w.listsTheirIssues(t, as) })
			t.Run("a list under a strategic priority is one under none", func(t *testing.T) { w.listsNothingUnderAPriority(t, as) })
			t.Run("a list of an unseen project is one of a missing project", func(t *testing.T) { w.listsAnUnseenProjectAsMissing(t, as) })
		})
	}
	t.Run("a repeated create after the project stops naming them", w.repeatsACreateOnceUnnamed)
}

func (w limitedWork) listsTheirProjects(t *testing.T, as limitedWorker) {
	type list struct {
		Items []struct {
			Key             string  `json:"key"`
			DefaultAssignee *string `json:"default_assignee"`
		} `json:"items"`
		Total int `json:"total"`
	}
	want := slices.Sorted(slices.Values(as.sees))
	for _, path := range limitedProjectLists {
		answer := w.send(t, as, http.MethodGet, path, nil, "")
		apitest.RequireTaken(t, "GET "+path, answer, http.StatusOK)
		limitedCreatorCall{T: t, unseen: as.unseen}.requireNamesNothingUnseen("GET "+path, answer)
		read := apitest.DecodeBody[list](t, answer)
		keys := []string{}
		for _, project := range read.Items {
			keys = append(keys, project.Key)
			if assigned := strings.Contains(path, "default_assignee"); assigned && (project.DefaultAssignee == nil || *project.DefaultAssignee != apitest.BrokerTestPerson) {
				t.Errorf("GET %s: the default assignee of %s is %v, want %s", path, project.Key, project.DefaultAssignee, apitest.BrokerTestPerson)
			}
		}
		if !slices.Equal(keys, want) || read.Total != len(want) {
			t.Errorf("GET %s lists %v of %d, want %v of %d", path, keys, read.Total, want, len(want))
		}
	}
}

func (w limitedWork) listsTheirIssues(t *testing.T, as limitedWorker) {
	lists := map[string][]string{}
	for _, path := range limitedIssueLists {
		lists[path] = as.sees
	}
	for _, path := range limitedProjectIssueLists {
		for _, project := range as.sees {
			lists[fmt.Sprintf(path, project)] = []string{project}
		}
	}
	for path, projects := range lists {
		items, total := apitest.FetchAllV2IssuePages(t, func(target string) *httptest.ResponseRecorder {
			answer := w.send(t, as, http.MethodGet, target, nil, "")
			limitedCreatorCall{T: t, unseen: as.unseen}.requireNamesNothingUnseen("GET "+target, answer)
			if strings.Contains(answer.Body.String(), creatorsGoal) {
				t.Errorf("GET %s names the strategic priority: %s", target, answer.Body)
			}
			return answer
		}, path, 20)
		listed := map[string]apitest.V2IssueListTestItem{}
		for _, item := range items {
			listed[item.Key] = item
		}
		want := w.keysOf(t, `project_key = any($1) and ($2 = '' or status = $2) and (not $3 or closed_at is null)`,
			projects, map[bool]string{true: "todo"}[strings.Contains(path, "status=todo")], strings.Contains(path, "open=true"))
		if got := slices.Sorted(maps.Keys(listed)); !slices.Equal(got, want) || total != len(want) {
			t.Errorf("GET %s lists %v of %d, want %v of %d", path, got, total, want, len(want))
		}
		if !slices.Contains(projects, apitest.BrokerTestProject) {
			continue
		}
		if waits := listed[w.waitsUnseen]; waits.Eligible == nil || *waits.Eligible || waits.UnmetBlockers == nil || len(waits.UnmetBlockers) != 0 {
			t.Errorf("GET %s: %s, which an unseen issue blocks, is eligible %s with the blockers %v, want it blocked by nothing named",
				path, w.waitsUnseen, apitest.AsJSON(t, waits.Eligible), waits.UnmetBlockers)
		}
		if urgent := listed[w.urgentByUnseen]; urgent.ResolvedPriority == nil || *urgent.ResolvedPriority != 0 || urgent.PriorityFrom != nil || urgent.Parent != nil {
			t.Errorf("GET %s: %s, whose priority an unseen issue sets, has the priority %s from %s below %s, want 0 from nothing named",
				path, w.urgentByUnseen, apitest.AsJSON(t, urgent.ResolvedPriority), apitest.AsJSON(t, urgent.PriorityFrom), apitest.AsJSON(t, urgent.Parent))
		}
		if goaled := listed[w.goaled]; goaled.Progress.Children == nil || goaled.Progress.Children.Total != 1 {
			t.Errorf("GET %s: %s has the children %s, want the seen one alone counted", path, w.goaled, apitest.AsJSON(t, goaled.Progress.Children))
		}
	}
}

func (w limitedWork) keysOf(t *testing.T, where string, arguments ...any) []string {
	t.Helper()
	rows, err := w.Database.Pool.Query(t.Context(), `select key from issues where `+where, arguments...)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(keys)
	return keys
}

func (w limitedWork) requireSameAnswer(t *testing.T, as limitedWorker, path, named, missing string) {
	t.Helper()
	of := w.send(t, as, http.MethodGet, strings.ReplaceAll(path, "%s", named), nil, "")
	gone := w.send(t, as, http.MethodGet, strings.ReplaceAll(path, "%s", missing), nil, "")
	if got := strings.ReplaceAll(of.Body.String(), named, missing); of.Code != gone.Code || got != gone.Body.String() {
		t.Errorf("GET %s with %s: %d %s, want what %s answers, %d %s", path, named, of.Code, of.Body, missing, gone.Code, gone.Body)
	}
}

func (w limitedWork) listsNothingUnderAPriority(t *testing.T, as limitedWorker) {
	for _, path := range limitedIssueLists {
		w.requireSameAnswer(t, as, apitest.WithQuery(path, "advances=%s"), creatorsGoal, "unmade")
	}
	for _, path := range limitedProjectIssueLists {
		w.requireSameAnswer(t, as, apitest.WithQuery(fmt.Sprintf(path, apitest.BrokerTestProject), "advances=%s"), creatorsGoal, "unmade")
	}
}

func (w limitedWork) listsAnUnseenProjectAsMissing(t *testing.T, as limitedWorker) {
	for _, path := range limitedProjectIssueLists {
		for _, unseen := range as.unseen {
			project, _, _ := strings.Cut(unseen, "-")
			w.requireSameAnswer(t, as, path, project, apitest.MissingProject)
		}
	}
}

func createsInTheirProject(call limitedCreatorCall) {
	created, _ := call.created("a create with a seen parent and blocker", map[string]any{"title": "Ladders", "parent": call.parent, "needs": []string{call.twin}})
	if created.Project != apitest.BrokerTestProject || created.Parent == nil || *created.Parent != call.parent || !slices.Equal(created.Needs, []string{call.twin}) {
		call.Errorf("the create answers the project %s, the parent %v and needs %v, want %s, %s and %s",
			created.Project, created.Parent, created.Needs, apitest.BrokerTestProject, call.parent, call.twin)
	}
}

func namesOfAnUnseenProjectAreRefusedAsMissing(call limitedCreatorCall) {
	for _, unseen := range call.unseen {
		project, _, _ := strings.Cut(unseen, "-")
		missing := project + "-999999"
		call.requireAsMissing("a project", project, apitest.MissingProject, http.StatusNotFound, apicode.NotFound, func(name string) map[string]any {
			return map[string]any{"project": name}
		})
		call.requireAsMissing("a parent", unseen, missing, http.StatusBadRequest, apicode.ParentInput, func(name string) map[string]any {
			return map[string]any{"parent": name}
		})
		for field, code := range map[string]apicode.Code{"needs": apicode.NeedsInput, "blocked_by": apicode.BlockedByInput} {
			call.requireAsMissing(field, unseen, missing, http.StatusBadRequest, code, func(name string) map[string]any {
				return map[string]any{field: []string{name}}
			})
		}
		for _, parent := range []string{call.parent, call.underUnseen} {
			call.requireAsMissing("a check below "+parent, unseen, missing, http.StatusBadRequest, apicode.InvalidMarkdown, func(name string) map[string]any {
				return map[string]any{"parent": parent, "spec": apitest.CheckServing("c1", "dispatch://"+name+"/spec#b-r1")}
			})
		}
	}
}

func createNamingAStrategicPriority(call limitedCreatorCall) {
	stored := apitest.CountRows(call.T, call.Database, `select count(*) from priority_tuples`)
	_, none := call.created("a create that names no strategic priority", map[string]any{"title": "Ropes"})
	for _, goal := range []string{creatorsGoal, "unmade"} {
		created, answer := call.created("a create that names the strategic priority "+goal, map[string]any{"title": "Ropes", "advances": []string{goal}})
		if got, want := sameForAnyCreate(answer), sameForAnyCreate(none); len(created.Advances) != 0 || got != want {
			call.Errorf("a create that names the strategic priority %s answers\n%s\nwant what one that names none answers,\n%s", goal, got, want)
		}
	}
	if after := apitest.CountRows(call.T, call.Database, `select count(*) from priority_tuples`); after != stored {
		call.Errorf("the creates stored %d strategic priorities, want none", after-stored)
	}
}

func createAssignedToSomebody(call limitedCreatorCall) {
	created, _ := call.created("a create assigned to the project's owner", map[string]any{"title": "Baskets", "assignee": apitest.BrokerTestPerson})
	if created.Assignee == nil || *created.Assignee != apitest.BrokerTestPerson {
		call.Errorf("a create assigned to %s answers the assignee %v", apitest.BrokerTestPerson, created.Assignee)
	}
	call.requireAsMissing("a person whom nothing in the project names", creatorsStranger, creatorsUnknownPerson, http.StatusBadRequest, apicode.AssigneeNotAllowed, func(name string) map[string]any {
		return map[string]any{"assignee": name}
	})
}

func createTypingAnUnseenKey(call limitedCreatorCall) {
	for _, unseen := range call.unseen {
		project, _, _ := strings.Cut(unseen, "-")
		answers := map[string]string{}
		for _, key := range []string{unseen, project + "-999999"} {
			spec := "The plan follows " + key + " and dispatch://" + key + "/spec."
			answer := call.send(map[string]any{"title": "Shears", "spec": spec})
			issue := apitest.RequireCreatedIssue(call.T, answer)
			answers[key] = strings.ReplaceAll(sameForAnyCreate(answer), key, "<typed>")
			var written string
			if err := call.Database.Pool.QueryRow(call.Context(), `select v.markdown from artifacts a join artifact_versions v on v.artifact_id = a.id
				where a.issue_key = $1 and a.is_primary`, issue.Key).Scan(&written); err != nil {
				call.Fatal(err)
			}
			if strings.TrimSpace(written) != spec {
				call.Errorf("the create stores %q, want %q", written, spec)
			}
		}
		if answers[unseen] != answers[project+"-999999"] {
			call.Errorf("a create that types an unseen key answers\n%s\nwant what one that types a missing key answers,\n%s", answers[unseen], answers[project+"-999999"])
		}
	}
}

func importThatAnUnseenIssueHolds(call limitedCreatorCall) {
	before := call.stored(call.T)
	answer := call.send(map[string]any{"title": "", "external": heldByTheUnseen})
	apitest.RequireRefused(call.T, answer, http.StatusBadRequest, apicode.ExternalProjectMismatch.Name(), "an issue of another project")
	call.requireNamesNothingUnseen("an import that an unseen issue holds", answer)
	if after := call.stored(call.T); after != before {
		call.Errorf("the refused import wrote rows: %s, before %s", after, before)
	}
}

func (w limitedWork) repeatsACreateOnceUnnamed(t *testing.T) {
	type repeated struct {
		what   string
		repeat func() *httptest.ResponseRecorder
		absent func() *httptest.ResponseRecorder
	}
	creates := []repeated{}
	for _, as := range w.workers {
		for _, path := range limitedIssueCreates {
			send := func(project, key string) *httptest.ResponseRecorder {
				return w.send(t, as, http.MethodPost, path, map[string]any{"project": project, "title": "Gloves", "force": true}, key)
			}
			key := uuid.NewString()
			what := "POST " + path + " " + as.name
			first := send(apitest.BrokerTestProject, key)
			apitest.RequireTaken(t, what, first, http.StatusCreated)
			apitest.RequireAnswerAgain(t, what, first, send(apitest.BrokerTestProject, key))
			creates = append(creates, repeated{what,
				func() *httptest.ResponseRecorder { return send(apitest.BrokerTestProject, key) },
				func() *httptest.ResponseRecorder { return send(apitest.MissingProject, uuid.NewString()) },
			})
		}
	}
	w.stopNaming(t, apitest.BrokerTestProject)
	before := w.stored(t)
	for _, create := range creates {
		repeat, absent := create.repeat(), create.absent()
		if repeat.Code != http.StatusNotFound || repeat.Code != absent.Code || repeat.Body.String() != absent.Body.String() {
			t.Errorf("the repeat of %s answers %d %s, want what a missing project answers, %d %s", create.what, repeat.Code, repeat.Body, absent.Code, absent.Body)
		}
	}
	if after := w.stored(t); after != before {
		t.Errorf("the repeats wrote rows: %s, before %s", after, before)
	}
	testserver.SeedMember(t, w.Database, w.Deps, limitedCreator, "restricted", apitest.BrokerTestProject)
}
