//go:build testhooks

package going_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

//nolint:paralleltest // it installs a process-wide block schema.
func TestARefusedRepeatOfACommandRowKeepsNoEffectOfItsFirstAttempt(t *testing.T) {
	waiting := pmdoctest.BothWaitingSchema("poll")
	pmdoctest.UseBlockSchema(t, pmdoctest.WaitingCopySchema("poll"))
	f := newCommandDocument(t)
	path, client := f.Propose(t, testserver.CommandDocumentWords, agentwire.PlanChange{Tool: testserver.CommandSuggestTool, Arguments: apitest.CommandJSON(t, map[string]string{
		"issue": f.Issue, "artifact": f.Artifact, "quote": testserver.CommandDocumentQuote,
		"replace_with": testserver.CommandDocumentReplacement, "body": ":::ask{#q-install}\nA newly waiting question.\n:::\n",
	})})
	plan := f.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "approve the suggestion's row", f.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	run, step := apitest.ClaimCommandRows(t, client, plan.Run, []int{0})
	checks := apitest.InstallAtDirectCommit(t, waiting)
	row := run.Rows[0]
	answer, err := client.Call(t.Context(), agentwire.CallRequest{
		Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
		Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments,
	})
	if err != nil || answer.Status != http.StatusBadRequest || !strings.Contains(string(answer.Body), "DECISION_BLOCK_IN_BODY") {
		t.Fatalf("the row = %d %s, %v; want 400 DECISION_BLOCK_IN_BODY", answer.Status, answer.Body, err)
	}
	if checks.Load() == 0 {
		t.Fatal("the row reached no commit, so no install overtook it")
	}
	landings, err := goingplan.Landings(t.Context(), f.Db.Pool, plan.Run)
	if err != nil || len(landings) != 1 {
		t.Fatalf("landings = %+v (%v), want the refused row's", landings, err)
	}
	if landings[0].Answer.Status != http.StatusBadRequest || landings[0].Effect != nil {
		t.Fatalf("the refused row is recorded with status %d and effect %+v, want 400 and no effect", landings[0].Answer.Status, landings[0].Effect)
	}
	f.RequireSuggestions(t, 0, 0)
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestAReversalWhoseWriteInstallsOvertakeReversesTheRowOnce(t *testing.T) {
	first, second := pmdoctest.WaitingCopySchema("poll"), pmdoctest.BothWaitingSchema("poll")
	pmdoctest.UseBlockSchema(t, first)
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Unpublished chart")
	path, client := w.Propose(t, "Publish the chart title", apitest.E4Rename(t, issue, "Published chart"))
	plan := w.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "approve the row", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
	applied := w.Issues(t)[0].Seq

	checks := apitest.InstallAtDirectCommit(t, second, first)
	reversed := apitest.ReverseCommand(w.Alice, path)
	docs.OnTransactionSchemaCheckForTest(nil)
	apitest.RequireCommandStatus(t, "reverse the run across two installs", reversed, http.StatusOK)
	if checks.Load() < 3 {
		t.Fatalf("the reversal reached %d commits, want a repeat after each install", checks.Load())
	}
	if got := apitest.CountRows(t, w.Db, `select count(*) from events where issue_key = $1 and seq > $2`, issue, applied); got != 1 {
		t.Errorf("the reversal left %d events, want one", got)
	}
	apitest.E4IssueTitle(t, w.Alice, issue, "", "Unpublished chart")
}

// A plan's own issues are no copies of each other. An install between the duplicate check of a
// row's create and its seed runs both again, and the second check knows the plan's issues too.
//
//nolint:paralleltest // it installs a process-wide block schema.
func TestACreateOfAPlanThatAnInstallOvertakesIsCheckedAgainAsOneOfThePlansIssues(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindDefault(t, pmdoc.BuiltSchemaVersion()+1, "note"))
	w := testserver.NewCommandWitness(t)
	parent := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Summer ferry service")
	const title = "Test the emergency navigation beacon"
	add := agentwire.PlanChange{Tool: "dispatch_issue", Arguments: apitest.CommandJSON(t, map[string]string{
		"project": apitest.CommandWitnessProject, "parent": parent, "title": title,
		"spec": "Light the beacon at dusk.\n\n:::callout{#c1}\nRecord how long it burns.\n:::\n",
	})}
	path, client := w.Propose(t, "Create a beacon test for each pier", add, add)
	plan := w.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "approve both creates",
		w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}, apitest.CommandTick{Row: 1, Tick: true}), http.StatusOK)
	checks := 0
	w.Server.NearCopyGateRun = func() {
		if checks++; checks == 2 {
			if err := pmdoc.Install(pmdoctest.CalloutKindDefault(t, 1, "note")); err != nil {
				t.Errorf("install a schema after the second create's duplicate check: %v", err)
			}
		}
	}

	apitest.ApplyCommandRows(t, client, plan.Run, []int{0, 1})

	if checks != 3 {
		t.Errorf("the two creates ran %d duplicate checks, want one for the first and two for the second", checks)
	}
	landings, err := goingplan.Landings(t.Context(), w.Db.Pool, plan.Run)
	if err != nil || len(landings) != 2 || landings[0].Effect == nil || landings[1].Effect == nil {
		t.Fatalf("the plan's landings are %+v (%v), want one for each create with its effect", landings, err)
	}
	for _, row := range []struct {
		create string
		order  string
		kind   bool
	}{{"first", "", false}, {"second", " desc", true}} {
		spec := apitest.StoredText(t, w.Db, "the "+row.create+" create's spec", `
			select v.markdown from issues i join artifacts a on a.issue_key = i.key and a.slug = 'spec'
			join artifact_versions v on v.artifact_id = a.id
			where i.project_key = $1 and i.title = $2 order by i.created_at`+row.order+` limit 1`, apitest.CommandWitnessProject, title)
		if strings.Contains(spec, `kind="note"`) != row.kind {
			t.Errorf("the %s create stored %q, want the callout's kind written %t", row.create, spec, row.kind)
		}
	}
	for what, query := range map[string]string{
		"issues":           `select count(*) from issues where project_key = $1 and title = $2`,
		"duplicate checks": `select count(*) from near_copy_checks where project_key = $1 and title = $2 and issue_key is not null`,
	} {
		if got := apitest.CountRows(t, w.Db, query, apitest.CommandWitnessProject, title); got != 2 {
			t.Errorf("the plan's two creates left %d %s, want 2", got, what)
		}
	}
}
