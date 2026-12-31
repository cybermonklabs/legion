package legionfacts

import (
	"maps"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion/metrics"
)

const precisionTolerance = 1e-4 + 1e-9

func TestAStoredRowGrownToAMomentIsTheComputationAtThatMomentToATenThousandthOfAnHour(t *testing.T) {
	t.Parallel()
	run := newConsumer(t, 0)
	run.pass(t)
	pool, project := run.database.Pool, run.fixture.Project

	population, err := metrics.ReadProject(t.Context(), pool, project, run.now)
	if err != nil {
		t.Fatalf("read the population: %v", err)
	}
	closed := metrics.ProjectFactsClosed(population, nil)

	compared, grown := 0, 0
	largest, largestAt := 0.0, ""
	for _, later := range []time.Duration{time.Minute, 90 * time.Minute, 30 * time.Hour} {
		moment := run.now.Add(later)
		rows, err := readStored(t.Context(), pool, project, moment)
		if err != nil {
			t.Fatalf("read the stored rows at %s: %v", moment, err)
		}
		for _, key := range slices.Sorted(maps.Keys(rows)) {
			row := rows[key]
			computation, has := closed[key]
			if !has {
				t.Errorf("%s has a stored row and the computation answers no facts of it", key)
				continue
			}
			if computation.ClosedAt != nil {
				continue
			}
			if len(computation.Growth) > 0 {
				grown++
			}
			compared++
			want := computation.Grown(computation.Growth, moment.Sub(computation.AsOf))
			got := map[string]float64{"work_hours": row.WorkHours, "slot_hours": row.SlotHours}
			wanted := map[string]float64{"work_hours": want.WorkHours, "slot_hours": want.SlotHours}
			for column, hours := range row.PhaseHours {
				got["hours_by_phase."+column] = hours
			}
			for column, hours := range want.PhaseHours {
				wanted["hours_by_phase."+column] = hours
			}
			names := slices.Sorted(maps.Keys(got))
			for name := range wanted {
				if !slices.Contains(names, name) {
					names = append(names, name)
				}
			}
			for _, name := range names {
				difference := math.Abs(got[name] - wanted[name])
				if difference > largest {
					largest, largestAt = difference, key+" "+name+" at "+moment.UTC().Format(time.RFC3339)
				}
				if difference > precisionTolerance {
					t.Errorf("%s %s read at %s = %v, the computation at that moment %v: %g hours apart",
						key, name, moment.UTC(), got[name], wanted[name], difference)
				}
			}
		}
	}
	if compared == 0 || grown == 0 {
		t.Fatalf("compared %d open rows at a moment, %d of them growing: this test examined nothing that grows", compared, grown)
	}
	t.Logf("%d reads of open rows compared, %d of them growing; the largest difference %g hours (%s)", compared, grown, largest, largestAt)
}
