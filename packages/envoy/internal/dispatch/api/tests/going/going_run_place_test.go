//go:build testhooks

package going_test

import (
	"fmt"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"net/http"
	"strings"
	"testing"
)

func TestAPlaceItsPersonLostIsGivenToNoRunAndNamedByNoRoute(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	ferry := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	private := w.VaultIssue(t)
	plan := waitingPlan(t, w, w.Alice, ferry, "Ferry work again")
	apitest.SeedExec(t, w.Db, "put the waiting plan on the vault page", `update going_runs set context = $2::jsonb where id = $1::uuid`,
		plan, `{"path":"/issues/`+private+`","issue":"`+private+`","project":"VAULT"}`)

	place := &apiMoveGoing.GoingContextInputForTest{Path: "/issues/" + private, Project: "VAULT", Issue: private}
	c := w.Converse(t, w.Alice)
	ask := func(words, answer string) string {
		t.Helper()
		c.Script.Store(&apitest.ScriptedDecisions{})
		c.Writer.Say(answer)
		asked := c.Writer.Count()
		c.Last = testserver.AskAndWait(t, c.As, apiMoveGoing.GoingRunInputForTest{Words: words, Line: "ask", Continues: c.Last, Context: place})
		return c.Writer.Since(asked)
	}
	read := func(path string) string {
		t.Helper()
		res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path, nil, "")
		apitest.RequireCommandStatus(t, "read "+path, res, http.StatusOK)
		return res.Body.String()
	}

	const answered = "Two changes wait for review."
	if given := ask("What is open here?", answered); !strings.Contains(given, private) {
		t.Fatalf("control: while alice reads %s, the model is not given it as the page; it read:\n%s", private, given)
	}
	first := c.Last
	places := []string{apitest.GoingConversations, apitest.GoingConversations + "/" + first, meInboxPath}
	for _, path := range places {
		if body := read(path); !strings.Contains(body, "VAULT") {
			t.Fatalf("control: while alice reads VAULT, %s does not name the place: %s", path, body)
		}
	}
	if body := read(apitest.CommandBarRuns + "/" + first); !strings.Contains(body, answered) {
		t.Fatalf("control: while alice reads VAULT, the answer given on its page is not read back: %s", body)
	}

	w.LeaveVault(t, private)
	for _, path := range []string{apitest.GoingConversations, meInboxPath} {
		if body := read(path); strings.Contains(body, "VAULT") {
			t.Errorf("after alice lost VAULT, %s names it: %s", path, body)
		}
	}
	for _, path := range []string{apitest.GoingConversations + "/" + first, apitest.CommandBarRuns + "/" + first} {
		res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path, nil, "")
		if body := res.Body.String(); res.Code != http.StatusNotFound || !strings.Contains(body, "GOING_RUN_NOT_FOUND") || strings.Contains(body, answered) {
			t.Errorf("after alice lost VAULT, %s answers %d %s; want 404 GOING_RUN_NOT_FOUND, as for a run that is not there", path, res.Code, body)
		}
	}
	before := apitest.CountRows(t, w.Db, `select count(*) from going_runs`)
	refused := apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns,
		apiMoveGoing.GoingRunInputForTest{Words: "And what should I do about that?", Line: "ask", Continues: first, Context: place}, "")
	if refused.Code != http.StatusNotFound || !strings.Contains(refused.Body.String(), "GOING_RUN_NOT_FOUND") {
		t.Errorf("after alice lost VAULT, a follow-up of its run answers %d %s; want 404 GOING_RUN_NOT_FOUND", refused.Code, refused.Body)
	}
	if after := apitest.CountRows(t, w.Db, `select count(*) from going_runs`); after != before {
		t.Errorf("%d runs began as the follow-up of a run that alice may no longer read", after-before)
	}
	c.Script.Store(&apitest.ScriptedDecisions{})
	c.Writer.Say("Ask the owner of the project.")
	asked := c.Writer.Count()
	fresh := apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns,
		apiMoveGoing.GoingRunInputForTest{Words: "And what should I do about that?", Line: "ask", Context: place}, "")
	nobodys := apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns,
		apiMoveGoing.GoingRunInputForTest{Words: "And what should I do about that?", Line: "ask",
			Context: &apiMoveGoing.GoingContextInputForTest{Path: "/issues/NOWHERE-1", Project: "NOWHERE", Issue: "NOWHERE-1"}}, "")
	if fresh.Code != http.StatusNotFound || !strings.Contains(fresh.Body.String(), "PROJECT_NOT_FOUND") || fresh.Body.String() != strings.ReplaceAll(nobodys.Body.String(), "NOWHERE", "VAULT") {
		t.Errorf("after alice lost VAULT, a new run on its page answers %d %s; want 404 PROJECT_NOT_FOUND, as on the page of a project that nobody made: %d %s",
			fresh.Code, fresh.Body, nobodys.Code, nobodys.Body)
	}
	if after := apitest.CountRows(t, w.Db, `select count(*) from going_runs`); after != before {
		t.Errorf("%d runs began on the page of a project that alice may no longer read", after-before)
	}
	if given := c.Writer.Since(asked); strings.Contains(given, "VAULT") {
		t.Errorf("after alice lost VAULT, the model of a new run on its page is given it:\n%s", given)
	}
}

func TestAPlaceNamingAnIssueNotYetCreatedIsJudgedByItsProject(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	ferry := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	private := w.VaultIssue(t)
	w.LeaveVault(t, private)
	var number int
	if err := w.Db.Pool.QueryRow(t.Context(), `update projects set next_number = next_number + 1 where key = $1 returning next_number - 1`,
		apitest.CommandWitnessProject).Scan(&number); err != nil {
		t.Fatal(err)
	}
	moved := fmt.Sprintf("%s-%d", apitest.CommandWitnessProject, number)
	apitest.SeedExec(t, w.Db, "an issue no event names, so that it can move", `insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, $2, $3, 'Moving work', '{"kind":"user","id":"alice@d.example"}', $4)`, moved, apitest.CommandWitnessProject, number, fmt.Sprintf("U%05d", number))
	unseenIssue(t, w)
	apitest.SeedExec(t, w.Db, "move "+moved+" to MOAT", `with resolved as (delete from issue_resolved where issue_key = $1), state as (delete from user_issue_state where issue_key = $1)
		update issues set key = 'MOAT-' || (900 + number), project_key = 'MOAT', number = 900 + number where key = $1`, moved)
	c := w.Converse(t, w.Alice)
	for _, place := range []struct {
		name, issue string
		kept, found bool
	}{
		{"an issue of a project alice reads", ferry, true, true},
		{"a key of that project that no issue holds yet", apitest.CommandWitnessProject + "-9000", true, false},
		{"a key of a project that does not exist", "NOWHERE-1", false, false},
		{"an issue of a project alice lost", private, false, false},
		{"a key of that project that no issue holds", "VAULT-9000", false, false},
		{"a key whose issue moved to a project alice cannot see", moved, false, false},
	} {
		const answered = "Nothing waits here."
		if !place.found {
			before := apitest.CountRows(t, w.Db, `select count(*) from going_runs`)
			about := apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns, apiMoveGoing.GoingRunInputForTest{Words: "What is open here?", Line: "ask",
				Context: &apiMoveGoing.GoingContextInputForTest{Path: "/issues/" + place.issue, Issue: place.issue}}, "")
			if about.Code != http.StatusNotFound || !strings.Contains(about.Body.String(), "ISSUE_NOT_FOUND") ||
				apitest.CountRows(t, w.Db, `select count(*) from going_runs`) != before {
				t.Errorf("a run about %s (%s) answers %d %s; want 404 ISSUE_NOT_FOUND and no run, as about an issue that nobody made",
					place.name, place.issue, about.Code, about.Body)
			}
		}
		c.Script.Store(&apitest.ScriptedDecisions{})
		c.Writer.Say(answered)
		asked := c.Writer.Count()
		run := testserver.AskAndWait(t, w.Alice, apiMoveGoing.GoingRunInputForTest{Words: "What is open here?", Line: "ask",
			Context: &apiMoveGoing.GoingContextInputForTest{Path: "/issues/" + place.issue}})
		given := c.Writer.Since(asked)
		var stored *string
		if err := w.Db.Pool.QueryRow(t.Context(), `select context::text from going_runs where id = $1::uuid`, run).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if (stored != nil) != place.kept || strings.Contains(given, place.issue) != place.kept {
			t.Errorf("a run on the page of %s (%s) is stored with a place: %t, and gives it to the model: %t; want both %t; the model read:\n%s",
				place.name, place.issue, stored != nil, strings.Contains(given, place.issue), place.kept, given)
		}
		res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, apitest.CommandBarRuns+"/"+run, nil, "")
		apitest.RequireCommandStatus(t, "read the run", res, http.StatusOK)
		if body := res.Body.String(); !strings.Contains(body, answered) {
			t.Errorf("the answer of a run on the page of %s (%s) is not read back: %s", place.name, place.issue, body)
		}
	}
}
