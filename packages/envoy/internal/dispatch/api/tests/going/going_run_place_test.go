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
	for _, start := range []struct {
		name, continues, code string
		context               *apiMoveGoing.GoingContextInputForTest
	}{
		{"a follow-up of its run", first, "GOING_RUN_NOT_FOUND", nil},
		{"a follow-up of its run on its page", first, "PROJECT_NOT_FOUND", place},
		{"a new run on its page", "", "PROJECT_NOT_FOUND", place},
	} {
		refused := apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns,
			apiMoveGoing.GoingRunInputForTest{Words: "And what should I do about that?", Line: "ask", Continues: start.continues, Context: start.context}, "")
		if body := refused.Body.String(); refused.Code != http.StatusNotFound || !strings.Contains(body, `"`+start.code+`"`) || strings.Contains(body, "VAULT") {
			t.Errorf("after alice lost VAULT, %s answers %d %s; want 404 %s", start.name, refused.Code, body, start.code)
		}
	}
	if after := apitest.CountRows(t, w.Db, `select count(*) from going_runs`); after != before {
		t.Errorf("%d runs began after alice lost VAULT, on its page or as the follow-up of a run she may no longer read", after-before)
	}
}

// Once a project is private, a run starts only about an issue that its person reads, and a key that no issue holds is
// refused as a hidden issue is. The place that a run keeps is judged by its project all the same, so a kept place may
// name an issue not yet created.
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
	const answered = "Nothing waits here."
	ask := func(place *apiMoveGoing.GoingContextInputForTest) (string, string) {
		t.Helper()
		c.Script.Store(&apitest.ScriptedDecisions{})
		c.Writer.Say(answered)
		asked := c.Writer.Count()
		run := testserver.AskAndWait(t, w.Alice, apiMoveGoing.GoingRunInputForTest{Words: "What is open here?", Line: "ask", Context: place})
		return run, c.Writer.Since(asked)
	}
	on := func(issue string) *apiMoveGoing.GoingContextInputForTest {
		return &apiMoveGoing.GoingContextInputForTest{Path: "/issues/" + issue, Issue: issue}
	}
	refusal := func(issue string) string {
		t.Helper()
		before := apitest.CountRows(t, w.Db, `select count(*) from going_runs`)
		res := apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns,
			apiMoveGoing.GoingRunInputForTest{Words: "What is open here?", Line: "ask", Context: on(issue)}, "")
		if after := apitest.CountRows(t, w.Db, `select count(*) from going_runs`); after != before {
			t.Errorf("a refused start on the page of %s began %d runs", issue, after-before)
		}
		return fmt.Sprintf("%d %s", res.Code, strings.ReplaceAll(res.Body.String(), issue, "<the key>"))
	}
	hidden := refusal(private)
	if !strings.HasPrefix(hidden, "404 ") || !strings.Contains(hidden, `"ISSUE_NOT_FOUND"`) {
		t.Fatalf("a start on the page of %s, which alice lost: %s, want 404 ISSUE_NOT_FOUND", private, hidden)
	}
	for _, place := range []struct {
		name, issue        string
		starts, read, kept bool
	}{
		{"an issue of a project alice reads", ferry, true, true, true},
		{"a key of that project that no issue holds yet", apitest.CommandWitnessProject + "-9000", false, true, true},
		{"a key of a project that does not exist", "NOWHERE-1", false, true, false},
		{"an issue of a project alice lost", private, false, false, false},
		{"a key of that project that no issue holds", "VAULT-9000", false, false, false},
		{"a key whose issue moved to a project alice cannot see", moved, false, true, false},
	} {
		if place.starts {
			run, given := ask(on(place.issue))
			var stored *string
			if err := w.Db.Pool.QueryRow(t.Context(), `select context::text from going_runs where id = $1::uuid`, run).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if stored == nil || !strings.Contains(given, place.issue) {
				t.Errorf("a run on the page of %s (%s) is stored with a place: %t, and gives it to the model: %t; want both; the model read:\n%s",
					place.name, place.issue, stored != nil, strings.Contains(given, place.issue), given)
			}
			res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, apitest.CommandBarRuns+"/"+run, nil, "")
			apitest.RequireCommandStatus(t, "read the run", res, http.StatusOK)
			if body := res.Body.String(); !strings.Contains(body, answered) {
				t.Errorf("the answer of a run on the page of %s (%s) is not read back: %s", place.name, place.issue, body)
			}
		} else if refused := refusal(place.issue); refused != hidden {
			t.Errorf("a start on the page of %s (%s): %s, want the refusal of a start on an issue alice lost: %s", place.name, place.issue, refused, hidden)
		}
		run, _ := ask(nil)
		apitest.SeedExec(t, w.Db, "keep the place "+place.issue+" on a run", `update going_runs set context = $2::jsonb where id = $1::uuid`,
			run, `{"path":"/issues/`+place.issue+`","issue":"`+place.issue+`"}`)
		res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, apitest.GoingConversations+"/"+run, nil, "")
		body := res.Body.String()
		switch {
		case !place.read:
			if res.Code != http.StatusNotFound || !strings.Contains(body, "GOING_RUN_NOT_FOUND") || strings.Contains(body, place.issue) {
				t.Errorf("the conversation of a run that keeps the place %s (%s) answers %d %s; want 404 GOING_RUN_NOT_FOUND", place.name, place.issue, res.Code, body)
			}
		case res.Code != http.StatusOK || strings.Contains(body, place.issue) != place.kept:
			t.Errorf("the conversation of a run that keeps the place %s (%s) answers %d and names it: %t; want 200 and %t: %s",
				place.name, place.issue, res.Code, strings.Contains(body, place.issue), place.kept, body)
		}
	}
}
