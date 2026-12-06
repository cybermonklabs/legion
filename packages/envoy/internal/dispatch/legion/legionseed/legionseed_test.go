package legionseed

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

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
// into it. It opens no database: build and keepObservations write nothing.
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
		run.keepObservations()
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
