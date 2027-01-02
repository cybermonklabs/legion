//go:build testhooks

package issues_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	limitedCreator        = apitest.AccessRestricted
	limitedCreatorsOther  = "SIDE"
	creatorsStranger      = "stranger@example.com"
	creatorsUnknownPerson = "nobody-knows@example.com"
	creatorsGoal          = "goal-of-the-company"
	nearCopyTitle         = "Astrolabe calibration drifts after a reseat"
	seenDefault           = "example/held"
	heldByTheUnseen       = seenDefault + "#1"
	heldByTheSeen         = seenDefault + "#2"
)

type limitedCreates struct {
	*testserver.PrivateProjectRig
	roles                                   *atomic.Pointer[storetest.RequestRoles]
	token                                   string
	parent, twin                            string
	underUnseen, closedUnseen, waitsUnseen  string
	urgentByUnseen                          string
	unseen, unseenClosed, unseenBlocksASeen string
	others                                  string
}

func newLimitedCreates(t *testing.T, private bool) limitedCreates {
	t.Helper()
	options := testserver.NearCopyVerdictOptions(t)
	options.TestHooks = true
	options.ParentStatusRuleProjects = []string{apitest.BrokerTestProject, apitest.PrivateTestProject}
	f := limitedCreates{roles: &atomic.Pointer[storetest.RequestRoles]{}}
	f.roles.Store(&storetest.RequestRoles{})
	options.Register = testserver.BesideRequests(t, f.roles.Load, storetest.RequestAsReleased, apptest.RegisterModules)
	f.PrivateProjectRig = testserver.NewPrivateProjectRig(t, options)
	const seen, unseen = apitest.BrokerTestProject, apitest.PrivateTestProject
	f.CreateProject(t, limitedCreatorsOther)
	testserver.SetDefaultRepository(t, f.Handler, seen, seenDefault)
	testserver.SeedMember(t, f.Database, f.Deps, creatorsStranger, "full", "")
	for _, project := range []string{seen, limitedCreatorsOther} {
		testserver.SeedMember(t, f.Database, f.Deps, limitedCreator, "restricted", project)
	}
	apitest.CreateTestPriority(t, f.Handler, map[string]any{"id": creatorsGoal, "title": "The goal"}, apitest.BrokerTestPerson)

	astrolabe := apitest.DuplicateSpecAstrolabe
	blocks := astrolabe + "\n\n:::requirement{#r1}\nA requirement.\n:::\n\n:::callout{#k1 kind=\"note\" title=\"\"}\nA callout.\n:::\n"
	f.unseen = f.Issue(t, unseen, nearCopyTitle, map[string]any{"priority": 0, "spec": blocks, "external": heldByTheUnseen})
	f.others = f.Issue(t, limitedCreatorsOther, nearCopyTitle, map[string]any{"priority": 0, "spec": blocks})
	f.unseenClosed = f.Issue(t, unseen, "A finished plan of the unseen project", nil)
	f.parent = f.Issue(t, seen, "A plan for the harvest", map[string]any{"priority": 2})
	f.twin = f.Issue(t, seen, nearCopyTitle, map[string]any{"spec": astrolabe, "parent": f.unseen, "priority": 2})
	f.underUnseen = f.Issue(t, seen, "Crates for the pickers", map[string]any{"parent": f.unseen, "priority": 3, "external": heldByTheSeen})
	f.closedUnseen = f.Issue(t, seen, "A finished part", map[string]any{"parent": f.unseenClosed})
	f.unseenBlocksASeen = f.Issue(t, unseen, "A step of the unseen project", map[string]any{"needs": []string{f.parent}})
	f.waitsUnseen = f.Issue(t, seen, "A part that waits", map[string]any{"needs": []string{f.unseenBlocksASeen}})
	f.urgentByUnseen = f.Issue(t, seen, "A part whose priority is set above it", map[string]any{"parent": f.unseen})
	for _, key := range []string{f.closedUnseen, f.unseenClosed} {
		apitest.RequireTaken(t, "close "+key, f.AsPerson(t, http.MethodPatch, "/api/v2/issues/"+key, map[string]any{"status": "done"}), http.StatusOK)
	}
	if private {
		for _, project := range []string{seen, unseen, limitedCreatorsOther} {
			f.MakeProjectPrivate(t, project)
		}
	}
	want := 0
	if private {
		want = 3
	}
	if held := apitest.CountRows(t, f.Database, `select count(*) from projects where visibility = 'private'`); held != int64(want) {
		t.Fatalf("%d projects are private, want %d", held, want)
	}
	f.token = apitest.DecodeBody[apitest.AgentTokenResponse](t, apitest.WantStatus(t, "the limited member's token", apitest.DispatchRequest(t, f.Handler, http.MethodPost,
		"/api/v2/me/agent-tokens", map[string]any{"name": "an agent", "scopes": []string{model.ScopePerson}, "projects": []string{seen}}, limitedCreator), http.StatusCreated)).Token
	return f
}

func (f limitedCreates) stored(t *testing.T) string {
	t.Helper()
	var held string
	if err := f.Database.Pool.QueryRow(t.Context(), `select concat_ws(' ', (select count(*) from issues), (select count(*) from issue_links),
		(select count(*) from issue_external_links), (select count(*) from priority_tuples), (select count(*) from artifacts),
		(select count(*) from events), (select sum(next_number) from projects))`).Scan(&held); err != nil {
		t.Fatal(err)
	}
	return held
}

type limitedCreatorCall struct {
	*testing.T
	limitedCreates
	unseen  []string
	holdsP0 bool
	version string
	send    func(body map[string]any) *httptest.ResponseRecorder
	sendTo  func(method, path string, body map[string]any) *httptest.ResponseRecorder
}

const (
	atTheirSignIn  = "at their sign-in"
	withTheirToken = "with their token"
)

func (f limitedCreates) inEachRowSecurityState(t *testing.T, callers []string, check func(call limitedCreatorCall)) {
	t.Helper()
	testserver.InEachRowSecurityState(t, f.Database, f.roles, nil, func(state testserver.RowSecurityState) {
		for _, version := range []string{"v1", "v2"} {
			path := "/api/" + version + "/issues"
			for _, caller := range []struct {
				name    string
				unseen  []string
				holdsP0 bool
				send    func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder
			}{
				{atTheirSignIn, []string{f.unseen}, true, func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
					return apitest.DispatchRequest(t, f.Handler, method, path, body, limitedCreator)
				}},
				{withTheirToken, []string{f.unseen, f.others}, false, func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
					body["actor"] = map[string]any{"kind": "session", "id": "0f1e2d3c4b5a6978"}
					return apitest.AgentRequest(t, f.Handler, method, path, body, f.token)
				}},
			} {
				if !slices.Contains(callers, caller.name) {
					continue
				}
				t.Run(strings.Join([]string{state.Name, version, caller.name}, "/"), func(t *testing.T) {
					check(limitedCreatorCall{t, f, caller.unseen, caller.holdsP0, version, func(body map[string]any) *httptest.ResponseRecorder {
						t.Helper()
						whole := map[string]any{"project": apitest.BrokerTestProject, "title": "A new issue", "force": true}
						maps.Copy(whole, body)
						return caller.send(t, http.MethodPost, path, whole)
					}, func(method, path string, body map[string]any) *httptest.ResponseRecorder {
						t.Helper()
						return caller.send(t, method, path, body)
					}})
				})
			}
		}
	})
}

func (call limitedCreatorCall) requireAsMissing(what, unseen, missing string, status int, code apicode.Code, body func(name string) map[string]any) {
	call.Helper()
	before := call.stored(call.T)
	gone := call.send(body(missing))
	of := call.send(body(unseen))
	if after := call.stored(call.T); after != before {
		call.Errorf("%s: the refused creates wrote rows: %s, before %s", what, after, before)
	}
	if got, _ := testserver.RefusalOf(call.T, gone); gone.Code != status || got != code.Name() {
		call.Errorf("%s, missing: %d %s, want %d %s", what, gone.Code, gone.Body, status, code.Name())
	}
	if got := strings.ReplaceAll(of.Body.String(), unseen, missing); of.Code != gone.Code || got != gone.Body.String() {
		call.Errorf("%s, unseen: %d %s, want what a missing one answers, %d %s", what, of.Code, of.Body, gone.Code, gone.Body)
	}
}

func (call limitedCreatorCall) requireNamesNothingUnseen(what string, answer *httptest.ResponseRecorder) {
	call.Helper()
	for _, unseen := range call.unseen {
		project, _, _ := strings.Cut(unseen, "-")
		if strings.Contains(answer.Body.String(), project) {
			call.Errorf("%s: the answer names %s: %s", what, project, answer.Body)
		}
	}
}

func (call limitedCreatorCall) created(what string, body map[string]any) (model.Issue, *httptest.ResponseRecorder) {
	call.Helper()
	answer := call.send(body)
	if answer.Code != http.StatusCreated {
		call.Fatalf("%s: %d %s, want 201", what, answer.Code, answer.Body)
	}
	call.requireNamesNothingUnseen(what, answer)
	return apitest.DecodeBody[model.Issue](call.T, answer), answer
}

var ofOneCreate = []struct {
	pattern *regexp.Regexp
	as      string
}{
	{regexp.MustCompile(`[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}`), "<id>"},
	{regexp.MustCompile(`"\d{4}-\d\d-\d\dT[^"]*"`), `"<time>"`},
	{regexp.MustCompile(`\b` + apitest.BrokerTestProject + `-\d+\b`), "<issue>"},
	{regexp.MustCompile(`"number":\s*\d+`), `"number":<number>`},
	{regexp.MustCompile(`"rank":\s*"[^"]*"`), `"rank":"<rank>"`},
	{regexp.MustCompile(`"suggestions":\s*\{.*\}\}`), `"suggestions":<suggestions>}`},
}

func sameForAnyCreate(answer *httptest.ResponseRecorder) string {
	body := strings.TrimSpace(answer.Body.String())
	for _, each := range ofOneCreate {
		body = each.pattern.ReplaceAllLiteralString(body, each.as)
	}
	return fmt.Sprintf("%d %s", answer.Code, body)
}

// TestALimitedMemberCreatesAnIssueWhileEveryProjectIsPublic creates issues as a limited member whom BRK and SIDE name and
// PRIV doesn't: at their sign-in, and with a token that lists BRK alone, to which SIDE is as unseen as PRIV. Whatever the
// body names of an unseen project is answered as what doesn't exist, and nothing is stored. So is a block of an unseen document
// that a check in the new issue's text serves, also where its type is wrong or its issue is above the new one.
func TestALimitedMemberCreatesAnIssueWhileEveryProjectIsPublic(t *testing.T) {
	t.Parallel()
	newLimitedCreates(t, false).inEachRowSecurityState(t, []string{atTheirSignIn, withTheirToken}, checkALimitedMembersCreates)
}

func TestALimitedMemberCreatesAnIssueWhileEveryProjectIsPrivate(t *testing.T) {
	t.Parallel()
	newLimitedCreates(t, true).inEachRowSecurityState(t, []string{atTheirSignIn, withTheirToken}, checkALimitedMembersCreates)
}

func checkALimitedMembersCreates(call limitedCreatorCall) {
	t := call.T
	call.requireNewIssuePointsOnlyAtBlocksThatTheyRead()
	created, _ := call.created("a create with a seen parent and blocker", map[string]any{"title": "Ladders", "parent": call.parent, "needs": []string{call.twin}})
	if created.Parent == nil || *created.Parent != call.parent || !slices.Equal(created.Needs, []string{call.twin}) {
		t.Errorf("the create answers parent %v and needs %v, want %s and %s", created.Parent, created.Needs, call.parent, call.twin)
	}

	for _, unseen := range call.unseen {
		project, _, _ := strings.Cut(unseen, "-")
		for what, body := range map[string]map[string]any{
			"a project":                                        {},
			"a project, with a blank title":                    {"title": " "},
			"a project, with a stranger as assignee":           {"assignee": creatorsStranger},
			"a project, with its owner as assignee":            {"assignee": apitest.BrokerTestPerson},
			"a project, with an import that an issue holds":    {"external": heldByTheUnseen},
			"a project, with a seen parent":                    {"parent": call.parent},
			"a project, with a near copy":                      {"title": nearCopyTitle, "spec": apitest.DuplicateSpecAstrolabe, "force": false},
			"a project, with priorities, one that nobody made": {"advances": []string{creatorsGoal, "unmade"}},
		} {
			call.requireAsMissing(what, project, apitest.MissingProject, http.StatusNotFound, apicode.NotFound, func(name string) map[string]any {
				named := map[string]any{"project": name}
				maps.Copy(named, body)
				return named
			})
		}
		for what, fields := range map[string]map[string]any{
			"unassigned beside its owner":                      {"unassigned": true, "assignee": apitest.BrokerTestPerson},
			"unassigned beside a stranger":                     {"unassigned": true, "assignee": creatorsStranger},
			"unassigned beside an assignee that is the member": {"unassigned": true, "assignee": limitedCreator},
		} {
			before := call.stored(t)
			answers := map[string]string{}
			for _, name := range []string{project, apitest.MissingProject} {
				body := map[string]any{"project": name}
				maps.Copy(body, fields)
				answer := call.send(body)
				if answer.Code < http.StatusBadRequest {
					t.Errorf("a project, %s: %d %s, want a refusal", what, answer.Code, answer.Body)
				}
				answers[name] = fmt.Sprintf("%d %s", answer.Code, strings.ReplaceAll(answer.Body.String(), name, "<project>"))
			}
			if answers[project] != answers[apitest.MissingProject] || call.stored(t) != before {
				t.Errorf("a project, %s, unseen: %s, missing: %s, want the same and nothing stored", what, answers[project], answers[apitest.MissingProject])
			}
		}

		for _, missing := range []string{project + "-999999", apitest.MissingProject + "-1"} {
			call.requireAsMissing("a parent", unseen, missing, http.StatusBadRequest, apicode.ParentInput, func(name string) map[string]any {
				return map[string]any{"parent": name}
			})
			for field, code := range map[string]apicode.Code{"needs": apicode.NeedsInput, "blocked_by": apicode.BlockedByInput} {
				call.requireAsMissing(field, unseen, missing, http.StatusBadRequest, code, func(name string) map[string]any {
					return map[string]any{field: []string{call.twin, name}, "parent": call.parent}
				})
			}
		}
	}
	call.requireAsMissing("a closed parent", call.unseenClosed, apitest.PrivateTestProject+"-999999", http.StatusBadRequest, apicode.ParentInput,
		func(name string) map[string]any { return map[string]any{"parent": name} })

	_, below := call.created("a create below a seen issue that an unseen one is above", map[string]any{"title": "Shears", "parent": call.underUnseen, "needs": []string{call.waitsUnseen}})
	if !strings.Contains(below.Body.String(), call.underUnseen) {
		t.Errorf("the create below %s doesn't name it: %s", call.underUnseen, below.Body)
	}
	urgent := call.send(map[string]any{"title": "Gloves", "parent": call.urgentByUnseen})
	call.requireNamesNothingUnseen("a create below a seen issue whose priority an unseen one sets", urgent)
	if call.holdsP0 {
		if issue := apitest.RequireCreatedIssue(t, urgent); issue.PriorityFrom != nil || issue.ResolvedPriority == nil || *issue.ResolvedPriority != 0 {
			t.Errorf("the create below %s answers the priority %v from %v, want 0 from nothing named", call.urgentByUnseen, issue.ResolvedPriority, issue.PriorityFrom)
		}
	} else {
		apitest.RequireRefused(t, urgent, http.StatusForbidden, apicode.OAuthScopeRequired.Name(), call.urgentByUnseen)
	}

	before := call.stored(t)
	closed := call.send(map[string]any{"parent": call.closedUnseen})
	apitest.RequireRefused(t, closed, http.StatusConflict, apicode.ParentStatusConflict.Name())
	call.requireNamesNothingUnseen("a closed parent that an unseen closed one is above", closed)
	if listed := apitest.DecodeBody[struct{ Issues []struct{ Key string } }](t, closed).Issues; len(listed) != 1 || listed[0].Key != call.closedUnseen {
		t.Errorf("the refusal of a closed parent lists %v, want %s alone", listed, call.closedUnseen)
	}
	loop := call.send(map[string]any{"parent": call.parent, "needs": []string{call.waitsUnseen}})
	if code, _ := testserver.RefusalOf(t, loop); loop.Code != http.StatusConflict || code != "DEPENDENCY_CYCLE" && code != "ISSUE_CYCLE" {
		t.Errorf("a loop through an unseen issue: %d %s, want 409 for the cycle", loop.Code, loop.Body)
	}
	call.requireNamesNothingUnseen("a loop through an unseen issue", loop)

	near := call.send(map[string]any{"title": nearCopyTitle, "spec": apitest.DuplicateSpecAstrolabe, "force": false})
	call.requireNamesNothingUnseen("a near copy", near)
	if refusal := apitest.RequireDuplicateRefusal(t, near); len(refusal.Candidates) != 1 || refusal.Candidates[0].Key != call.twin {
		t.Errorf("a near copy is refused over %v, want %s alone", refusal.Candidates, call.twin)
	}

	held := call.send(map[string]any{"title": "", "external": heldByTheUnseen})
	call.requireNamesNothingUnseen("an import that an unseen issue holds", held)
	if code, words := testserver.RefusalOf(t, held); held.Code != http.StatusBadRequest || code != apicode.ExternalProjectMismatch.Name() ||
		words != heldByTheUnseen+" is already linked to an issue of another project, so it cannot be imported into project "+apitest.BrokerTestProject {
		t.Errorf("an import that an unseen issue holds: %d %s", held.Code, held.Body)
	}
	again := call.send(map[string]any{"title": "", "external": heldByTheSeen})
	apitest.RequireTaken(t, "an import that a seen issue holds", again, http.StatusOK)
	call.requireNamesNothingUnseen("an import that a seen issue holds", again)

	for _, login := range []string{creatorsStranger, creatorsUnknownPerson} {
		refused := call.send(map[string]any{"assignee": login})
		unknown := call.send(map[string]any{"assignee": creatorsUnknownPerson})
		apitest.RequireRefused(t, refused, http.StatusBadRequest, apicode.AssigneeNotAllowed.Name())
		if strings.ReplaceAll(refused.Body.String(), login, creatorsUnknownPerson) != unknown.Body.String() {
			t.Errorf("assigned to %s: %s, want what an unknown address answers, %s", login, refused.Body, unknown.Body)
		}
	}
	if after := call.stored(t); after != before {
		t.Errorf("the refused creates and the repeated import wrote rows: %s, before %s", after, before)
	}
	for _, login := range []string{apitest.BrokerTestPerson, limitedCreator} {
		assigned, _ := call.created("a create assigned to "+login, map[string]any{"title": "Baskets", "assignee": login})
		if assigned.Assignee == nil || *assigned.Assignee != login {
			t.Errorf("a create assigned to %s answers the assignee %v", login, assigned.Assignee)
		}
	}

	links := apitest.CountRows(t, call.Database, `select count(*) from priority_tuples`)
	_, none := call.created("a create that names no priority", map[string]any{"title": "Ropes"})
	for _, goal := range []string{creatorsGoal, "unmade"} {
		advancing, answer := call.created("a create that names the priority "+goal, map[string]any{"title": "Ropes", "advances": []string{goal}})
		if got, want := sameForAnyCreate(answer), sameForAnyCreate(none); got != want {
			t.Errorf("a create that names the priority %s answers\n%s\nwant what one that names none answers,\n%s", goal, got, want)
		}
		if len(advancing.Advances) != 0 {
			t.Errorf("a create that names the priority %s answers the priorities %v", goal, advancing.Advances)
		}
	}
	if after := apitest.CountRows(t, call.Database, `select count(*) from priority_tuples`); after != links {
		t.Errorf("the creates stored %d priorities, want none", after-links)
	}

	for _, unseen := range call.unseen {
		project, _, _ := strings.Cut(unseen, "-")
		answers := map[string]string{}
		missing := project + "-999999"
		for _, key := range []string{unseen, missing} {
			title, spec := "Ask about "+key, "The plan follows "+key+" and dispatch://"+key+"/spec."
			answer := call.send(map[string]any{"title": title, "spec": spec})
			issue := apitest.RequireCreatedIssue(t, answer)
			answers[key] = strings.ReplaceAll(sameForAnyCreate(answer), key, "<typed>")
			if words := strings.NewReplacer(missing, "", unseen, "").Replace(strings.ToUpper(answer.Body.String())); strings.Contains(words, project+"-") {
				t.Errorf("the create that types %s names another issue of %s: %s", key, project, answer.Body)
			}
			var titled, written string
			if err := call.Database.Pool.QueryRow(t.Context(), `select i.title, v.markdown from issues i join artifacts a on a.issue_key = i.key and a.is_primary
				join artifact_versions v on v.artifact_id = a.id where i.key = $1`, issue.Key).Scan(&titled, &written); err != nil {
				t.Fatal(err)
			}
			if titled != title || strings.TrimSpace(written) != spec {
				t.Errorf("the create stores %q and %q, want %q and %q", titled, written, title, spec)
			}
		}
		if answers[unseen] != answers[missing] {
			t.Errorf("a create that types an unseen key answers\n%s\nwant what a missing one answers,\n%s", answers[unseen], answers[missing])
		}
	}
}

func (call limitedCreatorCall) requireNewIssuePointsOnlyAtBlocksThatTheyRead() {
	call.Helper()
	for _, parent := range []string{call.parent, call.underUnseen} {
		serving := func(target string) *httptest.ResponseRecorder {
			return call.send(map[string]any{"parent": parent, "spec": apitest.CheckServing("c1", target)})
		}
		before := call.stored(call.T)
		missing := "dispatch://" + call.twin + "/spec#b-absent"
		gone := serving(missing)
		apitest.RequireRefused(call.T, gone, http.StatusBadRequest, apicode.InvalidMarkdown.Name(), "which no document holds")
		for _, unseen := range call.unseen {
			for _, block := range []string{"r1", "k1", "absent"} {
				target := "dispatch://" + unseen + "/spec#b-" + block
				if of := serving(target); of.Code != gone.Code || strings.ReplaceAll(of.Body.String(), target, missing) != gone.Body.String() {
					call.Errorf("a check below %s that serves %s: %d %s, want what a missing block answers, %d %s", parent, target, of.Code, of.Body, gone.Code, gone.Body)
				}
			}
		}
		if after := call.stored(call.T); after != before {
			call.Errorf("the refused checks below %s wrote rows: %s, before %s", parent, after, before)
		}
	}
}

// TestALimitedMembersRelatedItemsAreOfTheirProject puts a near copy that the limited member reads below more copies of unseen
// projects than any list of an answer holds, so that a copy that is counted before it is left out takes the place of the seen one.
func TestALimitedMembersRelatedItemsAreOfTheirProject(t *testing.T) {
	t.Parallel()
	for _, caller := range []string{atTheirSignIn, withTheirToken} {
		t.Run(caller, func(t *testing.T) {
			t.Parallel()
			f := newLimitedCreates(t, false)
			for range 12 {
				for _, project := range []string{apitest.PrivateTestProject, limitedCreatorsOther} {
					f.Issue(t, project, nearCopyTitle, map[string]any{"spec": apitest.DuplicateSpecAstrolabe})
				}
			}
			f.inEachRowSecurityState(t, []string{caller}, func(call limitedCreatorCall) {
				_, answer := call.created("a create like many issues", map[string]any{"title": nearCopyTitle, "spec": apitest.DuplicateSpecAstrolabe})
				suggestions := testserver.CreatedSuggestions(call.T, answer)
				elsewhere := slices.ContainsFunc(suggestions.Related, func(related displaymodel.WriteSuggestion) bool {
					return related.Owner.Title != nearCopyTitle || !strings.HasPrefix(related.Owner.Key, apitest.BrokerTestProject+"-")
				})
				if suggestions.Outcome != "found" || len(suggestions.Related) == 0 || elsewhere {
					call.Errorf("the create's advice: %+v, want related items, each a near copy in %s", suggestions, apitest.BrokerTestProject)
				}
			})
		})
	}
}

func TestARepeatedCreateAnswersALimitedMemberByWhatTheySeeNow(t *testing.T) {
	t.Parallel()
	f := newLimitedCreates(t, false)
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/issues"
		send := func(key string, body map[string]any) *httptest.ResponseRecorder {
			return apitest.KeyedRequest(t, f.Handler, http.MethodPost, path, body, limitedCreator, key)
		}
		created, refused := uuid.NewString(), uuid.NewString()
		issue := map[string]any{"project": apitest.BrokerTestProject, "title": "Ladders for " + version, "force": true}
		copied := map[string]any{"project": apitest.BrokerTestProject, "title": nearCopyTitle, "spec": apitest.DuplicateSpecAstrolabe}
		first, near := send(created, issue), send(refused, copied)
		apitest.RequireCreatedIssue(t, first)
		apitest.RequireDuplicateRefusal(t, near)
		apitest.RequireAnswerAgain(t, version+" the repeat of a create", first, send(created, issue))
		apitest.RequireAnswerAgain(t, version+" the repeat of a refused near copy", near, send(refused, copied))

		name := func(change func(tx pgx.Tx) error) { apitest.AccessWrite(t, f.Database, "change who BRK names", change) }
		by := model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}
		name(func(tx pgx.Tx) error {
			_, _, err := access.RemovePrincipal(t.Context(), tx, f.Deps.Events, apitest.BrokerTestProject, access.PrincipalPerson, limitedCreator, by)
			return err
		})
		before := f.stored(t)
		missing := send(uuid.NewString(), map[string]any{"project": apitest.MissingProject, "title": "Ladders", "force": true})
		for what, repeat := range map[string]*httptest.ResponseRecorder{"a create": send(created, issue), "a refused near copy": send(refused, copied)} {
			if repeat.Code >= http.StatusOK && repeat.Code < http.StatusMultipleChoices || strings.Contains(repeat.Body.String(), apitest.BrokerTestProject+"-") ||
				strings.Contains(repeat.Body.String(), nearCopyTitle) {
				t.Errorf("%s: with BRK unseen the repeat of %s answers %d %s", version, what, repeat.Code, repeat.Body)
			}
		}
		if repeat := send(created, issue); repeat.Code != missing.Code || repeat.Body.String() != missing.Body.String() {
			t.Errorf("%s: with BRK unseen the repeat of a create answers %d %s, want what a missing project answers, %d %s", version, repeat.Code, repeat.Body, missing.Code, missing.Body)
		}
		if after := f.stored(t); after != before {
			t.Errorf("%s: the repeats wrote rows: %s, before %s", version, after, before)
		}
		testserver.SeedMember(t, f.Database, f.Deps, limitedCreator, "restricted", apitest.BrokerTestProject)
	}
}

func TestAFullMembersCreateStillTakesPrioritiesAndAnyKnownAssignee(t *testing.T) {
	t.Parallel()
	f := newLimitedCreates(t, false)
	for _, version := range []string{"v1", "v2"} {
		send := func(fields map[string]any) *httptest.ResponseRecorder {
			body := map[string]any{"project": apitest.BrokerTestProject, "title": "Ropes", "force": true}
			maps.Copy(body, fields)
			return apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/"+version+"/issues", body, apitest.BrokerTestPerson)
		}
		issue := apitest.RequireCreatedIssue(t, send(map[string]any{"advances": []string{creatorsGoal}, "assignee": creatorsStranger, "parent": f.unseen}))
		if !slices.Equal(apitest.AdvanceEntries(issue.Advances), []string{creatorsGoal + " own"}) || issue.Assignee == nil || *issue.Assignee != creatorsStranger {
			t.Errorf("%s: a full member's create answers the priorities %v and the assignee %v", version, issue.Advances, issue.Assignee)
		}
		apitest.RequireRefused(t, send(map[string]any{"advances": []string{"unmade"}}), http.StatusBadRequest, apicode.AdvancesInput.Name())
	}
}
