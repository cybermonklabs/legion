package metrics

import (
	"maps"
	"math"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion/legiontest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// TestTheFactsShareOutEachIssuesBarHours: each hour is counted once. An issue's parts add up to
// its work time less its queued time and less the hours it waited while a child worked (the
// child's own facts count those), an ask's hours are waiting on a person, and the rest go to the
// phases the status history draws, with no observation at all.
func TestTheFactsShareOutEachIssuesBarHours(t *testing.T) {
	root := newIssue("INFRA-1").worked("implementer", hour(0)).closedAt(hour(10)).
		statusAt(hour(0), "in_progress").
		statusAt(hour(6), "needs_review").
		statusAt(hour(10), "done").
		asked(hour(1), hour(2))
	child := newIssue("INFRA-2").under("INFRA-1").worked("implementer", hour(3)).closedAt(hour(5)).
		statusAt(hour(3), "in_progress").
		statusAt(hour(5), "done")
	population := fixture(hour(-24), hour(24), root, child)

	facts := factsAt(population, nil)
	// The root waited on its child from hour 3 to hour 5, and the child waited on none.
	waited := map[string]float64{"INFRA-1": 2, "INFRA-2": 0}
	for key, row := range facts {
		var sum float64
		for _, spent := range row.PhaseHours {
			sum += spent
		}
		want := row.WorkHours - row.QueuedHours - waited[key]
		if math.Abs(sum-want) > 0.001 {
			t.Errorf("%s holds %g h by phase, want its bar hours %g: %v", key, sum, want, row.PhaseHours)
		}
	}
	if got := facts["INFRA-1"]; got.PhaseHours[breakdownPerson] != 1 || got.PhaseHours[legion.ColumnAwaitingChildren] != 0 {
		t.Errorf("the root waited %g h on a person and holds %g h of waiting on children among its parts, want 1 and none: %v",
			got.PhaseHours[breakdownPerson], got.PhaseHours[legion.ColumnAwaitingChildren], got.PhaseHours)
	}
	if got := facts["INFRA-1"]; got.WorkHours != 10 || got.ReviewRounds != 1 || !got.Root || got.Tree != "INFRA-1" {
		t.Errorf("the root's facts are %+v, want 10 h of work, one review round and its own tree", got)
	}
	if got := facts["INFRA-2"]; got.WorkHours != 2 || got.Root || got.Tree != "INFRA-1" {
		t.Errorf("the child's facts are %+v, want 2 h of work in the root's tree", got)
	}
}

// TestAMergedIssuesWaitForItsChecksIsAPartOfItsOwn: the parts an issue's hours are shared out over
// are the board's columns (partsOf over legion.Columns), so the hours a merged issue waits in
// `verifying` while its close waits for the checks of its Verification document stand under that
// column's own part. With no column for the phase they fell to `other`, the part that holds the
// hours no other part took, where no reader could tell a wait for checks from any other hour the
// parts do not name.
func TestAMergedIssuesWaitForItsChecksIsAPartOfItsOwn(t *testing.T) {
	issue := newIssue("INFRA-1").worked("implementer", hour(0)).closedAt(hour(6)).
		observeString(legion.FieldPhase, hour(0), "implementing").
		observeString(legion.FieldPhase, hour(3), "verifying").
		observeString(legion.FieldPhase, hour(6), "done")
	got := factsAt(fixture(hour(-24), hour(24), issue), nil)["INFRA-1"]
	if got.PhaseHours["verifying"] != 3 || got.PhaseHours[breakdownOther] != 0 {
		t.Errorf("the merged issue holds %g h under `verifying` and %g h under `other`, want its three hours of waiting for its checks under its own part: %v",
			got.PhaseHours["verifying"], got.PhaseHours[breakdownOther], got.PhaseHours)
	}
}

// TestEveryIssueWithPhaseWorkHasFactsWhateverItsHoursAre: an open issue's hours run to the
// population's end, an issue whose work took no measured time keeps an entry with no part, and an
// issue no Legion role worked has no entry at all.
func TestEveryIssueWithPhaseWorkHasFactsWhateverItsHoursAre(t *testing.T) {
	open := newIssue("INFRA-1").worked("implementer", hour(0)).statusAt(hour(0), "in_progress")
	instant := newIssue("INFRA-2").under("INFRA-1").worked("implementer", hour(4)).closedAt(hour(4))
	untouched := newIssue("INFRA-3").under("INFRA-1").closedAt(hour(6))
	facts := factsAt(fixture(hour(-24), hour(8), open, instant, untouched), nil)

	if got := facts["INFRA-1"]; got.WorkHours != 8 {
		t.Errorf("the open issue holds %g h of work, want the eight to the population's end: %+v", got.WorkHours, got)
	}
	got, has := facts["INFRA-2"]
	if !has || len(got.PhaseHours) != 0 || got.WorkHours != 0 {
		t.Errorf("the issue that closed where it opened has facts %+v (%t), want an entry with no part", got, has)
	}
	if _, worked := facts["INFRA-3"]; worked {
		t.Error("an issue no Legion role worked has facts, want none: a reader takes an entry for Legion worked it")
	}
}

// TestTheFactsCountTheSlotHoursAndTheDepthInTheTree: the slot hours are the stretch the issue's
// own `slot` observations say it held a slot, and the depth is the child_of links between the
// issue and its tree's root.
func TestTheFactsCountTheSlotHoursAndTheDepthInTheTree(t *testing.T) {
	// The root took slot 1 at hour 2 and gave it up at hour 7, so it held one for five hours.
	root := newIssue("INFRA-1").worked("architect", hour(0)).closedAt(hour(12)).
		statusAt(hour(0), "in_progress").
		statusAt(hour(12), "done").
		observe(legion.FieldSlot, hour(2), "1").
		observe(legion.FieldSlot, hour(7), "null")
	child := newIssue("INFRA-2").under("INFRA-1").worked("implementer", hour(3)).closedAt(hour(9)).
		statusAt(hour(3), "in_progress").
		statusAt(hour(9), "done")
	grandchild := newIssue("INFRA-3").under("INFRA-2").worked("tester", hour(5)).closedAt(hour(8)).
		statusAt(hour(5), "in_progress").
		statusAt(hour(8), "done")
	facts := factsAt(fixture(hour(-24), hour(24), root, child, grandchild), nil)

	if got := facts["INFRA-1"]; got.SlotHours != 5 {
		t.Errorf("the root held a slot for %g h, want the five from hour 2 to hour 7: %+v", got.SlotHours, got)
	}
	if got := facts["INFRA-2"]; got.SlotHours != 0 {
		t.Errorf("the child held a slot for %g h, want none: it has no slot observation of its own", got.SlotHours)
	}
	depths := map[string]int{"INFRA-1": 0, "INFRA-2": 1, "INFRA-3": 2}
	for key, want := range depths {
		got := facts[key]
		if got.Tree != "INFRA-1" || got.TreeDepth != want {
			t.Errorf("%s is %d links below %s, want %d below INFRA-1", key, got.TreeDepth, got.Tree, want)
		}
	}
}

// TestTheFactsNameWhenAnIssueOpenedClosedAndWasWorked: the issue's own row gives the opening and
// the close, the bar spans give the first and the last moment of its measured work, and an issue
// whose work took no measured time has neither moment.
func TestTheFactsNameWhenAnIssueOpenedClosedAndWasWorked(t *testing.T) {
	worked := newIssue("INFRA-1").openedAt(hour(-2)).worked("implementer", hour(1)).closedAt(hour(6)).
		statusAt(hour(1), "in_progress").
		statusAt(hour(6), "done")
	instant := newIssue("INFRA-2").under("INFRA-1").openedAt(hour(0)).
		worked("implementer", hour(4)).closedAt(hour(4))
	open := newIssue("INFRA-3").under("INFRA-1").openedAt(hour(1)).
		worked("tester", hour(2)).statusAt(hour(2), "in_progress")
	facts := factsAt(fixture(hour(-24), hour(8), worked, instant, open), nil)

	got := facts["INFRA-1"]
	if !got.OpenedAt.Equal(hour(-2)) || got.ClosedAt == nil || !got.ClosedAt.Equal(hour(6)) {
		t.Errorf("the worked issue opened at %s and closed at %v, want hour -2 and hour 6", got.OpenedAt, got.ClosedAt)
	}
	if got.WorkFirstAt == nil || !got.WorkFirstAt.Equal(hour(1)) || got.WorkLastAt == nil || !got.WorkLastAt.Equal(hour(6)) {
		t.Errorf("its work ran from %v to %v, want hour 1 to hour 6", got.WorkFirstAt, got.WorkLastAt)
	}
	if got := facts["INFRA-2"]; got.WorkFirstAt != nil || got.WorkLastAt != nil {
		t.Errorf("the issue whose work took no measured time ran from %v to %v, want neither moment: %+v",
			got.WorkFirstAt, got.WorkLastAt, got)
	}
	if got := facts["INFRA-3"]; got.ClosedAt != nil || got.WorkLastAt == nil || !got.WorkLastAt.Equal(hour(8)) {
		t.Errorf("the open issue closed at %v and was last worked at %v, want no close and the population's end",
			got.ClosedAt, got.WorkLastAt)
	}
}

// TestTheFactsOfNamedIssuesAreTheFactsOfTheWholeProject: ReadIssues reads one tree where
// ReadProject reads every issue of the project, and the facts of the issues asked for are the
// same either way, field by field, as are the filings of the filed issues named with them. A
// consumer can therefore recompute one issue's row without reading a whole project's event
// history.
func TestTheFactsOfNamedIssuesAreTheFactsOfTheWholeProject(t *testing.T) {
	database := storetest.Open(t)
	// Two trees, so a read of one tree's issues covers one tree and leaves the other unread. Each
	// tree's sessions file an issue of every class beside the architect's children (Spec.Filings):
	// one into the tree, one outside every tree and one by the controller.
	fixture := legiontest.Seed(t, database.Pool, legiontest.Spec{Trees: 2, AwaitingChildren: true, Filings: true})
	now := fixture.To
	// The first tree: Seed writes each tree's root, that tree's children and then the issues its
	// sessions filed, so the history's first issues per tree are the first tree's.
	perTree := len(fixture.Keys) / len(fixture.Roots)
	keys, otherTree := fixture.Keys[:perTree], fixture.Keys[perTree:]

	startedProject := time.Now()
	project, err := ReadProject(t.Context(), database.Pool, fixture.Project, now)
	projectRead := time.Since(startedProject)
	if err != nil {
		t.Fatalf("read the project: %v", err)
	}
	// The tree's keys name its filed issues too: ReadIssues keeps the ones a Legion session of the
	// project filed.
	startedIssues := time.Now()
	named, err := ReadIssues(t.Context(), database.Pool, fixture.Project, keys, keys, now)
	issuesRead := time.Since(startedIssues)
	if err != nil {
		t.Fatalf("read the named issues: %v", err)
	}
	// The same filed issues and no key asked for: the scope then holds the tree only through the
	// filers ReadIssues adds to it, and each filing's class and filer's phase read the filer's
	// timeline.
	filedAlone, err := ReadIssues(t.Context(), database.Pool, fixture.Project, nil, keys, now)
	if err != nil {
		t.Fatalf("read the named filed issues alone: %v", err)
	}

	whole, part := factsAt(project, nil), factsAt(named, nil)
	if len(whole) != len(fixture.PhaseWork) {
		t.Fatalf("the project's facts hold %d issues (%v), want the %d with Legion phase work",
			len(whole), slices.Sorted(maps.Keys(whole)), len(fixture.PhaseWork))
	}
	compared, worked := 0, 0
	for _, key := range keys {
		want, has := whole[key]
		if !has {
			// An issue no Legion role worked (the follow-up a person filed, and the three issues
			// Spec.Filings files), which has facts in neither read.
			continue
		}
		compared++
		got := part[key]
		if !reflect.DeepEqual(want, got) {
			t.Errorf("%s reads %+v from its own tree and %+v from the whole project, want one answer", key, got, want)
		}
		if want.WorkHours > 0 {
			worked++
		}
	}
	if compared == 0 || worked == 0 {
		t.Fatalf("%d of the tree's issues were compared and %d of them hold work hours, which proves nothing",
			compared, worked)
	}
	if got := whole[fixture.Roots[0]].PhaseHours[legion.ColumnAwaitingChildren]; got <= 0 {
		t.Errorf("root %s holds %g h in awaiting_children, want nonzero awaiting_children phase hours", fixture.Roots[0], got)
	}
	// The other tree is outside the keys asked for, so its issues carry no Legion work this read
	// gathered and no facts: that is what makes the two reads different reads.
	for _, key := range otherTree {
		if got, read := part[key]; read {
			t.Errorf("the facts of %s, in the tree nobody asked for, are %+v, want none", key, got)
		}
	}
	// The filings of the tree's filed issues are the whole project's, filing for filing, in the
	// order both read them, from the tree's read and from the read of its filed issues alone.
	inTree := make(map[string]bool, len(keys))
	for _, key := range keys {
		inTree[key] = true
	}
	var filings []IssueFiling
	for _, filing := range ProjectFilings(project) {
		if inTree[filing.Key] {
			filings = append(filings, filing)
		}
	}
	if len(filings) == 0 {
		t.Fatalf("the project's filings hold none of the tree's issues, so the reads' filings compare nothing")
	}
	for _, read := range []struct {
		name       string
		population *Population
	}{{"the tree's read", named}, {"the read of its filed issues alone", filedAlone}} {
		if got := ProjectFilings(read.population); !reflect.DeepEqual(got, filings) {
			t.Errorf("%s answers the filings\n%+v\nand the whole project\n%+v", read.name, got, filings)
		}
	}
	t.Logf("%d issues compared, %d of them with work hours, and %d filings; ReadProject took %s over %d issues and ReadIssues took %s over %d",
		compared, worked, len(filings), projectRead, len(fixture.Keys), issuesRead, len(keys))
}

// TestTheFactsOfTheWantedIssuesAreTheirFactsAmongEveryIssue: the computation asked for some
// issues of a population computes the facts of those alone, and each equals the facts the same
// population answers for it when every issue is computed, field by field: no issue's facts read
// what the computation of another issue left behind. The issues asked for are every other issue
// of two trees, an issue no Legion role worked among them, which has facts in neither.
func TestTheFactsOfTheWantedIssuesAreTheirFactsAmongEveryIssue(t *testing.T) {
	database := storetest.Open(t)
	fixture := legiontest.Seed(t, database.Pool, legiontest.Spec{Trees: 2})
	population, err := ReadProject(t.Context(), database.Pool, fixture.Project, fixture.To)
	if err != nil {
		t.Fatalf("read the project: %v", err)
	}
	wanted := map[string]bool{fixture.NoPhaseWork[0]: true}
	for index, key := range fixture.Keys {
		if index%2 == 1 {
			wanted[key] = true
		}
	}
	every, some := factsAt(population, nil), factsAt(population, wanted)
	kept := 0
	for _, key := range slices.Sorted(maps.Keys(every)) {
		got, computed := some[key]
		switch {
		case !wanted[key] && computed:
			t.Errorf("%s was not asked for and its facts were computed: %+v", key, got)
		case wanted[key] && !computed:
			t.Errorf("%s was asked for, has Legion phase work and no facts were computed", key)
		case wanted[key] && !reflect.DeepEqual(got, every[key]):
			t.Errorf("%s computed among the issues asked for is\n%+v\nand among every issue\n%+v", key, got, every[key])
		case wanted[key]:
			kept++
		}
	}
	if _, computed := some[fixture.NoPhaseWork[0]]; computed {
		t.Errorf("%s, which no Legion role worked, has facts", fixture.NoPhaseWork[0])
	}
	if kept == 0 || kept == len(every) {
		t.Fatalf("%d of the %d issues with facts were asked for, which proves nothing", kept, len(every))
	}
	t.Logf("%d of %d issues' facts computed alone, each equal to its facts among every issue", kept, len(every))
}
