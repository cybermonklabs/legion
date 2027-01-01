//go:build testhooks

package access_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	unreadGoal      = "goal-of-the-company"
	otherUnreadGoal = unreadGoal + "-next"
	becomesLimited  = "becomes-limited@example.com"
)

var (
	advancesRevisionTold  = regexp.MustCompile(`"advances_revision":\s*[1-9]`)
	noPriorityHeld        = regexp.MustCompile(`"advances":\s*\[\]`)
	onlyPrioritiesChanged = regexp.MustCompile(`"changed":\s*\["advances"\]`)
)

type issuesUnderAGoal struct {
	*testserver.PrivateProjectRig
	under, below, beside string
}

func newIssuesUnderAGoal(t *testing.T) issuesUnderAGoal {
	t.Helper()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{TestHooks: true})
	for _, goal := range []string{unreadGoal, otherUnreadGoal} {
		apitest.CreateTestPriority(t, rig.Handler, map[string]any{"id": goal, "title": "The title of " + goal}, apitest.BrokerTestPerson)
	}
	under := rig.Issue(t, apitest.BrokerTestProject, "Work under a goal", map[string]any{"advances": []string{unreadGoal}, "priority": 2})
	below := rig.Issue(t, apitest.BrokerTestProject, "Work below it", map[string]any{"parent": under})
	beside := rig.Issue(t, apitest.BrokerTestProject, "Work under no goal", nil)
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.AccessRestricted, "restricted", apitest.BrokerTestProject)
	return issuesUnderAGoal{rig, under, below, beside}
}

func (issues issuesUnderAGoal) send(t *testing.T, login, method, path string, body any) string {
	t.Helper()
	answer := apitest.DispatchRequest(t, issues.Handler, method, path, body, login)
	apitest.RequireTaken(t, method+" "+path+" as "+login, answer, http.StatusOK)
	return answer.Body.String()
}

func (issues issuesUnderAGoal) advanceTheOtherGoalToo(t *testing.T) {
	t.Helper()
	issues.send(t, apitest.BrokerTestPerson, http.MethodPatch, "/api/v2/issues/"+issues.under, map[string]any{"advances": []string{unreadGoal, otherUnreadGoal}})
}

func (issues issuesUnderAGoal) priorities(t *testing.T) (advances []string, revision int64) {
	t.Helper()
	held := apitest.DecodeAnswer[model.Issue](t, []byte(issues.send(t, apitest.BrokerTestPerson, http.MethodGet, "/api/v2/issues/"+issues.under, nil)))
	return apitest.AdvanceEntries(held.Advances), held.AdvancesRevision
}

func requirePriorityTold(t *testing.T, what, body string) {
	t.Helper()
	if !strings.Contains(body, unreadGoal) || !advancesRevisionTold.MatchString(body) {
		t.Fatalf("%s tells a full member no priority or no revision: %s", what, body)
	}
}

func requireNoPriorityTold(t *testing.T, what, body string) {
	t.Helper()
	if strings.Contains(body, unreadGoal) || advancesRevisionTold.MatchString(body) {
		t.Errorf("%s tells a limited member a priority or a revision: %s", what, body)
	}
}

func TestALimitedMemberReadsAnIssueWithoutItsPriorities(t *testing.T) {
	t.Parallel()
	issues := newIssuesUnderAGoal(t)
	for _, path := range []string{"/api/v1/issues/" + issues.under, "/api/v2/issues/" + issues.under, "/api/v2/issues?project=" + apitest.BrokerTestProject} {
		requirePriorityTold(t, "GET "+path, issues.send(t, apitest.BrokerTestPerson, http.MethodGet, path, nil))
		shown := issues.send(t, apitest.AccessRestricted, http.MethodGet, path, nil)
		requireNoPriorityTold(t, "GET "+path, shown)
		if !noPriorityHeld.MatchString(shown) || !strings.Contains(shown, `"priority":2`) {
			t.Errorf("GET %s: %s, want empty priorities beside the issue's own rank", path, shown)
		}
	}
}

func TestALimitedMembersListReadsEachIssueAsUnderNoPriority(t *testing.T) {
	t.Parallel()
	issues := newIssuesUnderAGoal(t)
	every := slices.Sorted(slices.Values([]string{issues.under, issues.below, issues.beside}))
	for _, row := range []struct {
		filter        string
		full, limited []string
	}{
		{"advances=" + unreadGoal, slices.Sorted(slices.Values([]string{issues.under, issues.below})), nil},
		{"advances=any", slices.Sorted(slices.Values([]string{issues.under, issues.below})), nil},
		{"advances=none", []string{issues.beside}, every},
		{"advances=none&advances=" + unreadGoal, every, every},
		{"advances=any&own=true", []string{issues.under}, nil},
		{"advances=none&own=true", nil, nil},
	} {
		for login, want := range map[string][]string{apitest.BrokerTestPerson: row.full, apitest.AccessRestricted: row.limited} {
			var listed []string
			for _, issue := range apitest.ListIssues(t, issues.Handler, "project="+apitest.BrokerTestProject+"&"+row.filter, login) {
				listed = append(listed, issue.Key)
			}
			if slices.Sort(listed); !slices.Equal(listed, want) {
				t.Errorf("%s lists %v to %s, want %v", row.filter, listed, login, want)
			}
		}
	}
}

func TestALimitedMembersEventsSayThatPrioritiesChangedAndNameNone(t *testing.T) {
	t.Parallel()
	issues := newIssuesUnderAGoal(t)
	issues.advanceTheOtherGoalToo(t)
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/issues/" + issues.under + "/events"
		requirePriorityTold(t, "GET "+path, issues.send(t, apitest.BrokerTestPerson, http.MethodGet, path, nil))
		shown := issues.send(t, apitest.AccessRestricted, http.MethodGet, path, nil)
		requireNoPriorityTold(t, "GET "+path, shown)
		if !onlyPrioritiesChanged.MatchString(shown) {
			t.Errorf("GET %s does not say that the priorities changed: %s", path, shown)
		}
	}
}

func TestALimitedMembersOpenSocketSaysThatPrioritiesChangedAndNamesNone(t *testing.T) {
	t.Parallel()
	issues := newIssuesUnderAGoal(t)
	testserver.SeedMember(t, issues.Database, issues.Deps, becomesLimited, "full", apitest.BrokerTestProject)
	server := httptest.NewServer(issues.Handler)
	testcleanup.Add(t, server.Close)
	sockets := map[string]eventSocket{}
	for _, login := range []string{apitest.BrokerTestPerson, becomesLimited} {
		socket := openEventSocket(t, &testserver.SightFixture{Rig: issues.BrokerTokenRig}, server, personReader(t, login))
		testserver.SubscribeEvents(t, socket.SocketClient, "events", nil)
		sockets[login] = socket
	}
	testserver.SeedMember(t, issues.Database, issues.Deps, becomesLimited, "restricted", "")
	issues.advanceTheOtherGoalToo(t)
	event := func(login string) string {
		return string(testserver.EventFeedEvent(t, sockets[login].SocketClient, "events").Event)
	}
	requirePriorityTold(t, "the live event", event(apitest.BrokerTestPerson))
	shown := event(becomesLimited)
	requireNoPriorityTold(t, "the live event", shown)
	if !onlyPrioritiesChanged.MatchString(shown) {
		t.Errorf("the live event does not say that the priorities changed: %s", shown)
	}
}

func TestAKeptAnswerTellsNoPriorityToAMemberWhoBecameLimited(t *testing.T) {
	t.Parallel()
	issues := newIssuesUnderAGoal(t)
	testserver.SeedMember(t, issues.Database, issues.Deps, becomesLimited, "full", apitest.BrokerTestProject)
	writes := []struct {
		name, method, path string
		body               map[string]any
		refusal            apicode.Code
	}{
		{"a write", http.MethodPatch, "", map[string]any{"title": "Work with a kept answer"}, apicode.Code{}},
		{"a change of status", http.MethodPost, "/status-change", map[string]any{"status": "in_progress"}, apicode.Code{}},
		{"a write of another revision", http.MethodPatch, "", map[string]any{"advances": []string{}, "advances_revision": 99}, apicode.AdvancesRevision},
		{"a write of a priority that nobody made", http.MethodPatch, "", map[string]any{"advances": []string{unreadGoal, unreadGoal + "-unmade"}}, apicode.AdvancesInput},
	}
	type keptWrite struct {
		what, method, path, key string
		body                    map[string]any
		refusal                 apicode.Code
		first                   *httptest.ResponseRecorder
	}
	var kept []keptWrite
	send := func(write keptWrite) *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, issues.Handler, write.method, write.path, write.body, becomesLimited, write.key)
	}
	for _, version := range []string{"v1", "v2"} {
		for _, each := range writes {
			write := keptWrite{version + " " + each.name, each.method, "/api/" + version + "/issues/" + issues.under + each.path, uuid.NewString(), each.body, each.refusal, nil}
			if each.path != "" && version == "v2" {
				write.method, write.path, write.body = http.MethodPut, "/api/v2/issues/"+issues.under+"/state", map[string]any{"state": "testing"}
			}
			write.first = send(write)
			if refused := write.first.Code >= http.StatusBadRequest; refused == write.refusal.IsZero() {
				t.Fatalf("%s: %d %s, want the refusal %q", write.what, write.first.Code, write.first.Body, write.refusal.Name())
			}
			if write.refusal.IsZero() {
				requirePriorityTold(t, write.what, write.first.Body.String())
			} else if code, words := testserver.RefusalOf(t, write.first); code != write.refusal.Name() || words == wordsOfAnyKeptRefusal {
				t.Fatalf("%s is refused with %s %q, want %s and its reason", write.what, code, words, write.refusal.Name())
			}
			kept = append(kept, write)
		}
	}
	testserver.SeedMember(t, issues.Database, issues.Deps, becomesLimited, "restricted", "")
	for _, write := range kept {
		again := send(write)
		if again.Code != write.first.Code {
			t.Errorf("the repeat of %s: %d %s, want the kept %d", write.what, again.Code, again.Body, write.first.Code)
			continue
		}
		requireNoPriorityTold(t, "the repeat of "+write.what, again.Body.String())
		if write.refusal.IsZero() {
			if !strings.Contains(again.Body.String(), issues.under) {
				t.Errorf("the repeat of %s lacks its issue: %s", write.what, again.Body)
			}
		} else if code, words := testserver.RefusalOf(t, again); code != write.refusal.Name() || words != wordsOfAnyKeptRefusal {
			t.Errorf("the repeat of %s is refused with %s %q, want %s without its reason", write.what, code, words, write.refusal.Name())
		}
	}
}

func TestALimitedMembersWriteLeavesThePrioritiesAsTheyAre(t *testing.T) {
	t.Parallel()
	issues := newIssuesUnderAGoal(t)
	advances, revision := issues.priorities(t)
	if !slices.Equal(advances, []string{unreadGoal + " own"}) || revision == 0 {
		t.Fatalf("the issue starts under %v at revision %d, want %s", advances, revision, unreadGoal)
	}
	for _, version := range []string{"v1", "v2"} {
		for name, body := range map[string]map[string]any{
			"what it read":                    {"title": "Renamed through " + version, "advances": []string{}, "advances_revision": 0},
			"none, at no revision":            {"advances": []string{}},
			"another priority":                {"advances": []string{otherUnreadGoal}, "advances_revision": revision},
			"a priority that nobody made":     {"advances": []string{unreadGoal + "-unmade"}},
			"a revision that the issue lacks": {"advances": []string{unreadGoal}, "advances_revision": revision + 1},
		} {
			requireNoPriorityTold(t, version+" write of "+name, issues.send(t, apitest.AccessRestricted, http.MethodPatch, "/api/"+version+"/issues/"+issues.under, body))
			if after, at := issues.priorities(t); !slices.Equal(after, advances) || at != revision {
				t.Errorf("the %s write of %s leaves the priorities %v at revision %d, want %v at %d", version, name, after, at, advances, revision)
			}
		}
	}
	for _, fields := range []map[string]any{{"labels": []string{"ferry"}}, {"status": "done"}} {
		issues.send(t, apitest.BrokerTestPerson, http.MethodPatch, "/api/v2/issues/"+issues.beside, fields)
	}
	for _, body := range []map[string]any{
		{"components": map[string]any{"mode": "none", "reason": "It changes no component."}, "advances": []string{}},
		{"labels": []string{}, "advances": []string{}, "advances_revision": 0},
	} {
		refused := apitest.DispatchRequest(t, issues.Handler, http.MethodPatch, "/api/v2/issues/"+issues.beside, body, apitest.BrokerTestPerson)
		apitest.RequireRefused(t, refused, http.StatusConflict, apicode.IssueClosed.Name())
		issues.send(t, apitest.AccessRestricted, http.MethodPatch, "/api/v2/issues/"+issues.beside, body)
	}
}

func TestALimitedMembersNewIssueHasNoPriorityOfItsOwn(t *testing.T) {
	t.Parallel()
	issues := newIssuesUnderAGoal(t)
	for name, goal := range map[string]string{"a priority": otherUnreadGoal, "a priority that nobody made": unreadGoal + "-unmade"} {
		for where, want := range map[string][]string{"": {}, issues.under: {unreadGoal + " inherited"}} {
			body := map[string]any{"project": apitest.BrokerTestProject, "title": "New work", "force": true, "advances": []string{goal}}
			if where != "" {
				body["parent"] = where
			}
			answer := apitest.DispatchRequest(t, issues.Handler, http.MethodPost, "/api/v2/issues", body, apitest.AccessRestricted)
			created := apitest.CreatedIssue(t, "create naming "+name, answer)
			requireNoPriorityTold(t, "the create that names "+name, answer.Body.String())
			held := apitest.DecodeAnswer[model.Issue](t, []byte(issues.send(t, apitest.BrokerTestPerson, http.MethodGet, "/api/v2/issues/"+created.Key, nil)))
			if after := apitest.AdvanceEntries(held.Advances); !slices.Equal(after, want) || held.AdvancesRevision != 0 {
				t.Errorf("the create below %q that names %s leaves the priorities %v at revision %d, want %v at 0", where, name, after, held.AdvancesRevision, want)
			}
		}
	}
}

func TestALimitedMembersStatusChangeTellsNoPriority(t *testing.T) {
	t.Parallel()
	issues := newIssuesUnderAGoal(t)
	path := "/api/v1/issues/" + issues.under + "/status-change"
	change := func(dry bool) map[string]any {
		return map[string]any{"status": "in_progress", "include_children": true, "dry_run": dry}
	}
	requirePriorityTold(t, "the plan of the change", issues.send(t, apitest.BrokerTestPerson, http.MethodPost, path, change(true)))
	for _, dry := range []bool{true, false} {
		what := fmt.Sprintf("the change with dry_run %t", dry)
		shown := issues.send(t, apitest.AccessRestricted, http.MethodPost, path, change(dry))
		requireNoPriorityTold(t, what, shown)
		if !strings.Contains(shown, issues.below) {
			t.Errorf("%s leaves out the child %s: %s", what, issues.below, shown)
		}
	}
}
