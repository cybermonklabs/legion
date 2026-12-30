//go:build testhooks

package issues_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	Node            json.RawMessage `json:"node"`
	Edges           json.RawMessage `json:"edges"`
	Targets         json.RawMessage `json:"targets"`
	Decisions       json.RawMessage `json:"decisions"`
	Entries         json.RawMessage `json:"entries"`
	Candidates      json.RawMessage `json:"candidates"`
	Markdown        json.RawMessage `json:"markdown"`
	BlockerEvidence struct {
		Plans json.RawMessage `json:"plans"`
	} `json:"blocker_evidence"`
}

func TestPlanReadsLeaveOutANeededIssueTheReaderCannotSee(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	counter := &testserver.RoundTrips{}
	tour := testserver.NewRouteTourTracing(t, counter)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	hidden, seen := testserver.NewDependencyPlanIssue(t, tour, "work"), testserver.NewDependencyPlanIssue(t, tour, "work")
	waiter, shortened := testserver.NewDependencyPlanIssue(t, tour, "join", "alone"), tour.Issue(t)
	hiddenNeed, seenNeed := hidden.Need("work"), seen.Need("work")
	apitest.WantStatus(t, "select the plan that waits on both issues", tour.Serve(waiter.Selection(t, uuid.NewString(), 2,
		apitest.GraphTask("join", hiddenNeed, seenNeed), apitest.GraphTask("alone", hiddenNeed))), http.StatusOK)

	task := func(id, body string, needs ...string) string {
		return ":::plan_task{#" + id + " needs=\"" + strings.Join(needs, " ") + "\" role=\"implementer\"}\n" + body + "\n:::\n"
	}
	plan := testserver.CreateIssueDocument(t, tour.Handler, waiter.Issue.Key, "plan.md", strings.Join([]string{
		task("join", "Join both inputs.", hiddenNeed, seenNeed),
		task("alone", "Take one input.", hiddenNeed),
		":::plan_task{#delegated issue=\"dispatch://" + hidden.Issue.Key + "\"}\nHand the work over.\n:::\n",
		"> " + strings.ReplaceAll(strings.TrimSpace(task("quoted", "Quote both inputs.", hiddenNeed, seenNeed)), "\n", "\n> ") + "\n",
		"::::callout{#around kind=\"note\" title=\"Around\"}\nRead this first.\n\n" + task("nested", "Nest both inputs.", hiddenNeed, seenNeed) + "::::\n",
		"::::decision{#choice}\nKeep the order.\n\n" + task("decided", "Decide on both inputs.", hiddenNeed, seenNeed) + "::::\n",
		task("deadbeef01", "Take the first of a pair.", hiddenNeed, seenNeed),
		task("deadbeef02", "Take the second of a pair.", hiddenNeed, seenNeed),
	}, "\n"))
	testserver.CreateIssueDocument(t, tour.Handler, waiter.Issue.Key, "notes.md", task("noted", "Note both inputs.", hiddenNeed, seenNeed))
	testserver.SettleServed(t, tour.Served)
	notes := testserver.CreateIssueDocument(t, tour.Handler, waiter.Issue.Key, "notes.md", task("noted", "Note both inputs again.", hiddenNeed, seenNeed))
	many := []string{hiddenNeed}
	for n := range 20 {
		many = append(many, fmt.Sprintf("dispatch://%s/tasks/default/step-%02d", seen.Issue.Key, n))
	}
	cut := testserver.CreateIssueDocument(t, tour.Handler, shortened.Key, "plan.md",
		task("cut-in-its-opening", "Take each input.", many...)+"\n"+
			task("cut-in-its-body", strings.Repeat("Carry the inputs over. ", 40)+"Stop.", hiddenNeed, seenNeed))
	testserver.SettleServed(t, tour.Served)
	apitest.SeedExec(t, tour.Database, "delete the recorded texts of the plan whose excerpts are cut",
		`delete from document_block_texts where artifact_id = $1`, cut.ID)

	issue := "/issues/" + waiter.Issue.Key
	for _, id := range []string{"join", "quoted", "around"} {
		apitest.WantStatus(t, "propose "+id, apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1"+issue+"/nodes/"+
			url.PathEscape(apitest.QmArtifactRefKey(t, tour.Database, plan.ID)+"#"+id)+"/state", map[string]any{"state": "proposed"}, "alice"), http.StatusOK)
	}
	testserver.SettleServed(t, tour.Served)
	block := func(id string) string { return "dispatch://" + waiter.Issue.Key + "/artifact/plan-md#b-" + id }
	targets := func(references ...string) string {
		return "/reference-targets?" + url.Values{"ref": references}.Encode()
	}
	node := func(reference string) string { return "/api/v1/references?view=node&to=" + url.QueryEscape(reference) }
	paths := map[string]struct {
		path       string
		sightReads int
	}{
		"blocker evidence":                {"/api/v2" + issue + "?exclude=artifacts&include=blocker_evidence", 1},
		"v1 steps":                        {"/api/v1" + issue + "/steps", 1},
		"v2 step tasks":                   {"/api/v2" + issue + "/step-tasks", 1},
		"tree":                            {"/api/v2" + issue + "/tree", 1},
		"tree branch of a document":       {"/api/v2" + issue + "/tree?branch=" + url.QueryEscape(apitest.QmArtifactRefKey(t, tour.Database, notes.ID)), 1},
		"plan view of the tree":           {"/api/v2" + issue + "/tree?view=plan", 1},
		"plan view of cut excerpts":       {"/api/v2/issues/" + shortened.Key + "/tree?view=plan", 1},
		"v1 reference targets":            {"/api/v1" + targets(block("join"), block("quoted"), block("around")), 1},
		"v2 reference targets":            {"/api/v2" + targets(block("join"), block("quoted"), block("around")), 1},
		"pinned reference target":         {"/api/v1" + targets(block("quoted")+"@v1"), 2},
		"v1 references":                   {"/api/v1/references?to=" + url.QueryEscape(seenNeed), 1},
		"v2 references":                   {"/api/v2/references?to=" + url.QueryEscape(seenNeed), 1},
		"node of a task":                  {node(block("join")), 1},
		"node of a quoted task":           {node(block("quoted")), 1},
		"node of a pinned task":           {node(block("quoted") + "@v1"), 1},
		"proposed nodes":                  {"/api/v1" + issue + "/proposed", 1},
		"v1 decisions":                    {"/api/v1" + issue + "/decisions", 1},
		"v2 decisions":                    {"/api/v2" + issue + "/decisions", 1},
		"v1 version with task identities": {"/api/v1/artifacts/" + notes.ID + "/versions/2?blocks=true&task-identities=true", 1},
		"v2 version with task identities": {"/api/v2/artifacts/" + notes.ID + "/versions/2?include=blocks&task-identities=true", 1},
		"v1 node of a shared id":          {node(block("deadbeef")), 1},
		"v2 references of a shared id":    {"/api/v2/references?to=" + url.QueryEscape(block("deadbeef")), 1},
	}
	read := func(t *testing.T, path, login, trees string) (body string, sightReads int) {
		t.Helper()
		request := apitest.NewDispatchRequest(t, http.MethodGet, path, nil, login)
		request.Header.Set("Dispatch-Trees", trees)
		counter.Take()
		response := httptest.NewRecorder()
		tour.Handler.ServeHTTP(response, request.WithContext(context.WithValue(request.Context(), apitest.CountedRead{}, true)))
		trips, batched := counter.TakeBatched()
		for _, statement := range append(trips, batched...) {
			if strings.Contains(statement, "with ordinality k(key, ordinality)") {
				sightReads++
			}
		}
		t.Logf("GET %s as %s took %d round trips", path, login, len(trips))
		status := http.StatusOK
		if strings.HasSuffix(path, "b-deadbeef") {
			status = http.StatusConflict
		}
		return apitest.WantStatus(t, "GET "+path+" as "+login, response, status).Body.String(), sightReads
	}
	members := func(t *testing.T, body string) string {
		t.Helper()
		var answer planNeedMembers
		if err := json.Unmarshal([]byte(body), &answer); err != nil {
			t.Fatal(err)
		}
		return string(answer.Tasks) + string(answer.Items) + string(answer.Nodes) + string(answer.BlockerEvidence.Plans) +
			string(answer.Node) + string(answer.Edges) + string(answer.Targets) +
			string(answer.Decisions) + string(answer.Entries) + string(answer.Candidates) + string(answer.Markdown)
	}
	openingOfTheCut := regexp.MustCompile(`:::plan_task\{#cut-in-its-opening [^{}]*?( *)",`)
	withoutTheHidden := func(members string) string {
		members = openingOfTheCut.ReplaceAllStringFunc(members, func(opening string) string {
			end := openingOfTheCut.FindStringSubmatch(opening)[1] + `",`
			return strings.TrimSuffix(opening, end) + `\"}` + end
		})
		return strings.NewReplacer(
			` needs=\"`+hiddenNeed+`\"`, "", ` issue=\"dispatch://`+hidden.Issue.Key+`\"`, "", hiddenNeed+" ", "",
			`"`+hiddenNeed+`",`, "", `"`+hiddenNeed+`"`, "",
		).Replace(members)
	}
	type answers struct{ alice, bob string }
	before := make(map[string]answers, len(paths))
	for name, of := range paths {
		alice, _ := read(t, of.path, "alice", "0")
		bob, _ := read(t, of.path, "bob", "0")
		if !namesIssue(members(t, bob), hidden.Issue.Key) {
			t.Fatalf("GET %s as bob, who still sees %s, does not name it: %s", of.path, hidden.Issue.Key, bob)
		}
		before[name] = answers{alice, bob}
	}
	for _, name := range []string{"tree", "plan view of the tree"} {
		if delegated := ` issue=\"dispatch://` + hidden.Issue.Key + `\"`; !strings.Contains(members(t, before[name].bob), delegated) {
			t.Fatalf("GET %s as bob, who still sees %s, does not hold%s: %s", paths[name].path, hidden.Issue.Key, delegated, before[name].bob)
		}
	}
	testserver.MakeDependencyNoticeProjectPrivate(t, tour, core.LegionProjectOfForTest(hidden.Issue.Key))
	for name, of := range paths {
		t.Run(name, func(t *testing.T) {
			if alice, _ := read(t, of.path, "alice", "0"); alice != before[name].alice {
				t.Errorf("GET %s as alice, who sees %s, changed from\n%s\nto\n%s", of.path, hidden.Issue.Key, before[name].alice, alice)
			}
			bob, sightReads := read(t, of.path, "bob", "0")
			if namesIssue(bob, hidden.Issue.Key) {
				t.Errorf("GET %s as bob, who cannot see %s, names it: %s", of.path, hidden.Issue.Key, bob)
			}
			if got, want := members(t, bob), withoutTheHidden(members(t, before[name].bob)); got != want {
				t.Errorf("GET %s as bob, who cannot see %s, answers\n%s\nwant\n%s", of.path, hidden.Issue.Key, got, want)
			}
			if sightReads != of.sightReads {
				t.Errorf("GET %s as bob read which issues he sees %d times, want %d", of.path, sightReads, of.sightReads)
			}
			if drawn, _ := read(t, of.path, "bob", "1"); namesIssue(drawn, hidden.Issue.Key) {
				t.Errorf("GET %s with its trees as bob, who cannot see %s, names it: %s", of.path, hidden.Issue.Key, drawn)
			}
		})
	}
}

func TestAPlanTaskCutAnywhereLosesItsHiddenNeed(t *testing.T) {
	t.Parallel()
	const (
		hidden, seen = "dispatch://QZX-17/artifact/plan-md#b-inlet", "dispatch://BRK-1/artifact/plan-md#b-outlet"
		body         = "\nJoin both inputs.\n:::"
	)
	for _, opening := range []string{
		`:::plan_task{#join needs="` + hidden + " " + seen + `" size="M" issue="dispatch://QZX-17" role="implementer"}`,
		`:::plan_task{#join needs="` + seen + " " + hidden + `" size="M" issue="dispatch://QZX-17" role="implementer"}`,
		`:::plan_task{#join issue="dispatch://QZX-17" needs="` + seen + " " + hidden + `"}`,
	} {
		whole := opening + body
		for end := range len(whole) + 1 {
			for _, piece := range []string{whole[:end], whole[:end] + "…"} {
				openings, _, err := core.PlanPieceOpeningsForTest(piece, nil)
				if err != nil {
					t.Fatalf("read the plan task %q: %v", piece, err)
				}
				shown := core.PlanMarkdownProjectionMarkdownOfForTest(core.RenderVisiblePlanMarkdownForTest(piece, openings, map[string]bool{"BRK-1": true}))
				if strings.ContainsAny(shown, "QZX") || strings.Contains(shown, "17") || strings.Contains(shown, "inlet") {
					t.Errorf("the plan task %q shows a reader who cannot see QZX-17 %q", piece, shown)
				}
				if strings.Contains(piece, seen) && !strings.Contains(shown, seen) {
					t.Errorf("the plan task %q shows a reader who sees BRK-1 %q, want its need %s", piece, shown, seen)
				}
			}
		}
	}
}

func TestACutPlanTaskThatNamesNoWholeIssueLosesItsLastNeed(t *testing.T) {
	t.Parallel()
	for piece, want := range map[string]string{
		`:::plan_task{#join needs="dispatch://QZX-`:                     `:::plan_task{#join}`,
		`:::plan_task{#join needs="dispatch://QZX-17`:                   `:::plan_task{#join}`,
		`:::plan_task{#join issue="dispatch://QZ…`:                      `:::plan_task{#join}…`,
		`:::plan_task{#join needs="dispatch://QZX-17/spec#b-a"} Join`:   `:::plan_task{}`,
		`:::plan_task{#join needs="a" needs="dispatch://QZX-17/spec`:    `:::plan_task{}`,
		"Write :::plan_task{ before the id":                             "Write :::plan_task{ before the id",
		`:::plan_task{#join needs="first second`:                        `:::plan_task{#join needs="first"}`,
		`:::plan_task{#join role="implementer" needs="first second"} …`: `:::plan_task{#join role="implementer" needs="first second"} …`,
	} {
		projections, err := core.PlanProjectionsForForTest(t.Context(), nil, model.Viewer{}, []string{piece}, func(piece string, _ []string) ([]core.SavedPlanOpeningForTest, []string, error) {
			openings, _, err := core.PlanPieceOpeningsForTest(piece, nil)
			return openings, nil, err
		})
		if err != nil {
			t.Fatalf("read the plan task %q: %v", piece, err)
		}
		shown := piece
		if len(projections) != 0 {
			shown = core.PlanMarkdownProjectionMarkdownForTest(&projections[0])
		}
		if shown != want {
			t.Errorf("the plan task %q shows a reader who sees no issue %q, want %q", piece, shown, want)
		}
	}
}
