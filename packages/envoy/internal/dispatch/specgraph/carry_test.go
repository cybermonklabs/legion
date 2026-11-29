package specgraph

import (
	"slices"
	"testing"
	"time"
)

// A result counts only at the commit that it read, and a run of a CI job only at the commit that
// the job tested (R8). So a run of a check of the code
// counts at its own commit alone, and not at a later commit, even where no file that the check's
// tie covers changed; a run of the check's job that ended there with no result of the check is no
// fault of CI at the later commit; and a program, a query and an agent of the code each read their
// runs so. Each row is TestCheckState's base, a pass of C's job at c1 and a failing example planted
// on c1, with the row's change at the subject c2, whose tree is c1's with docs/x.md changed, a file
// that no tie covers. Each control holds a record of c2 itself, which counts there, and the step
// planted C's fault again at c2 (faultAgainAt), since no failing example counts at another commit
// either (R9).
func TestARunCountsOnlyAtTheCommitItRead(t *testing.T) {
	t.Parallel()
	atC2 := func(change func(c *checkCase)) func(c *checkCase) {
		return func(c *checkCase) {
			c.commit("c2", "c1", "docs/x.md")
			c.Subject.Commit = "c2"
			change(c)
		}
	}
	ended := func(commit, leg string) JobRun {
		return JobRun{Job: "go-checks", Leg: leg, Commit: commit, Ended: true}
	}
	later := checkStateRun.Add(time.Hour)
	q, k := checkStateCodeQuery.ID, checkStateCodeAgent.ID
	for _, row := range []struct {
		name   string
		change func(c *checkCase)
		want   CheckState // ID "" is C
	}{
		{name: "a pass at c1", change: atC2(func(*checkCase) {}),
			want: CheckState{State: "unknown", Reason: "subject_moved"}},
		{name: "control: a pass at c1 and a pass at c2", change: atC2(func(c *checkCase) {
			c.Results = append(c.Results, checkRun("c2", OutcomePass, later))
			c.faultAgainAt("c2")
		}), want: CheckState{State: "true", Reason: "passed", From: "c2"}},
		{name: "a failure at c1 and a later pass at c2", change: atC2(func(c *checkCase) {
			c.Results[0].Outcome = OutcomeFail
			c.Results = append(c.Results, checkRun("c2", OutcomePass, later))
			c.faultAgainAt("c2")
		}), want: CheckState{State: "true", Reason: "passed", From: "c2"}},
		{name: "a run of the job at c1 that ended with no result in leg arm, and a pass at c2 in leg linux", change: atC2(func(c *checkCase) {
			c.Results[0].Leg = "linux"
			c.Results = append(c.Results, legRun("c2", "linux", 1, OutcomePass, later))
			c.JobRuns = []JobRun{ended("c1", "linux"), ended("c1", "arm"), ended("c2", "linux")}
			c.faultAgainAt("c2")
		}), want: CheckState{State: "true", Reason: "passed", From: "c2"}},
		{name: "control: the run of the job at c2 ended with no result in leg arm", change: atC2(func(c *checkCase) {
			c.Results[0].Leg = "linux"
			c.Results = append(c.Results, legRun("c2", "linux", 1, OutcomePass, later))
			c.JobRuns = []JobRun{ended("c1", "linux"), ended("c2", "linux"), ended("c2", "arm")}
		}), want: CheckState{State: "unknown", Reason: "ci_fault", Detail: "arm"}},
		{name: "no run of C, and a run of the job at c1 that ended", change: atC2(func(c *checkCase) {
			c.Results = c.Results[1:]
			c.JobRuns = []JobRun{ended("c1", "")}
		}), want: CheckState{State: "unknown", Reason: "no_result"}},
		{name: "control: no run of C, and a run of the job at c2 that ended", change: atC2(func(c *checkCase) {
			c.Results = c.Results[1:]
			c.JobRuns = []JobRun{ended("c2", "")}
		}), want: CheckState{State: "unknown", Reason: "ci_fault"}},
		{name: "a query of the code: a pass at c1", change: func(c *checkCase) { c.codeResults(checkStateCodeQuery, "c1") },
			want: CheckState{ID: q, State: "unknown", Reason: "subject_moved"}},
		{name: "control: a query of the code with a pass at c2", change: func(c *checkCase) { c.codeResults(checkStateCodeQuery, "c2") },
			want: CheckState{ID: q, State: "true", Reason: "passed", From: "c2"}},
		{name: "an agent of the code: a pass at c1", change: func(c *checkCase) { c.codeResults(checkStateCodeAgent, "c1") },
			want: CheckState{ID: k, State: "unknown", Reason: "subject_moved"}},
		{name: "control: an agent of the code with a pass at c2", change: func(c *checkCase) { c.codeResults(checkStateCodeAgent, "c2") },
			want: CheckState{ID: k, State: "true", Reason: "passed", From: "c2"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newCheckCase(t)
			row.change(s)
			want := row.want
			if want.ID == "" {
				want.ID = checkStateCheck.ID
			}
			states := checkStates(t, s.input())
			if i := slices.IndexFunc(states, func(c CheckState) bool { return c.ID == want.ID }); i < 0 || states[i] != want {
				t.Errorf("deriveChecks = %+v\nwant %+v", states, want)
			}
		})
	}
}

// R9: "Dispatch carries no failing example to another commit, as it carries no result (R8). At each
// new commit, the test runs on its fault again, and only what it finds there counts." The
// failing-example control of v-state: the test failed on its fault at c1, the merge to c2 changes
// no file that the test reads, and the test does not run on its fault at c2, so C reads unknown
// there. The second row is the control for the other direction, where the step plants the fault at
// c2 and the test fails on it.
func TestACaughtFailingExampleDoesNotCarryToANewCommit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		plant bool
		want  CheckState
	}{
		{name: "the test does not run on its fault at the new commit", want: CheckState{State: "unknown", Reason: "no_failing_example"}},
		{name: "control: the test runs on its fault at the new commit", plant: true, want: CheckState{State: "true", Reason: "passed", From: "c2"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newCheckCase(t)
			s.commit("c2", "c1", "docs/x.md")
			s.Subject.Commit = "c2"
			at := checkStateRun.Add(time.Hour)
			s.Results = append(s.Results, checkRun("c2", OutcomePass, at))
			if row.plant {
				s.Results = append(s.Results, caughtFault("c2", at.Add(5*time.Minute)))
			}
			want := row.want
			want.ID = checkStateCheck.ID
			states := checkStates(t, s.input())
			if i := slices.IndexFunc(states, func(c CheckState) bool { return c.ID == want.ID }); i < 0 || states[i] != want {
				t.Errorf("deriveChecks = %+v\nwant %+v", states, want)
			}
		})
	}
}

// R9 and R8: a failing example counts at the commit that it read and nowhere else, and a record
// that the judge cannot place is no exception: it counts where the commit it names is the
// subject's, and there it keeps the check from true. The commit it names is its planted_on where
// the history holds that commit, and its own commit otherwise. Each row is TestCheckState's base
// at the subject c2, with a pass of C and a caught failing example planted on c2, a commit the
// history holds, and the row's record after them, which the judge cannot place. Each control
// reads a record that names c2, where it counts and the check reads unknown; drop the record and
// the control reads true, so each control can fail.
func TestAnUnplaceableFailingExampleCountsAtItsOwnCommitAlone(t *testing.T) {
	t.Parallel()
	passed := CheckState{State: "true", Reason: "passed", From: "c2"}
	for _, row := range []struct {
		name   string
		change func(r *Result)
		want   CheckState
	}{
		{name: "planted on c9, which the history does not hold, and its own commit is not the subject's",
			change: func(r *Result) { r.PlantedOn = "c9" }, want: passed},
		{name: "control: planted on c9, which the history does not hold, and its own commit is the subject's",
			change: func(r *Result) { r.Commit, r.PlantedOn = "c2", "c9" },
			want:   CheckState{State: "unknown", Reason: "planted_on_outside_history", Detail: "c9"}},
		{name: "planted on its own commit, which CI tested, and that commit is not the subject's",
			change: func(r *Result) { r.Commit, r.PlantedOn = "f-c1", "f-c1" }, want: passed},
		{name: "planted on the subject's own commit, which CI tested", change: func(r *Result) { r.Commit, r.PlantedOn = "c2", "c2" },
			want: CheckState{State: "unknown", Reason: "planted_on_tested_commit"}},
		{name: "no fault path, planted on c1", change: func(r *Result) { r.PlantedOn, r.FaultPaths = "c1", nil }, want: passed},
		{name: "control: no fault path, planted on c2", change: func(r *Result) { r.FaultPaths = nil },
			want: CheckState{State: "unknown", Reason: "no_fault_paths"}},
		{name: "no planted_on, and its own commit is not the subject's", change: func(r *Result) { r.PlantedOn = "" }, want: passed},
		{name: "control: no planted_on, and its own commit is the subject's", change: func(r *Result) { r.PlantedOn, r.Commit = "", "c2" },
			want: CheckState{State: "unknown", Reason: "no_planted_on"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := unplaceableCase(t, row.change)
			want := row.want
			want.ID = checkStateCheck.ID
			states := checkStates(t, s.input())
			if i := slices.IndexFunc(states, func(c CheckState) bool { return c.ID == want.ID }); i < 0 || states[i] != want {
				t.Errorf("deriveChecks = %+v\nwant %+v", states, want)
			}
		})
	}
}

// A member added to a record moves no state toward true. A record with no planted_on whose own
// commit is the subject's reads the check unknown there; a planted_on added to it that names a
// commit the history does not hold leaves it at its own commit, so the check still reads unknown,
// now for the reason that names what the record lacks. Its control is the same planted_on naming
// a commit the history holds, c1, which moves the record there, so that the subject's own records
// decide: that move is the right that TestAddingAMemberMovesNoStateTowardTrue grants such a
// member (plantedOnElsewhere).
func TestAPlantedOnOutsideTheHistoryKeepsARecordAtItsOwnCommit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		plantedOn string
		want      CheckState
	}{
		{name: "no planted_on", want: CheckState{State: "unknown", Reason: "no_planted_on"}},
		{name: "a planted_on added that names c9, which the history does not hold", plantedOn: "c9",
			want: CheckState{State: "unknown", Reason: "planted_on_outside_history", Detail: "c9"}},
		{name: "control: a planted_on added that names c1, which the history holds", plantedOn: "c1",
			want: CheckState{State: "true", Reason: "passed", From: "c2"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := unplaceableCase(t, func(r *Result) { r.Commit, r.PlantedOn = "c2", row.plantedOn })
			want := row.want
			want.ID = checkStateCheck.ID
			states := checkStates(t, s.input())
			if i := slices.IndexFunc(states, func(c CheckState) bool { return c.ID == want.ID }); i < 0 || states[i] != want {
				t.Errorf("deriveChecks = %+v\nwant %+v", states, want)
			}
		})
	}
}

// unplaceableCase is TestCheckState's base at the subject c2, with a pass of C and a caught
// failing example planted on c2, and after them one more failing example, which change makes.
func unplaceableCase(t *testing.T, change func(r *Result)) *checkCase {
	t.Helper()
	s := newCheckCase(t)
	s.commit("c2", "c1", "docs/x.md")
	s.Subject.Commit = "c2"
	at := checkStateRun.Add(time.Hour)
	later := caughtFault("c2", at.Add(10*time.Minute))
	change(&later)
	s.Results = append(s.Results, checkRun("c2", OutcomePass, at), caughtFault("c2", at.Add(5*time.Minute)), later)
	return s
}
