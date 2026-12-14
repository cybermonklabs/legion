package legionfacts

import (
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/legion/legiontest"
)

// TestAProjectNamingADaemonTheSamplerNeverReadGetsItsFacts: a project with a Legion setting whose
// daemon the sampler has never read holds no observation and, at first, no stored row, and its
// issues still carry the phase work the event log holds. Every Legion number is read from the
// stored facts, so the pass computes such a project as it computes one the sampler has read: one
// row for each issue with Legion phase work. A project Dispatch reads no daemon of, which holds
// neither an observation nor a row, is still no work of the loop.
func TestAProjectNamingADaemonTheSamplerNeverReadGetsItsFacts(t *testing.T) {
	run := newConsumer(t, 2)
	ctx := t.Context()
	const named, unnamed = "NAMED", "UNNAMED"
	histories := map[string]legiontest.Fixture{}
	for _, project := range []string{named, unnamed} {
		histories[project] = legiontest.Seed(t, run.database.Pool, legiontest.Spec{Project: project, Trees: 3, Unobserved: 3, Now: run.at})
	}
	run.exec(t, "name the daemon of "+named, `
		insert into legion_settings (project, state_url, created_by)
		values ($1, 'http://legion-named.internal:13370', '{"kind":"user","id":"alice"}'::jsonb)
	`, named)
	for _, project := range []string{named, unnamed} {
		var observed int
		if err := run.database.Pool.QueryRow(ctx, `select count(*) from legion_observations where project = $1`, project).Scan(&observed); err != nil {
			t.Fatalf("count the observations of %s: %v", project, err)
		}
		if observed > 0 || len(histories[project].PhaseWork) == 0 {
			t.Fatalf("%s holds %d observations and %d issues with phase work, want none and some, or this test examines nothing",
				project, observed, len(histories[project].PhaseWork))
		}
	}

	run.pass(t)
	for project, want := range map[string][]string{named: histories[named].PhaseWork, unnamed: nil} {
		stored, err := readStored(ctx, run.database.Pool, project, run.at)
		if err != nil {
			t.Fatalf("read the stored facts of %s: %v", project, err)
		}
		got, wanted := slices.Sorted(maps.Keys(stored)), slices.Sorted(slices.Values(want))
		if !slices.Equal(got, wanted) {
			t.Errorf("%s holds the stored rows of %v after a pass, want one for each of its issues with Legion phase work, %v", project, got, wanted)
		}
		t.Logf("%s: %d stored rows, of %d issues with phase work", project, len(stored), len(histories[project].PhaseWork))
	}
}

// TestLegionProjectsTakesASnapshotRecordedProject: a project whose daemon gave a good answer to a
// snapshot request is recorded from that answer with no Legion setting, its cursor following the
// bus in the store the read gave it, and Dispatch reads it as a Legion project
// (legion.ReadSourceOf). The pass computes such a project as it computes one that names a daemon,
// though it holds no observation and no stored row yet: one row for each issue with Legion phase
// work. A project whose cursor follows the bus with no store, its daemon never having answered the
// starting read it still owes, is no work of the loop while it holds neither an observation nor a
// row.
func TestLegionProjectsTakesASnapshotRecordedProject(t *testing.T) {
	t.Parallel()
	run := newConsumer(t, 2)
	ctx := t.Context()
	const recorded, owed = "RECORDED", "OWED"
	histories := map[string]legiontest.Fixture{}
	for _, project := range []string{recorded, owed} {
		histories[project] = legiontest.Seed(t, run.database.Pool, legiontest.Spec{Project: project, Trees: 3, Unobserved: 3, Now: run.at})
	}
	run.exec(t, "record "+recorded+" from its daemon's snapshot", `
		insert into legion_event_cursors (project, state_url, run, last_seq, state_id)
		values ($1, $2, 'run-1', 7, '3f6b2c8e-91d4-4a7b-b5e0-6c2d8f1a9e47')
	`, recorded, legion.BusIdentity)
	run.exec(t, "owe the starting read of "+owed, `
		insert into legion_event_cursors (project, state_url, read_reasons) values ($1, $2, $3)
	`, owed, legion.BusIdentity, []string{legion.ReadReasonRetry})
	for _, project := range []string{recorded, owed} {
		var observed, settings int
		if err := run.database.Pool.QueryRow(ctx, `
			select (select count(*) from legion_observations where project = $1), (select count(*) from legion_settings where project = $1)
		`, project).Scan(&observed, &settings); err != nil {
			t.Fatalf("count the observations and the setting of %s: %v", project, err)
		}
		if observed > 0 || settings > 0 || len(histories[project].PhaseWork) == 0 {
			t.Fatalf("%s holds %d observations, %d settings and %d issues with phase work, want none, none and some, or this test examines nothing",
				project, observed, settings, len(histories[project].PhaseWork))
		}
	}

	run.pass(t)
	for project, want := range map[string][]string{recorded: histories[recorded].PhaseWork, owed: nil} {
		stored, err := readStored(ctx, run.database.Pool, project, run.at)
		if err != nil {
			t.Fatalf("read the stored facts of %s: %v", project, err)
		}
		got, wanted := slices.Sorted(maps.Keys(stored)), slices.Sorted(slices.Values(want))
		if !slices.Equal(got, wanted) {
			t.Errorf("%s holds the stored rows of %v after a pass, want one for each of its issues with Legion phase work, %v", project, got, wanted)
		}
	}
}
