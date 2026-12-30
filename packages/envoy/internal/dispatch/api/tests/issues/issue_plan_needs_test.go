//go:build testhooks

package issues_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// servedPlanNeed is one item of plan_needs, plan_needed_by or a child's plan_needs as an issue
// read answers it.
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

// storedQualifiedNeed makes a target and a waiter whose selected task-form plan holds a qualified
// need: its task work needs the target's task work. It selects that plan while qualified-reference
// creation is on, then turns creation off, as a build serving the fallback has it, so every read
// after it reads a need this build could not have created.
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

// readPlanNeedsBody reads target as login as readPlanNeeds does, and answers the body as served
// beside its decoding, so a check can find an issue key in any member of it.
func readPlanNeedsBody(t *testing.T, tour *testserver.RouteTour, target, login string) (servedIssuePlanNeeds, string) {
	t.Helper()
	response := apitest.WantStatus(t, "GET "+target+" as "+login,
		apitest.DispatchRequest(t, tour.Handler, http.MethodGet, target, nil, login), http.StatusOK)
	return apitest.DecodeBody[servedIssuePlanNeeds](t, response), response.Body.String()
}

// namesIssue reports whether body names the issue key anywhere, alone or in a reference: the key
// with no letter or digit before it and no digit after it, so TOUR3-1 is not found in TOUR3-10.
func namesIssue(body, key string) bool {
	return regexp.MustCompile(`(^|[^A-Za-z0-9])` + regexp.QuoteMeta(key) + `([^0-9]|$)`).MatchString(body)
}

func TestHistoricalIssueNamesItsCurrentPlanNeedsAsAbsent(t *testing.T) {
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
	path, parentPath := "/api/v1/issues/"+waiter.Issue.Key, "/api/v1/issues/"+parent.Key
	alice := readPlanNeeds(t, tour, path, "alice")
	wantPlanNeeds(t, "the owner's current outgoing needs", alice.PlanNeeds, outgoing)
	wantPlanNeeds(t, "the owner's current incoming needs", alice.PlanNeededBy, incoming)
	bob, body := readPlanNeedsBody(t, tour, path, "bob")
	wantPlanNeeds(t, "the public reader's current outgoing needs", bob.PlanNeeds, outgoing)
	wantPlanNeeds(t, "the public reader's current incoming needs", bob.PlanNeededBy)
	if namesIssue(body, private.Issue.Key) {
		t.Fatalf("the public current read identifies the private waiter: %s", body)
	}
	children := readPlanNeeds(t, tour, parentPath, "alice").Children
	if len(children) != 1 || children[0].Key != waiter.Issue.Key || !slices.Equal(children[0].PlanNeeds, []servedPlanNeed{outgoing}) {
		t.Fatalf("current children = %+v, want %s with plan_needs [%+v]", children, waiter.Issue.Key, outgoing)
	}

	cut := apitest.DatabaseCut(t, tour.Database)
	readAtCut := func(path, login string) (map[string]any, []string) {
		t.Helper()
		response := apitest.WantStatus(t, "read plan needs at the cut as "+login,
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
		past, absent := readAtCut(path, login)
		for _, key := range []string{"plan_needs", "plan_needed_by"} {
			if _, present := past[key]; present || !slices.Contains(absent, "/"+key) {
				t.Errorf("read as %s: %s present = %t, declared omissions = %v", login, key, present, absent)
			}
		}
		pastParent, absent := readAtCut(parentPath, login)
		childRows, ok := pastParent["children"].([]any)
		if !ok || len(childRows) != 1 {
			t.Fatalf("read as %s: historical children = %+v, want sole child %s", login, pastParent["children"], waiter.Issue.Key)
		}
		child, ok := childRows[0].(map[string]any)
		if !ok || child["key"] != waiter.Issue.Key {
			t.Fatalf("read as %s: historical child = %+v, want %s", login, childRows[0], waiter.Issue.Key)
		}
		if _, present := child["plan_needs"]; present || !apitest.NamedAbsent(absent, "/children/0/plan_needs") {
			t.Errorf("read as %s: child plan_needs present = %t, declared omissions = %v", login, present, absent)
		}
	}
}

func TestIssueReadsLeaveOutABlockedIssueTheReaderCannotSee(t *testing.T) {
	tour := testserver.NewRouteTour(t)
	blocker, visible, hidden := testserver.NewDependencyPlanIssue(t, tour, "work"), testserver.NewDependencyPlanIssue(t, tour, "work"), testserver.NewDependencyPlanIssue(t, tour, "work")
	for _, waiter := range []testserver.DependencyPlanIssue{visible, hidden} {
		apitest.WantStatus(t, "block "+waiter.Issue.Key, waiter.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
			map[string][]string{"blocked_by": {blocker.Issue.Key}}), http.StatusOK)
	}
	testserver.MakeDependencyNoticeProjectPrivate(t, tour, core.LegionProjectOfForTest(hidden.Issue.Key))
	type waiters struct {
		Blocks   []string `json:"blocks"`
		Evidence struct {
			Dependents []servedBlockerDependent `json:"dependents"`
		} `json:"blocker_evidence"`
	}
	v1, v2 := "/api/v1/issues/"+blocker.Issue.Key, "/api/v2/issues/"+blocker.Issue.Key
	for _, path := range []string{v1, testserver.WithAsOf(t, v1, apitest.DatabaseCut(t, tour.Database)), v2 + "?include=blocks", v2 + "?include=blocker_evidence"} {
		for login, want := range map[string][]string{"alice": {visible.Issue.Key, hidden.Issue.Key}, "bob": {visible.Issue.Key}} {
			response := apitest.WantStatus(t, "GET "+path+" as "+login, apitest.DispatchRequest(t, tour.Handler, http.MethodGet, path, nil, login), http.StatusOK)
			body, read := response.Body.String(), apitest.DecodeBody[waiters](t, response)
			got := read.Blocks
			for _, dependent := range read.Evidence.Dependents {
				got = append(got, dependent.Key)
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
// plan need: each issue read that names issue links names the need beside them, on the waiter and on
// the target, and hides it from a caller who cannot see the issue at its far end, as it hides that
// issue.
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

	t.Run("issue GET on the waiter lists the plan need", func(t *testing.T) {
		read := readPlanNeeds(t, tour, "/api/v1/issues/"+waiter.Issue.Key, "alice")
		wantPlanNeeds(t, "GET /api/v1/issues/"+waiter.Issue.Key+" plan_needs", read.PlanNeeds, need)
	})
	t.Run("include=plan_needs on the waiter lists the plan need", func(t *testing.T) {
		read := readPlanNeeds(t, tour, "/api/v2/issues/"+waiter.Issue.Key+"?exclude=artifacts&include=plan_needs", "alice")
		wantPlanNeeds(t, "GET /api/v2/issues/"+waiter.Issue.Key+"?include=plan_needs plan_needs", read.PlanNeeds, need)
	})
	t.Run("issue GET on the target lists the waiter", func(t *testing.T) {
		read := readPlanNeeds(t, tour, "/api/v1/issues/"+target.Issue.Key, "alice")
		wantPlanNeeds(t, "GET /api/v1/issues/"+target.Issue.Key+" plan_needed_by", read.PlanNeededBy, neededBy)
	})
	t.Run("include=blocks on the target lists the waiter", func(t *testing.T) {
		read := readPlanNeeds(t, tour, "/api/v2/issues/"+target.Issue.Key+"?exclude=artifacts&include=blocks", "alice")
		wantPlanNeeds(t, "GET /api/v2/issues/"+target.Issue.Key+"?include=blocks plan_needed_by", read.PlanNeededBy, neededBy)
	})
	t.Run("issue GET on the parent lists its child's plan need", func(t *testing.T) {
		read := readPlanNeeds(t, tour, "/api/v1/issues/"+parent.Key, "alice")
		if len(read.Children) != 1 || read.Children[0].Key != waiter.Issue.Key || !slices.Equal(read.Children[0].PlanNeeds, []servedPlanNeed{need}) {
			t.Fatalf("GET /api/v1/issues/%s children = %+v, want %s with plan_needs [%+v]", parent.Key, read.Children, waiter.Issue.Key, need)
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
		for _, path := range []string{"/api/v1/issues/" + waiter.Issue.Key, "/api/v2/issues/" + waiter.Issue.Key + "?exclude=artifacts&include=plan_needs"} {
			wantPlanNeeds(t, "GET "+path+" plan_needs as alice, who sees "+target.Issue.Key, readPlanNeeds(t, tour, path, "alice").PlanNeeds, need)
			wantPlanNeeds(t, "GET "+path+" plan_needs as bob, who cannot see "+target.Issue.Key, readPlanNeeds(t, tour, path, "bob").PlanNeeds)
		}
	})
	t.Run("a caller who cannot see the waiter is not told of it", func(t *testing.T) {
		waiter, target, need := storedQualifiedNeed(t, tour)
		neededBy := servedPlanNeed{Issue: waiter.Issue.Key, Task: need.Task, Reference: need.Reference}
		testserver.MakeDependencyNoticeProjectPrivate(t, tour, core.LegionProjectOfForTest(waiter.Issue.Key))
		for _, path := range []string{"/api/v1/issues/" + target.Issue.Key, "/api/v2/issues/" + target.Issue.Key + "?exclude=artifacts&include=blocks"} {
			wantPlanNeeds(t, "GET "+path+" plan_needed_by as alice, who sees "+waiter.Issue.Key, readPlanNeeds(t, tour, path, "alice").PlanNeededBy, neededBy)
			wantPlanNeeds(t, "GET "+path+" plan_needed_by as bob, who cannot see "+waiter.Issue.Key, readPlanNeeds(t, tour, path, "bob").PlanNeededBy)
		}
		evidence := "/api/v2/issues/" + target.Issue.Key + "?exclude=artifacts&include=blocker_evidence"
		if seen := planNeedDependents(readPlanNeeds(t, tour, evidence, "alice")); len(seen) != 1 || seen[0].Key != waiter.Issue.Key {
			t.Fatalf("GET %s as alice, who sees %s: plan-need dependents %+v, want %s", evidence, waiter.Issue.Key, seen, waiter.Issue.Key)
		}
		if hidden := planNeedDependents(readPlanNeeds(t, tour, evidence, "bob")); len(hidden) != 0 {
			t.Fatalf("GET %s as bob, who cannot see %s: plan-need dependents %+v, want none", evidence, waiter.Issue.Key, hidden)
		}
	})
	// The reads below withhold a stored plan need whose far-end issue the caller cannot see as a
	// whole: no item, so no key, no reference and no count holds it, and no member of the answer
	// names that issue. A caller who sees both issues gets every edge in full.
	t.Run("hidden viewer gets no plan need (waiter side)", func(t *testing.T) {
		waiter, target, _ := storedQualifiedNeed(t, tour)
		hidden := target.Issue.Key
		testserver.MakeDependencyNoticeProjectPrivate(t, tour, core.LegionProjectOfForTest(hidden))
		v1 := "/api/v1/issues/" + waiter.Issue.Key
		wantPlanNeeds(t, "GET "+v1+" plan_needs as bob, who cannot see "+hidden, readPlanNeeds(t, tour, v1, "bob").PlanNeeds)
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
		wantPlanNeeds(t, "GET "+v1+" plan_needed_by as bob, who cannot see "+hidden, readPlanNeeds(t, tour, v1, "bob").PlanNeededBy)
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
		viaV1 := readPlanNeeds(t, tour, v1, "bob")
		if len(viaV1.Children) != 1 || viaV1.Children[0].Key != waiter.Issue.Key || len(viaV1.Children[0].PlanNeeds) != 0 {
			t.Fatalf("GET %s as bob, who cannot see %s: children = %+v, want %s with no plan_needs", v1, hidden, viaV1.Children, waiter.Issue.Key)
		}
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
		v1 := "/api/v1/issues/" + waiter.Issue.Key
		wantPlanNeeds(t, "GET "+v1+" plan_needs as alice, who sees "+target.Issue.Key, readPlanNeeds(t, tour, v1, "alice").PlanNeeds, need)
		v2 := "/api/v2/issues/" + waiter.Issue.Key + "?exclude=artifacts&include=plan_needs"
		read, body := readPlanNeedsBody(t, tour, v2, "alice")
		wantPlanNeeds(t, "GET "+v2+" plan_needs as alice, who sees "+target.Issue.Key, read.PlanNeeds, need)
		if !namesIssue(body, target.Issue.Key) {
			t.Fatalf("GET %s as alice, who sees %s, does not name it: %s", v2, target.Issue.Key, body)
		}
		v1 = "/api/v1/issues/" + target.Issue.Key
		wantPlanNeeds(t, "GET "+v1+" plan_needed_by as alice, who sees "+waiter.Issue.Key, readPlanNeeds(t, tour, v1, "alice").PlanNeededBy, neededBy)
		v2 = "/api/v2/issues/" + target.Issue.Key + "?exclude=artifacts&include=blocks"
		read, body = readPlanNeedsBody(t, tour, v2, "alice")
		wantPlanNeeds(t, "GET "+v2+" plan_needed_by as alice, who sees "+waiter.Issue.Key, read.PlanNeededBy, neededBy)
		if !namesIssue(body, waiter.Issue.Key) {
			t.Fatalf("GET %s as alice, who sees %s, does not name it: %s", v2, waiter.Issue.Key, body)
		}
		for _, path := range []string{"/api/v1/issues/" + parent.Key, "/api/v2/issues/" + parent.Key + "?exclude=artifacts&include=children"} {
			parentRead, parentBody := readPlanNeedsBody(t, tour, path, "alice")
			if len(parentRead.Children) != 1 || parentRead.Children[0].Key != waiter.Issue.Key ||
				!slices.Equal(parentRead.Children[0].PlanNeeds, []servedPlanNeed{need}) {
				t.Fatalf("GET %s as alice, who sees %s: children = %+v, want %s with plan_needs [%+v]",
					path, target.Issue.Key, parentRead.Children, waiter.Issue.Key, need)
			}
			if !namesIssue(parentBody, target.Issue.Key) {
				t.Fatalf("GET %s as alice, who sees %s, does not name it: %s", path, target.Issue.Key, parentBody)
			}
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
}

type planNeedMembers struct {
	Tasks           json.RawMessage `json:"tasks"`
	Items           json.RawMessage `json:"items"`
	Nodes           json.RawMessage `json:"nodes"`
	BlockerEvidence struct {
		Plans json.RawMessage `json:"plans"`
	} `json:"blocker_evidence"`
}

func TestAPlansListsLeaveOutAHiddenNeedThatItsTypedLineKeeps(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	counter := &testserver.RoundTrips{}
	tour := testserver.NewRouteTourTracing(t, counter)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	hidden, seen := testserver.NewDependencyPlanIssue(t, tour, "work"), testserver.NewDependencyPlanIssue(t, tour, "work")
	waiter := testserver.NewDependencyPlanIssue(t, tour, "join", "alone")
	hiddenNeed, seenNeed := hidden.Need("work"), seen.Need("work")
	apitest.WantStatus(t, "select the plan that waits on both issues", tour.Serve(waiter.Selection(t, uuid.NewString(), 2,
		apitest.GraphTask("join", hiddenNeed, seenNeed), apitest.GraphTask("alone", hiddenNeed))), http.StatusOK)
	typed := []string{
		`:::plan_task{#join needs="` + hiddenNeed + " " + seenNeed + `" role="implementer"}`,
		`:::plan_task{#delegated issue="dispatch://` + hidden.Issue.Key + `"}`,
	}
	testserver.CreateIssueDocument(t, tour.Handler, waiter.Issue.Key, "plan.md",
		typed[0]+"\nJoin both inputs.\n:::\n\n"+typed[1]+"\nHand the work over.\n:::\n")
	testserver.SettleServed(t, tour.Served)

	read := func(t *testing.T, path, login string) (body, members string, sightReads int) {
		t.Helper()
		request := apitest.NewDispatchRequest(t, http.MethodGet, path, nil, login)
		counter.Take()
		response := httptest.NewRecorder()
		tour.Handler.ServeHTTP(response, request.WithContext(context.WithValue(request.Context(), apitest.CountedRead{}, true)))
		trips, batched := counter.TakeBatched()
		for _, statement := range append(trips, batched...) {
			if strings.Contains(statement, "with ordinality k(key, ordinality)") {
				sightReads++
			}
		}
		body = apitest.WantStatus(t, "GET "+path+" as "+login, response, http.StatusOK).Body.String()
		var answer planNeedMembers
		if err := json.Unmarshal([]byte(body), &answer); err != nil {
			t.Fatal(err)
		}
		return body, string(answer.Tasks) + string(answer.Items) + string(answer.Nodes) + string(answer.BlockerEvidence.Plans), sightReads
	}
	issue := "/issues/" + waiter.Issue.Key
	planView, lists := "/api/v2"+issue+"/tree?view=plan", []string{
		"/api/v2" + issue + "?exclude=artifacts&include=blocker_evidence",
		"/api/v1" + issue + "/steps",
		"/api/v2" + issue + "/step-tasks",
	}
	type answers struct{ alice, bob string }
	before := map[string]answers{}
	for _, path := range append(lists, planView) {
		alice, _, _ := read(t, path, "alice")
		_, bob, _ := read(t, path, "bob")
		if !namesIssue(bob, hidden.Issue.Key) {
			t.Fatalf("GET %s as bob, who still sees %s, does not name it: %s", path, hidden.Issue.Key, bob)
		}
		before[path] = answers{alice, bob}
	}
	testserver.MakeDependencyNoticeProjectPrivate(t, tour, core.LegionProjectOfForTest(hidden.Issue.Key))
	for path, was := range before {
		if alice, _, _ := read(t, path, "alice"); alice != was.alice {
			t.Errorf("GET %s as alice, who sees %s, changed from\n%s\nto\n%s", path, hidden.Issue.Key, was.alice, alice)
		}
	}

	withoutTheHidden := strings.NewReplacer(`"`+hiddenNeed+`",`, "", `"`+hiddenNeed+`"`, "")
	for _, path := range lists {
		body, bob, sightReads := read(t, path, "bob")
		if namesIssue(body, hidden.Issue.Key) {
			t.Errorf("GET %s as bob, who cannot see %s, names it: %s", path, hidden.Issue.Key, body)
		}
		if want := withoutTheHidden.Replace(before[path].bob); bob != want {
			t.Errorf("GET %s as bob, who cannot see %s, answers\n%s\nwant\n%s", path, hidden.Issue.Key, bob, want)
		}
		if sightReads != 1 {
			t.Errorf("GET %s as bob read which issues he sees %d times, want once", path, sightReads)
		}
	}
	_, bob, _ := read(t, planView, "bob")
	if bob != before[planView].bob {
		t.Errorf("GET %s as bob, who cannot see %s, answers\n%s\nwant each line as it was typed\n%s", planView, hidden.Issue.Key, bob, before[planView].bob)
	}
	for _, line := range typed {
		if encoded := strings.ReplaceAll(line, `"`, `\"`); !strings.Contains(bob, encoded) {
			t.Errorf("GET %s as bob does not hold the typed line %s: %s", planView, line, bob)
		}
	}
}
