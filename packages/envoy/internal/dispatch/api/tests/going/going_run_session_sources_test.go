//go:build testhooks

package going_test

import (
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestASessionThatEndedWithholdsNothingAndOneInAHiddenProjectStillDoes(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	testserver.CreateTestIssue(t, w.Alice, "VAULT", "Harbour code "+apitest.HarbourCode+" opens the east gate")
	w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
	c := w.Converse(t, w.Bob)
	c.Ask(t, "which agents are working", "Two sessions are working.", &apitest.ScriptedDecisions{})
	run := c.Last
	const wrote, ended = "ses_wrote_in_vault", "ses_gone"
	if _, err := w.Db.Pool.Exec(t.Context(), `delete from going_run_steps where run_id = $1::uuid`, run); err != nil {
		t.Fatal(err)
	}
	made := func(t *testing.T, session string) bool {
		t.Helper()
		if _, err := w.Db.Pool.Exec(t.Context(), `delete from going_run_steps where run_id = $1::uuid`, run); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Db.Pool.Exec(t.Context(), `insert into going_run_steps (run_id, step, kind, body, note)
			values ($1::uuid, 1, $2, jsonb_build_object('made_from', jsonb_build_object('session', jsonb_build_array($3::text))), 'Noted what was read')`,
			run, agentwire.StepModel, session); err != nil {
			t.Fatal(err)
		}
		hidden, err := api.ServerHidesRunWordsForTest(w.Server, t.Context(), model.Actor{Kind: "user", ID: apitest.CommandWitnessBob, Credential: core.PersonCredentialForTest, Proven: true}, run)
		if err != nil {
			t.Fatal(err)
		}
		return hidden
	}
	if _, err := w.Db.Pool.Exec(t.Context(), `insert into session_projects (session_id, project_key) values ($1, 'VAULT')`, wrote); err != nil {
		t.Fatal(err)
	}
	if !made(t, wrote) {
		t.Fatal("an answer made from a session that wrote in VAULT is shown to bob, who may not see VAULT")
	}
	if made(t, ended) {
		t.Error("an answer made from a session that ended, and wrote in no project, is withheld from bob, who lost nothing")
	}
}
