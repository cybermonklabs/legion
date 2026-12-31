//go:build testhooks

package delivery_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery/measures"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry"
)

var liveFrom = time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)

const liveRepo = "acme/widgets"

func livePR(n int) delivery.DeliveryPRView {
	merged := liveFrom.Add(time.Duration(n) * time.Hour)
	issue, title, priority, agent := "ACME-1", "First issue", "P1", "s-1"
	return delivery.DeliveryPRView{
		ID: liveRepo + "#" + strconv.Itoa(n), Repo: liveRepo, Number: n, Title: "feat: change " + strconv.Itoa(n),
		URL: "https://github.com/" + liveRepo + "/pull/" + strconv.Itoa(n), Author: "octocat",
		CreatedAt: &merged, MergedAt: &merged, Issue: &issue, IssueTitle: &title, Priority: &priority,
		Components: []string{"ACME/api"}, Sessions: []string{"s-1"}, ParentAgent: &agent,
		DeployedStatus: delivery.DeployedStatusWaiting,
	}
}

func withIssue(pr delivery.DeliveryPRView, key, title string) delivery.DeliveryPRView {
	pr.Issue, pr.IssueTitle = &key, &title
	return pr
}

func shippedBy(pr delivery.DeliveryPRView, run int64, at time.Time) delivery.DeliveryPRView {
	pr.DeployRun, pr.DeployedAt, pr.DeployedStatus = &run, &at, delivery.DeployedStatusDeployed
	return pr
}

func liveRun(id int64, n int, prs ...delivery.DeliveryPRView) delivery.DeliveryRunView {
	started := liveFrom.Add(time.Duration(n) * time.Hour)
	completed := started.Add(time.Hour)
	success := delivery.DeliveryJobConclusionSuccess
	runSuccess := delivery.DeliveryRunConclusionSuccess
	shipped := []delivery.DeliveryShippedPRView{}
	for _, pr := range prs {
		shipped = append(shipped, delivery.DeliveryShippedPRView{ID: pr.ID, Title: pr.Title})
	}
	return delivery.DeliveryRunView{
		ID: id, URL: "https://github.com/" + liveRepo + "/actions/runs/" + strconv.FormatInt(id, 10),
		HeadSHA: fmt.Sprintf("%040d", id), HeadAt: started.Add(-10 * time.Minute), StartedAt: started,
		CompletedAt: &completed, Conclusion: &runSuccess,
		Production: &delivery.DeliveryRunProductionView{Conclusion: &success, CompletedAt: &completed},
		FailedJobs: []delivery.DeliveryRunJobView{}, PRs: shipped,
	}
}

func liveTimelineOf(to time.Time, prs []delivery.DeliveryPRView, waiting []delivery.DeliveryWaitingPRView, runs []delivery.DeliveryRunView) core.DeliveryTimelineWithMeasuresForTest {
	rows := make([]core.DeliveryRowForTest, len(prs))
	issueTitles := map[string]string{}
	components := map[string]delivery.DeliveryComponentView{}
	sessionTitles := map[string]string{}
	sessionPRCounts := map[string]int{}
	for i, pr := range prs {
		rows[i] = core.NewDeliveryRowForTest(pr)
		if pr.Issue != nil {
			issueTitles[*pr.Issue] = *pr.IssueTitle
		}
		for _, component := range pr.Components {
			components[component] = delivery.DeliveryComponentView{Title: strings.TrimPrefix(component, "ACME/")}
		}
		if len(pr.Sessions) > 0 {
			sessionPRCounts[pr.Sessions[0]]++
			sessionTitles[pr.Sessions[0]] = "Session " + pr.Sessions[0]
		}
	}
	window := delivery.DeliveryWindowView{From: liveFrom, To: to}
	freshness := delivery.DeliveryFreshnessView{LastEventAt: &to, LastReconcileAt: &to}
	return core.DeliveryTimelineWithMeasuresForTest{
		DeliveryTimelineResponse: delivery.DeliveryTimelineResponse{
			Window: window, PRs: prs, Waiting: waiting, Runs: runs,
			FacetCounts: core.DeliveryFacetCountsForTest(rows, core.DeliverySelectionForTest{}), ColorCounts: core.DeliveryColorCountsForTest(rows),
			Components: components, IssueTitles: issueTitles, Freshness: freshness,
			SessionGroups: []delivery.SessionGroup{}, SessionTitles: sessionTitles, SessionPRCounts: sessionPRCounts,
		},
		Measures: liveMeasuresOf(window, to, len(runs)),
	}
}

func liveMeasuresOf(window delivery.DeliveryWindowView, computedAt time.Time, deploys int) core.DeliveryMeasuresResponseForTest {
	return core.DeliveryMeasuresResponseForTest{
		Window: window, ComputedAt: computedAt,
		Measures:    measures.Result{DeployFrequency: measures.DeployFrequency{SuccessfulDeploys: deploys}, Daily: []measures.DailyPoint{}},
		FlagsSource: core.DeliveryFlagsSourceNoneForTest, UnownedP0: []delivery.UnownedIssue{}, Targets: measures.DefaultTargets,
		Status:    measures.Status{UnownedP0: true},
		Freshness: delivery.DeliveryFreshnessView{LastEventAt: &computedAt},
	}
}

func livePipelineOf(computedAt time.Time, n int) core.DeliveryPipelineResponseForTest {
	empty := measures.Timing{Days: []measures.Day{}}
	return core.DeliveryPipelineResponseForTest{
		Days:       []string{"2026-09-25", "2026-09-26", "2026-09-27", "2026-09-28", "2026-09-29", "2026-09-30", "2026-10-01"},
		ComputedAt: computedAt,
		PRChecks:   core.DeliveryPipelinePRChecksForTest{Run: empty, SlowestJobs: []measures.JobTiming{}, FailingJobs: []measures.FailingJob{}},
		ProductionApply: measures.DeployJobTiming{Job: "deploy / production", Timing: measures.Timing{
			Days: []measures.Day{}, Total: measures.Cell{N: n, Success: n},
		}},
		MergeToProduction: measures.LeadTimeTiming{Days: []measures.LeadTimeDay{}},
		OpenedToMerge:     measures.LeadTimeTiming{Days: []measures.LeadTimeDay{}},
		Targets:           measures.DefaultTargets,
		Freshness:         delivery.DeliveryFreshnessView{LastEventAt: &computedAt},
	}
}

var liveLegionAt = liveFrom.Add(48 * time.Hour)

func liveLegionBoard(at time.Time, started bool) core.LegionBoardResponseForTest {
	grown := at.Sub(liveLegionAt).Minutes()
	cards := map[string][]core.LegionBoardCardForTest{
		legion.ColumnImplementing: {{
			Key: "ACME-2", Title: "The implementer's child", Priority: new(1), ResolvedPriority: new(1),
			Phase: legion.PhaseImplementing, PhaseSince: new(liveLegionAt.Add(-3 * time.Hour)), Slot: new(0),
			Roles: []string{"implementer"}, BlockedBy: []string{}, Needs: []string{}, SlotUse: new(legion.SlotUseWorking), Tree: "ACME-1",
		}},
		legion.ColumnAwaitingChildren: {{
			Key: "ACME-1", Title: "The parent waiting on its child", Priority: new(1), ResolvedPriority: new(1),
			Phase: legion.PhaseAwaitingChildren, PhaseSince: new(liveLegionAt.Add(-4 * time.Hour)), Roles: []string{},
			BlockedBy: []string{"ACME-2"}, Needs: []string{"ACME-2"},
			Waiting: &core.LegionBoardWaitingForTest{
				Reason: legion.WaitingBlocked, Since: new(liveLegionAt.Add(-4 * time.Hour)),
				BlockedBy: []string{"ACME-2"}, Needs: []string{"ACME-2"},
			},
			Tree: "ACME-1",
		}},
	}
	queued := core.LegionBoardCardForTest{
		Key: "ACME-3", Title: "The queued root", Priority: new(2), ResolvedPriority: new(2),
		Phase: legion.PhaseAdmitted, PhaseSince: new(liveLegionAt.Add(-3 * time.Hour)), Roles: []string{},
		BlockedBy: []string{}, Needs: []string{}, Tree: "ACME-3",
	}
	segments := []telemetry.IssueSegment{
		{Project: "ACME", IssueKey: "ACME-1", IssueType: "task", Kind: "stage", Segment: "design", Segments: 1, Minutes: new(120.0), ComputedAt: new(liveLegionAt.Add(-10 * time.Minute))},
		{Project: "ACME", IssueKey: "ACME-2", IssueType: "task", Kind: "stage", Segment: "implementing", Segments: 1, Minutes: new(180 + grown), Open: 1, ComputedAt: new(liveLegionAt.Add(-10 * time.Minute))},
	}
	slots := 1
	if started {
		queued.Slot, queued.Roles, queued.SlotUse = new(1), []string{"architect"}, new(legion.SlotUseWorking)
		cards[legion.ColumnDesign] = []core.LegionBoardCardForTest{queued}
		segments = append(segments, telemetry.IssueSegment{
			Project: "ACME", IssueKey: "ACME-3", IssueType: "task", Kind: "stage", Segment: "design", Segments: 1, Minutes: new(15.0), Open: 1, ComputedAt: new(at.Add(-time.Minute)),
		})
		slots = 2
	} else {
		queued.WaitingPlace = new(1)
		queued.Waiting = &core.LegionBoardWaitingForTest{Reason: legion.WaitingReady, Since: new(liveLegionAt.Add(-3 * time.Hour)), BlockedBy: []string{}, Needs: []string{}}
		cards[legion.ColumnQueue] = []core.LegionBoardCardForTest{queued}
	}
	columns := make([]core.LegionBoardColumnForTest, 0, len(legion.Columns))
	for _, column := range legion.Columns {
		held := cards[column.ID]
		if held == nil {
			held = []core.LegionBoardCardForTest{}
		}
		columns = append(columns, core.LegionBoardColumnForTest{ID: column.ID, Label: core.LegionBoardColumnLabelsForTest[column.ID], Cards: held})
	}
	header := core.LegionBoardHeaderForTest{
		SlotsInUse: slots, SlotCap: new(3), Trees: 2, QueueLength: len(cards[legion.ColumnQueue]),
		ReadAt: new(at.Add(-30 * time.Second)), ReadOK: true,
	}
	numbers := core.LegionBoardTelemetryForTest{
		State:    core.TelemetryConfiguredForTest,
		Window:   delivery.DeliveryWindowView{From: at.AddDate(0, 0, -core.LegionBoardTelemetryDaysForTest), To: at},
		Segments: segments,
		Stages: []telemetry.IssueStage{{
			Project: "ACME", IssueKey: "ACME-2", IssueType: "task", Stage: "implementing", Visits: 2, OpenVisits: 1,
			Minutes: new(45.0), SendBacks: 1, RepeatVisits: 1, RepeatMinutes: new(0.0), OpenSince: new(liveLegionAt.Add(-3 * time.Hour)), ComputedAt: new(liveLegionAt.Add(-10 * time.Minute)),
		}},
		StageStats: []telemetry.StageStat{{
			Project: "ACME", IssueType: "task", Kind: "stage", Segment: "implementing", Ended: 4,
			P50Minutes: new(90.0), P90Minutes: new(240.0), Hours: new(9.5), Share: new(0.5),
		}},
		TypeSummaries: []telemetry.TypeSummary{{
			Project: "ACME", IssueType: "task", Finished: 4, FinishedLast7Days: 4, P50HoursToFinish: new(20.0),
			P90HoursToFinish: new(48.0), OpenVisits: 2, OldestOpenVisitMinutes: new(240.0), OpenVisitMinutes: []float64{240, 180},
			LargestSegment: new("implementing"), LargestShare: new(0.5),
		}},
	}
	return core.LegionBoardResponseForTest{
		Project: "ACME", Header: header, Columns: columns, Telemetry: numbers,
		Settings: map[string]json.RawMessage{"max_slots": json.RawMessage(`3`)}, ComputedAt: at,
	}
}

func liveDiff(t *testing.T, held, next core.DeliveryLiveEncodedForTest) (core.DeliveryLiveDelta, bool) {
	t.Helper()
	delta, ok := core.DiffDeliveryBodyForTest(next, core.DeliveryLiveEncodedRevsForTest(&held))
	if !ok {
		got, want := testserver.LiveComparable(t, held), testserver.LiveComparable(t, next)
		for _, field := range core.DeliveryLiveClassesWithChangesOfForTest(core.DeliveryLiveKindsForTest[core.DeliveryLiveEncodedKindForTest(&next)]) {
			delete(got, field)
			delete(want, field)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("no delta, but the bodies differ:\nheld: %v\nnext: %v", got, want)
		}
		return delta, false
	}
	applied := testserver.LiveApply(t, held, delta)
	if got, want := testserver.LiveComparable(t, applied), testserver.LiveComparable(t, next); !reflect.DeepEqual(got, want) {
		t.Fatalf("the delta does not land on the next body:\napplied: %v\nnext:    %v", got, want)
	}
	if got, want := liveFlatRevs(liveApplyRevs(core.DeliveryLiveEncodedRevsForTest(&held), delta.Revs)), liveFlatRevs(core.DeliveryLiveEncodedRevsForTest(&next)); !reflect.DeepEqual(got, want) {
		t.Fatalf("the delta's revisions do not land on the next body's:\napplied: %v\nnext:    %v", got, want)
	}
	return delta, true
}

func liveApplyRevs(held core.DeliveryLiveRevs, changes access.DeliveryLiveRevChanges) core.DeliveryLiveRevs {
	flat := liveFlatRevs(held)
	for list, revs := range changes.Items {
		for id, rev := range revs {
			liveSetRev(flat, rev, "items", list, id)
		}
	}
	for name, revs := range changes.Maps {
		for key, rev := range revs {
			liveSetRev(flat, rev, "maps", name, key)
		}
	}
	for name, facets := range changes.Counts {
		for facet, revs := range facets {
			for key, rev := range revs {
				liveSetRev(flat, rev, "counts", name, facet, key)
			}
		}
	}
	for name, rev := range changes.Fields {
		flat[liveRevPath("fields", name)] = rev
	}
	return liveUnflatRevs(flat)
}

func liveRevPath(parts ...string) string { return strings.Join(parts, "\x00") }

func liveSetRev(flat map[string]string, rev *string, parts ...string) {
	if rev == nil {
		delete(flat, liveRevPath(parts...))
	} else {
		flat[liveRevPath(parts...)] = *rev
	}
}

func liveFlatRevs(revs core.DeliveryLiveRevs) map[string]string {
	flat := map[string]string{}
	for list, items := range revs.Items {
		for id, rev := range items {
			flat[liveRevPath("items", list, id)] = rev
		}
	}
	for name, entries := range revs.Maps {
		for key, rev := range entries {
			flat[liveRevPath("maps", name, key)] = rev
		}
	}
	for name, facets := range revs.Counts {
		for facet, values := range facets {
			for key, rev := range values {
				flat[liveRevPath("counts", name, facet, key)] = rev
			}
		}
	}
	for name, rev := range revs.Fields {
		flat[liveRevPath("fields", name)] = rev
	}
	return flat
}

func liveUnflatRevs(flat map[string]string) core.DeliveryLiveRevs {
	revs := core.DeliveryLiveRevs{Items: map[string]map[string]string{}, Maps: map[string]map[string]string{}, Counts: map[string]map[string]map[string]string{}, Fields: map[string]string{}}
	for path, rev := range flat {
		parts := strings.Split(path, "\x00")
		switch parts[0] {
		case "items":
			if revs.Items[parts[1]] == nil {
				revs.Items[parts[1]] = map[string]string{}
			}
			revs.Items[parts[1]][parts[2]] = rev
		case "maps":
			if revs.Maps[parts[1]] == nil {
				revs.Maps[parts[1]] = map[string]string{}
			}
			revs.Maps[parts[1]][parts[2]] = rev
		case "counts":
			if revs.Counts[parts[1]] == nil {
				revs.Counts[parts[1]] = map[string]map[string]string{}
			}
			if revs.Counts[parts[1]][parts[2]] == nil {
				revs.Counts[parts[1]][parts[2]] = map[string]string{}
			}
			revs.Counts[parts[1]][parts[2]][parts[3]] = rev
		case "fields":
			revs.Fields[parts[1]] = rev
		}
	}
	return revs
}

func liveCounts(delta core.DeliveryLiveDelta, name string) map[string]map[string]int {
	out := map[string]map[string]int{}
	for facet, counts := range delta.Counts[name] {
		out[facet] = map[string]int{}
		for key, count := range counts {
			if count == nil {
				out[facet][key] = -1
			} else {
				out[facet][key] = *count
			}
		}
	}
	return out
}

func liveMapValues(t *testing.T, delta core.DeliveryLiveDelta, name string) map[string]any {
	t.Helper()
	out := map[string]any{}
	for key, raw := range delta.Maps[name] {
		var value any
		if err := json.Unmarshal(raw, &value); err != nil {
			t.Fatalf("%s[%s]: %v", name, key, err)
		}
		out[key] = value
	}
	return out
}

func liveSections(delta core.DeliveryLiveDelta) (set, items, maps_, counts []string) {
	return slices.Sorted(maps.Keys(delta.Set)), slices.Sorted(maps.Keys(delta.Items)),
		slices.Sorted(maps.Keys(delta.Maps)), slices.Sorted(maps.Keys(delta.Counts))
}

func TestAnUnchangedBodyDiffsToNothing(t *testing.T) {
	t.Parallel()
	to := liveFrom.Add(48 * time.Hour)
	body := liveTimelineOf(to, []delivery.DeliveryPRView{livePR(1), livePR(2)}, []delivery.DeliveryWaitingPRView{}, []delivery.DeliveryRunView{liveRun(7, 3)})
	held := testserver.MustEncodeLive(t, core.DeliveryLiveTimelineForTest, body)
	again := testserver.MustEncodeLive(t, core.DeliveryLiveTimelineForTest, body)
	if _, ok := liveDiff(t, held, again); ok {
		t.Fatal("an unchanged timeline sent a delta")
	}
	if _, ok := core.DiffDeliveryBodyForTest(held, core.DeliveryLiveEncodedRevsForTest(&held)); ok {
		t.Fatal("a body diffed against its own revisions sent a delta")
	}
	measuresBody := testserver.MustEncodeLive(t, core.DeliveryLiveMeasuresForTest, body.Measures)
	if _, ok := liveDiff(t, measuresBody, testserver.MustEncodeLive(t, core.DeliveryLiveMeasuresForTest, body.Measures)); ok {
		t.Fatal("unchanged measures sent a delta")
	}
	pipeline := testserver.MustEncodeLive(t, core.DeliveryLivePipelineForTest, livePipelineOf(to, 3))
	if _, ok := liveDiff(t, pipeline, testserver.MustEncodeLive(t, core.DeliveryLivePipelineForTest, livePipelineOf(to, 3))); ok {
		t.Fatal("an unchanged pipeline sent a delta")
	}
}

func TestOneMergeSendsOnlyTheCountsItMoved(t *testing.T) {
	t.Parallel()
	to := liveFrom.Add(48 * time.Hour)
	elsewhere := livePR(9)
	elsewhere.Repo, elsewhere.ID, elsewhere.Author = "acme/other", "acme/other#9", "hubot"
	elsewhere.Sessions, elsewhere.ParentAgent, elsewhere.DeployedStatus = []string{"s-2"}, new("s-2"), delivery.DeployedStatusNotTracked
	before := []delivery.DeliveryPRView{livePR(1), livePR(2), livePR(3), elsewhere}
	merged := withIssue(livePR(4), "ACME-2", "Second issue")
	after := append(slices.Clone(before), merged)

	held := testserver.MustEncodeLive(t, core.DeliveryLiveTimelineForTest, liveTimelineOf(to, before, []delivery.DeliveryWaitingPRView{}, []delivery.DeliveryRunView{}))
	next := testserver.MustEncodeLive(t, core.DeliveryLiveTimelineForTest, liveTimelineOf(to, after, []delivery.DeliveryWaitingPRView{}, []delivery.DeliveryRunView{}))
	delta, ok := liveDiff(t, held, next)
	if !ok {
		t.Fatal("a merge sent no delta")
	}

	if got := testserver.LiveUpsertIDs(t, delta, "prs"); !slices.Equal(got, []string{"acme/widgets#4"}) {
		t.Errorf("items.prs.upsert = %v, want the merged pull request alone", got)
	}
	if got := delta.Items["prs"].Remove; len(got) != 0 {
		t.Errorf("items.prs.remove = %v, want none", got)
	}
	wantFacets := map[string]map[string]int{
		"repo": {liveRepo: 4}, "parent_agent": {"s-1": 4}, "session": {"s-1": 4}, "issue": {"ACME-2": 1},
		"priority": {"P1": 5}, "component": {"ACME/api": 5}, "author": {"octocat": 4}, "rework": {"value": 5},
		"deployed": {"waiting": 4},
	}
	if got := liveCounts(delta, "facet_counts"); !reflect.DeepEqual(got, wantFacets) {
		t.Errorf("counts.facet_counts = %v, want %v", got, wantFacets)
	}
	wantColors := map[string]map[string]int{
		"repo": {liveRepo: 4}, "author": {"octocat": 4}, "priority": {"P1": 5}, "component": {"ACME/api": 5},
		"parent_agent": {"s-1": 4},
	}
	if got := liveCounts(delta, "color_counts"); !reflect.DeepEqual(got, wantColors) {
		t.Errorf("counts.color_counts = %v, want %v", got, wantColors)
	}
	if got := liveMapValues(t, delta, "session_pr_counts"); !reflect.DeepEqual(got, map[string]any{"s-1": float64(4)}) {
		t.Errorf("maps.session_pr_counts = %v, want the one session", got)
	}
	if got := liveMapValues(t, delta, "issue_titles"); !reflect.DeepEqual(got, map[string]any{"ACME-2": "Second issue"}) {
		t.Errorf("maps.issue_titles = %v, want only the newly named issue", got)
	}
	set, items, mapNames, counts := liveSections(delta)
	if len(set) != 0 || !slices.Equal(items, []string{"prs"}) ||
		!slices.Equal(mapNames, []string{"issue_titles", "session_pr_counts"}) ||
		!slices.Equal(counts, []string{"color_counts", "facet_counts"}) {
		t.Errorf("delta sections: set %v, items %v, maps %v, counts %v; want nothing beyond the merge's", set, items, mapNames, counts)
	}
}

func TestAKeyThatLeftIsNull(t *testing.T) {
	t.Parallel()
	to := liveFrom.Add(48 * time.Hour)
	second := withIssue(livePR(2), "ACME-2", "Second issue")
	second.Author = "hubot"
	held := testserver.MustEncodeLive(t, core.DeliveryLiveTimelineForTest, liveTimelineOf(to, []delivery.DeliveryPRView{livePR(1), second}, []delivery.DeliveryWaitingPRView{}, []delivery.DeliveryRunView{}))
	relinked := withIssue(second, "ACME-1", "First issue")
	next := testserver.MustEncodeLive(t, core.DeliveryLiveTimelineForTest, liveTimelineOf(to, []delivery.DeliveryPRView{livePR(1), relinked}, []delivery.DeliveryWaitingPRView{}, []delivery.DeliveryRunView{}))
	delta, ok := liveDiff(t, held, next)
	if !ok {
		t.Fatal("a re-linked pull request sent no delta")
	}
	if got := liveCounts(delta, "facet_counts")["issue"]; !reflect.DeepEqual(got, map[string]int{"ACME-1": 2, "ACME-2": -1}) {
		t.Errorf("counts.facet_counts.issue = %v, want ACME-1 2 and ACME-2 null", got)
	}
	if raw := delta.Counts["facet_counts"]["issue"]["ACME-2"]; raw != nil {
		t.Errorf("the count that left is %d, want null", *raw)
	}
	if rev, ok := delta.Revs.Counts["facet_counts"]["issue"]["ACME-2"]; !ok || rev != nil {
		t.Errorf("revs.counts.facet_counts.issue.ACME-2 = %v (present %v), want null", rev, ok)
	}
	if got := liveMapValues(t, delta, "issue_titles"); !reflect.DeepEqual(got, map[string]any{"ACME-2": nil}) {
		t.Errorf("maps.issue_titles = %v, want ACME-2 null", got)
	}
	if rev, ok := delta.Revs.Maps["issue_titles"]["ACME-2"]; !ok || rev != nil {
		t.Errorf("revs.maps.issue_titles.ACME-2 = %v (present %v), want null", rev, ok)
	}
	encoded, err := json.Marshal(delta)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"ACME-2":null`} {
		if !bytes.Contains(encoded, []byte(want)) {
			t.Errorf("the delta's JSON lacks %s: %s", want, encoded)
		}
	}
}

func TestAPullRequestThatLeftTheWindowIsRemoved(t *testing.T) {
	t.Parallel()
	heldTo := liveFrom.Add(48 * time.Hour)
	held := testserver.MustEncodeLive(t, core.DeliveryLiveTimelineForTest, liveTimelineOf(heldTo, []delivery.DeliveryPRView{livePR(1), livePR(2), livePR(3)}, []delivery.DeliveryWaitingPRView{}, []delivery.DeliveryRunView{}))
	nextBody := liveTimelineOf(heldTo.Add(90*time.Minute), []delivery.DeliveryPRView{livePR(2), livePR(3)}, []delivery.DeliveryWaitingPRView{}, []delivery.DeliveryRunView{})
	nextBody.Window.From = liveFrom.Add(90 * time.Minute)
	next := testserver.MustEncodeLive(t, core.DeliveryLiveTimelineForTest, nextBody)
	delta, ok := liveDiff(t, held, next)
	if !ok {
		t.Fatal("a pull request leaving the window sent no delta")
	}
	if got := delta.Items["prs"]; !slices.Equal(got.Remove, []string{"acme/widgets#1"}) || len(got.Upsert) != 0 {
		t.Errorf("items.prs = %+v, want #1 removed and nothing upserted", got)
	}
	if rev, ok := delta.Revs.Items["prs"]["acme/widgets#1"]; !ok || rev != nil {
		t.Errorf("revs.items.prs[#1] = %v (present %v), want null", rev, ok)
	}
	if got := liveCounts(delta, "facet_counts")["repo"]; !reflect.DeepEqual(got, map[string]int{liveRepo: 2}) {
		t.Errorf("counts.facet_counts.repo = %v, want 2", got)
	}
	var window delivery.DeliveryWindowView
	if err := json.Unmarshal(delta.Set["window"], &window); err != nil || !window.From.Equal(nextBody.Window.From) {
		t.Errorf("set.window = %s (%v), want the moved window", delta.Set["window"], err)
	}
}

func TestADeployFlipsEveryWaitingPullRequestItShipped(t *testing.T) {
	t.Parallel()
	to := liveFrom.Add(72 * time.Hour)
	prs := make([]delivery.DeliveryPRView, 20)
	for i := range prs {
		prs[i] = livePR(i + 1)
	}
	waitingMerged := liveFrom.Add(-2 * time.Hour)
	waiting := []delivery.DeliveryWaitingPRView{{MergedAt: waitingMerged}, {MergedAt: waitingMerged.Add(time.Hour)}}
	old := liveRun(99, 0)
	held := testserver.MustEncodeLive(t, core.DeliveryLiveTimelineForTest, liveTimelineOf(to, prs, waiting, []delivery.DeliveryRunView{old}))

	deployedAt := liveFrom.Add(30 * time.Hour)
	shipped := make([]delivery.DeliveryPRView, len(prs))
	for i, pr := range prs {
		shipped[i] = shippedBy(pr, 100, deployedAt)
	}
	flipped := []delivery.DeliveryWaitingPRView{{MergedAt: waitingMerged, DeployedAt: &deployedAt}, {MergedAt: waitingMerged.Add(time.Hour), DeployedAt: &deployedAt}}
	next := testserver.MustEncodeLive(t, core.DeliveryLiveTimelineForTest, liveTimelineOf(to, shipped, flipped, []delivery.DeliveryRunView{old, liveRun(100, 29, shipped...)}))

	delta, ok := liveDiff(t, held, next)
	if !ok {
		t.Fatal("a deploy sent no delta")
	}
	if got := testserver.LiveUpsertIDs(t, delta, "prs"); len(got) != 20 {
		t.Errorf("items.prs.upsert holds %d pull requests, want the 20 it shipped", len(got))
	}
	if got := testserver.LiveUpsertIDs(t, delta, "runs"); !slices.Equal(got, []string{"100"}) {
		t.Errorf("items.runs.upsert = %v, want the deploy alone", got)
	}
	set, items, mapNames, counts := liveSections(delta)
	if !slices.Equal(set, []string{"measures", "waiting"}) {
		t.Errorf("set = %v, want waiting whole and the measures the deploy moved", set)
	}
	if !slices.Equal(items, []string{"prs", "runs"}) || len(mapNames) != 0 || !slices.Equal(counts, []string{"facet_counts"}) {
		t.Errorf("items %v, maps %v, counts %v; want prs and runs, no map, the facet counts", items, mapNames, counts)
	}
	if got := liveCounts(delta, "facet_counts"); !reflect.DeepEqual(got, map[string]map[string]int{"deployed": {"deployed": 20, "waiting": -1}}) {
		t.Errorf("counts.facet_counts = %v, want deployed 20 and waiting null", got)
	}
}

func TestAWindowThatMovedAloneSendsNothing(t *testing.T) {
	t.Parallel()
	prs := []delivery.DeliveryPRView{livePR(1), livePR(2)}
	heldTo := liveFrom.Add(48 * time.Hour)
	held := testserver.MustEncodeLive(t, core.DeliveryLiveTimelineForTest, liveTimelineOf(heldTo, prs, []delivery.DeliveryWaitingPRView{}, []delivery.DeliveryRunView{}))
	nextTo := heldTo.Add(time.Minute)
	moved := testserver.MustEncodeLive(t, core.DeliveryLiveTimelineForTest, liveTimelineOf(nextTo, prs, []delivery.DeliveryWaitingPRView{}, []delivery.DeliveryRunView{}))
	if delta, ok := core.DiffDeliveryBodyForTest(moved, core.DeliveryLiveEncodedRevsForTest(&held)); ok {
		t.Fatalf("a window that moved alone sent %+v", delta)
	}
	window := delivery.DeliveryWindowView{From: liveFrom, To: heldTo}
	heldMeasures := testserver.MustEncodeLive(t, core.DeliveryLiveMeasuresForTest, liveMeasuresOf(window, heldTo, 1))
	window.To = nextTo
	if delta, ok := core.DiffDeliveryBodyForTest(testserver.MustEncodeLive(t, core.DeliveryLiveMeasuresForTest, liveMeasuresOf(window, nextTo, 1)), core.DeliveryLiveEncodedRevsForTest(&heldMeasures)); ok {
		t.Fatalf("a measures window that moved alone sent %+v", delta)
	}

	retitled := slices.Clone(prs)
	retitled[1].Title = "feat: renamed"
	next := testserver.MustEncodeLive(t, core.DeliveryLiveTimelineForTest, liveTimelineOf(nextTo, retitled, []delivery.DeliveryWaitingPRView{}, []delivery.DeliveryRunView{}))
	delta, ok := liveDiff(t, held, next)
	if !ok {
		t.Fatal("a retitled pull request sent no delta")
	}
	if set, _, _, _ := liveSections(delta); !slices.Equal(set, []string{"window"}) {
		t.Errorf("set = %v, want the window included with the change", set)
	}
	var got delivery.DeliveryWindowView
	if err := json.Unmarshal(delta.Set["window"], &got); err != nil || !got.To.Equal(nextTo) {
		t.Errorf("set.window = %s (%v), want to %s", delta.Set["window"], err, nextTo)
	}
	afterMove, ok := core.DiffDeliveryBodyForTest(next, core.DeliveryLiveEncodedRevsForTest(&moved))
	if !ok {
		t.Fatal("a retitled pull request sent no delta to a page holding the moved window")
	}
	if _, included := afterMove.Set["window"]; included {
		t.Error("set.window was sent to a page that already holds it")
	}
}

func TestComputedAtAndFreshnessAloneAreNoChange(t *testing.T) {
	t.Parallel()
	heldAt := liveFrom.Add(48 * time.Hour)
	nextAt := heldAt.Add(5 * time.Minute)
	window := delivery.DeliveryWindowView{From: liveFrom, To: heldAt}
	failure := "rate limited"

	timeline := liveTimelineOf(heldAt, []delivery.DeliveryPRView{livePR(1)}, []delivery.DeliveryWaitingPRView{}, []delivery.DeliveryRunView{})
	held := testserver.MustEncodeLive(t, core.DeliveryLiveTimelineForTest, timeline)
	timeline.Freshness = delivery.DeliveryFreshnessView{LastEventAt: &nextAt, LastError: &failure, UnfetchableCount: 3}
	timeline.Measures.ComputedAt = nextAt
	timeline.Measures.Freshness = timeline.Freshness
	if delta, ok := core.DiffDeliveryBodyForTest(testserver.MustEncodeLive(t, core.DeliveryLiveTimelineForTest, timeline), core.DeliveryLiveEncodedRevsForTest(&held)); ok {
		t.Errorf("timeline: freshness and computed_at alone sent %+v", delta)
	}

	measuresBody := liveMeasuresOf(window, heldAt, 1)
	heldMeasures := testserver.MustEncodeLive(t, core.DeliveryLiveMeasuresForTest, measuresBody)
	measuresBody.ComputedAt, measuresBody.Freshness = nextAt, delivery.DeliveryFreshnessView{LastError: &failure}
	if delta, ok := core.DiffDeliveryBodyForTest(testserver.MustEncodeLive(t, core.DeliveryLiveMeasuresForTest, measuresBody), core.DeliveryLiveEncodedRevsForTest(&heldMeasures)); ok {
		t.Errorf("measures: freshness and computed_at alone sent %+v", delta)
	}

	pipeline := livePipelineOf(heldAt, 3)
	heldPipeline := testserver.MustEncodeLive(t, core.DeliveryLivePipelineForTest, pipeline)
	pipeline.ComputedAt, pipeline.Freshness = nextAt, delivery.DeliveryFreshnessView{LastError: &failure}
	if delta, ok := core.DiffDeliveryBodyForTest(testserver.MustEncodeLive(t, core.DeliveryLivePipelineForTest, pipeline), core.DeliveryLiveEncodedRevsForTest(&heldPipeline)); ok {
		t.Errorf("pipeline: freshness and computed_at alone sent %+v", delta)
	}
}

func TestAChangedMeasureSendsTheMeasuresWhole(t *testing.T) {
	t.Parallel()
	at := liveFrom.Add(48 * time.Hour)
	window := delivery.DeliveryWindowView{From: liveFrom, To: at}
	held := testserver.MustEncodeLive(t, core.DeliveryLiveMeasuresForTest, liveMeasuresOf(window, at, 1))
	nextBody := liveMeasuresOf(window, at.Add(time.Minute), 2)
	next := testserver.MustEncodeLive(t, core.DeliveryLiveMeasuresForTest, nextBody)
	delta, ok := liveDiff(t, held, next)
	if !ok {
		t.Fatal("a changed measure sent no delta")
	}
	if set, items, mapNames, counts := liveSections(delta); !slices.Equal(set, []string{"measures"}) || len(items)+len(mapNames)+len(counts) != 0 {
		t.Errorf("set %v, items %v, maps %v, counts %v; want the measures alone", set, items, mapNames, counts)
	}
	var sent measures.Result
	if err := json.Unmarshal(delta.Set["measures"], &sent); err != nil || !reflect.DeepEqual(sent, nextBody.Measures) {
		t.Errorf("set.measures = %s (%v), want the new measures whole", delta.Set["measures"], err)
	}

	nextBody = liveMeasuresOf(window, at, 1)
	nextBody.UnownedP0 = []delivery.UnownedIssue{{Key: "ACME-7", Title: "Outage"}}
	nextBody.Status.UnownedP0 = false
	if delta, ok := liveDiff(t, held, testserver.MustEncodeLive(t, core.DeliveryLiveMeasuresForTest, nextBody)); !ok {
		t.Error("an unowned P0 sent no delta")
	} else if set, _, _, _ := liveSections(delta); !slices.Equal(set, []string{"status", "unowned_p0"}) {
		t.Errorf("set = %v, want status and unowned_p0", set)
	}

	prs := []delivery.DeliveryPRView{livePR(1)}
	timeline := liveTimelineOf(at, prs, []delivery.DeliveryWaitingPRView{}, []delivery.DeliveryRunView{})
	heldTimeline := testserver.MustEncodeLive(t, core.DeliveryLiveTimelineForTest, timeline)
	timeline.Measures = liveMeasuresOf(timeline.Window, at.Add(time.Minute), 3)
	delta, ok = liveDiff(t, heldTimeline, testserver.MustEncodeLive(t, core.DeliveryLiveTimelineForTest, timeline))
	if !ok {
		t.Fatal("the timeline's changed measures sent no delta")
	}
	var sentWhole core.DeliveryMeasuresResponseForTest
	if err := json.Unmarshal(delta.Set["measures"], &sentWhole); err != nil || !reflect.DeepEqual(sentWhole.Measures, timeline.Measures.Measures) || !sentWhole.ComputedAt.Equal(timeline.Measures.ComputedAt) {
		t.Errorf("set.measures = %s (%v), want the timeline's new measures whole", delta.Set["measures"], err)
	}
}

func TestAPipelineCardThatMovedIsTheOnlyField(t *testing.T) {
	t.Parallel()
	at := liveFrom.Add(12 * time.Hour)
	held := testserver.MustEncodeLive(t, core.DeliveryLivePipelineForTest, livePipelineOf(at, 3))
	next := testserver.MustEncodeLive(t, core.DeliveryLivePipelineForTest, livePipelineOf(at.Add(time.Minute), 4))
	delta, ok := liveDiff(t, held, next)
	if !ok {
		t.Fatal("a production deploy's timing moved and sent no delta")
	}
	if set, items, mapNames, counts := liveSections(delta); !slices.Equal(set, []string{"production_apply"}) || len(items)+len(mapNames)+len(counts) != 0 {
		t.Errorf("set %v, items %v, maps %v, counts %v; want production_apply alone", set, items, mapNames, counts)
	}
	if got := slices.Sorted(maps.Keys(delta.Revs.Fields)); !slices.Equal(got, []string{"production_apply"}) {
		t.Errorf("revs.fields = %v, want production_apply alone", got)
	}
}

func TestDiffAgainstAPagesRevsAfterReconnect(t *testing.T) {
	t.Parallel()
	to := liveFrom.Add(48 * time.Hour)
	page := testserver.MustEncodeLive(t, core.DeliveryLiveTimelineForTest, liveTimelineOf(to, []delivery.DeliveryPRView{livePR(1), livePR(2), livePR(3)}, []delivery.DeliveryWaitingPRView{}, []delivery.DeliveryRunView{}))

	retitled := livePR(2)
	retitled.Title = "feat: renamed"
	nowBody := liveTimelineOf(to, []delivery.DeliveryPRView{retitled, livePR(3), livePR(5)}, []delivery.DeliveryWaitingPRView{}, []delivery.DeliveryRunView{})
	nowBody.SessionGroups = []delivery.SessionGroup{{
		ID: "8b1f0e64-58c4-4a3b-9b1e-6f4b2a8d1c11", Name: "Planners", Sessions: []string{"s-1"},
		CreatedBy: model.Actor{Kind: "user", ID: "alice"}, CreatedAt: to, UpdatedBy: model.Actor{Kind: "user", ID: "alice"}, UpdatedAt: to,
	}}
	now := testserver.MustEncodeLive(t, core.DeliveryLiveTimelineForTest, nowBody)

	delta, ok := liveDiff(t, page, now)
	if !ok {
		t.Fatal("a reconnecting page was sent nothing")
	}
	if got := testserver.LiveUpsertIDs(t, delta, "prs"); !slices.Equal(got, []string{"acme/widgets#2", "acme/widgets#5"}) {
		t.Errorf("items.prs.upsert = %v, want #2 and #5 in the body's order", got)
	}
	if got := delta.Items["prs"].Remove; !slices.Equal(got, []string{"acme/widgets#1"}) {
		t.Errorf("items.prs.remove = %v, want #1", got)
	}
	if got := testserver.LiveUpsertIDs(t, delta, "session_groups"); !slices.Equal(got, []string{nowBody.SessionGroups[0].ID}) {
		t.Errorf("items.session_groups.upsert = %v, want the new group", got)
	}
	if _, sent := delta.Items["runs"]; sent {
		t.Error("items.runs was sent, though no run changed")
	}
	if extra, ok := core.DiffDeliveryBodyForTest(now, liveApplyRevs(core.DeliveryLiveEncodedRevsForTest(&page), delta.Revs)); ok {
		t.Errorf("after the resume's delta the page is sent %+v more", extra)
	}
}

func TestAListWithARepeatedIDIsRefused(t *testing.T) {
	t.Parallel()
	body := liveTimelineOf(liveFrom.Add(time.Hour), []delivery.DeliveryPRView{livePR(1), livePR(1)}, []delivery.DeliveryWaitingPRView{}, []delivery.DeliveryRunView{})
	if _, _, err := core.EncodeDeliveryBodyForTest(core.DeliveryLiveTimelineForTest, body); err == nil || !strings.Contains(err.Error(), `"acme/widgets#1" twice`) {
		t.Fatalf("encode = %v, want a refusal naming the repeated id", err)
	}
}

// TestTheLiveFixturesAreWhatTheDiffWrites holds packages/contracts/fixtures/live, which the
// contracts' and the dashboard's Bun tests read, to the frames this package writes: a timeline
// snapshot, the delta of one deploy, a merge and a pull request leaving the window, the snapshot
// a page subscribing afterwards gets (applying the delta to the first gives its body, but for the
// freshness a delta never carries), a freshness verdict, an error, the event feed's start, one of
// its events and its end, and an agent view's responder verdict, the one agent frame whose data
// Dispatch writes itself. It writes a `legion` view's snapshot and delta as well
// (liveLegionBoard): the delta sends the columns, the header and the event store's numbers that
// moved, each whole. `go test ./internal/dispatch/api -run TestTheLiveFixturesAreWhatTheDiffWrites -update`
// rewrites them.
//
// If this test fails because it is brittle, delete it.
//
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it sets pmdoc's block ID generator for the whole process (pmdoc.SetBlockIDGenerator in liveFixtureEventFrame).
func TestTheLiveFixturesAreWhatTheDiffWrites(t *testing.T) {
	heldTo := liveFrom.Add(48 * time.Hour)
	second := withIssue(livePR(2), "ACME-2", "Second issue")
	second.Author = "hubot"
	held := testserver.MustEncodeLive(t, core.DeliveryLiveTimelineForTest, liveTimelineOf(heldTo,
		[]delivery.DeliveryPRView{livePR(1), second, livePR(3)},
		[]delivery.DeliveryWaitingPRView{{MergedAt: liveFrom.Add(-3 * time.Hour)}},
		[]delivery.DeliveryRunView{liveRun(41, 0)}))

	nextTo := heldTo.Add(90 * time.Minute)
	deployedAt := liveFrom.Add(47 * time.Hour)
	shipped := shippedBy(livePR(3), 42, deployedAt)
	nextBody := liveTimelineOf(nextTo,
		[]delivery.DeliveryPRView{shipped, livePR(4)},
		[]delivery.DeliveryWaitingPRView{{MergedAt: liveFrom.Add(-3 * time.Hour), DeployedAt: &deployedAt}},
		[]delivery.DeliveryRunView{liveRun(41, 0), liveRun(42, 46, shipped)})
	nextBody.Window.From = liveFrom.Add(90 * time.Minute)
	nextBody.Measures.Window = nextBody.Window
	next := testserver.MustEncodeLive(t, core.DeliveryLiveTimelineForTest, nextBody)

	delta, ok := liveDiff(t, held, next)
	if !ok {
		t.Fatal("the fixture's change sent no delta")
	}
	snapshotAt := heldTo.Add(-time.Minute)
	delta.Sub, delta.Seq, delta.ChangedAt = "timeline-1", "42", &deployedAt

	legionHeld := testserver.MustEncodeLive(t, core.LegionBoardViewForTest, liveLegionBoard(liveLegionAt, false))
	legionNextAt := liveLegionAt.Add(90 * time.Minute)
	legionNext := testserver.MustEncodeLive(t, core.LegionBoardViewForTest, liveLegionBoard(legionNextAt, true))
	legionDelta, ok := liveDiff(t, legionHeld, legionNext)
	if !ok {
		t.Fatal("the Legion board's change sent no delta")
	}
	if set := slices.Sorted(maps.Keys(legionDelta.Set)); len(legionDelta.Maps) != 0 || !slices.Equal(set, []string{"columns", "header", "telemetry"}) {
		t.Fatalf("the Legion board's delta sends the maps %v and the fields %v, want no map, and the columns, the header and the telemetry", legionDelta.Maps, set)
	}
	legionSnapshotAt, legionChangedAt := liveLegionAt.Add(-time.Minute), legionNextAt.Add(-time.Minute)
	legionDelta.Sub, legionDelta.Seq, legionDelta.ChangedAt = "legion-1", "42", &legionChangedAt

	event := testserver.LiveFixtureEventFrame(t)
	frames := map[string]any{
		"snapshot.json":        core.DeliveryLiveEncodedSnapshotForTest(held, "timeline-1", 41, &snapshotAt),
		"delta.json":           delta,
		"after.json":           core.DeliveryLiveEncodedSnapshotForTest(next, "timeline-1", 42, &deployedAt),
		"legion_snapshot.json": core.DeliveryLiveEncodedSnapshotForTest(legionHeld, "legion-1", 41, &legionSnapshotAt),
		"legion_delta.json":    legionDelta,
		"heartbeat.json":       core.LiveHeartbeatForTest,
		"freshness.json": core.DeliveryLiveFreshness{
			Type:      "freshness",
			Freshness: delivery.DeliveryFreshnessView{LastEventAt: &snapshotAt, LastReconcileAt: new(snapshotAt.Add(-2 * time.Hour))},
			Stale:     core.DeliveryReconciledSourcesForTest,
		},
		"error.json": dispatchwire.LiveError{
			Type: "error", Sub: "timeline-1", Code: "DELIVERY_NOT_CONFIGURED",
			Message: "delivery is not configured; set delivery_settings through PUT /api/v2/settings/delivery",
		},
		"events_start.json": access.LiveEventsStartForTest("events-1", 41, true),
		"event.json":        event,
		"ended.json":        access.LiveEndedForTest("events-1", access.LiveEndedBehindForTest),
		"agent.json":        access.LiveAgentFrameForTest("agent-1", access.AgentEventResponderForTest, access.ResponderEventForTest(true)),
	}
	for name, frame := range frames {
		got, err := json.MarshalIndent(frame, "", "  ")
		if err != nil {
			t.Fatalf("encode %s: %v", name, err)
		}
		got = append(got, '\n')
		path := filepath.Join("../../..", "..", "..", "..", "contracts", "fixtures", "live", name)
		if *apitest.UpdateFixtures {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, got, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s (run with -update to write it): %v", path, err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s differs from the frame the diff writes (run with -update):\n%s", path, got)
		}
	}
}

// TestTheClientLiveFixturesAreFramesTheSocketReads holds the page's frames in
// packages/contracts/fixtures/live, which the contracts' Bun tests hold to LiveSubscribe and
// LiveUnsubscribe key for key, to what the socket reads: each decodes into the struct the socket
// decodes it into, and each subscribe's resume decodes as its view's kind's. The decode here
// refuses a member the struct does not declare, where the socket ignores one
// (decodeSocketClientFrame, so a newer build's page is served): a key the contract gains that the
// server does not read fails here, rather than reaching every page as a member the server quietly
// drops.
func TestTheClientLiveFixturesAreFramesTheSocketReads(t *testing.T) {
	t.Parallel()
	read := func(name string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join("../../..", "..", "..", "..", "contracts", "fixtures", "live", name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		return data
	}
	for name, kind := range map[string]string{
		"subscribe_timeline.json": core.DeliveryLiveTimelineForTest,
		"subscribe_events.json":   access.LiveEventsViewForTest,
		"subscribe_agent.json":    access.LiveAgentViewForTest,
	} {
		frame := apitest.DecodeSocketFrameAs[access.LiveSubscribe](t, read(name))
		if frame.Type != "subscribe" || frame.Sub == "" || frame.View.Kind != kind {
			t.Errorf("%s = %+v, want a subscribe to a %s view", name, frame, kind)
			continue
		}
		var err error
		complete := false
		switch kind {
		case core.DeliveryLiveTimelineForTest:
			var resume *core.DeliveryLiveResume
			resume, err = access.DecodeLiveResumeForTest[core.DeliveryLiveResume](frame.Resume)
			complete = resume != nil && frame.View.Window != nil && frame.View.Query != nil
		case access.LiveEventsViewForTest:
			var resume *core.EventsLiveResume
			resume, err = access.DecodeLiveResumeForTest[core.EventsLiveResume](frame.Resume)
			complete = resume != nil
		case access.LiveAgentViewForTest:
			complete = !access.HasLiveResumeForTest(frame.Resume) && frame.View.SessionID != nil
		}
		if err != nil || !complete {
			t.Errorf("%s = %+v with resume %s, want every member its view's kind takes, as that kind's (%v)", name, frame, frame.Resume, err)
		}
	}
	unsubscribe := apitest.DecodeSocketFrameAs[access.LiveUnsubscribe](t, read("unsubscribe.json"))
	if unsubscribe.Type != "unsubscribe" || unsubscribe.Sub == "" {
		t.Errorf("unsubscribe.json = %+v, want an unsubscribe the socket reads", unsubscribe)
	}
}
