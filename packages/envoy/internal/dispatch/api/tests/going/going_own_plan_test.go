//go:build testhooks

package going_test

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const vaultProject = "VAULT"

func witnessBesideAVault(t *testing.T) (w testserver.CommandWitness, issue, hidden string) {
	t.Helper()
	w = testserver.NewCommandWitness(t)
	issue = testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable")
	hidden = testserver.CreateTestIssue(t, w.Bob, vaultProject, "The vault")
	apitest.SeedExec(t, w.Db, "make the vault private", `update projects set owner=$1, visibility='private' where key=$2`, apitest.CommandWitnessBob, vaultProject)
	return w, issue, hidden
}

// earlierRuns has each run that is created from here on stored as a build before the notes of a run's reads stored it.
func earlierRuns(t *testing.T, database *store.Store) {
	t.Helper()
	apitest.SeedExec(t, database, "the shape of an earlier build", `create function run_of_an_earlier_build() returns trigger language plpgsql as
		$$ begin new.shape := `+strconv.Itoa(store.GoingRunShapeWithSources-1)+`; return new; end $$`)
	apitest.SeedExec(t, database, "give each run that shape", `create trigger a_run_of_an_earlier_build before insert on going_runs
		for each row execute function run_of_an_earlier_build()`)
}

func requireWholeEvents(t *testing.T, w testserver.CommandWitness, run string) {
	t.Helper()
	var events, last int
	var ending string
	if err := w.Db.Pool.QueryRow(t.Context(), `select count(*), max(sequence), (select name from going_run_events where run_id = $1 order by sequence desc limit 1)
		from going_run_events where run_id = $1`, run).Scan(&events, &last, &ending); err != nil {
		t.Fatal(err)
	}
	if events != last || ending != "end" {
		t.Errorf("the run stores %d events up to number %d, the last one %q, want each number once and the end last", events, last, ending)
	}
}

func requireUndoable(t *testing.T, w testserver.CommandWitness, path string, want bool) {
	t.Helper()
	answer := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path, nil, "")
	apitest.RequireCommandStatus(t, "read the run", answer, http.StatusOK)
	if run := apitest.DecodeBody[struct{ Undoable bool }](t, answer); run.Undoable != want {
		t.Errorf("the run says undoable %t, want %t: %s", run.Undoable, want, answer.Body)
	}
}

// TestAMemberTakesTheirOwnPlanFromTheProposalToTheUndo: a run's plan, steps and events can be hidden from the person whose
// run it is: from a limited member while nothing says which projects they come from, as in a run of an earlier build.
func TestAMemberTakesTheirOwnPlanFromTheProposalToTheUndo(t *testing.T) {
	t.Parallel()
	for _, member := range []struct {
		name, role, project string
		earlier             bool
	}{
		{name: "a limited member", role: "restricted", project: apitest.CommandWitnessProject},
		{name: "a limited member with a run of an earlier build", role: "restricted", project: apitest.CommandWitnessProject, earlier: true},
		{name: "a full member with a run of an earlier build", role: "full", earlier: true},
	} {
		t.Run(member.name, func(t *testing.T) {
			t.Parallel()
			w, issue, _ := witnessBesideAVault(t)
			testserver.SeedMember(t, w.Db, w.Server.Deps, apitest.CommandWitnessAlice, member.role, member.project)
			if member.earlier {
				earlierRuns(t, w.Db)
			}
			path, client := w.Propose(t, "Rename the ferry work", apitest.E4Rename(t, issue, "Summer timetable"))
			plan := w.ReadPlan(t, path)
			reviewed := w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true})
			apitest.RequireCommandStatus(t, "approve the plan", reviewed, http.StatusOK)
			apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
			apitest.E4IssueTitle(t, w.Alice, issue, "", "Summer timetable")
			requireWholeEvents(t, w, plan.Run)
			requireUndoable(t, w, path, true)
			apitest.RequireCommandStatus(t, "undo the plan", apitest.ReverseCommand(w.Alice, path), http.StatusOK)
			apitest.E4IssueTitle(t, w.Alice, issue, "", "Ferry timetable")
			requireUndoable(t, w, path, false)
		})
	}
}

// TestAPlanOfALimitedMemberWaitsForItsProjects: while a plan does not say yet which projects it comes from, a limited member
// does not see it. The control is the same plan in a run of an earlier build, which never says it.
func TestAPlanOfALimitedMemberWaitsForItsProjects(t *testing.T) {
	t.Parallel()
	w, issue, _ := witnessBesideAVault(t)
	testserver.SeedMember(t, w.Db, w.Server.Deps, apitest.CommandWitnessAlice, "restricted", apitest.CommandWitnessProject)
	path, _ := w.Propose(t, "Rename the ferry work", apitest.E4Rename(t, issue, "Summer timetable"))
	run := w.ReadPlan(t, path).Run
	withoutTriggers := func(statement string, args ...any) {
		t.Helper()
		if err := pgx.BeginFunc(t.Context(), w.Db.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
				return err
			}
			_, err := tx.Exec(t.Context(), statement, args...)
			return err
		}); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	read := func(when string, want int) {
		t.Helper()
		apitest.RequireCommandStatus(t, "read the plan "+when, apitest.DispatchRequest(t, w.Alice, http.MethodGet, path+"/plan", nil, ""), want)
	}
	withoutTriggers(`update going_plans set target_project_keys = null, target_owner_required = null, target_parties = null where run_id = $1`, run)
	read("before its projects are known", http.StatusNotFound)
	withoutTriggers(`update going_runs set shape = $2 where id = $1`, run, store.GoingRunShapeWithSources-1)
	read("of an earlier build", http.StatusOK)
}

// TestARunWithHiddenEventsIsStopped: a person loses the project that a plan of their run changes. The run stays theirs,
// and its plan is hidden from them with the event that announced it. The end of the run gets the number after that event.
func TestARunWithHiddenEventsIsStopped(t *testing.T) {
	t.Parallel()
	w, _, hidden := witnessBesideAVault(t)
	testserver.SeedMember(t, w.Db, w.Server.Deps, apitest.CommandWitnessAlice, "full", vaultProject)
	path, _ := w.Propose(t, "Rename the vault", apitest.E4Rename(t, hidden, "The open vault"))
	plan := w.ReadPlan(t, path)
	apitest.SeedExec(t, w.Db, "take the vault from alice", `delete from project_access where project_key = $1 and principal = $2`, vaultProject, apitest.CommandWitnessAlice)
	send := func(method, path string, body any) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, w.Alice, method, path, body, "")
	}
	apitest.RequireCommandStatus(t, "read the run", send(http.MethodGet, path, nil), http.StatusOK)
	apitest.RequireCommandStatus(t, "read the hidden plan", send(http.MethodGet, path+"/plan", nil), http.StatusNotFound)
	apitest.RequireCommandStatus(t, "approve the hidden plan", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusNotFound)
	apitest.RequireCommandStatus(t, "stop the run", send(http.MethodPut, path+"/state", map[string]string{"state": "stopped"}), http.StatusOK)
	requireWholeEvents(t, w, plan.Run)
}
