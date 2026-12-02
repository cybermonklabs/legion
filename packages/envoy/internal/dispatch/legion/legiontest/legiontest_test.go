package legiontest

import (
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/legion/metrics"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

// TestTheSeededHistoryAnswersFactsForEveryIssueLegionWorked: a seed of the default history, read
// back through metrics.ReadProject and shared out by metrics.ProjectFactsClosed, grown to the
// read's end, answers facts for at least the 200 issues the checks of this change count, and the
// four shapes the rig promises are in it: an open issue whose hours run to the moment of the
// computation, an issue whose work took no measured time and so holds no phase hours, an issue no
// Legion role worked and so has no entry, and a spread of phases that reaches every column of the
// board.
func TestTheSeededHistoryAnswersFactsForEveryIssueLegionWorked(t *testing.T) {
	database := storetest.Open(t)
	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)

	started := time.Now()
	fixture := Seed(t, database.Pool, Spec{Project: "LEGION", Now: now, AwaitingChildren: true, DeploymentStep: true})
	seeded := time.Since(started)

	population, err := metrics.ReadProject(t.Context(), database.Pool, fixture.Project, now)
	if err != nil {
		t.Fatalf("read the project: %v", err)
	}
	facts := map[string]metrics.IssueFacts{}
	for key, closed := range metrics.ProjectFactsClosed(population, nil) {
		facts[key] = closed.FactsAt(population.To)
	}
	if len(facts) < 200 {
		t.Fatalf("the facts hold %d issues of the %d seeded, want at least the 200 the checks count",
			len(facts), len(fixture.Keys))
	}
	if len(facts) != len(fixture.PhaseWork) {
		t.Errorf("the facts hold %d issues and the fixture names %d with Legion phase work, want one number",
			len(facts), len(fixture.PhaseWork))
	}
	for _, key := range fixture.PhaseWork {
		if _, has := facts[key]; !has {
			t.Fatalf("%s carries Legion phase work and has no facts entry", key)
		}
	}

	working := 0
	for _, key := range fixture.Open {
		got, has := facts[key]
		if !has {
			t.Fatalf("the open issue %s has no facts entry", key)
		}
		if got.WorkHours > 0 && len(got.PhaseHours) > 0 {
			working++
		}
	}
	if working == 0 {
		t.Errorf("none of the %d open issues holds work hours above zero, want the hours they have run to %s",
			len(fixture.Open), now.Format(time.RFC3339))
	}

	empty := 0
	for _, key := range fixture.NoMeasuredWork {
		got, has := facts[key]
		if !has {
			t.Fatalf("the issue %s whose work took no measured time has no facts entry", key)
		}
		if len(got.PhaseHours) == 0 && got.WorkHours == 0 {
			empty++
		} else {
			t.Errorf("%s holds %+v, want an entry with no phase hours at all", key, got)
		}
	}
	if empty == 0 {
		t.Error("no issue of the history holds an entry with no phase hours, which the facts' own rule needs")
	}

	for _, key := range fixture.NoPhaseWork {
		if got, has := facts[key]; has {
			t.Fatalf("%s has the facts %+v and no Legion role worked it, want no entry: a reader takes an entry for Legion worked it",
				key, got)
		}
	}

	for phase, column := range legion.PhaseColumns {
		if len(fixture.Phases[phase]) == 0 {
			t.Errorf("the history reaches no issue in phase %q, so the board's %q column is never reached", phase, column)
		}
	}

	// Each issue the sampler recorded at a step of a role the deployment defines holds that step's
	// hours under the board's step column, and no hour under `other`: the column is reached in
	// the facts as well as in the rows.
	for _, key := range fixture.Phases[legion.PhaseStep] {
		if got := facts[key]; got.PhaseHours[legion.ColumnStep] <= 0 || got.PhaseHours["other"] > 0 {
			t.Errorf("%s stood at a step of a role the deployment defines and holds %g h under %s and %g h under other, want hours under %s and none under other",
				key, got.PhaseHours[legion.ColumnStep], legion.ColumnStep, got.PhaseHours["other"], legion.ColumnStep)
		}
	}

	// What the history is for: hours that land in more than one part, review rounds above one,
	// and roots that waited on a person and on children. A fixture whose every issue holds one
	// part states nothing about a computation that shares hours out part by part.
	parts, rounds, waited, waitedChildren := 0, 0, 0, 0
	for key, got := range facts {
		if len(got.PhaseHours) >= 3 {
			parts++
		}
		if got.ReviewRounds >= 2 {
			rounds++
		}
		if got.Root && got.PhaseHours[legion.ColumnAwaiting] > 0 {
			waited++
		}
		if got.Root && got.PhaseHours[legion.ColumnAwaitingChildren] > 0 {
			waitedChildren++
		}
		if got.Tree == "" {
			t.Fatalf("%s holds the facts %+v and names no tree", key, got)
		}
	}
	if parts == 0 || rounds == 0 || waited == 0 || waitedChildren == 0 {
		t.Errorf("%d issues hold three parts or more, %d hold two review rounds or more, %d roots waited on a person and %d roots hold awaiting_children hours, want each above zero",
			parts, rounds, waited, waitedChildren)
	}

	t.Logf("%d issues seeded in %s, %d with facts, %d open (%d of them with hours above zero), %d with no measured work, %d no role worked; the window runs %s to %s",
		len(fixture.Keys), seeded, len(facts), len(fixture.Open), working, empty, len(fixture.NoPhaseWork),
		fixture.From.Format(time.RFC3339), fixture.To.Format(time.RFC3339))
}

// TestCoalescingKeepsTheLastValueOfEachFieldInEachBatch: Spec.Coalesce cuts the observations, in
// time order with ties in the order they were recorded, into batches of its size, keeps the last
// value of each issue's field in each batch, and writes what it keeps in the order it was
// recorded, and the Fixture's observation fields are read off what it keeps. The seven
// observations below are recorded out of time order. No batch, a batch of one and a batch of two
// keep all seven: cut in the order recorded, the first batch of two would hold A's phase twice.
// Batches of three keep all but A's `planning`, which A's `accepting`, observed at the same hour
// and recorded after it, follows in its batch. One batch of seven keeps the last value of each of
// the three fields, and with the slot numbers gone neither issue holds a slot. Over the default
// history a batch of one writes the rows and the Fixture of no batch at all, and the Fixture read
// off its observations says what its trees wrote: each root holds its slot from hour 1 to hour
// 50 of its tree, and the oldest tree, which opens an hour after From, is first observed an hour
// into it. It opens no database: build, coalesce and readObservations write nothing.
func TestCoalescingKeepsTheLastValueOfEachFieldInEachBatch(t *testing.T) {
	at := func(hour int) time.Time { return time.Date(2026, 11, 11, hour, 0, 0, 0, time.UTC) }
	type observation struct {
		issue, field, value string
		at                  time.Time
	}
	recorded := []observation{
		{"A", legion.FieldPhase, `"admitted"`, at(0)},
		{"A", legion.FieldPhase, `"planning"`, at(2)},
		{"B", legion.FieldSlot, `0`, at(1)},
		{"A", legion.FieldSlot, `1`, at(1)},
		{"A", legion.FieldPhase, `"accepting"`, at(2)},
		{"A", legion.FieldSlot, `null`, at(3)},
		{"B", legion.FieldSlot, `null`, at(5)},
	}
	every := []int{0, 1, 2, 3, 4, 5, 6}
	everyPhase := map[string][]string{"admitted": {"A"}, "planning": {"A"}, "accepting": {"A"}}
	bothSlots := map[string]float64{"A": 2, "B": 4}
	for _, c := range []struct {
		batch  int
		kept   []int
		first  time.Time
		phases map[string][]string
		slots  map[string]float64
	}{
		{0, every, at(0), everyPhase, bothSlots},
		{1, every, at(0), everyPhase, bothSlots},
		{2, every, at(0), everyPhase, bothSlots},
		{3, []int{0, 2, 3, 4, 5, 6}, at(0), map[string][]string{"admitted": {"A"}, "accepting": {"A"}}, bothSlots},
		{7, []int{4, 5, 6}, at(2), map[string][]string{"accepting": {"A"}}, map[string]float64{}},
	} {
		run := &seeding{spec: Spec{Coalesce: c.batch}, fixture: Fixture{Phases: map[string][]string{}, SlotHours: map[string]float64{}}}
		for _, each := range recorded {
			run.observe(each.issue, each.field, each.value, each.at)
		}
		run.fixture.Sampled = len(run.rows.observeAt)
		run.coalesce()
		run.readObservations()
		var got, want []observation
		for row, observed := range run.rows.observeAt {
			got = append(got, observation{run.rows.observeIssues[row], run.rows.observeFields[row], run.rows.observeValues[row], observed})
		}
		for _, row := range c.kept {
			want = append(want, recorded[row])
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("batches of %d kept %v, want %v", c.batch, got, want)
		}
		fixture := run.fixture
		if fixture.Observations != len(c.kept) || fixture.Sampled != len(recorded) || !fixture.FirstObserved.Equal(c.first) ||
			!reflect.DeepEqual(fixture.Phases, c.phases) || !reflect.DeepEqual(fixture.SlotHours, c.slots) {
			t.Errorf("batches of %d read %d of %d observations, the first at %s, the phases %v and the slot hours %v; want %d of %d, %s, %v and %v",
				c.batch, fixture.Observations, fixture.Sampled, fixture.FirstObserved, fixture.Phases, fixture.SlotHours,
				len(c.kept), len(recorded), c.first, c.phases, c.slots)
		}
	}

	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	whole, one := build(Spec{Now: now}), build(Spec{Now: now, Coalesce: 1})
	if !reflect.DeepEqual(one.rows, whole.rows) || !reflect.DeepEqual(one.fixture, whole.fixture) {
		t.Error("a batch of one changed the default history's rows or its Fixture, want them as with no batch at all")
	}
	fixture := whole.fixture
	if fixture.Observations == 0 || fixture.Observations != fixture.Sampled {
		t.Errorf("the default history wrote %d of the %d observations the sampler recorded, want every one of some", fixture.Observations, fixture.Sampled)
	}
	if len(fixture.SlotHours) != 2*DefaultTrees {
		t.Errorf("%d issues of the default history held a slot, want each tree's root and implemented child, %d", len(fixture.SlotHours), 2*DefaultTrees)
	}
	for _, root := range fixture.Roots {
		if got := fixture.SlotHours[root]; got != 49 {
			t.Errorf("%s held a slot for %g h, want the 49 from hour 1 to hour 50 of its tree", root, got)
		}
	}
	if want := fixture.From.Add(2 * time.Hour); !fixture.FirstObserved.Equal(want) {
		t.Errorf("the default history is first observed at %s, want %s, an hour into its oldest tree", fixture.FirstObserved, want)
	}
}
