//go:build testhooks

package delivery_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/prioritystore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

func TestAdvancesInheritance(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	for _, project := range []string{"ALPHA", "BETA", "GAMMA"} {
		apitest.CreateTestProject(t, handler, project)
	}
	shipTheDaemon := apitest.CreateTestPriority(t, handler, map[string]any{
		"id": "ship-the-daemon", "title": "Ship the daemon", "owner": "alice",
	}, "alice").ID
	cutTheQueue := apitest.CreateTestPriority(t, handler, map[string]any{
		"id": "cut-the-queue", "title": "Cut the queue", "owner": "bob",
	}, "alice").ID
	holdTheLine := apitest.CreateTestPriority(t, handler, map[string]any{
		"id": "hold-the-line", "title": "Hold the line", "owner": "alice",
	}, "alice").ID

	trees := map[string]string{}
	for _, project := range []string{"ALPHA", "BETA", "GAMMA"} {
		root := apitest.CreateAdvancingIssue(t, handler, map[string]any{
			"project": project, "title": project + " root", "force": true,
			"advances": []string{shipTheDaemon},
		}, "alice")
		child := apitest.CreateAdvancingIssue(t, handler, map[string]any{
			"project": project, "title": project + " child", "force": true, "parent": root.Key,
		}, "alice")
		grandchild := apitest.CreateAdvancingIssue(t, handler, map[string]any{
			"project": project, "title": project + " grandchild", "force": true, "parent": child.Key,
		}, "alice")
		trees[project+" root"], trees[project+" child"], trees[project+" grandchild"] = root.Key, child.Key, grandchild.Key
	}
	served := apitest.CreateAdvancingIssue(t, handler, map[string]any{
		"project": "ALPHA", "title": "ALPHA second child", "force": true,
		"parent": trees["ALPHA root"], "advances": []string{cutTheQueue},
	}, "alice")
	servedChild := apitest.CreateAdvancingIssue(t, handler, map[string]any{
		"project": "ALPHA", "title": "ALPHA second grandchild", "force": true, "parent": served.Key,
	}, "alice")
	trees["ALPHA second child"], trees["ALPHA second grandchild"] = served.Key, servedChild.Key

	unrelated := apitest.CreateAdvancingIssue(t, handler, map[string]any{
		"project": "BETA", "title": "Unrelated work", "force": true,
	}, "alice")

	shipTree := map[string][]string{}
	for _, project := range []string{"ALPHA", "BETA", "GAMMA"} {
		shipTree[trees[project+" root"]] = []string{shipTheDaemon + " own"}
		shipTree[trees[project+" child"]] = []string{shipTheDaemon + " inherited"}
		shipTree[trees[project+" grandchild"]] = []string{shipTheDaemon + " inherited"}
	}
	shipTree[served.Key] = []string{cutTheQueue + " own", shipTheDaemon + " inherited"}
	shipTree[servedChild.Key] = []string{cutTheQueue + " inherited", shipTheDaemon + " inherited"}
	assertAdvancesRead(t, handler, "/api/v1/issues?advances="+shipTheDaemon, shipTree)

	assertAdvancesRead(t, handler, "/api/v1/issues?advances="+cutTheQueue, map[string][]string{
		served.Key:      {cutTheQueue + " own", shipTheDaemon + " inherited"},
		servedChild.Key: {cutTheQueue + " inherited", shipTheDaemon + " inherited"},
	})

	keepTheLights := apitest.CreateTestPriority(t, handler, map[string]any{
		"id": "keep-the-lights-on", "title": "Keep the lights on", "owner": "bob",
	}, "alice").ID
	lightsParent := apitest.CreateAdvancingIssue(t, handler, map[string]any{
		"project": "ALPHA", "title": "Lights parent", "force": true, "advances": []string{keepTheLights},
	}, "alice")
	lightsInherited := apitest.CreateAdvancingIssue(t, handler, map[string]any{
		"project": "ALPHA", "title": "Lights child that inherits", "force": true, "parent": lightsParent.Key,
	}, "alice")
	lightsRestated := apitest.CreateAdvancingIssue(t, handler, map[string]any{
		"project": "ALPHA", "title": "Lights child that restates", "force": true, "parent": lightsParent.Key,
		"advances": []string{keepTheLights},
	}, "alice")
	assertAdvancesRead(t, handler, "/api/v1/issues?advances="+keepTheLights, map[string][]string{
		lightsParent.Key:    {keepTheLights + " own"},
		lightsInherited.Key: {keepTheLights + " inherited"},
		lightsRestated.Key:  {keepTheLights + " own"},
	})
	assertAdvancesRead(t, handler, "/api/v1/issues?advances="+keepTheLights+"&own=true", map[string][]string{
		lightsParent.Key: {keepTheLights + " own"},
	})
	ownShip := map[string][]string{}
	for _, project := range []string{"ALPHA", "BETA", "GAMMA"} {
		ownShip[trees[project+" root"]] = []string{shipTheDaemon + " own"}
	}
	assertAdvancesRead(t, handler, "/api/v1/issues?advances="+shipTheDaemon+"&own=true", ownShip)
	assertAdvancesRead(t, handler, "/api/v1/issues?advances="+cutTheQueue+"&own=true", map[string][]string{
		served.Key: {cutTheQueue + " own", shipTheDaemon + " inherited"},
	})

	// the deepest chain a write allows (refuseParentTooDeep), under a priority of its own.
	chain := make([]string, 0, refs.IssueDepthCap+1)
	for depth := range refs.IssueDepthCap + 1 {
		body := map[string]any{
			"project": "GAMMA", "title": fmt.Sprintf("Deep %02d", depth), "force": true,
		}
		if depth == 0 {
			body["advances"] = []string{holdTheLine}
		} else {
			body["parent"] = chain[depth-1]
		}
		chain = append(chain, apitest.CreateAdvancingIssue(t, handler, body, "alice").Key)
	}
	deepTree := map[string][]string{chain[0]: {holdTheLine + " own"}}
	for _, key := range chain[1:] {
		deepTree[key] = []string{holdTheLine + " inherited"}
	}
	assertAdvancesRead(t, handler, "/api/v1/issues?advances="+holdTheLine, deepTree)
	deepest := apitest.ReadTestIssue(t, handler, chain[len(chain)-1])
	if got := apitest.AdvanceEntries(deepest.Advances); !slices.Equal(got, []string{holdTheLine + " inherited"}) {
		t.Fatalf("the issue %d links below its root advances %v, want %s inherited",
			refs.IssueDepthCap, got, holdTheLine)
	}

	none := apitest.ListedIssueKeys(t, handler, "/api/v1/issues?advances=none")
	for key := range shipTree {
		if slices.Contains(none, key) {
			t.Fatalf("the work advancing no priority names %s, which is under %s", key, shipTheDaemon)
		}
	}
	for _, key := range chain {
		if slices.Contains(none, key) {
			t.Fatalf("the work advancing no priority names %s, which is under %s", key, holdTheLine)
		}
	}
	if !slices.Contains(none, unrelated.Key) {
		t.Fatalf("the work advancing no priority = %v, want %s among it", none, unrelated.Key)
	}

	union := apitest.ListedIssueKeys(t, handler, "/api/v1/issues?advances="+cutTheQueue+"&advances="+holdTheLine)
	wantUnion := append([]string{served.Key, servedChild.Key}, chain...)
	slices.Sort(wantUnion)
	if got := slices.Sorted(slices.Values(union)); !slices.Equal(got, wantUnion) {
		t.Fatalf("the two priorities together answer %d issues (%v), want the %d of both trees",
			len(got), got, len(wantUnion))
	}

	closedUnder := trees["BETA grandchild"]
	closedUnplaced := apitest.CreateAdvancingIssue(t, handler, map[string]any{
		"project": "BETA", "title": "Finished and under nothing", "force": true,
	}, "alice").Key
	for _, key := range []string{closedUnder, closedUnplaced} {
		if closed := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key,
			map[string]any{"status": "done"}, "alice"); closed.Code != http.StatusOK {
			t.Fatalf("close %s: status=%d body=%s", key, closed.Code, closed.Body.String())
		}
	}
	both := "/api/v1/issues?advances=" + shipTheDaemon + "&advances=none"
	everything := apitest.ListedIssueKeys(t, handler, both)
	for _, key := range []string{closedUnder, closedUnplaced, unrelated.Key, trees["ALPHA root"]} {
		if !slices.Contains(everything, key) {
			t.Fatalf("the priority and `none` together answer %v, want %s among them", everything, key)
		}
	}
	for _, key := range chain[1:] {
		if slices.Contains(everything, key) {
			t.Fatalf("the priority and `none` together name %s, which advances %s", key, holdTheLine)
		}
	}
	open := apitest.ListedIssueKeys(t, handler, both+"&open=true")
	for _, key := range []string{closedUnder, closedUnplaced} {
		if slices.Contains(open, key) {
			t.Fatalf("the open work under the priority or under none names %s, which is closed", key)
		}
	}
	if !slices.Contains(open, trees["ALPHA root"]) || !slices.Contains(open, unrelated.Key) {
		t.Fatalf("the open work under the priority or under none = %v, want the open issues of both arms", open)
	}
	if len(open) != len(everything)-2 {
		t.Fatalf("the open read answers %d issues against the whole read's %d, want the two closed ones gone",
			len(open), len(everything))
	}

	target := "/api/v1/issues?advances=" + shipTheDaemon
	whole := apitest.ListedIssueKeys(t, handler, target)
	paged := []string{}
	for offset := 0; offset < len(whole); offset += 5 {
		page := listedIssuePage(t, handler, fmt.Sprintf("%s&limit=5&offset=%d", target, offset))
		if page.Total != len(whole) {
			t.Fatalf("the page at offset %d answers total %d, want the %d issues the filter matches",
				offset, page.Total, len(whole))
		}
		if want := min(5, len(whole)-offset); len(page.Issues) != want {
			t.Fatalf("the page at offset %d holds %d issues, want %d", offset, len(page.Issues), want)
		}
		for _, row := range page.Issues {
			paged = append(paged, row.Key)
		}
	}
	if !slices.Equal(paged, whole) {
		t.Fatalf("the pages together answer %v, want the unpaged listing's %v", paged, whole)
	}

	if deleted := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v1/priorities/"+holdTheLine,
		nil, "alice"); deleted.Code != http.StatusNoContent {
		t.Fatalf("delete %s: status=%d body=%s", holdTheLine, deleted.Code, deleted.Body.String())
	}
	if keys := apitest.ListedIssueKeys(t, handler, "/api/v1/issues?advances="+holdTheLine); len(keys) != 0 {
		t.Fatalf("the deleted priority answers %v, want no issue", keys)
	}
	nowNone := apitest.ListedIssueKeys(t, handler, "/api/v1/issues?advances=none")
	stillUnderShip := apitest.ListedIssueKeys(t, handler, "/api/v1/issues?advances="+shipTheDaemon)
	for _, key := range chain {
		if !slices.Contains(nowNone, key) {
			t.Fatalf("the work advancing no priority does not name %s, whose priority is gone", key)
		}
		if slices.Contains(stillUnderShip, key) {
			t.Fatalf("%s is drawn under %s after its own priority was deleted", key, shipTheDaemon)
		}
	}
	deepRows := map[string][]string{}
	for _, key := range chain {
		deepRows[key] = []string{}
	}
	assertAdvancesRead(t, handler, "/api/v1/issues?project=GAMMA&advances=none", deepRows)
	if got := apitest.AdvanceEntries(apitest.ReadTestIssue(t, handler, chain[0]).Advances); len(got) != 0 {
		t.Fatalf("%s advances %v after its priority was deleted, want nothing", chain[0], got)
	}
}

func TestAdvancesToAGonePriorityReadAsNone(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	ctx := context.Background()
	apitest.CreateTestProject(t, handler, "CORE")
	kept := apitest.CreateTestPriority(t, handler, map[string]any{"id": "kept-goal", "title": "Kept goal"}, "alice").ID
	dropped := apitest.CreateTestPriority(t, handler, map[string]any{"id": "dropped-goal", "title": "Dropped goal"}, "alice").ID
	root := apitest.CreateAdvancingIssue(t, handler, map[string]any{
		"project": "CORE", "title": "Root under both", "force": true, "advances": []string{kept, dropped},
	}, "alice")
	child := apitest.CreateAdvancingIssue(t, handler, map[string]any{
		"project": "CORE", "title": "Child under both", "force": true, "parent": root.Key,
	}, "alice")
	only := apitest.CreateAdvancingIssue(t, handler, map[string]any{
		"project": "CORE", "title": "Under the dropped goal alone", "force": true, "advances": []string{dropped},
	}, "alice")
	rootRevision := apitest.ReadTestIssue(t, handler, root.Key).AdvancesRevision
	onlyRevision := apitest.ReadTestIssue(t, handler, only.Key).AdvancesRevision
	if onlyRevision == 0 {
		t.Fatalf("%s answers no advances revision before the delete, want the log position of its relation", only.Key)
	}

	if deleted := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v1/priorities/"+dropped,
		nil, "alice"); deleted.Code != http.StatusNoContent {
		t.Fatalf("delete %s: status=%d body=%s", dropped, deleted.Code, deleted.Body.String())
	}

	want := map[string][]string{
		root.Key:  {kept + " own"},
		child.Key: {kept + " inherited"},
		only.Key:  {},
	}
	for key, entries := range want {
		if got := apitest.AdvanceEntries(apitest.ReadTestIssue(t, handler, key).Advances); !slices.Equal(got, entries) {
			t.Fatalf("%s advances %v when read after %s was deleted, want %v", key, got, dropped, entries)
		}
	}
	if got := apitest.ReadTestIssue(t, handler, root.Key).AdvancesRevision; got != rootRevision {
		t.Fatalf("%s's revision is %d after the delete, want the %d it had", root.Key, got, rootRevision)
	}
	if got := apitest.ReadTestIssue(t, handler, only.Key).AdvancesRevision; got != onlyRevision {
		t.Fatalf("%s's revision is %d after the delete, want the %d its relation to the gone priority holds",
			only.Key, got, onlyRevision)
	}
	assertAdvancesRead(t, handler, "/api/v1/issues?project=CORE", want)
	assertAdvancesRead(t, handler, "/api/v1/issues?project=CORE&advances=none", map[string][]string{only.Key: {}})
	if keys := apitest.ListedIssueKeys(t, handler, "/api/v1/issues?advances="+dropped); len(keys) != 0 {
		t.Fatalf("the deleted priority answers %v, want no issue", keys)
	}

	restated := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+root.Key, map[string]any{
		"advances": []string{kept, dropped}, "advances_revision": rootRevision,
	}, "alice")
	if code, text := testserver.RefusalOf(t, restated); restated.Code != http.StatusBadRequest || code != apicode.AdvancesInput.V1Name() {
		t.Fatalf("a write naming the gone priority: status=%d code=%s error=%q, want 400 %s",
			restated.Code, code, text, apicode.AdvancesInput.V1Name())
	}

	retracted := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+root.Key, map[string]any{
		"advances": []string{}, "advances_revision": rootRevision,
	}, "alice")
	if retracted.Code != http.StatusOK {
		t.Fatalf("retract %s's relations: status=%d body=%s", root.Key, retracted.Code, retracted.Body.String())
	}
	after := apitest.ReadTestIssue(t, handler, root.Key)
	if len(after.Advances) != 0 {
		t.Fatalf("%s advances %v after the whole-set retraction, want nothing", root.Key, apitest.AdvanceEntries(after.Advances))
	}
	if after.AdvancesRevision <= rootRevision {
		t.Fatalf("%s's revision is %d after the retraction, want it past the %d it had", root.Key, after.AdvancesRevision, rootRevision)
	}
	history, err := prioritystore.History(ctx, database.Pool, prioritystore.KindIssue, root.Key, prioritystore.RelationAdvances)
	if err != nil {
		t.Fatalf("read %s's advances history: %v", root.Key, err)
	}
	acts := map[string][]bool{}
	for _, act := range history {
		acts[act.ToID] = append(acts[act.ToID], act.Asserted)
	}
	if !slices.Equal(acts[kept], []bool{true, false}) || !slices.Equal(acts[dropped], []bool{true}) {
		t.Fatalf("%s's advances history = %v, want %s stated then retracted and %s stated alone", root.Key, acts, kept, dropped)
	}
}

func assertAdvancesRead(t *testing.T, handler http.Handler, target string, want map[string][]string) {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	rows := apitest.DecodeBody[[]displaymodel.IssueSummary](t, response)
	got := make(map[string][]string, len(rows))
	for _, row := range rows {
		got[row.Key] = apitest.AdvanceEntries(row.Advances)
	}
	if len(got) != len(want) {
		t.Fatalf("%s answers %d issues (%v), want %d", target, len(got), slices.Sorted(maps.Keys(got)), len(want))
	}
	for key, entries := range want {
		answered, listed := got[key]
		if !listed {
			t.Fatalf("%s answers no row for %s", target, key)
		}
		if !slices.Equal(answered, entries) {
			t.Fatalf("%s says %s advances %v, want %v", target, key, answered, entries)
		}
	}
}

func listedIssuePage(t *testing.T, handler http.Handler, target string) displaymodel.IssueSummaryPage {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[displaymodel.IssueSummaryPage](t, response)
}

func TestListIssuesFiltersByRepeatedStatus(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "STAT")
	keys := map[string]string{}
	for _, status := range []string{model.IssueStatusTriage, "todo", "in_progress", "backlog", "done"} {
		moved := status
		if status == model.IssueStatusTriage {
			moved = ""
		}
		keys[status] = apitest.SeedPriorityIssue(t, handler, "STAT", "Work in "+status, moved, "", nil)
	}
	every := slices.Sorted(maps.Values(keys))
	for query, statuses := range map[string][]string{
		"project=STAT":                         nil,
		"project=STAT&status=":                 nil,
		"project=STAT&status=todo":             {"todo"},
		"project=STAT&status=todo&status=todo": {"todo"},
		"project=STAT&status=todo&status=backlog&status=in_progress": {"todo", "backlog", "in_progress"},
		"project=STAT&status=done&status=":                           {"done"},
	} {
		want := every
		if statuses != nil {
			want = []string{}
			for _, status := range statuses {
				want = append(want, keys[status])
			}
			slices.Sort(want)
		}
		if got := slices.Sorted(slices.Values(apitest.ListedIssueKeys(t, handler, "/api/v1/issues?"+query))); !slices.Equal(got, want) {
			t.Fatalf("?%s answers %v, want %v", query, got, want)
		}
	}
}

func TestAStatusTheLifecycleDoesNotHoldIsNoRefusal(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "STAT")
	apitest.SeedPriorityIssue(t, handler, "STAT", "Work in triage", "", "", nil)
	apitest.SeedPriorityIssue(t, handler, "STAT", "Work in todo", "todo", "", nil)
	working := apitest.SeedPriorityIssue(t, handler, "STAT", "Work in progress", "in_progress", "", nil)
	for _, query := range []string{"status=almost", "project=STAT&status=almost", "project=STAT&status=Todo", "project=STAT&status=almost&status=closed"} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?"+query, nil, "alice")
		if body := strings.TrimSpace(response.Body.String()); response.Code != http.StatusOK || body != "[]" {
			t.Fatalf("?%s: status=%d body=%s, want 200 and the empty list", query, response.Code, body)
		}
	}
	if page := listedIssuePage(t, handler, "/api/v1/issues?project=STAT&status=almost&limit=10"); len(page.Issues) != 0 || page.Total != 0 {
		t.Fatalf("a paged unknown status answers %d rows counting %d, want an empty page counting none", len(page.Issues), page.Total)
	}
	for _, query := range []string{"project=STAT&status=almost&status=in_progress", "project=STAT&status=in_progress&status=Todo"} {
		if got := apitest.ListedIssueKeys(t, handler, "/api/v1/issues?"+query); !slices.Equal(got, []string{working}) {
			t.Fatalf("?%s answers %v, want the in_progress issue %s alone", query, got, working)
		}
	}
}

func TestAdvancesAnyIsTheComplementOfNone(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	for _, project := range []string{"LEFT", "RIGHT"} {
		apitest.CreateTestProject(t, handler, project)
	}
	kept := apitest.CreateTestPriority(t, handler, map[string]any{"id": "kept-goal", "title": "Kept goal"}, "alice").ID
	dropped := apitest.CreateTestPriority(t, handler, map[string]any{"id": "dropped-goal", "title": "Dropped goal"}, "alice").ID

	root := apitest.SeedPriorityIssue(t, handler, "LEFT", "Root under the kept goal", "", "", []string{kept})
	child := apitest.SeedPriorityIssue(t, handler, "LEFT", "Child inheriting it", "in_progress", root, nil)
	grandchild := apitest.SeedPriorityIssue(t, handler, "LEFT", "Grandchild inheriting it", "", child, nil)
	above := apitest.SeedPriorityIssue(t, handler, "RIGHT", "Above the issue that states it", "in_progress", "", nil)
	stated := apitest.SeedPriorityIssue(t, handler, "RIGHT", "Stating it below a root that does not", "", above, []string{kept})
	underDropped := apitest.SeedPriorityIssue(t, handler, "RIGHT", "Under the dropped goal", "", "", []string{dropped})
	belowDropped := apitest.SeedPriorityIssue(t, handler, "RIGHT", "Below the dropped goal", "", underDropped, nil)
	unrelated := apitest.SeedPriorityIssue(t, handler, "LEFT", "Under nothing", "", "", nil)
	if deleted := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v1/priorities/"+dropped,
		nil, "alice"); deleted.Code != http.StatusNoContent {
		t.Fatalf("delete %s: status=%d body=%s", dropped, deleted.Code, deleted.Body.String())
	}

	wantAny := slices.Sorted(slices.Values([]string{root, child, grandchild, stated}))
	wantNone := slices.Sorted(slices.Values([]string{above, underDropped, belowDropped, unrelated}))
	sorted := func(target string) []string {
		return slices.Sorted(slices.Values(apitest.ListedIssueKeys(t, handler, target)))
	}
	if got := sorted("/api/v1/issues?advances=" + core.AnyAdvancesFilterForTest); !slices.Equal(got, wantAny) {
		t.Fatalf("advances=any answers %v, want the issues that state the kept goal or sit below one that does: %v", got, wantAny)
	}
	if got := sorted("/api/v1/issues?advances=" + core.NoAdvancesFilterForTest); !slices.Equal(got, wantNone) {
		t.Fatalf("advances=none answers %v, want %v", got, wantNone)
	}
	every := apitest.ListedIssueKeys(t, handler, "/api/v1/issues")
	if got := apitest.ListedIssueKeys(t, handler, "/api/v1/issues?advances=any&advances=none"); !slices.Equal(got, every) {
		t.Fatalf("any and none together answer %v, want the whole listing %v", got, every)
	}
	if got := sorted("/api/v1/issues?advances=any&advances=" + kept); !slices.Equal(got, wantAny) {
		t.Fatalf("any beside %s answers %v, want any's own %v", kept, got, wantAny)
	}
	assertAdvancesRead(t, handler, "/api/v1/issues?advances=any", map[string][]string{
		root: {kept + " own"}, child: {kept + " inherited"}, grandchild: {kept + " inherited"}, stated: {kept + " own"},
	})

	for _, narrowed := range []string{"project=LEFT", "project=RIGHT", "status=in_progress", "status=triage&status=todo"} {
		whole := sorted("/api/v1/issues?" + narrowed)
		some := sorted("/api/v1/issues?" + narrowed + "&advances=any")
		none := sorted("/api/v1/issues?" + narrowed + "&advances=none")
		if len(some) == 0 || len(none) == 0 {
			t.Fatalf("?%s splits into %v and %v, want both arms holding an issue so the split decides something", narrowed, some, none)
		}
		for _, key := range some {
			if slices.Contains(none, key) {
				t.Fatalf("?%s answers %s under both any and none", narrowed, key)
			}
		}
		if union := slices.Sorted(slices.Values(slices.Concat(some, none))); !slices.Equal(union, whole) {
			t.Fatalf("?%s's any %v and none %v together are %v, want the listing %v", narrowed, some, none, union, whole)
		}
	}
}

func TestListIssuesAnswersTheMoveOnlyWhenAsked(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	ctx := context.Background()
	apitest.CreateTestProject(t, handler, "MOVE")
	twice := apitest.SeedPriorityIssue(t, handler, "MOVE", "Moved twice", "", "", nil)
	apitest.MoveTestIssue(t, handler, twice, "backlog", "bob")
	apitest.MoveTestIssue(t, handler, twice, "icebox", "alice")
	if retitled := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+twice,
		map[string]any{"title": "Moved twice, then retitled"}, "bob"); retitled.Code != http.StatusOK {
		t.Fatalf("retitle %s: status=%d body=%s", twice, retitled.Code, retitled.Body.String())
	}
	unrecorded := apitest.SeedPriorityIssue(t, handler, "MOVE", "Parked before moves were recorded", "", "", nil)
	if _, err := database.Pool.Exec(ctx, `update issues set status = 'backlog' where key = $1`, unrecorded); err != nil {
		t.Fatalf("park %s with no event: %v", unrecorded, err)
	}
	returned := apitest.SeedPriorityIssue(t, handler, "MOVE", "Parked and taken back", "backlog", "", nil)
	apitest.MoveTestIssue(t, handler, returned, "todo", "bob")
	never := apitest.SeedPriorityIssue(t, handler, "MOVE", "Never parked", "", "", nil)

	var wantAt, retitledAt time.Time
	if err := database.Pool.QueryRow(ctx, `
		select created_at from events
		where issue_key = $1 and type = 'issue.updated' and payload->'changed' @> '"status"'::jsonb
		order by seq desc limit 1`, twice).Scan(&wantAt); err != nil {
		t.Fatalf("read the time %s was moved into icebox: %v", twice, err)
	}
	if err := database.Pool.QueryRow(ctx, `
		select created_at from events where issue_key = $1 and type = 'issue.updated'
		order by seq desc limit 1`, twice).Scan(&retitledAt); err != nil {
		t.Fatalf("read the time %s was retitled: %v", twice, err)
	}
	if !retitledAt.After(wantAt) {
		t.Fatalf("%s's newest event is at %v, want the retitle after its move at %v", twice, retitledAt, wantAt)
	}

	for _, query := range []string{"project=MOVE", "project=MOVE&limit=10", "project=MOVE&moved=false"} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?"+query, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("list ?%s: status=%d body=%s", query, response.Code, response.Body.String())
		}
		if body := response.Body.String(); strings.Contains(body, `"moved_at"`) || strings.Contains(body, `"moved_by"`) {
			t.Fatalf("?%s, which asks for no move, answers a row carrying one: %s", query, body)
		}
	}

	for _, query := range []string{"project=MOVE&moved=true", "project=MOVE&moved=true&limit=10"} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?"+query, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("list ?%s: status=%d body=%s", query, response.Code, response.Body.String())
		}
		var rows []displaymodel.IssueSummary
		if strings.Contains(query, "limit=") {
			rows = apitest.DecodeBody[displaymodel.IssueSummaryPage](t, response).Issues
		} else {
			rows = apitest.DecodeBody[[]displaymodel.IssueSummary](t, response)
		}
		byKey := map[string]displaymodel.IssueSummary{}
		for _, row := range rows {
			byKey[row.Key] = row
		}
		if len(byKey) != 4 {
			t.Fatalf("?%s answers %d issues, want the 4 of the project", query, len(byKey))
		}
		moved := byKey[twice]
		if moved.MovedAt == nil || !moved.MovedAt.Equal(wantAt) {
			t.Fatalf("?%s says %s was moved at %v, want %v, its move into icebox", query, twice, moved.MovedAt, wantAt)
		}
		if moved.MovedBy == nil || *moved.MovedBy != (model.Actor{Kind: "user", ID: "alice", Proven: true}) {
			t.Fatalf("?%s says %s was moved by %v, want alice, who moved it into icebox", query, twice, moved.MovedBy)
		}
		for _, key := range []string{unrecorded, returned, never} {
			if row := byKey[key]; row.MovedAt != nil || row.MovedBy != nil {
				t.Fatalf("?%s says %s (%s) was moved at %v by %v, want neither", query, key, row.Status, row.MovedAt, row.MovedBy)
			}
		}
	}
}

func faultListingStatuses(statuses []string) string {
	var query strings.Builder
	for _, status := range statuses {
		query.WriteString("&status=" + status)
	}
	return query.String()
}

func TestTheListingAnswersTheFaultLists(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	for _, project := range []string{"CORE", "OPS"} {
		apitest.CreateTestProject(t, handler, project)
	}
	for _, id := range []string{"ship-the-daemon", "pace-the-work", "gone-goal"} {
		apitest.CreateTestPriority(t, handler, map[string]any{"id": id, "title": id}, "alice")
	}

	apitest.SeedPriorityIssue(t, handler, "CORE", "Unplaced in progress", "in_progress", "", nil)
	apitest.SeedPriorityIssue(t, handler, "OPS", "Unplaced in testing", "testing", "", nil)
	apitest.SeedPriorityIssue(t, handler, "CORE", "Unplaced in review", "needs_review", "", nil)
	retroRoot := apitest.SeedPriorityIssue(t, handler, "CORE", "Unplaced root in retro", "retro", "", nil)
	apitest.SeedPriorityIssue(t, handler, "CORE", "The child that carries the relation", "todo", retroRoot, []string{"ship-the-daemon"})
	placed := apitest.SeedPriorityIssue(t, handler, "CORE", "Placed in progress", "in_progress", "", []string{"ship-the-daemon"})
	apitest.SeedPriorityIssue(t, handler, "CORE", "Placed by inheritance in testing", "testing", placed, nil)
	apitest.SeedPriorityIssue(t, handler, "OPS", "In review under the gone goal", "needs_review", "", []string{"gone-goal"})

	backlogParent := apitest.SeedPriorityIssue(t, handler, "CORE", "Backlog work's parent", "todo", "", []string{"pace-the-work"})
	backlogChild := apitest.SeedPriorityIssue(t, handler, "CORE", "Backlog work", "todo", backlogParent, []string{"ship-the-daemon"})
	apitest.MoveTestIssue(t, handler, backlogChild, "backlog", "bob")
	inheritedOnly := apitest.SeedPriorityIssue(t, handler, "CORE", "In backlog under its parent's priority alone", "todo", backlogParent, nil)
	apitest.MoveTestIssue(t, handler, inheritedOnly, "backlog", "bob")
	restated := apitest.SeedPriorityIssue(t, handler, "CORE", "In backlog restating its parent's priority", "todo", backlogParent, []string{"pace-the-work"})
	apitest.MoveTestIssue(t, handler, restated, "backlog", "bob")
	apitest.SeedPriorityIssue(t, handler, "OPS", "Iced on its own", "icebox", "", []string{"ship-the-daemon"})
	unrecorded := apitest.SeedPriorityIssue(t, handler, "OPS", "In backlog with no recorded move", "todo", "", []string{"pace-the-work"})
	if _, err := database.Pool.Exec(context.Background(), `update issues set status = 'backlog' where key = $1`, unrecorded); err != nil {
		t.Fatalf("move %s to backlog with no event: %v", unrecorded, err)
	}
	apitest.SeedPriorityIssue(t, handler, "OPS", "In backlog under nothing", "backlog", "", nil)
	apitest.SeedPriorityIssue(t, handler, "OPS", "Iced under the gone goal", "icebox", "", []string{"gone-goal"})
	apitest.SeedPriorityIssue(t, handler, "CORE", "Finished under a priority", "done", "", []string{"ship-the-daemon"})
	if deleted := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v1/priorities/gone-goal",
		nil, "alice"); deleted.Code != http.StatusNoContent {
		t.Fatalf("delete gone-goal: status=%d body=%s", deleted.Code, deleted.Body.String())
	}

	body := apitest.ReadPriorities(t, handler, "")
	unplaced, inBacklog := body.WorkUnderNoPriority, body.PriorityWorkParked
	notFaulted := map[string]string{
		inheritedOnly: "it names no priority itself",
		restated:      "the issue above it carries the priority it names",
	}
	for key, why := range notFaulted {
		if slices.Contains(apitest.FaultKeys(inBacklog.Issues), key) {
			t.Fatalf("the priorities read lists %s as priority work in backlog or icebox, want it left out: %s", key, why)
		}
	}
	if unplaced.Count != 5 || len(unplaced.Issues) != unplaced.Count {
		t.Fatalf("the priorities read counts %d issues in flight under no priority and draws %d, want all 5 drawn",
			unplaced.Count, len(unplaced.Issues))
	}
	if inBacklog.Count != 3 || len(inBacklog.Issues) != inBacklog.Count {
		t.Fatalf("the priorities read counts %d priority issues in backlog or icebox and draws %d, want all 3 drawn",
			inBacklog.Count, len(inBacklog.Issues))
	}

	unplacedListing := "/api/v1/issues?advances=none" + faultListingStatuses(model.IssueStatusesInFlight)
	if got, want := slices.Sorted(slices.Values(apitest.ListedIssueKeys(t, handler, unplacedListing))),
		slices.Sorted(slices.Values(apitest.FaultKeys(unplaced.Issues))); !slices.Equal(got, want) {
		t.Fatalf("%s answers %v, want the work in flight under no priority %v", unplacedListing, got, want)
	}

	response := apitest.DispatchRequest(t, handler, http.MethodGet, apitest.BacklogTabListing, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list %s: status=%d body=%s", apitest.BacklogTabListing, response.Code, response.Body.String())
	}
	rows := map[string]displaymodel.IssueSummary{}
	for _, row := range apitest.DecodeBody[[]displaymodel.IssueSummary](t, response) {
		rows[row.Key] = row
	}
	for key, why := range notFaulted {
		if _, listed := rows[key]; listed {
			t.Fatalf("%s answers %s, want it left out: %s", apitest.BacklogTabListing, key, why)
		}
	}
	if got, want := slices.Sorted(maps.Keys(rows)), slices.Sorted(slices.Values(apitest.FaultKeys(inBacklog.Issues))); !slices.Equal(got, want) {
		t.Fatalf("%s answers %v, want the priority work in backlog or icebox %v", apitest.BacklogTabListing, got, want)
	}
	for _, fault := range inBacklog.Issues {
		row := rows[fault.Key]
		sameAt := (row.MovedAt == nil) == (fault.MovedAt == nil) && (row.MovedAt == nil || row.MovedAt.Equal(*fault.MovedAt))
		sameBy := (row.MovedBy == nil) == (fault.MovedBy == nil) && (row.MovedBy == nil || *row.MovedBy == *fault.MovedBy)
		if !sameAt || !sameBy {
			t.Fatalf("%s says %s was moved at %v by %v, where the read's list says %v by %v",
				apitest.BacklogTabListing, fault.Key, row.MovedAt, row.MovedBy, fault.MovedAt, fault.MovedBy)
		}
		if got, want := apitest.AdvanceEntries(fault.Advances), apitest.AdvanceEntries(row.Advances); !slices.Equal(got, want) {
			t.Fatalf("the read's list says %s advances %v, where %s answers %v", fault.Key, got, apitest.BacklogTabListing, want)
		}
	}
	if got := apitest.AdvanceEntries(apitest.BacklogRow(t, body, backlogChild).Advances); !slices.Equal(got, []string{"pace-the-work inherited", "ship-the-daemon own"}) {
		t.Fatalf("the read's list says %s advances %v, want ship-the-daemon its own and pace-the-work inherited from its parent",
			backlogChild, got)
	}
	scoped := "/api/v1/issues?advances=pace-the-work&open=true"
	scopedKeys := apitest.ListedIssueKeys(t, handler, scoped)
	for key := range notFaulted {
		if !slices.Contains(scopedKeys, key) {
			t.Fatalf("%s answers %v, want %s among them: it advances pace-the-work", scoped, scopedKeys, key)
		}
	}
	if row := rows[backlogChild]; row.MovedBy == nil || *row.MovedBy != (model.Actor{Kind: "user", ID: "bob", Proven: true}) {
		t.Fatalf("%s says %s was moved by %v, want bob, so the comparison above is of a recorded move", apitest.BacklogTabListing, backlogChild, row.MovedBy)
	}
	if row := rows[unrecorded]; row.MovedAt != nil || row.MovedBy != nil {
		t.Fatalf("%s says %s was moved at %v by %v, want neither: no event records its move", apitest.BacklogTabListing, unrecorded, row.MovedAt, row.MovedBy)
	}
}
