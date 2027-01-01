//go:build testhooks

package issues_test

import (
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

// graphViewPlanNeed is one item of a child's plan_needs as the wire carries it.
type graphViewPlanNeed struct {
	Issue     string `json:"issue"`
	Task      string `json:"task"`
	Reference string `json:"reference"`
}

// graphViewWriter installs the document writer schema of version until the returned restore runs.
func graphViewWriter(t *testing.T, version int) func() {
	t.Helper()
	restore, err := pmdoc.UseManifestForTest(apitest.ManifestAsOf(t, version))
	if err != nil {
		t.Fatal(err)
	}
	return restore
}

// graphViewPlanTuples reads every page of the root's Plan view as login and answers its tuples.
func graphViewPlanTuples(t *testing.T, handler http.Handler, root, login string) []displaymodel.IssueTreeTuple {
	t.Helper()
	q := url.Values{"view": {"plan"}}
	var tuples []displaymodel.IssueTreeTuple
	for page := 0; ; page++ {
		if page >= 5 {
			t.Fatal("the Plan view's cursor did not end")
		}
		read := apitest.DecodeBody[struct {
			Tuples []displaymodel.IssueTreeTuple `json:"tuples"`
			Cursor *string                       `json:"cursor"`
		}](t, apitest.WantStatus(t, "read the Plan view", apitest.DispatchRequest(t, handler, http.MethodGet,
			"/api/v2/issues/"+root+"/tree?"+q.Encode(), nil, login), http.StatusOK))
		tuples = append(tuples, read.Tuples...)
		if read.Cursor == nil {
			return tuples
		}
		q.Set("cursor", *read.Cursor)
	}
}

// graphViewChildPlanNeeds reads the root's child issues as login and answers the plan_needs of child.
func graphViewChildPlanNeeds(t *testing.T, handler http.Handler, root, child, login string) []graphViewPlanNeed {
	t.Helper()
	read := apitest.DecodeBody[struct {
		Nodes []struct {
			Child *struct {
				Key       string              `json:"key"`
				PlanNeeds []graphViewPlanNeed `json:"plan_needs"`
			} `json:"child"`
		} `json:"nodes"`
	}](t, apitest.WantStatus(t, "read the child issues", apitest.DispatchRequest(t, handler, http.MethodGet,
		"/api/v2/issues/"+root+"/tree?kind=issue", nil, login), http.StatusOK))
	for _, node := range read.Nodes {
		if node.Child != nil && node.Child.Key == child {
			return node.Child.PlanNeeds
		}
	}
	t.Fatalf("the child issues of %s hold no %s: %+v", root, child, read.Nodes)
	return nil
}

// graphViewPlanNeedTo is true of a Plan view plan_needs tuple to the issue key.
func graphViewPlanNeedTo(key string) func(displaymodel.IssueTreeTuple) bool {
	return func(tuple displaymodel.IssueTreeTuple) bool {
		return tuple.Kind == "plan_needs" && tuple.To.Kind == "issue" && tuple.To.ID == key
	}
}

// graphMapArrow is one arrow of the map as the wire carries it.
type graphMapArrow struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Links int    `json:"links"`
	Kind  string `json:"kind"`
}

// graphMapOutside is one outside issue of the map as the wire carries it.
type graphMapOutside struct {
	Key          string   `json:"key"`
	Title        string   `json:"title"`
	WaitedOnBy   []string `json:"waited_on_by"`
	PlanNeededBy []string `json:"plan_needed_by"`
}

// graphViewMap reads the root's map as login and answers its arrows, its outside issues and the
// body as sent.
func graphViewMap(t *testing.T, handler http.Handler, root, login string) ([]graphMapArrow, []graphMapOutside, string) {
	t.Helper()
	response := apitest.WantStatus(t, "read the map", apitest.DispatchRequest(t, handler, http.MethodGet,
		"/api/v2/issues/"+root+"/map", nil, login), http.StatusOK)
	answer := apitest.DecodeBody[struct {
		Arrows  []graphMapArrow   `json:"arrows"`
		Outside []graphMapOutside `json:"outside"`
	}](t, response)
	return answer.Arrows, answer.Outside, response.Body.String()
}

// TestIssueGraphViewsCarryStoredPlanNeeds stores a qualified plan need with the writer that
// creates it (schema 27), then reads the tree and the map with the writer that cannot (schema
// 26): each view still answers the stored need as a wait of its own kind.
//
//nolint:paralleltest // Each phase installs a process-wide document writer schema.
func TestIssueGraphViewsCarryStoredPlanNeeds(t *testing.T) {
	tour := testserver.NewRouteTour(t)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	root := tour.Issue(t)
	target := testserver.NewDependencyPlanIssue(t, tour, "work")
	waiter := testserver.NewDependencyPlanIssue(t, tour, "work")
	hidden := testserver.NewDependencyPlanIssue(t, tour, "work")
	// mid and buried join the tree after the subtests that read it as it first stands: mid under
	// target, buried, which only the private project's owner sees, under mid, so buried's card is
	// mid's.
	mid := testserver.NewDependencyPlanIssue(t, tour, "work")
	buried := testserver.NewDependencyPlanIssue(t, tour, "work")
	for _, child := range []testserver.DependencyPlanIssue{target, waiter} {
		apitest.WantStatus(t, "place the issue under the root", tour.Serve(child.RequestFor(t, http.MethodPatch, "",
			testserver.TourPerson("alice"), map[string]any{"parent": root.Key})), http.StatusOK)
	}
	restore := graphViewWriter(t, 27)
	apitest.WantStatus(t, "select a task that needs a task of the sibling and of an issue outside the tree",
		tour.Serve(waiter.Selection(t, uuid.NewString(), 2, apitest.GraphTask("work", target.Need("work"), hidden.Need("work")))), http.StatusOK)
	restore()
	t.Cleanup(graphViewWriter(t, 26))
	testserver.MakeDependencyNoticeProjectPrivate(t, tour, core.LegionProjectOfForTest(hidden.Issue.Key))
	apitest.WantStatus(t, "the reader cannot open the private target", hidden.Call(t, http.MethodGet, "", testserver.TourPerson("bob"), nil), http.StatusNotFound)

	plan, err := workflowstore.NewestPlan(t.Context(), tour.Database.Pool, waiter.Issue.Key)
	if err != nil || plan == nil {
		t.Fatalf("selected plan of the waiter = %+v, %v", plan, err)
	}
	var task string
	for _, held := range plan.Tasks {
		if held.ID == "work" {
			task = held.TaskKey()
		}
	}
	if task == "" {
		t.Fatalf("the waiter's selected plan holds no task work: %+v", plan.Tasks)
	}
	onTarget := graphViewPlanNeed{Issue: target.Issue.Key, Task: task, Reference: target.Need("work")}
	onHidden := graphViewPlanNeed{Issue: hidden.Issue.Key, Task: task, Reference: hidden.Need("work")}
	planNeed := func(to string) displaymodel.IssueTreeTuple {
		return displaymodel.IssueTreeTuple{Kind: "plan_needs",
			From: displaymodel.IssueTreeEnd{Kind: "issue", ID: waiter.Issue.Key}, To: displaymodel.IssueTreeEnd{Kind: "issue", ID: to}}
	}

	t.Run("tree plan view has the plan need", func(t *testing.T) {
		if tuples := graphViewPlanTuples(t, tour.Handler, root.Key, "bob"); !slices.Contains(tuples, planNeed(target.Issue.Key)) {
			t.Fatalf("Plan view tuples = %+v, want the plan_needs tuple %+v", tuples, planNeed(target.Issue.Key))
		}
	})
	t.Run("tree children carry the plan need", func(t *testing.T) {
		if got, want := graphViewChildPlanNeeds(t, tour.Handler, root.Key, waiter.Issue.Key, "bob"), []graphViewPlanNeed{onTarget}; !reflect.DeepEqual(got, want) {
			t.Fatalf("child %s plan_needs = %+v, want %+v", waiter.Issue.Key, got, want)
		}
	})
	t.Run("map has the plan need arrow", func(t *testing.T) {
		type arrow struct {
			From  string `json:"from"`
			To    string `json:"to"`
			Links int    `json:"links"`
			Kind  string `json:"kind"`
		}
		type outside struct {
			Key          string   `json:"key"`
			WaitedOnBy   []string `json:"waited_on_by"`
			PlanNeededBy []string `json:"plan_needed_by"`
		}
		answer := apitest.DecodeBody[struct {
			Arrows  []arrow   `json:"arrows"`
			Outside []outside `json:"outside"`
		}](t, apitest.WantStatus(t, "read the map", apitest.DispatchRequest(t, tour.Handler, http.MethodGet,
			"/api/v2/issues/"+root.Key+"/map", nil, "alice"), http.StatusOK))
		if want := (arrow{From: target.Issue.Key, To: waiter.Issue.Key, Links: 1, Kind: "plan_needs"}); !slices.Contains(answer.Arrows, want) {
			t.Fatalf("map arrows = %+v, want %+v", answer.Arrows, want)
		}
		want := outside{Key: hidden.Issue.Key, WaitedOnBy: []string{}, PlanNeededBy: []string{waiter.Issue.Key}}
		if !slices.ContainsFunc(answer.Outside, func(got outside) bool { return reflect.DeepEqual(got, want) }) {
			t.Fatalf("map outside = %+v, want %+v", answer.Outside, want)
		}
	})
	t.Run("a plan need target the reader cannot see stays hidden", func(t *testing.T) {
		both := []graphViewPlanNeed{onTarget, onHidden}
		slices.SortFunc(both, func(a, b graphViewPlanNeed) int { return strings.Compare(a.Issue, b.Issue) })
		if got := graphViewChildPlanNeeds(t, tour.Handler, root.Key, waiter.Issue.Key, "alice"); !reflect.DeepEqual(got, both) {
			t.Fatalf("child %s plan_needs read by the private project's owner = %+v, want %+v", waiter.Issue.Key, got, both)
		}
		if tuples := graphViewPlanTuples(t, tour.Handler, root.Key, "alice"); !slices.Contains(tuples, planNeed(hidden.Issue.Key)) {
			t.Fatalf("Plan view tuples read by the private project's owner = %+v, want %+v", tuples, planNeed(hidden.Issue.Key))
		}
		if got := graphViewChildPlanNeeds(t, tour.Handler, root.Key, waiter.Issue.Key, "bob"); slices.Contains(got, onHidden) {
			t.Fatalf("child %s plan_needs read by another reader = %+v, which names the hidden %s", waiter.Issue.Key, got, hidden.Issue.Key)
		}
		if tuples := graphViewPlanTuples(t, tour.Handler, root.Key, "bob"); slices.ContainsFunc(tuples, func(tuple displaymodel.IssueTreeTuple) bool {
			return tuple.To.ID == hidden.Issue.Key || tuple.From.ID == hidden.Issue.Key
		}) {
			t.Fatalf("Plan view tuples read by another reader = %+v, which name the hidden %s", tuples, hidden.Issue.Key)
		}
	})
	t.Run("tree plan view hidden viewer gets no tuple", func(t *testing.T) {
		tuples := graphViewPlanTuples(t, tour.Handler, root.Key, "bob")
		if !slices.ContainsFunc(tuples, graphViewPlanNeedTo(target.Issue.Key)) {
			t.Fatalf("Plan view tuples read by another reader = %+v, want the plan_needs tuple to the seen %s", tuples, target.Issue.Key)
		}
		if named := slices.IndexFunc(tuples, func(tuple displaymodel.IssueTreeTuple) bool {
			return tuple.To.ID == hidden.Issue.Key || tuple.From.ID == hidden.Issue.Key
		}); named >= 0 {
			t.Fatalf("Plan view tuple %+v read by another reader names the hidden %s", tuples[named], hidden.Issue.Key)
		}
	})
	t.Run("tree plan view seeing viewer gets it", func(t *testing.T) {
		tuples := graphViewPlanTuples(t, tour.Handler, root.Key, "alice")
		for _, key := range []string{target.Issue.Key, hidden.Issue.Key} {
			if !slices.ContainsFunc(tuples, graphViewPlanNeedTo(key)) {
				t.Fatalf("Plan view tuples read by the private project's owner = %+v, want the plan_needs tuple to %s", tuples, key)
			}
		}
	})
	t.Run("tree children hidden viewer gets no plan need", func(t *testing.T) {
		if got, want := graphViewChildPlanNeeds(t, tour.Handler, root.Key, waiter.Issue.Key, "bob"), []graphViewPlanNeed{onTarget}; !reflect.DeepEqual(got, want) {
			t.Fatalf("child %s plan_needs read by another reader = %+v, want %+v, which names no hidden %s", waiter.Issue.Key, got, want, hidden.Issue.Key)
		}
	})
	t.Run("tree children seeing viewer gets both", func(t *testing.T) {
		both := []graphViewPlanNeed{onTarget, onHidden}
		slices.SortFunc(both, func(a, b graphViewPlanNeed) int { return strings.Compare(a.Issue, b.Issue) })
		if got := graphViewChildPlanNeeds(t, tour.Handler, root.Key, waiter.Issue.Key, "alice"); !reflect.DeepEqual(got, both) {
			t.Fatalf("child %s plan_needs read by the private project's owner = %+v, want %+v", waiter.Issue.Key, got, both)
		}
	})

	// The waiter's next selected plan also needs mid and buried, both under target; buried's
	// project then turns private. The task restates the hidden need, so the plan keeps it.
	restoreLinks := graphViewWriter(t, 27)
	apitest.WantStatus(t, "place buried under mid", tour.Serve(buried.RequestFor(t, http.MethodPatch, "",
		testserver.TourPerson("alice"), map[string]any{"parent": mid.Issue.Key})), http.StatusOK)
	apitest.WantStatus(t, "place mid under target", tour.Serve(mid.RequestFor(t, http.MethodPatch, "",
		testserver.TourPerson("alice"), map[string]any{"parent": target.Issue.Key})), http.StatusOK)
	apitest.WantStatus(t, "select a task that also needs mid and buried",
		tour.Serve(waiter.Selection(t, uuid.NewString(), 3, apitest.GraphTask("work",
			target.Need("work"), hidden.Need("work"), mid.Need("work"), buried.Need("work")))), http.StatusOK)
	restoreLinks()
	testserver.MakeDependencyNoticeProjectPrivate(t, tour, core.LegionProjectOfForTest(buried.Issue.Key))
	apitest.WantStatus(t, "the reader cannot open buried", buried.Call(t, http.MethodGet, "", testserver.TourPerson("bob"), nil), http.StatusNotFound)

	t.Run("map hidden viewer gets no plan-need arrow or card", func(t *testing.T) {
		arrows, outside, body := graphViewMap(t, tour.Handler, root.Key, "bob")
		if want := (graphMapArrow{From: target.Issue.Key, To: waiter.Issue.Key, Links: 1, Kind: "plan_needs"}); !slices.Contains(arrows, want) {
			t.Fatalf("map arrows read by another reader = %+v, want the seen plan need's arrow %+v", arrows, want)
		}
		if want := (graphMapArrow{From: mid.Issue.Key, To: waiter.Issue.Key, Links: 1, Kind: "plan_needs"}); !slices.Contains(arrows, want) {
			t.Fatalf("map arrows read by another reader = %+v, want %+v, whose links count no need of the hidden %s", arrows, want, buried.Issue.Key)
		}
		for _, arrow := range arrows {
			if arrow.From == hidden.Issue.Key || arrow.To == hidden.Issue.Key || arrow.From == buried.Issue.Key || arrow.To == buried.Issue.Key {
				t.Fatalf("map arrow %+v read by another reader names a hidden issue", arrow)
			}
		}
		for _, card := range outside {
			if card.Key == hidden.Issue.Key || card.Key == buried.Issue.Key || len(card.PlanNeededBy) > 0 {
				t.Fatalf("map outside issue %+v read by another reader comes from a hidden plan need", card)
			}
		}
		if strings.Contains(body, `"`+hidden.Issue.Key+`"`) {
			t.Fatalf("map read by another reader names the hidden %s: %s", hidden.Issue.Key, body)
		}
	})
	t.Run("map seeing viewer gets them", func(t *testing.T) {
		arrows, outside, _ := graphViewMap(t, tour.Handler, root.Key, "alice")
		for _, want := range []graphMapArrow{
			{From: target.Issue.Key, To: waiter.Issue.Key, Links: 1, Kind: "plan_needs"},
			{From: mid.Issue.Key, To: waiter.Issue.Key, Links: 2, Kind: "plan_needs"},
		} {
			if !slices.Contains(arrows, want) {
				t.Fatalf("map arrows read by the private projects' owner = %+v, want %+v", arrows, want)
			}
		}
		if !slices.ContainsFunc(outside, func(card graphMapOutside) bool {
			return card.Key == hidden.Issue.Key && card.Title != "" && len(card.WaitedOnBy) == 0 && slices.Equal(card.PlanNeededBy, []string{waiter.Issue.Key})
		}) {
			t.Fatalf("map outside read by the private projects' owner = %+v, want %s, plan-needed by %s alone", outside, hidden.Issue.Key, waiter.Issue.Key)
		}
	})
}
