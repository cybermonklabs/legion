package independent_test

import (
	"maps"
	"math"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/legion/legiontest"
	"github.com/sjawhar/envoy/internal/dispatch/legion/metrics"
	"github.com/sjawhar/envoy/internal/dispatch/legionfacts/independent"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

// hourTolerance is how far apart two readings of one hour figure may stand: 0.1 hour, which is
// what R1 holds the two sides of its check to. Every count beside it is compared exactly.
const hourTolerance = 0.1

// issueFloor is the least number of issues one comparison proves anything over, which R1's check
// states: below it the fixture is too small to have reached the shapes the rules differ on.
const issueFloor = 200

// TestEveryFactEqualsTheIndependentReadingOfTheRequirement is the check of R1 itself: the one
// computation of the per-issue facts, as the stored rows hold them (metrics.ProjectFactsClosed)
// grown to the read's end, against a reading written from the requirement's words (package
// independent), over one history of more than 200 issues with Legion phase work.
//
// It fails where the two disagree on any fact, below the floor of issues, and where the
// history's issue with no measured work is missing from either side.
func TestEveryFactEqualsTheIndependentReadingOfTheRequirement(t *testing.T) {
	database := storetest.Open(t)
	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	fixture := legiontest.Seed(t, database.Pool, legiontest.Spec{Project: "LEGION", Now: now, AwaitingChildren: true})

	population, err := metrics.ReadProject(t.Context(), database.Pool, fixture.Project, now)
	if err != nil {
		t.Fatalf("read the project's population: %v", err)
	}
	computed := map[string]metrics.IssueFacts{}
	for key, closed := range metrics.ProjectFactsClosed(population, nil) {
		computed[key] = closed.FactsAt(population.To)
	}
	computedScope := population.Project
	computedWindow := independent.Window{From: population.From, To: population.To}

	scope := independent.Scope{Project: fixture.Project}
	window := independent.Window{To: now}
	reading, err := independent.Read(t.Context(), database.Pool, scope, window)
	if err != nil {
		t.Fatalf("read the project independently: %v", err)
	}

	compared, zeroHours, awaitingChildren, differences := 0, 0, 0, 0
	for _, key := range slices.Sorted(maps.Keys(union(reading.Issues, computed))) {
		mine, read := reading.Issues[key]
		theirs, computedIt := computed[key]
		switch {
		case !read:
			t.Errorf("%s has facts from the computation and none from the reading", key)
			differences++
			continue
		case !computedIt:
			t.Errorf("%s has facts from the reading and none from the computation", key)
			differences++
			continue
		}
		compared++
		if mine.ZeroHours() {
			zeroHours++
		}
		if mine.Root && mine.PhaseHours["awaiting_children"] > 0 && theirs.PhaseHours["awaiting_children"] > 0 {
			awaitingChildren++
		}
		differences += compareFacts(t, key, mine, theirs)
	}

	if compared < issueFloor {
		t.Errorf("the two sides compared %d issues, want at least %d", compared, issueFloor)
	}
	// The history holds an issue whose work took no measured time, and R1 keeps it. A reading
	// that dropped it would compare every other issue and say nothing about that rule.
	if zeroHours == 0 {
		t.Errorf("no issue of the %d compared has hours that are all zero, and the history holds %d",
			compared, len(fixture.NoMeasuredWork))
	}
	// The history holds parents that waited in `awaiting_children` past their working children's
	// spans, so both sides must compare nonzero `awaiting_children` hours on a real parent.
	if awaitingChildren == 0 {
		t.Errorf("no root of the %d compared issues holds nonzero awaiting_children phase hours on both sides", compared)
	}
	if differences > 0 {
		t.Errorf("%d facts differ between the reading and the computation", differences)
	}
	t.Logf("the independent reading covered scope %s over window %s; the computation covered scope %s over window %s",
		reading.Scope, reading.Window, computedScope, computedWindow)
	t.Logf("%d issues compared, %d of them with hours that are all zero, %d roots with awaiting_children hours, %d differences",
		compared, zeroHours, awaitingChildren, differences)
}

// TestAStepOfADeploymentRoleReadsAlikeOnBothSides is R1's check over the phase `step`, which the
// history of the check above never reaches: the two sides compared over issues the sampler saw
// at a step of a role the deployment defines, `checker`, which is none of Legion's six. STEP-1, a
// root with no children, implements for 2 h, stands at the checker's step for 3 h and is reviewed
// for 3 h, so 3 h are under `step` on both sides and none is under `other`. STEP-2 waits in
// `awaiting_children` from hour 2 to hour 6 while its child STEP-3 stands at the checker's step,
// so those 4 h are STEP-3's own work and on no part of STEP-2: a root waits on a child at such a
// step as on a child at any phase from planning to awaiting merge. STEP-4's task is `checker
// implementer`: the checker's session writes first, at hour 0, so its work time starts there and
// its first 3 h are the checker's step. STEP-5 stands at the checker's step from hour 4, and the
// checker's session is the only one that has written on it, which is Legion phase work as an
// implementer's would be.
//
// It fails where the two sides disagree on any fact of the five issues, where either side holds
// facts the other does not, and where either side does not put an issue's step hours under `step`
// or starts its work time elsewhere, so a fixture that never reached the step, or a computation
// that lost it, cannot pass as an agreement.
func TestAStepOfADeploymentRoleReadsAlikeOnBothSides(t *testing.T) {
	database := storetest.Open(t)
	ctx := t.Context()
	start := time.Date(2026, 11, 10, 4, 0, 0, 0, time.UTC)
	now := start.Add(8 * time.Hour)
	at := func(hours int) time.Time { return start.Add(time.Duration(hours) * time.Hour) }
	exec := func(what, sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}

	exec("seed project", `insert into projects (key, name, default_assignee) values ('STEP', 'Steps', 'alice')`)
	exec("seed issues", `
		insert into issues (key, project_key, number, title, status, rank, parent_key, created_by, created_at) values
			('STEP-1', 'STEP', 1, 'At a step of the checker', 'in_progress', '00000001', null, '{"kind":"system","id":"test"}', $1),
			('STEP-2', 'STEP', 2, 'A root waiting on its child', 'in_progress', '00000002', null, '{"kind":"system","id":"test"}', $1),
			('STEP-3', 'STEP', 3, 'A child at a step of the checker', 'in_progress', '00000003', 'STEP-2', '{"kind":"system","id":"test"}', $1),
			('STEP-4', 'STEP', 4, 'Checked before it is implemented', 'in_progress', '00000004', null, '{"kind":"system","id":"test"}', $1),
			('STEP-5', 'STEP', 5, 'Worked by the checker alone', 'in_progress', '00000005', null, '{"kind":"system","id":"test"}', $1)
	`, at(-1))
	for _, worked := range []struct {
		key, role string
		seq, hour int
	}{
		{"STEP-1", "implementer", 1, 0},
		{"STEP-2", "implementer", 1, 0},
		{"STEP-3", "implementer", 1, 1},
		{"STEP-4", "checker", 1, 0},
		{"STEP-4", "implementer", 2, 3},
		{"STEP-5", "checker", 1, 4},
	} {
		exec("seed "+worked.key+"'s "+worked.role, `
			insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			values ($1, $2, 'comment.created', $3::text::jsonb, '{}', false, $4)
		`, worked.key, worked.seq, legiontest.SessionActor(worked.role, worked.key), at(worked.hour))
	}
	for _, observed := range []struct {
		key, field, value string
		hour              int
	}{
		{"STEP-1", "phase", `"implementing"`, 0},
		{"STEP-1", "phase", `"step"`, 2},
		{"STEP-1", "step_role", `"checker"`, 2},
		{"STEP-1", "phase", `"reviewing"`, 5},
		{"STEP-1", "step_role", `null`, 5},
		{"STEP-2", "phase", `"implementing"`, 0},
		{"STEP-2", "phase", `"awaiting_children"`, 2},
		{"STEP-2", "phase", `"accepting"`, 6},
		{"STEP-3", "phase", `"implementing"`, 1},
		{"STEP-3", "phase", `"step"`, 2},
		{"STEP-3", "step_role", `"checker"`, 2},
		{"STEP-3", "phase", `"held"`, 6},
		{"STEP-3", "step_role", `null`, 6},
		{"STEP-4", "phase", `"step"`, 0},
		{"STEP-4", "step_role", `"checker"`, 0},
		{"STEP-4", "phase", `"implementing"`, 3},
		{"STEP-4", "step_role", `null`, 3},
		{"STEP-5", "phase", `"step"`, 4},
		{"STEP-5", "step_role", `"checker"`, 4},
	} {
		exec("seed "+observed.key+"'s "+observed.field+" at hour "+strconv.Itoa(observed.hour), `
			insert into legion_observations (project, issue_key, field, value, observed_at)
			values ('STEP', $1, $2, $3::text::jsonb, $4)
		`, observed.key, observed.field, observed.value, at(observed.hour))
	}

	population, err := metrics.ReadProject(ctx, database.Pool, "STEP", now)
	if err != nil {
		t.Fatalf("read the project's population: %v", err)
	}
	computed := map[string]metrics.IssueFacts{}
	for key, closed := range metrics.ProjectFactsClosed(population, nil) {
		computed[key] = closed.FactsAt(population.To)
	}
	reading, err := independent.Read(ctx, database.Pool, independent.Scope{Project: "STEP"}, independent.Window{To: now})
	if err != nil {
		t.Fatalf("read the project independently: %v", err)
	}

	keys := slices.Sorted(maps.Keys(union(reading.Issues, computed)))
	if want := []string{"STEP-1", "STEP-2", "STEP-3", "STEP-4", "STEP-5"}; !slices.Equal(keys, want) {
		t.Errorf("the two sides hold facts of %v, want %v", keys, want)
	}
	differences := 0
	for _, key := range keys {
		mine, read := reading.Issues[key]
		theirs, computedIt := computed[key]
		if !read || !computedIt {
			t.Errorf("%s has facts from the reading (%t) and from the computation (%t), want both", key, read, computedIt)
			differences++
			continue
		}
		differences += compareFacts(t, key, mine, theirs)
	}
	if differences > 0 {
		t.Errorf("%d facts differ between the reading and the computation", differences)
	}
	// Each side on its own puts each issue's step hours under `step` and starts its work time at
	// its first worker event, so two sides that both lost a step cannot pass as agreeing.
	type measured struct {
		hours map[string]float64
		work  float64
	}
	for _, want := range []struct {
		key        string
		step, work float64
		why        string
	}{
		{"STEP-1", 3, 8, "it stood at the checker's step from hour 2 to hour 5"},
		{"STEP-4", 3, 8, "its checker wrote first, at hour 0, and it stood at the checker's step until hour 3"},
		{"STEP-5", 4, 4, "its checker wrote first, at hour 4, and it stood at the checker's step from then on"},
	} {
		for side, got := range map[string]measured{
			"the reading":     {reading.Issues[want.key].PhaseHours, reading.Issues[want.key].WorkHours},
			"the computation": {computed[want.key].PhaseHours, computed[want.key].WorkHours},
		} {
			if math.Abs(got.hours["step"]-want.step) > hourTolerance || got.hours["other"] != 0 || math.Abs(got.work-want.work) > hourTolerance {
				t.Errorf("%s by %s spent %g h in step and %g h in other of %g h of work, want %g h in step and none in other of %g h: %s",
					want.key, side, got.hours["step"], got.hours["other"], got.work, want.step, want.work, want.why)
			}
		}
	}
	if waited := reading.Issues["STEP-2"].PhaseHours["awaiting_children"]; waited != 0 {
		t.Errorf("STEP-2 by the reading spent %g h in awaiting_children, want none: its child stood at the checker's step through all of it", waited)
	}
}

// TestAWaitInVerifyingReadsAlikeOnBothSides is R1's check over the phase `verifying`, which the
// history of the first check above never reaches: an issue whose pull request merged and whose
// close waits for the checks of its Verification document stands there, and both sides put those
// hours under a part of their own. VER-1 implements for 3 h, merges for 1 h and waits in
// `verifying` from hour 4 to the read's end at hour 8. VER-2 implements for 2 h, waits in
// `verifying` from hour 2 and closes on its checks at hour 5, so 3 h are under `verifying` and
// its work time ends at its close.
//
// It fails where the two sides disagree on any fact of the two issues, where either side holds
// facts the other does not, and where either side does not put an issue's hours in verifying
// under `verifying`, so two sides that both lost the phase to `other` cannot pass as agreeing.
func TestAWaitInVerifyingReadsAlikeOnBothSides(t *testing.T) {
	database := storetest.Open(t)
	ctx := t.Context()
	start := time.Date(2026, 11, 10, 4, 0, 0, 0, time.UTC)
	now := start.Add(8 * time.Hour)
	at := func(hours int) time.Time { return start.Add(time.Duration(hours) * time.Hour) }
	exec := func(what, sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}

	exec("seed project", `insert into projects (key, name, default_assignee) values ('VER', 'Verifying', 'alice')`)
	exec("seed issues", `
		insert into issues (key, project_key, number, title, status, rank, parent_key, created_by, created_at, closed_at) values
			('VER-1', 'VER', 1, 'Waiting for its checks', 'testing', '00000001', null, '{"kind":"system","id":"test"}', $1, null),
			('VER-2', 'VER', 2, 'Closed on its checks', 'done', '00000002', null, '{"kind":"system","id":"test"}', $1, $2)
	`, at(-1), at(5))
	for _, key := range []string{"VER-1", "VER-2"} {
		exec("seed "+key+"'s implementer", `
			insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			values ($1, 1, 'comment.created', $2::text::jsonb, '{}', false, $3)
		`, key, legiontest.SessionActor("implementer", key), at(0))
	}
	for _, observed := range []struct {
		key, value string
		hour       int
	}{
		{"VER-1", `"implementing"`, 0},
		{"VER-1", `"merging"`, 3},
		{"VER-1", `"verifying"`, 4},
		{"VER-2", `"implementing"`, 0},
		{"VER-2", `"verifying"`, 2},
		{"VER-2", `"done"`, 5},
	} {
		exec("seed "+observed.key+"'s phase at hour "+strconv.Itoa(observed.hour), `
			insert into legion_observations (project, issue_key, field, value, observed_at)
			values ('VER', $1, 'phase', $2::text::jsonb, $3)
		`, observed.key, observed.value, at(observed.hour))
	}

	population, err := metrics.ReadProject(ctx, database.Pool, "VER", now)
	if err != nil {
		t.Fatalf("read the project's population: %v", err)
	}
	computed := map[string]metrics.IssueFacts{}
	for key, closed := range metrics.ProjectFactsClosed(population, nil) {
		computed[key] = closed.FactsAt(population.To)
	}
	reading, err := independent.Read(ctx, database.Pool, independent.Scope{Project: "VER"}, independent.Window{To: now})
	if err != nil {
		t.Fatalf("read the project independently: %v", err)
	}

	keys := slices.Sorted(maps.Keys(union(reading.Issues, computed)))
	if want := []string{"VER-1", "VER-2"}; !slices.Equal(keys, want) {
		t.Errorf("the two sides hold facts of %v, want %v", keys, want)
	}
	differences := 0
	for _, key := range keys {
		mine, read := reading.Issues[key]
		theirs, computedIt := computed[key]
		if !read || !computedIt {
			t.Errorf("%s has facts from the reading (%t) and from the computation (%t), want both", key, read, computedIt)
			differences++
			continue
		}
		differences += compareFacts(t, key, mine, theirs)
	}
	if differences > 0 {
		t.Errorf("%d facts differ between the reading and the computation", differences)
	}
	for _, want := range []struct {
		key             string
		verifying, work float64
		why             string
	}{
		{"VER-1", 4, 8, "it waited in verifying from hour 4 to the read's end"},
		{"VER-2", 3, 5, "it waited in verifying from hour 2 to its close at hour 5"},
	} {
		for side, got := range map[string]struct {
			hours map[string]float64
			work  float64
		}{
			"the reading":     {reading.Issues[want.key].PhaseHours, reading.Issues[want.key].WorkHours},
			"the computation": {computed[want.key].PhaseHours, computed[want.key].WorkHours},
		} {
			if math.Abs(got.hours["verifying"]-want.verifying) > hourTolerance || got.hours["other"] != 0 || math.Abs(got.work-want.work) > hourTolerance {
				t.Errorf("%s by %s spent %g h in verifying and %g h in other of %g h of work, want %g h in verifying and none in other of %g h: %s",
					want.key, side, got.hours["verifying"], got.hours["other"], got.work, want.verifying, want.work, want.why)
			}
		}
	}
}

// TestIndependentReadAsOfSnapshotAndTitleTieBreak: Read stands what it takes from the log as of
// Window.To, in one snapshot. An issue created after To is absent; an issue closed after To is open
// and its work time runs to To; a retitle after To does not take a session's title away; a handoff
// after To makes no issue one that Legion worked. Where two titled events of a session share a
// moment the first inserted (the lower id) names it, as session_titles' trigger and fill name it.
// A non-zero Window.From and a zero Window.To are refused, not ignored.
func TestIndependentReadAsOfSnapshotAndTitleTieBreak(t *testing.T) {
	database := storetest.Open(t)
	ctx := t.Context()
	to := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	exec := func(what, sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}

	exec("seed project", `insert into projects (key, name, default_assignee) values ('SNAP', 'Snapshot', 'alice')`)
	// SNAP-1 opened before To and closed after it. SNAP-2 was created after To, and a Legion role
	// wrote on it before To, so only its own creation keeps it out as of To. SNAP-3 was created
	// before To and handed on only after it.
	exec("seed issues", `
		insert into issues (key, project_key, number, title, status, rank, created_by, created_at, closed_at) values
			('SNAP-1', 'SNAP', 1, 'Open at to', 'done', '00000001', '{"kind":"system","id":"test"}', $1, $2),
			('SNAP-2', 'SNAP', 2, 'Created after to', 'in_progress', '00000002', '{"kind":"system","id":"test"}', $3, null),
			('SNAP-3', 'SNAP', 3, 'Handed on after to', 'todo', '00000003', '{"kind":"system","id":"test"}', $4, null)
	`, to.Add(-4*time.Hour), to.Add(2*time.Hour), to.Add(time.Hour), to.Add(-2*time.Hour))
	// Two titled events of ses-tie at one moment: the first inserted must name the session, and
	// a retitle after To must not.
	exec("seed the first title of the moment", `
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		values ('SNAP-1', 1, 'comment.created', '{"kind":"session","id":"ses-tie","origin":{"session_title":"Legion implementer · SNAP-1"}}', '{}', false, $1)
	`, to.Add(-3*time.Hour))
	exec("seed the second title of the moment", `
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		values ('SNAP-1', 2, 'comment.created', '{"kind":"session","id":"ses-tie","origin":{"session_title":"Not a Legion title"}}', '{}', false, $1)
	`, to.Add(-3*time.Hour))
	exec("seed the retitle after to", `
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		values ('SNAP-1', 3, 'comment.created', '{"kind":"session","id":"ses-tie","origin":{"session_title":"Renamed after to"}}', '{}', false, $1)
	`, to.Add(time.Hour))
	exec("seed the role event before to of the issue created after to", `
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		values ('SNAP-2', 1, 'comment.created', '{"kind":"session","id":"ses-snap2","origin":{"session_title":"Legion implementer · SNAP-2"}}', '{}', false, $1)
	`, to.Add(-time.Hour))
	exec("seed the handoff after to", `
		insert into handoffs (issue_key, phase, version, body, author, created_at)
		values ('SNAP-3', 'implement', 1, '{}', '{"kind":"session","id":"ses-snap3"}', $1)
	`, to.Add(time.Hour))

	scope := independent.Scope{Project: "SNAP"}
	if _, err := independent.Read(ctx, database.Pool, scope, independent.Window{From: to.Add(-time.Hour), To: to}); err == nil {
		t.Fatal("independent.Read accepted a non-zero Window.From; want an error")
	}
	if _, err := independent.Read(ctx, database.Pool, scope, independent.Window{}); err == nil {
		t.Fatal("independent.Read accepted a zero Window.To; want an error")
	}

	reading, err := independent.Read(ctx, database.Pool, scope, independent.Window{To: to})
	if err != nil {
		t.Fatalf("independent.Read as of %s: %v", to.Format(time.RFC3339), err)
	}
	for _, absent := range []struct{ key, why string }{
		{"SNAP-2", "it was created after then"},
		{"SNAP-3", "no Legion work of it had been recorded by then"},
	} {
		if _, seen := reading.Issues[absent.key]; seen {
			t.Errorf("%s has facts as of %s though %s", absent.key, to.Format(time.RFC3339), absent.why)
		}
	}
	got, ok := reading.Issues["SNAP-1"]
	if !ok {
		t.Fatalf("SNAP-1 has no facts as of %s: the title of the moment's first event, or the retitle after it, was misread", to.Format(time.RFC3339))
	}
	if got.WorkHours != 3 || got.PhaseHours["implementing"] != 3 {
		t.Errorf("SNAP-1 as of %s = %+v, want 3 h of work, all of it implementing: it was open then, and its first worker event was 3 h before",
			to.Format(time.RFC3339), got)
	}

	later, err := independent.Read(ctx, database.Pool, scope, independent.Window{To: to.Add(3 * time.Hour)})
	if err != nil {
		t.Fatalf("independent.Read after to: %v", err)
	}
	for _, key := range []string{"SNAP-2", "SNAP-3"} {
		if _, seen := later.Issues[key]; !seen {
			t.Errorf("%s has no facts as of %s, after its Legion work was recorded", key, to.Add(3*time.Hour).Format(time.RFC3339))
		}
	}
}

// compareFacts reads each of one issue's five facts against the other side's, and answers how
// many of them differ: the two hour figures to a tenth of an hour, and every count, the root
// flag and the tree root exactly.
func compareFacts(t *testing.T, key string, mine independent.Facts, theirs metrics.IssueFacts) int {
	t.Helper()
	differences := 0
	if math.Abs(mine.WorkHours-theirs.WorkHours) > hourTolerance {
		t.Errorf("%s worked %g h by the reading and %g h by the computation",
			key, mine.WorkHours, theirs.WorkHours)
		differences++
	}
	if mine.ReviewRounds != theirs.ReviewRounds {
		t.Errorf("%s has %d review rounds by the reading and %d by the computation",
			key, mine.ReviewRounds, theirs.ReviewRounds)
		differences++
	}
	if mine.Root != theirs.Root {
		t.Errorf("%s is a root by the reading (%t) and by the computation (%t)", key, mine.Root, theirs.Root)
		differences++
	}
	if mine.Tree != theirs.Tree {
		t.Errorf("%s is in tree %s by the reading and in tree %s by the computation",
			key, mine.Tree, theirs.Tree)
		differences++
	}
	// A phase one side left out holds no hours of that phase, so the two are compared over
	// every phase either side names.
	for _, phase := range slices.Sorted(maps.Keys(union(mine.PhaseHours, theirs.PhaseHours))) {
		if math.Abs(mine.PhaseHours[phase]-theirs.PhaseHours[phase]) > hourTolerance {
			t.Errorf("%s spent %g h in %s by the reading and %g h by the computation",
				key, mine.PhaseHours[phase], phase, theirs.PhaseHours[phase])
			differences++
		}
	}
	return differences
}

// union is every key either side holds.
func union[Left, Right any](left map[string]Left, right map[string]Right) map[string]struct{} {
	keys := make(map[string]struct{}, len(left)+len(right))
	for key := range left {
		keys[key] = struct{}{}
	}
	for key := range right {
		keys[key] = struct{}{}
	}
	return keys
}

// TestIndependentReadLeavesOutTheEventsAndObservationsAfterTo: Read stands its events and its
// observations as of Window.To, as Window says. AFTR-1's only Legion work is a role event an hour
// after To, by a session that took its Legion title before To on another project's issue, so as of
// To no Legion work of AFTR-1 is recorded and it has no facts. AFTR-2's `tree` row, written an hour
// after To, names AFTR-1, so as of To AFTR-2 is still in a tree of its own. A read past both rows
// sees each of them, so the two answers at To are the bound's and not a rule's.
func TestIndependentReadLeavesOutTheEventsAndObservationsAfterTo(t *testing.T) {
	database := storetest.Open(t)
	ctx := t.Context()
	to := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	exec := func(what, sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	exec("seed projects", `insert into projects (key, name, default_assignee) values ('AFTR', 'After to', 'alice'), ('OTHR', 'Other', 'alice')`)
	exec("seed the other project's issue", `
		insert into issues (key, project_key, number, title, status, rank, created_by, created_at)
		values ('OTHR-1', 'OTHR', 1, 'Where the session took its title', 'in_progress', '00000001', '{"kind":"system","id":"test"}', $1)
	`, to.Add(-6*time.Hour))
	exec("seed the title AFTR-1's session took before to", `
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		values ('OTHR-1', 1, 'comment.created', '{"kind":"session","id":"ses-aftr1","origin":{"session_title":"Legion implementer · AFTR-1"}}', '{}', false, $1)
	`, to.Add(-5*time.Hour))
	exec("seed issues", `
		insert into issues (key, project_key, number, title, status, rank, created_by, created_at) values
			('AFTR-1', 'AFTR', 1, 'Worked only after to', 'in_progress', '00000001', '{"kind":"system","id":"test"}', $1),
			('AFTR-2', 'AFTR', 2, 'Put in another tree after to', 'in_progress', '00000002', '{"kind":"system","id":"test"}', $1)
	`, to.Add(-6*time.Hour))
	exec("seed AFTR-2's role event before to", `
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		values ('AFTR-2', 1, 'comment.created', '{"kind":"session","id":"ses-aftr2","origin":{"session_title":"Legion implementer · AFTR-2"}}', '{}', false, $1)
	`, to.Add(-3*time.Hour))
	exec("seed AFTR-1's role event after to", `
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		values ('AFTR-1', 1, 'comment.created', '{"kind":"session","id":"ses-aftr1","origin":{"session_title":"Legion implementer · AFTR-1"}}', '{}', false, $1)
	`, to.Add(time.Hour))
	exec("seed AFTR-2's tree row after to", `
		insert into legion_observations (project, issue_key, field, value, observed_at)
		values ('AFTR', 'AFTR-2', 'tree', '"AFTR-1"', $1)
	`, to.Add(time.Hour))

	scope := independent.Scope{Project: "AFTR"}
	reading, err := independent.Read(ctx, database.Pool, scope, independent.Window{To: to})
	if err != nil {
		t.Fatalf("independent.Read as of %s: %v", to.Format(time.RFC3339), err)
	}
	if facts, seen := reading.Issues["AFTR-1"]; seen {
		t.Errorf("AFTR-1 as of %s = %+v, want no facts: its only Legion work was recorded an hour after", to.Format(time.RFC3339), facts)
	}
	got, ok := reading.Issues["AFTR-2"]
	if !ok {
		t.Fatalf("AFTR-2 has no facts as of %s, though its first worker event was 3 h before", to.Format(time.RFC3339))
	}
	if got.Tree != "AFTR-2" {
		t.Errorf("AFTR-2 as of %s is in tree %s, want its own: the tree row that names AFTR-1 was written an hour after", to.Format(time.RFC3339), got.Tree)
	}

	later := to.Add(3 * time.Hour)
	after, err := independent.Read(ctx, database.Pool, scope, independent.Window{To: later})
	if err != nil {
		t.Fatalf("independent.Read as of %s: %v", later.Format(time.RFC3339), err)
	}
	if _, seen := after.Issues["AFTR-1"]; !seen {
		t.Errorf("AFTR-1 has no facts as of %s, after its Legion work was recorded", later.Format(time.RFC3339))
	}
	if tree := after.Issues["AFTR-2"].Tree; tree != "AFTR-1" {
		t.Errorf("AFTR-2 as of %s is in tree %s, want AFTR-1, which its tree row names by then", later.Format(time.RFC3339), tree)
	}
}
