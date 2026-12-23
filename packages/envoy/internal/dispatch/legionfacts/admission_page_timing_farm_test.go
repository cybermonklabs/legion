//go:build farm

package legionfacts

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// TestAnAdmissionPagePassEndsWithin24Seconds times five real, narrow passes after an
// untimed whole pass settles the seed's stand-in facts. Every run restores that settled
// snapshot before appending its sole new input, a move of the admission waiting line.
// The helper header lists the test-only files copied into the base checkout and its
// explicit LEGIONFACTS_FARM_BASELINE=1 mode (farmBaselineEnv); head never relaxes counts,
// bounds or the 24 s gate.
//
//nolint:paralleltest // logtest.Swap captures pass lines, and timing/restoration share one disposable seed.
func TestAnAdmissionPagePassEndsWithin24Seconds(t *testing.T) {
	m := openFarmMeasurement(t)
	m.measuredPass(t, "untimed seed settling pass (excluded from the five timings)", 0)
	settledTables := []string{"issue_facts", "issue_filings"}
	m.snapshot(t, "settled", settledTables)
	computed := m.run.computedAt(t)
	reads := boundedReads(m.run.database.Pool)
	var durations []time.Duration
	var failures []string
	var first tracedPage
	for iteration := range 5 {
		name := fmt.Sprintf("admission run %d", iteration+1)
		m.restore(t, t.Context(), "settled", settledTables)
		m.run.at = m.run.at.Add(time.Second)
		m.catchUp(t)
		before := m.run.head(t, `select coalesce(max(id), 0) from legion_observations`)
		m.moveAdmission(t)
		if inputs := counted(t, m.run.database.Pool, "new admission inputs", `select count(*) from legion_observations where id > $1`, before); inputs != 1 {
			failures = append(failures, fmt.Sprintf("%s: %.0f new observations, want exactly one new input", name, inputs))
		}
		page, elapsed := m.measuredPass(t, name, 0)
		if iteration == 0 {
			first = page
		}
		durations = append(durations, elapsed)
		logFarmReads(t, page, elapsed)
		if after := m.run.computedAt(t); !after.Equal(computed) {
			failures = append(failures, fmt.Sprintf("%s: computed_at moved %s -> %s: this was a whole-project rebuild, not a narrow admission pass", name, computed, after))
		}
		// Each count uses that read's own traced arguments, never the stored open-row
		// list or a guessed expansion of it. Both workflow counts are actual nodes.
		counts := map[string]float64{}
		for _, read := range reads {
			if !slices.Contains([]string{"observations", "plans", "runs"}, read.name) {
				continue
			}
			sent := sentRead(page, read)
			if len(sent) == 0 {
				failures = append(failures, fmt.Sprintf("%s: sent no %s read from which to count the page", name, read.name))
				continue
			}
			for _, statement := range sent {
				keys := scopeKeys(t, read.name, statement)
				switch read.name {
				case "observations":
					projects := argumentsOf[string](statement.Args)
					if len(projects) != 1 || projects[0] != m.run.fixture.Project {
						t.Fatalf("%s: observation arguments do not name the largest project: %v", name, statement.Args)
					}
					counts["issues"] += counted(t, m.run.database.Pool, "the traced scope's issues", `
						select count(*) from issues where project_key = $1 and key = any($2)`, projects[0], keys)
					counts["observations"] += counted(t, m.run.database.Pool, "the traced scope's observations", `
						select count(*) from legion_observations where project = $1 and issue_key = any($2)`, projects[0], keys)
				case "plans":
					_, nodes, _, _ := nodeCounts(t, m.run.database.Pool, workflowstore.KindPlan, keys)
					counts["plan nodes"] += nodes
				case "runs":
					_, nodes, _, _ := nodeCounts(t, m.run.database.Pool, workflowstore.KindStep, keys)
					counts["run/step nodes"] += nodes
				}
			}
		}
		for _, minimum := range []struct {
			name string
			rows float64
		}{{"issues", 2207}, {"observations", 937000}, {"run/step nodes", 25600}, {"plan nodes", 1400}} {
			t.Logf("%s actual traced page: %s=%.0f minimum=%.0f", name, minimum.name, counts[minimum.name], minimum.rows)
			if counts[minimum.name] < minimum.rows {
				failures = append(failures, fmt.Sprintf("%s: page has %.0f %s, below the mandatory minimum %.0f", name, counts[minimum.name], minimum.name, minimum.rows))
			}
		}
	}
	ordered := slices.Sorted(slices.Values(durations))
	median, longest := ordered[len(ordered)/2], ordered[len(ordered)-1]
	t.Logf("five complete admission passes: durations=%v median=%s longest=%s baseline=%t", durations, median, longest, m.baseline)
	if longest > 24*time.Second {
		if m.baseline {
			t.Logf("%s=1 records all five base timings without applying head's 24 s gate", farmBaselineEnv)
		} else {
			failures = append(failures, fmt.Sprintf("longest complete admission pass %s exceeds 24s", longest))
		}
	}
	// EXPLAIN runs only after all five pass measurements, including on a small seed
	// whose mandatory production-count gate is expected to fail.
	m.filedFarmPlans(t, first)
	for _, failure := range failures {
		t.Error(failure)
	}
}
