//go:build testhooks

package issues_test

import (
	"net/http"
	"regexp"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type servedPlanNeed struct {
	Issue     string `json:"issue"`
	Task      string `json:"task"`
	Reference string `json:"reference"`
}

type servedBlockerDependent struct {
	Key       string `json:"key"`
	LinkedAt  string `json:"linked_at"`
	Via       string `json:"via"`
	Task      string `json:"task"`
	Reference string `json:"reference"`
}

type servedIssuePlanNeeds struct {
	Blocks       []string          `json:"blocks"`
	PlanNeeds    *[]servedPlanNeed `json:"plan_needs"`
	PlanNeededBy *[]servedPlanNeed `json:"plan_needed_by"`
	Children     []struct {
		Key       string           `json:"key"`
		PlanNeeds []servedPlanNeed `json:"plan_needs"`
	} `json:"children"`
	BlockerEvidence *struct {
		Dependents []servedBlockerDependent `json:"dependents"`
	} `json:"blocker_evidence"`
}

func storedQualifiedNeed(t *testing.T, tour *testserver.RouteTour) (waiter, target testserver.DependencyPlanIssue, need servedPlanNeed) {
	t.Helper()
	target = testserver.NewDependencyPlanIssue(t, tour, "work")
	waiter = testserver.NewDependencyPlanIssue(t, tour, "work")
	restore := pmdoc.CreateStagedForTest()
	t.Cleanup(restore)
	apitest.WantStatus(t, "select the waiter's plan holding the qualified need", tour.Serve(waiter.Selection(t, uuid.NewString(), 2,
		apitest.GraphTask("work", target.Need("work")))), http.StatusOK)
	restore()
	plan, err := workflowstore.NewestPlan(t.Context(), tour.Database.Pool, waiter.Issue.Key)
	if err != nil || plan == nil {
		t.Fatalf("read the selected plan of %s: %+v, %v", waiter.Issue.Key, plan, err)
	}
	for _, task := range plan.Tasks {
		for _, held := range task.QualifiedNeeds {
			if held.Issue == target.Issue.Key {
				return waiter, target, servedPlanNeed{Issue: target.Issue.Key, Task: task.TaskKey(), Reference: held.Reference}
			}
		}
	}
	t.Fatalf("the selected plan of %s holds no qualified need into %s: %+v", waiter.Issue.Key, target.Issue.Key, plan.Tasks)
	return waiter, target, servedPlanNeed{}
}

func readPlanNeeds(t *testing.T, tour *testserver.RouteTour, target, login string) servedIssuePlanNeeds {
	t.Helper()
	return apitest.DecodeBody[servedIssuePlanNeeds](t, apitest.WantStatus(t, "GET "+target+" as "+login,
		apitest.DispatchRequest(t, tour.Handler, http.MethodGet, target, nil, login), http.StatusOK))
}

func wantPlanNeeds(t *testing.T, what string, got *[]servedPlanNeed, want ...servedPlanNeed) {
	t.Helper()
	if want == nil {
		want = []servedPlanNeed{}
	}
	if got == nil || !slices.Equal(*got, want) {
		t.Fatalf("%s = %+v, want %+v", what, got, want)
	}
}

func planNeedDependents(evidence servedIssuePlanNeeds) []servedBlockerDependent {
	if evidence.BlockerEvidence == nil {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(evidence.BlockerEvidence.Dependents), func(dependent servedBlockerDependent) bool {
		return dependent.Via != "plan_needs"
	})
}

func readPlanNeedsBody(t *testing.T, tour *testserver.RouteTour, target, login string) (servedIssuePlanNeeds, string) {
	t.Helper()
	response := apitest.WantStatus(t, "GET "+target+" as "+login,
		apitest.DispatchRequest(t, tour.Handler, http.MethodGet, target, nil, login), http.StatusOK)
	return apitest.DecodeBody[servedIssuePlanNeeds](t, response), response.Body.String()
}

func namesIssue(body, key string) bool {
	return regexp.MustCompile(`(^|[^A-Za-z0-9])` + regexp.QuoteMeta(key) + `([^0-9]|$)`).MatchString(body)
}

func requireNoPlanNeedMembers(t *testing.T, what string, read map[string]any) {
	t.Helper()
	for _, key := range []string{"plan_needs", "plan_needed_by"} {
		if value, present := read[key]; present {
			t.Errorf("%s carries %s %v, a member the v1 issue answer does not have", what, key, value)
		}
	}
	children, _ := read["children"].([]any)
	for index, row := range children {
		if child, isObject := row.(map[string]any); isObject {
			if value, present := child["plan_needs"]; present {
				t.Errorf("%s: child %d carries plan_needs %v, a member the v1 issue answer does not have", what, index, value)
			}
		}
	}
}

func readV1Issue(t *testing.T, tour *testserver.RouteTour, target, login string) map[string]any {
	t.Helper()
	read, _ := readV1IssueBody(t, tour, target, login)
	return read
}

func readV1IssueBody(t *testing.T, tour *testserver.RouteTour, target, login string) (map[string]any, string) {
	t.Helper()
	response := apitest.WantStatus(t, "GET "+target+" as "+login,
		apitest.DispatchRequest(t, tour.Handler, http.MethodGet, target, nil, login), http.StatusOK)
	return apitest.DecodeBody[map[string]any](t, response), response.Body.String()
}

func requireSoleChild(t *testing.T, what string, read map[string]any, key string) {
	t.Helper()
	rows, _ := read["children"].([]any)
	var child map[string]any
	if len(rows) == 1 {
		child, _ = rows[0].(map[string]any)
	}
	if child["key"] != key {
		t.Fatalf("%s: children = %+v, want sole child %s", what, read["children"], key)
	}
}

// The v1 issue answer carries no plan need, now or at a cut, and its Dispatch-As-Of-Absent header
// names none: the needs are the v2 read's, which names them for the same issues first, so their
// absence from v1 is not an absence of needs.
func TestTheV1IssueReadCarriesNoPlanNeedsNowOrAtACut(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	tour := testserver.NewRouteTour(t)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	waiter, _, outgoing := storedQualifiedNeed(t, tour)
	private := testserver.NewDependencyPlanIssue(t, tour, "private-work")
	reference := waiter.Need("work")
	apitest.WantStatus(t, "select the private issue's plan", tour.Serve(private.Selection(t, uuid.NewString(), 2,
		apitest.GraphTask("private-work", reference))), http.StatusOK)
	plan, err := workflowstore.NewestPlan(t.Context(), tour.Database.Pool, private.Issue.Key)
	if err != nil || plan == nil || len(plan.Tasks) != 1 {
		t.Fatalf("read the private issue's selected task: %+v, %v", plan, err)
	}
	incoming := servedPlanNeed{Issue: private.Issue.Key, Task: plan.Tasks[0].TaskKey(), Reference: reference}
	testserver.MakeDependencyNoticeProjectPrivate(t, tour, core.LegionProjectOfForTest(private.Issue.Key))

	parent := tour.Issue(t)
	apitest.WantStatus(t, "attach the waiter to its parent", waiter.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
		map[string]string{"parent": parent.Key}), http.StatusOK)
	apitest.WantStatus(t, "the public reader cannot open the private waiter", private.Call(t, http.MethodGet, "", testserver.TourPerson("bob"), nil),
		http.StatusNotFound)
	v2 := "/api/v2/issues/" + waiter.Issue.Key + "?exclude=artifacts&include="
	wantPlanNeeds(t, "the owner's v2 outgoing needs", readPlanNeeds(t, tour, v2+"plan_needs", "alice").PlanNeeds, outgoing)
	wantPlanNeeds(t, "the owner's v2 incoming needs", readPlanNeeds(t, tour, v2+"blocks", "alice").PlanNeededBy, incoming)
	publicOutgoing, outgoingBody := readPlanNeedsBody(t, tour, v2+"plan_needs", "bob")
	wantPlanNeeds(t, "the public reader's v2 outgoing needs", publicOutgoing.PlanNeeds, outgoing)
	publicIncoming, incomingBody := readPlanNeedsBody(t, tour, v2+"blocks", "bob")
	wantPlanNeeds(t, "the public reader's v2 incoming needs", publicIncoming.PlanNeededBy)
	for _, body := range []string{outgoingBody, incomingBody} {
		if namesIssue(body, private.Issue.Key) {
			t.Fatalf("the public v2 read identifies the private waiter: %s", body)
		}
	}
	children := readPlanNeeds(t, tour, "/api/v2/issues/"+parent.Key+"?exclude=artifacts&include=children", "alice").Children
	if len(children) != 1 || children[0].Key != waiter.Issue.Key || !slices.Equal(children[0].PlanNeeds, []servedPlanNeed{outgoing}) {
		t.Fatalf("v2 children = %+v, want %s with plan_needs [%+v]", children, waiter.Issue.Key, outgoing)
	}

	path, parentPath := "/api/v1/issues/"+waiter.Issue.Key, "/api/v1/issues/"+parent.Key
	requireNoPlanNeedMembers(t, "GET "+path+" as alice", readV1Issue(t, tour, path, "alice"))
	bob, body := readV1IssueBody(t, tour, path, "bob")
	requireNoPlanNeedMembers(t, "GET "+path+" as bob", bob)
	if namesIssue(body, private.Issue.Key) {
		t.Fatalf("the public current read identifies the private waiter: %s", body)
	}
	for _, login := range []string{"alice", "bob"} {
		present := readV1Issue(t, tour, parentPath, login)
		requireNoPlanNeedMembers(t, "GET "+parentPath+" as "+login, present)
		requireSoleChild(t, "GET "+parentPath+" as "+login, present, waiter.Issue.Key)
	}

	cut := apitest.DatabaseCut(t, tour.Database)
	readAtCut := func(path, login string) (map[string]any, []string) {
		t.Helper()
		response := apitest.WantStatus(t, "read the issue at the cut as "+login,
			apitest.DispatchRequest(t, tour.Handler, http.MethodGet, testserver.WithAsOf(t, path, cut), nil, login), http.StatusOK)
		if got := response.Header().Get(contracts.DispatchAsOfHeader); got != cut.String() {
			t.Fatalf("read as %s, cut = %q, want %s", login, got, cut)
		}
		if login == "bob" && namesIssue(response.Body.String(), private.Issue.Key) {
			t.Fatalf("the public historical read identifies the private waiter: %s", response.Body)
		}
		return apitest.DecodeBody[map[string]any](t, response), apitest.AbsentPointers(response.Header().Get(contracts.DispatchAsOfAbsentHeader))
	}
	for _, login := range []string{"alice", "bob"} {
		for _, target := range []string{path, parentPath} {
			past, absent := readAtCut(target, login)
			requireNoPlanNeedMembers(t, "GET "+target+" at the cut as "+login, past)
			for _, pointer := range []string{"/plan_needs", "/plan_needed_by", "/children/0/plan_needs"} {
				if apitest.NamedAbsent(absent, pointer) {
					t.Errorf("GET %s at the cut as %s names %s absent in %v, a member the v1 issue answer does not have", target, login, pointer, absent)
				}
			}
			if target == parentPath {
				requireSoleChild(t, "GET "+target+" at the cut as "+login, past, waiter.Issue.Key)
			}
		}
	}
}

func TestIssueReadsLeaveOutABlockedIssueTheReaderCannotSee(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	blocker, visible, hidden := testserver.NewDependencyPlanIssue(t, tour, "work"), testserver.NewDependencyPlanIssue(t, tour, "work"), testserver.NewDependencyPlanIssue(t, tour, "work")
	for _, waiter := range []testserver.DependencyPlanIssue{visible, hidden} {
		apitest.WantStatus(t, "block "+waiter.Issue.Key, waiter.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
			map[string][]string{"blocked_by": {blocker.Issue.Key}}), http.StatusOK)
	}
	testserver.MakeDependencyNoticeProjectPrivate(t, tour, core.LegionProjectOfForTest(hidden.Issue.Key))
	v1, v2 := "/api/v1/issues/"+blocker.Issue.Key, "/api/v2/issues/"+blocker.Issue.Key
	for _, path := range []string{v1, testserver.WithAsOf(t, v1, apitest.DatabaseCut(t, tour.Database)), v2 + "?include=blocks", v2 + "?include=blocker_evidence"} {
		for login, want := range map[string][]string{"alice": {visible.Issue.Key, hidden.Issue.Key}, "bob": {visible.Issue.Key}} {
			read, body := readPlanNeedsBody(t, tour, path, login)
			got := read.Blocks
			if read.BlockerEvidence != nil {
				for _, dependent := range read.BlockerEvidence.Dependents {
					got = append(got, dependent.Key)
				}
			}
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("GET %s as %s lists the waiting issues %v, want %v", path, login, got, want)
			}
			if login == "bob" && namesIssue(body, hidden.Issue.Key) {
				t.Errorf("GET %s as bob, who cannot see %s, names it: %s", path, hidden.Issue.Key, body)
			}
		}
	}
}

// A build that serves while qualified-reference creation is off still reads every stored qualified
// plan need: each v2 issue read that names issue links names the need beside them, on the waiter and
// on the target, and hides it from a caller who cannot see the issue at its far end, as it hides that
// issue. The v1 issue reads carry none of them.
//
//nolint:paralleltest // The fixture installs and removes a process-wide document writer schema.
func TestIssueReadsNameStoredQualifiedPlanNeeds(t *testing.T) {
	tour := testserver.NewRouteTour(t)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	waiter, target, need := storedQualifiedNeed(t, tour)
	neededBy := servedPlanNeed{Issue: waiter.Issue.Key, Task: need.Task, Reference: need.Reference}
	parent := tour.Issue(t)
	apitest.WantStatus(t, "attach the waiter to a parent", waiter.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
		map[string]string{"parent": parent.Key}), http.StatusOK)

	t.Run("the v1 issue GETs carry none of the members", func(t *testing.T) {
		for _, key := range []string{waiter.Issue.Key, target.Issue.Key, parent.Key} {
			path := "/api/v1/issues/" + key
			read := readV1Issue(t, tour, path, "alice")
			requireNoPlanNeedMembers(t, "GET "+path, read)
			if key == parent.Key {
				requireSoleChild(t, "GET "+path, read, waiter.Issue.Key)
			}
		}
	})
	t.Run("include=plan_needs on the waiter lists the plan need", func(t *testing.T) {
		read := readPlanNeeds(t, tour, "/api/v2/issues/"+waiter.Issue.Key+"?exclude=artifacts&include=plan_needs", "alice")
		wantPlanNeeds(t, "GET /api/v2/issues/"+waiter.Issue.Key+"?include=plan_needs plan_needs", read.PlanNeeds, need)
	})
	t.Run("include=blocks on the target lists the waiter", func(t *testing.T) {
		read := readPlanNeeds(t, tour, "/api/v2/issues/"+target.Issue.Key+"?exclude=artifacts&include=blocks", "alice")
		wantPlanNeeds(t, "GET /api/v2/issues/"+target.Issue.Key+"?include=blocks plan_needed_by", read.PlanNeededBy, neededBy)
	})
	t.Run("include=children on the parent lists its child's plan need", func(t *testing.T) {
		path := "/api/v2/issues/" + parent.Key + "?exclude=artifacts&include=children"
		read := readPlanNeeds(t, tour, path, "alice")
		if len(read.Children) != 1 || read.Children[0].Key != waiter.Issue.Key || !slices.Equal(read.Children[0].PlanNeeds, []servedPlanNeed{need}) {
			t.Fatalf("GET %s children = %+v, want %s with plan_needs [%+v]", path, read.Children, waiter.Issue.Key, need)
		}
	})
	t.Run("blocker_evidence dependents on the target names the waiter", func(t *testing.T) {
		read := readPlanNeeds(t, tour, "/api/v2/issues/"+target.Issue.Key+"?exclude=artifacts&include=blocker_evidence", "alice")
		dependents := planNeedDependents(read)
		if len(dependents) != 1 || dependents[0].Key != waiter.Issue.Key || dependents[0].Task != need.Task ||
			dependents[0].Reference != need.Reference || dependents[0].LinkedAt == "" {
			t.Fatalf("blocker_evidence of %s = %+v, want one dependent %s via plan_needs, task %s, reference %s, with linked_at",
				target.Issue.Key, read.BlockerEvidence, waiter.Issue.Key, need.Task, need.Reference)
		}
	})
	t.Run("a caller who cannot see the target is not told of it", func(t *testing.T) {
		waiter, target, need := storedQualifiedNeed(t, tour)
		testserver.MakeDependencyNoticeProjectPrivate(t, tour, core.LegionProjectOfForTest(target.Issue.Key))
		v1 := "/api/v1/issues/" + waiter.Issue.Key
		for _, login := range []string{"alice", "bob"} {
			requireNoPlanNeedMembers(t, "GET "+v1+" as "+login, readV1Issue(t, tour, v1, login))
		}
		path := "/api/v2/issues/" + waiter.Issue.Key + "?exclude=artifacts&include=plan_needs"
		wantPlanNeeds(t, "GET "+path+" plan_needs as alice, who sees "+target.Issue.Key, readPlanNeeds(t, tour, path, "alice").PlanNeeds, need)
		wantPlanNeeds(t, "GET "+path+" plan_needs as bob, who cannot see "+target.Issue.Key, readPlanNeeds(t, tour, path, "bob").PlanNeeds)
	})
	t.Run("a caller who cannot see the waiter is not told of it", func(t *testing.T) {
		waiter, target, need := storedQualifiedNeed(t, tour)
		neededBy := servedPlanNeed{Issue: waiter.Issue.Key, Task: need.Task, Reference: need.Reference}
		testserver.MakeDependencyNoticeProjectPrivate(t, tour, core.LegionProjectOfForTest(waiter.Issue.Key))
		v1 := "/api/v1/issues/" + target.Issue.Key
		for _, login := range []string{"alice", "bob"} {
			requireNoPlanNeedMembers(t, "GET "+v1+" as "+login, readV1Issue(t, tour, v1, login))
		}
		path := "/api/v2/issues/" + target.Issue.Key + "?exclude=artifacts&include=blocks"
		wantPlanNeeds(t, "GET "+path+" plan_needed_by as alice, who sees "+waiter.Issue.Key, readPlanNeeds(t, tour, path, "alice").PlanNeededBy, neededBy)
		wantPlanNeeds(t, "GET "+path+" plan_needed_by as bob, who cannot see "+waiter.Issue.Key, readPlanNeeds(t, tour, path, "bob").PlanNeededBy)
		evidence := "/api/v2/issues/" + target.Issue.Key + "?exclude=artifacts&include=blocker_evidence"
		if seen := planNeedDependents(readPlanNeeds(t, tour, evidence, "alice")); len(seen) != 1 || seen[0].Key != waiter.Issue.Key {
			t.Fatalf("GET %s as alice, who sees %s: plan-need dependents %+v, want %s", evidence, waiter.Issue.Key, seen, waiter.Issue.Key)
		}
		if hidden := planNeedDependents(readPlanNeeds(t, tour, evidence, "bob")); len(hidden) != 0 {
			t.Fatalf("GET %s as bob, who cannot see %s: plan-need dependents %+v, want none", evidence, waiter.Issue.Key, hidden)
		}
	})
	t.Run("hidden viewer gets no plan need (waiter side)", func(t *testing.T) {
		waiter, target, _ := storedQualifiedNeed(t, tour)
		hidden := target.Issue.Key
		testserver.MakeDependencyNoticeProjectPrivate(t, tour, core.LegionProjectOfForTest(hidden))
		v1 := "/api/v1/issues/" + waiter.Issue.Key
		requireNoPlanNeedMembers(t, "GET "+v1+" as bob, who cannot see "+hidden, readV1Issue(t, tour, v1, "bob"))
		v2 := "/api/v2/issues/" + waiter.Issue.Key + "?exclude=artifacts&include=plan_needs"
		read, body := readPlanNeedsBody(t, tour, v2, "bob")
		wantPlanNeeds(t, "GET "+v2+" plan_needs as bob, who cannot see "+hidden, read.PlanNeeds)
		if namesIssue(body, hidden) {
			t.Fatalf("GET %s as bob, who cannot see %s, names it: %s", v2, hidden, body)
		}
	})
	t.Run("hidden viewer gets no plan_needed_by (target side)", func(t *testing.T) {
		waiter, target, _ := storedQualifiedNeed(t, tour)
		hidden := waiter.Issue.Key
		testserver.MakeDependencyNoticeProjectPrivate(t, tour, core.LegionProjectOfForTest(hidden))
		v1 := "/api/v1/issues/" + target.Issue.Key
		requireNoPlanNeedMembers(t, "GET "+v1+" as bob, who cannot see "+hidden, readV1Issue(t, tour, v1, "bob"))
		v2 := "/api/v2/issues/" + target.Issue.Key + "?exclude=artifacts&include=blocks"
		read, body := readPlanNeedsBody(t, tour, v2, "bob")
		wantPlanNeeds(t, "GET "+v2+" plan_needed_by as bob, who cannot see "+hidden, read.PlanNeededBy)
		if namesIssue(body, hidden) {
			t.Fatalf("GET %s as bob, who cannot see %s, names it: %s", v2, hidden, body)
		}
	})
	t.Run("hidden viewer gets no child plan need (parent side)", func(t *testing.T) {
		waiter, target, _ := storedQualifiedNeed(t, tour)
		parent := tour.Issue(t)
		apitest.WantStatus(t, "attach the waiter to a parent", waiter.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
			map[string]string{"parent": parent.Key}), http.StatusOK)
		hidden := target.Issue.Key
		testserver.MakeDependencyNoticeProjectPrivate(t, tour, core.LegionProjectOfForTest(hidden))
		v1 := "/api/v1/issues/" + parent.Key
		viaV1 := readV1Issue(t, tour, v1, "bob")
		requireNoPlanNeedMembers(t, "GET "+v1+" as bob, who cannot see "+hidden, viaV1)
		requireSoleChild(t, "GET "+v1+" as bob, who cannot see "+hidden, viaV1, waiter.Issue.Key)
		v2 := "/api/v2/issues/" + parent.Key + "?exclude=artifacts&include=children"
		read, body := readPlanNeedsBody(t, tour, v2, "bob")
		if len(read.Children) != 1 || read.Children[0].Key != waiter.Issue.Key || len(read.Children[0].PlanNeeds) != 0 {
			t.Fatalf("GET %s as bob, who cannot see %s: children = %+v, want %s with no plan_needs", v2, hidden, read.Children, waiter.Issue.Key)
		}
		if namesIssue(body, hidden) {
			t.Fatalf("GET %s as bob, who cannot see %s, names it: %s", v2, hidden, body)
		}
	})
	t.Run("seeing viewer gets the full edge", func(t *testing.T) {
		waiter, target, need := storedQualifiedNeed(t, tour)
		neededBy := servedPlanNeed{Issue: waiter.Issue.Key, Task: need.Task, Reference: need.Reference}
		parent := tour.Issue(t)
		apitest.WantStatus(t, "attach the waiter to a parent", waiter.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
			map[string]string{"parent": parent.Key}), http.StatusOK)
		testserver.MakeDependencyNoticeProjectPrivate(t, tour, core.LegionProjectOfForTest(target.Issue.Key))
		testserver.MakeDependencyNoticeProjectPrivate(t, tour, core.LegionProjectOfForTest(waiter.Issue.Key))
		for _, key := range []string{waiter.Issue.Key, target.Issue.Key, parent.Key} {
			v1 := "/api/v1/issues/" + key
			read := readV1Issue(t, tour, v1, "alice")
			requireNoPlanNeedMembers(t, "GET "+v1+" as alice", read)
			if key == parent.Key {
				requireSoleChild(t, "GET "+v1+" as alice", read, waiter.Issue.Key)
			}
		}
		v2 := "/api/v2/issues/" + waiter.Issue.Key + "?exclude=artifacts&include=plan_needs"
		read, body := readPlanNeedsBody(t, tour, v2, "alice")
		wantPlanNeeds(t, "GET "+v2+" plan_needs as alice, who sees "+target.Issue.Key, read.PlanNeeds, need)
		if !namesIssue(body, target.Issue.Key) {
			t.Fatalf("GET %s as alice, who sees %s, does not name it: %s", v2, target.Issue.Key, body)
		}
		v2 = "/api/v2/issues/" + target.Issue.Key + "?exclude=artifacts&include=blocks"
		read, body = readPlanNeedsBody(t, tour, v2, "alice")
		wantPlanNeeds(t, "GET "+v2+" plan_needed_by as alice, who sees "+waiter.Issue.Key, read.PlanNeededBy, neededBy)
		if !namesIssue(body, waiter.Issue.Key) {
			t.Fatalf("GET %s as alice, who sees %s, does not name it: %s", v2, waiter.Issue.Key, body)
		}
		path := "/api/v2/issues/" + parent.Key + "?exclude=artifacts&include=children"
		parentRead, parentBody := readPlanNeedsBody(t, tour, path, "alice")
		if len(parentRead.Children) != 1 || parentRead.Children[0].Key != waiter.Issue.Key ||
			!slices.Equal(parentRead.Children[0].PlanNeeds, []servedPlanNeed{need}) {
			t.Fatalf("GET %s as alice, who sees %s: children = %+v, want %s with plan_needs [%+v]",
				path, target.Issue.Key, parentRead.Children, waiter.Issue.Key, need)
		}
		if !namesIssue(parentBody, target.Issue.Key) {
			t.Fatalf("GET %s as alice, who sees %s, does not name it: %s", path, target.Issue.Key, parentBody)
		}
	})
	t.Run("blocker_evidence hidden viewer gets no plan-need dependent", func(t *testing.T) {
		waiter, target, _ := storedQualifiedNeed(t, tour)
		hidden := waiter.Issue.Key
		testserver.MakeDependencyNoticeProjectPrivate(t, tour, core.LegionProjectOfForTest(hidden))
		path := "/api/v2/issues/" + target.Issue.Key + "?exclude=artifacts&include=blocker_evidence"
		read, body := readPlanNeedsBody(t, tour, path, "bob")
		if read.BlockerEvidence == nil || len(read.BlockerEvidence.Dependents) != 0 {
			t.Fatalf("GET %s as bob, who cannot see %s: blocker_evidence = %+v, want no dependent", path, hidden, read.BlockerEvidence)
		}
		if namesIssue(body, hidden) {
			t.Fatalf("GET %s as bob, who cannot see %s, names it: %s", path, hidden, body)
		}
	})
	t.Run("blocker_evidence seeing viewer gets it", func(t *testing.T) {
		waiter, target, need := storedQualifiedNeed(t, tour)
		testserver.MakeDependencyNoticeProjectPrivate(t, tour, core.LegionProjectOfForTest(waiter.Issue.Key))
		path := "/api/v2/issues/" + target.Issue.Key + "?exclude=artifacts&include=blocker_evidence"
		read, body := readPlanNeedsBody(t, tour, path, "alice")
		if read.BlockerEvidence == nil || len(read.BlockerEvidence.Dependents) != 1 {
			t.Fatalf("GET %s as alice, who sees %s: blocker_evidence = %+v, want one dependent", path, waiter.Issue.Key, read.BlockerEvidence)
		}
		if got := read.BlockerEvidence.Dependents[0]; got.Key != waiter.Issue.Key || got.Via != "plan_needs" || got.Task != need.Task ||
			got.Reference != need.Reference || got.LinkedAt == "" {
			t.Fatalf("GET %s as alice: dependent %+v, want %s via plan_needs, task %s, reference %s, with linked_at",
				path, got, waiter.Issue.Key, need.Task, need.Reference)
		}
		if !namesIssue(body, waiter.Issue.Key) {
			t.Fatalf("GET %s as alice, who sees %s, does not name it: %s", path, waiter.Issue.Key, body)
		}
	})
	t.Run("the reverse reads keep a visible direct issue need", func(t *testing.T) {
		waiter, target, original := storedQualifiedNeed(t, tour)
		reference := "dispatch://" + target.Issue.Key
		restore := pmdoc.CreateStagedForTest()
		t.Cleanup(restore)
		apitest.WantStatus(t, "select the waiter's plan with a direct issue need", tour.Serve(waiter.Selection(t, uuid.NewString(), 3,
			apitest.GraphTask("work", reference))), http.StatusOK)
		restore()
		testserver.MakeDependencyNoticeProjectPrivate(t, tour, core.LegionProjectOfForTest(waiter.Issue.Key))
		v1 := "/api/v1/issues/" + target.Issue.Key
		v2 := "/api/v2/issues/" + target.Issue.Key + "?exclude=artifacts&include="
		want := servedPlanNeed{Issue: waiter.Issue.Key, Task: original.Task, Reference: reference}
		requireNoPlanNeedMembers(t, "GET "+v1+" as alice", readV1Issue(t, tour, v1, "alice"))
		limitedV1, limitedV1Body := readV1IssueBody(t, tour, v1, "bob")
		requireNoPlanNeedMembers(t, "GET "+v1+" as bob", limitedV1)
		if namesIssue(limitedV1Body, waiter.Issue.Key) {
			t.Errorf("GET %s as bob names the private waiter %s: %s", v1, waiter.Issue.Key, limitedV1Body)
		}
		blocks := v2 + "blocks"
		wantPlanNeeds(t, "authorized reverse read "+blocks, readPlanNeeds(t, tour, blocks, "alice").PlanNeededBy, want)
		limited, limitedBody := readPlanNeedsBody(t, tour, blocks, "bob")
		wantPlanNeeds(t, "limited reverse read "+blocks, limited.PlanNeededBy)
		if namesIssue(limitedBody, waiter.Issue.Key) {
			t.Errorf("GET %s as bob names the private waiter %s: %s", blocks, waiter.Issue.Key, limitedBody)
		}
		path := v2 + "blocker_evidence"
		visible := planNeedDependents(readPlanNeeds(t, tour, path, "alice"))
		if len(visible) != 1 || visible[0].Key != want.Issue || visible[0].Task != want.Task ||
			visible[0].Reference != want.Reference || visible[0].LinkedAt == "" {
			t.Fatalf("GET %s as alice: dependents = %+v, want %+v with linked_at", path, visible, want)
		}
		hidden, body := readPlanNeedsBody(t, tour, path, "bob")
		if hidden.BlockerEvidence == nil || len(hidden.BlockerEvidence.Dependents) != 0 || namesIssue(body, waiter.Issue.Key) {
			t.Errorf("GET %s as bob exposed the private waiter or lost blocker evidence: %s", path, body)
		}
	})
}
