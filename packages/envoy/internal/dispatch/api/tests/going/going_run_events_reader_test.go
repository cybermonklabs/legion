//go:build testhooks

package going_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func calledFrame(t *testing.T, label string) goingrun.Frame {
	t.Helper()
	return goingrun.Frame{Name: "call", Data: apitest.CommandJSON(t, map[string]string{"label": label})}
}

func replyFrame(t *testing.T, words string) goingrun.Frame {
	t.Helper()
	return goingrun.Frame{Name: "reply", Data: apitest.CommandJSON(t, map[string]string{"text": words})}
}

func replayEvents(t *testing.T, handler http.Handler, path, token, cursor string) []string {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path+"/events", nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Last-Event-ID", cursor)
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	apitest.RequireCommandStatus(t, "replay the run's events", res, http.StatusOK)
	told := []string{}
	apitest.EachToldEvent(res.Body, func(event string) { told = append(told, event) })
	return told
}

func TestAReplayOfARunNamesNoIssueThatItsReaderMayNotSee(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue, private := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work"), w.VaultIssue(t)
	token := w.FerryToken(t)
	path := w.Ask(t, api.GoingRunInputForTest{Words: "close the login bugs", Line: "do"})
	w.Tell(t, path, calledFrame(t, "Read "+issue), calledFrame(t, "Read "+private), calledFrame(t, "Checked 2 issues in VAULT"),
		calledFrame(t, "Read the sub-issues of "+issue), replyFrame(t, "I found nothing to change on "+private+". What should be different?"))
	w.Stop(t, path)

	whole := replayEvents(t, w.Alice, path, "", "")
	if len(whole) != 6 || !strings.HasPrefix(whole[5], "end ") {
		t.Fatalf("control: alice reads the events %q, want the five that were stored and the end", whole)
	}
	seen := []string{whole[0], whole[2], whole[3], whole[5]}
	check := func(reader string, handler http.Handler, token string) {
		t.Helper()
		for cursor, want := range map[string][]string{"": seen, "1": seen[1:], "2": seen[1:], "4": seen[3:]} {
			if told := replayEvents(t, handler, path, token, cursor); !slices.Equal(told, want) {
				t.Errorf("%s replays after event %q\n%q\nwant\n%q", reader, cursor, told, want)
			}
		}
	}
	check("a token for "+apitest.CommandWitnessProject+" alone", w.Handler, token)
	w.LeaveVault(t, private)
	check("alice, who lost VAULT,", w.Alice, "")
}

func TestAnOpenStreamNamesNoIssueOfAProjectThatItsReaderLost(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue, private := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work"), w.VaultIssue(t)
	path := w.Ask(t, api.GoingRunInputForTest{Words: "close the login bugs", Line: "do"})
	told := w.OpenEvents(t, path, "")
	next := func(want string) {
		t.Helper()
		if event := testwait.Receive(t, "the next event of the open stream", told); !strings.Contains(event, want) {
			t.Errorf("the open stream tells %q, want the event with %q", event, want)
		}
	}
	w.Tell(t, path, calledFrame(t, "Read "+private))
	next("Read " + private)
	w.LeaveVault(t, private)
	w.Tell(t, path, replyFrame(t, "I found nothing to change on "+private+". What should be different?"), calledFrame(t, "Read "+issue))
	next("Read " + issue)
}

func TestAnOpenStreamEndsWhenItsReadersCredentialEnds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		token bool
	}{{"a revoked token", true}, {"an ended sign-in", false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
			res := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": "reader"}, "")
			apitest.RequireCommandStatus(t, "mint a token", res, http.StatusCreated)
			minted := apitest.DecodeBody[apitest.AgentTokenResponse](t, res)
			path := w.Ask(t, api.GoingRunInputForTest{Words: "close the login bugs", Line: "do"})
			token := ""
			if tc.token {
				token = minted.Token
			}
			told := w.OpenEvents(t, path, token)
			w.Tell(t, path, calledFrame(t, "Read "+issue))
			if event := testwait.Receive(t, "the event before the credential ended", told); !strings.Contains(event, issue) {
				t.Fatalf("control: the open stream tells %q, want the event that names %s", event, issue)
			}
			if tc.token {
				apitest.RequireCommandStatus(t, "revoke the token", apitest.DispatchRequest(t, w.Alice, http.MethodDelete,
					"/api/v1/me/agent-tokens/"+minted.ID, nil, ""), http.StatusNoContent)
			} else {
				apitest.SeedExec(t, w.Db, "end alice's sign-in", `update user_sessions set generation = generation + 1 where login = $1`, apitest.CommandWitnessAlice)
				apitest.RequireCommandStatus(t, "control: alice is signed out", apitest.DispatchRequest(t, w.Alice, http.MethodGet, path, nil, ""), http.StatusUnauthorized)
			}
			w.Tell(t, path, calledFrame(t, "Read the sub-issues of "+issue))
			if event := testwait.Receive(t, "the stream to close", told); event != "" {
				t.Fatalf("after its reader's credential ended the stream tells %q, want it closed", event)
			}
		})
	}
}

func TestAReplayJudgesABatchOfEventsInTheSameStatementsHoweverManyItHolds(t *testing.T) {
	t.Parallel()
	statements := &apitest.RequestStatements{}
	db := storetest.Open(t)
	db.Pool = storetest.Traced(t, db.Pool, statements, nil)
	w := testserver.NewCookieCommandWitness(t, db, false)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	sent := func() int {
		statements.Mu.Lock()
		defer statements.Mu.Unlock()
		return len(statements.Sent)
	}
	cost := func(events int) int {
		t.Helper()
		path := w.Ask(t, api.GoingRunInputForTest{Words: "close the login bugs", Line: "do"})
		var frames []goingrun.Frame
		for n := range events {
			frames = append(frames, calledFrame(t, "Read "+apitest.CommandWitnessProject+"-"+strconv.Itoa(n+1)))
		}
		w.Tell(t, path, frames...)
		w.Stop(t, path)
		before := sent()
		if told := replayEvents(t, w.Alice, path, "", ""); len(told) != events+1 {
			t.Fatalf("control: the replay tells %d events, want %d", len(told), events+1)
		}
		return sent() - before
	}
	if one, many := cost(1), cost(200); one == 0 || many != one {
		t.Fatalf("a replay of 1 event takes %d statements and a replay of 200 takes %d, want the same", one, many)
	}
}

func TestAKeyThatThePersonTypedReleasesNoOtherWords(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	private := w.VaultIssue(t)
	token := w.FerryToken(t)
	unfound := "I cannot find " + private + ". Which issue do you mean?"
	const project = "I found no issue in VAULT that fits. Which issues do you mean?"
	paths := map[string]string{}
	for _, reply := range []string{
		"[" + private + " — Vault work](dispatch://" + private + ") is the issue.",
		"[Vault work](dispatch://" + private + "/spec) is the spec.",
		private + " is done already.",
		project,
		unfound + " It was Vault work.",
		unfound,
	} {
		path := w.Ask(t, api.GoingRunInputForTest{Words: "read " + strings.ToLower(private) + " in VAULT", Line: "do"})
		w.Tell(t, path, replyFrame(t, reply))
		w.Stop(t, path)
		paths[reply] = path
	}
	check := func(reader string, handler http.Handler, token string, released func(string) bool) {
		t.Helper()
		for reply, path := range paths {
			want := ""
			if released(reply) {
				want = reply
			}
			var res *httptest.ResponseRecorder
			if token == "" {
				res = apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "")
			} else {
				res = apitest.AgentRequest(t, handler, http.MethodGet, path, nil, token)
			}
			apitest.RequireCommandStatus(t, "read the run", res, http.StatusOK)
			if got := apitest.DecodeBody[api.GoingRunWithPlanForTest](t, res).Reply; got != want {
				t.Errorf("%s reads the reply %q, want %q", reader, got, want)
			}
			told := replayEvents(t, handler, path, token, "")
			if got := slices.ContainsFunc(told, func(event string) bool { return strings.HasPrefix(event, "reply ") }); got != released(reply) {
				t.Errorf("%s replays %q for the reply %q, want the reply in it: %t", reader, told, reply, released(reply))
			}
		}
	}
	check("control: alice", w.Alice, "", func(string) bool { return true })
	unfoundOrProject := func(reply string) bool { return reply == unfound || reply == project }
	check("a token for "+apitest.CommandWitnessProject+" alone", w.Handler, token, unfoundOrProject)
	w.LeaveVault(t, private)
	check("alice, who lost VAULT,", w.Alice, "", unfoundOrProject)
}

func TestTheEventOfARefusedUndoNamesNoIssue(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	apitest.RequireCommandStatus(t, "move it to testing", apitest.DispatchRequest(t, w.Alice, http.MethodPatch, "/api/v2/issues/"+issue,
		map[string]any{"status": "testing"}, ""), http.StatusOK)
	apitest.RequireCommandStatus(t, "give it to Legion", apitest.DispatchRequest(t, w.Alice, http.MethodPatch, "/api/v2/issues/"+issue,
		map[string]any{"labels_add": []string{"legion"}}, ""), http.StatusOK)
	path := w.CarryOutAll(t, "move it back to todo", agentwire.PlanChange{Tool: "dispatch_issue_update",
		Arguments: apitest.CommandJSON(t, map[string]any{"issue": issue, "status": "todo"})})
	line := undoLineOf(t, w.Undo(t, path, http.StatusOK), 0)
	if len(line.Fields) != 1 || !strings.Contains(line.Fields[0].Message, issue+" stays todo") {
		t.Fatalf("control: the Undo answers %+v, want the refusal that names %s", line, issue)
	}
	told := w.RowsAndEnd(t, path)
	if want := (apitest.StreamedRun{Name: "row", Plan: 1, State: "kept", Reason: "kept; Dispatch refused to reverse it"}); told[len(told)-1] != want {
		t.Errorf("the Undo's event is %+v, want %+v", told[len(told)-1], want)
	}
	apitest.SeedExec(t, w.Db, "make FERRY private to Bob", `update projects set owner = $1, visibility = 'private' where key = $2`,
		apitest.CommandWitnessBob, apitest.CommandWitnessProject)
	apitest.SeedExec(t, w.Db, "take FERRY from alice", `delete from project_access where project_key = $1 and principal_kind = 'person' and principal = $2`,
		apitest.CommandWitnessProject, apitest.CommandWitnessAlice)
	apitest.RequireCommandStatus(t, "control: alice no longer reads "+issue,
		apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v2/issues/"+issue, nil, ""), http.StatusNotFound)
	if events := strings.Join(replayEvents(t, w.Alice, path, "", ""), "\n"); !strings.Contains(events, `"kept"`) || strings.Contains(events, apitest.CommandWitnessProject) {
		t.Errorf("after alice lost %s the run's events are\n%s\nwant the kept change without the project's key", apitest.CommandWitnessProject, events)
	}
}

func TestRefusedUndosOfOneRunTakeTurnsAtItsEvents(t *testing.T) {
	t.Parallel()
	ctx, w := testwait.Context(t), testserver.NewCommandWitness(t)
	issues := []string{testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "One"), w.FileIssue(t, "Two"), w.FileIssue(t, "Three"), w.FileIssue(t, "Four")}
	var renames []agentwire.PlanChange
	for _, issue := range issues {
		renames = append(renames, apitest.E4Rename(t, issue, "Renamed "+issue))
	}
	path := w.CarryOutAll(t, "rename all four", renames...)
	run := strings.TrimPrefix(path, apitest.CommandBarRuns+"/")
	landings, err := goingplan.Landings(ctx, w.Db.Pool, run)
	if err != nil || len(landings) != 4 {
		t.Fatalf("the run holds %d landings (%v), want 4", len(landings), err)
	}
	session, ok := auth.VerifySession(w.AliceCookie.Value, apitest.TestSigningKey)
	if !ok {
		t.Fatal("the fixture's session did not verify")
	}
	signIn := *core.NewGoingGrantForTest(core.GoingGrantFieldsForTest{Kind: core.GoingGrantSignInForTest, Login: session.Login, Generation: &session.Generation, Expires: &session.Expires})
	keep := func(l goingplan.Landing) error {
		return api.ServerKeepRefusedGoingUndoForTest(w.Server, ctx, run, apitest.CommandWitnessAlice, signIn, l, goingplan.UndoLine{Plan: l.Plan, Row: l.Row,
			Fields: []goingplan.UndoField{{Field: "title", Message: "kept; the write was refused"}}}, "kept; the write was refused")
	}
	for _, landing := range landings[:2] {
		if err := keep(landing); err != nil {
			t.Fatalf("control: one refused Undo after the other: %v", err)
		}
	}
	apitest.SeedExec(t, w.Db, "make the function that holds each event of a kept change", `create function hold_kept_event() returns trigger
		language plpgsql as $$ begin perform pg_advisory_xact_lock(158809); return new; end $$`)
	apitest.SeedExec(t, w.Db, "hold each event of a kept change", `create trigger hold_kept_event before insert on going_run_events for each row
		when (new.name = 'row' and new.data->>'state' = 'kept') execute function hold_kept_event()`)
	holder, err := w.Db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(158809)`); err != nil {
		t.Fatal(err)
	}
	kept := make(chan error, 2)
	for _, landing := range landings[2:] {
		go func() { kept <- keep(landing) }()
	}
	testwait.Eventually(t, "both refused Undos to wait", func() bool {
		var waiting int
		if err := w.Db.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity
			where datname = current_database() and wait_event_type = 'Lock'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting == 2
	})
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := testwait.Receive(t, "a refused Undo to be kept", kept); err != nil {
			t.Errorf("a refused Undo beside another was not kept: %v", err)
		}
	}
	var rows []int
	for _, event := range w.RowsAndEnd(t, path) {
		if event.State == "kept" {
			rows = append(rows, event.Row)
		}
	}
	if slices.Sort(rows); !slices.Equal(rows, []int{0, 1, 2, 3}) {
		t.Errorf("the events tell that the changes %v were kept, want all four", rows)
	}
}

func TestTheEndOfARunKeepsItsStateWithoutAReasonThatNamesAHiddenIssue(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue, private := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work"), w.VaultIssue(t)
	token := w.FerryToken(t)
	hidden, open := "CALL_FAILED: could not read "+private, "CALL_FAILED: could not read "+issue
	paths := map[string]string{hidden: w.Ask(t, api.GoingRunInputForTest{Words: "close the login bugs", Line: "do"})}
	client, lease := testserver.E4Lease(t, w.Server, strings.TrimPrefix(paths[hidden], apitest.CommandBarRuns+"/"))
	end := func(run, lease, reason string) {
		t.Helper()
		if err := client.End(t.Context(), agentwire.EndRequest{Run: run, LeaseToken: lease,
			State: agentwire.StateFailed, Reason: agentwire.CodeCallFailed}); err != nil {
			t.Fatalf("end the run: %v", err)
		}
		apitest.SeedExec(t, w.Db, "let the stored reason name the issue",
			`update going_runs set stop_reason = $2 where id = $1::uuid`, run, reason)
		apitest.SeedExec(t, w.Db, "let the stored end event name the issue",
			`update going_run_events set data = jsonb_set(data, '{reason}', to_jsonb($2::text))
			where run_id = $1::uuid and name = 'end'`, run, reason)
	}
	end(lease.Run, lease.LeaseToken, hidden)
	paths[open] = w.Ask(t, api.GoingRunInputForTest{Words: "close the login bugs", Line: "do"})
	claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "e4-plan-store"})
	if err != nil || claim.Run == nil {
		t.Fatalf("claim the second run: %+v, %v", claim, err)
	}
	end(claim.Run.ID, claim.Run.LeaseToken, open)

	check := func(reader string, handler http.Handler, token, reason string) {
		t.Helper()
		var res *httptest.ResponseRecorder
		if token == "" {
			res = apitest.DispatchRequest(t, handler, http.MethodGet, paths[reason], nil, "")
		} else {
			res = apitest.AgentRequest(t, handler, http.MethodGet, paths[reason], nil, token)
		}
		apitest.RequireCommandStatus(t, "read the run", res, http.StatusOK)
		run := apitest.DecodeBody[api.GoingRunWithPlanForTest](t, res)
		if run.State != "failed" || run.StopReason == nil || *run.StopReason != unknownEndWords || strings.Contains(res.Body.String(), reason) {
			t.Errorf("%s reads a run that ended with %q as %s, want failed with the reason %q", reader, reason, res.Body, unknownEndWords)
		}
		want := map[string]any{"state": "failed", "offers": []any{}, "reason": unknownEndWords}
		events := replayEvents(t, handler, paths[reason], token, "")
		var last map[string]any
		if data, ok := strings.CutPrefix(events[len(events)-1], "end "); !ok || json.Unmarshal([]byte(data), &last) != nil ||
			!goingplan.SameValue(apitest.CommandJSON(t, last), apitest.CommandJSON(t, want)) {
			t.Errorf("%s replays the end of a run that ended with %q as %q, want %v", reader, reason, events, want)
		}
	}
	for _, reason := range []string{hidden, open} {
		check("alice", w.Alice, "", reason)
		check("a token for "+apitest.CommandWitnessProject+" alone", w.Handler, token, reason)
	}
	w.LeaveVault(t, private)
	for _, reason := range []string{hidden, open} {
		check("alice, who lost VAULT,", w.Alice, "", reason)
	}
}

func TestASavedUndoRefusalNamesNoIssueThatItsReaderLost(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	api.ServerDepsForTest(w.Server).ParentStatusRule = *core.NewParentStatusRuleForTest(core.ParentStatusRuleFieldsForTest{Projects: []string{apitest.CommandWitnessProject}})
	issue, private := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work"), w.VaultIssue(t)
	apitest.RequireCommandStatus(t, "close the ferry work", apitest.DispatchRequest(t, w.Alice, http.MethodPatch,
		"/api/v2/issues/"+issue, map[string]any{"status": "done"}, ""), http.StatusOK)
	path := w.CarryOutAll(t, "reopen the ferry work", agentwire.PlanChange{Tool: "dispatch_issue_update",
		Arguments: apitest.CommandJSON(t, map[string]any{"issue": issue, "status": "todo"})})
	apitest.RequireCommandStatus(t, "put the open vault work under the ferry work", apitest.DispatchRequest(t, w.Alice, http.MethodPatch,
		"/api/v2/issues/"+private, map[string]any{"parent": issue}, ""), http.StatusOK)
	send := func(key string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPut, path+"/reversal", nil)
		if key != "" {
			req.Header.Set(contracts.IdempotencyKeyHeader, key)
		}
		res := httptest.NewRecorder()
		w.Alice.ServeHTTP(res, req)
		return res
	}
	told := func(res *httptest.ResponseRecorder) string {
		t.Helper()
		apitest.RequireCommandStatus(t, "undo the run", res, http.StatusOK)
		line := undoLineOf(t, apitest.DecodeBody[goingplan.Undo](t, res), 0)
		if len(line.Fields) != 1 || line.Fields[0].OK {
			t.Fatalf("the Undo answers %+v, want one change that was kept", line)
		}
		return line.Fields[0].Message
	}
	const fixed = "kept; Dispatch refused to reverse it"
	whole := told(send("before"))
	if !strings.HasPrefix(whole, fixed+": ") || !strings.Contains(whole, private) {
		t.Fatalf("control: the Undo says %q, want the refusal that names %s", whole, private)
	}
	if again := send("before"); !apitest.Replayed(again) || told(again) != whole {
		t.Fatalf("control: the same key answers %s, want the first answer", again.Body)
	}

	w.LeaveVault(t, private)
	if got := told(send("")); got != fixed {
		t.Errorf("after alice lost VAULT a repeat Undo says %q, want %q", got, fixed)
	}
	if res := send("before"); res.Code != http.StatusNotFound || strings.Contains(res.Body.String(), private) {
		t.Errorf("after alice lost VAULT the first key answers HTTP %d %s, want 404", res.Code, res.Body)
	}
	if got := told(send("after")); got != fixed {
		t.Errorf("after alice lost VAULT an Undo under a new key says %q, want %q", got, fixed)
	}
	if again := send("after"); !apitest.Replayed(again) || told(again) != fixed {
		t.Errorf("the new key answers %s again, want its first answer", again.Body)
	}

	testserver.SeedMember(t, w.Db, (*api.ServerDepsForTest(w.Server)), apitest.CommandWitnessAlice, "full", "VAULT")
	if got := told(send("")); got != whole {
		t.Errorf("once alice reads VAULT again a repeat Undo says %q, want %q", got, whole)
	}
	if again := send("after"); !apitest.Replayed(again) || told(again) != fixed {
		t.Errorf("once alice reads VAULT again the new key answers %s, want its first answer", again.Body)
	}
}

func TestThePlanInTheReadOfARunHoldsNoWordsThatNameAHiddenIssueOrProject(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	private := w.VaultIssue(t)
	token := w.FerryToken(t)
	path := w.CarryOutAll(t, "rename it", apitest.E4Rename(t, issue, "Renamed ferry work"))
	run := strings.TrimPrefix(path, apitest.CommandBarRuns+"/")
	summary, refusal := "Rename "+issue+" as "+private+" asks", "VAULT takes no change today."
	apitest.SeedExec(t, w.Db, "let the summary name the vault issue", `update going_plans set summary = $2 where run_id = $1::uuid`, run, summary)
	apitest.SeedExec(t, w.Db, "let the change be refused", `update going_plan_rows set state = 'failed' where run_id = $1::uuid`, run)
	apitest.SeedExec(t, w.Db, "let the refusal name the vault project", `update going_plan_landings set effect = null,
		answer = jsonb_set(answer, '{body}', $2::jsonb) where run_id = $1::uuid`, run, string(apitest.CommandJSON(t, []byte(apitest.CommandJSON(t, map[string]string{"message": refusal})))))
	check := func(reader string, res *httptest.ResponseRecorder, wantSummary, wantReason string) {
		t.Helper()
		apitest.RequireCommandStatus(t, "read the plan", res, http.StatusOK)
		plan := apitest.DecodeBody[goingplan.Plan](t, res)
		if plan.Summary != wantSummary || len(plan.Rows) != 1 || plan.Rows[0].Reason != wantReason {
			t.Errorf("%s reads the plan %s, want the summary %q and the reason %q", reader, res.Body, wantSummary, wantReason)
		}
	}
	check("control: alice", apitest.DispatchRequest(t, w.Alice, http.MethodGet, path+"/plan", nil, ""), summary, refusal)
	check("a token for "+apitest.CommandWitnessProject+" alone", apitest.AgentRequest(t, w.Handler, http.MethodGet, path+"/plan", nil, token),
		"Changes to issues", "Dispatch refused this change.")
	w.LeaveVault(t, private)
	check("alice, who lost VAULT,", apitest.DispatchRequest(t, w.Alice, http.MethodGet, path+"/plan", nil, ""),
		"Changes to issues", "Dispatch refused this change.")
}

func TestAKeptPlanReviewIsNotReplayedOnceItsSummaryNamesAHiddenIssue(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	private := w.VaultIssue(t)
	path, _ := w.Propose(t, "rename it", apitest.E4Rename(t, issue, "Renamed ferry work"))
	summary := "Rename " + issue + " as " + private + " asks"
	apitest.SeedExec(t, w.Db, "let the summary name the vault issue", `update going_plans set summary = $2 where run_id = $1::uuid`,
		strings.TrimPrefix(path, apitest.CommandBarRuns+"/"), summary)
	plan := w.ReadPlan(t, path)
	first := w.ApproveUnderKey(t, path, plan, "approve")
	apitest.RequireCommandStatus(t, "approve the plan", first, http.StatusOK)
	again := w.ApproveUnderKey(t, path, plan, "approve")
	apitest.RequireCommandStatus(t, "approve the plan again", again, http.StatusOK)
	if got := apitest.DecodeBody[goingplan.Plan](t, again).Summary; !apitest.Replayed(again) || got != summary {
		t.Fatalf("control: the same key answers the summary %q (replayed %t), want %q", got, apitest.Replayed(again), summary)
	}
	w.LeaveVault(t, private)
	if res := w.ApproveUnderKey(t, path, plan, "approve"); res.Code != http.StatusNotFound || strings.Contains(res.Body.String(), private) {
		t.Errorf("after alice lost VAULT the same key answers HTTP %d %s, want 404", res.Code, res.Body)
	}
}

func TestThePlanOfARunNamesNoIssueInItsOwnRowsThatItsReaderLost(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue, private := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work"), w.VaultIssue(t)
	title := "Rename for " + private
	path, _ := w.Propose(t, "rename it", apitest.E4Rename(t, issue, title))
	control := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path+"/plan", nil, "")
	apitest.RequireCommandStatus(t, "read the plan", control, http.StatusOK)
	if !strings.Contains(control.Body.String(), title) {
		t.Fatalf("control: alice reads the plan %s, want the new title %q in it", control.Body, title)
	}
	w.LeaveVault(t, private)
	if plan := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path+"/plan", nil, ""); plan.Code != http.StatusNotFound ||
		strings.Contains(plan.Body.String(), private) {
		t.Errorf("after alice lost VAULT the plan answers HTTP %d %s, want 404 that names no issue", plan.Code, plan.Body)
	}
	res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path, nil, "")
	apitest.RequireCommandStatus(t, "read the run", res, http.StatusOK)
	body := res.Body.String()
	if run := apitest.DecodeBody[api.GoingRunWithPlanForTest](t, res); run.Plan != nil || strings.Contains(body, private) {
		t.Errorf("after alice lost VAULT the run reads %s, want it without the plan", body)
	}
}

func TestThePlanOfARunNamesNoIssueInTheOldValuesOfItsRowsThatItsReaderLost(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	private := w.VaultIssue(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Prior title for "+private)
	path, client := w.Propose(t, "rename it", apitest.E4Rename(t, issue, "Plain replacement"))
	plan := w.ReadPlan(t, path)
	const key = "old-values"
	first := w.ApproveUnderKey(t, path, plan, key)
	apitest.RequireCommandStatus(t, "approve the rename", first, http.StatusOK)
	if !strings.Contains(first.Body.String(), private) {
		t.Fatalf("control: the review answers %s, want the old title that names %s in it", first.Body, private)
	}
	apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
	w.LeaveVault(t, private)
	if res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path+"/plan", nil, ""); res.Code != http.StatusNotFound ||
		strings.Contains(res.Body.String(), private) {
		t.Errorf("after alice lost VAULT the plan answers HTTP %d %s, want 404 that names no issue", res.Code, res.Body)
	}
	if res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path, nil, ""); strings.Contains(res.Body.String(), private) {
		t.Errorf("after alice lost VAULT the run reads HTTP %d %s, want it without the old title", res.Code, res.Body)
	}
	if res := w.ApproveUnderKey(t, path, plan, key); res.Code != http.StatusNotFound || strings.Contains(res.Body.String(), private) {
		t.Errorf("after alice lost VAULT the kept review answers HTTP %d %s (replayed %t), want 404", res.Code, res.Body, apitest.Replayed(res))
	}
	for range 2 {
		undo := httptest.NewRequest(http.MethodPut, path+"/reversal", nil)
		undo.Header.Set(contracts.IdempotencyKeyHeader, key+"-undo")
		res := httptest.NewRecorder()
		w.Alice.ServeHTTP(res, undo)
		if strings.Contains(res.Body.String(), private) {
			t.Errorf("after alice lost VAULT the undo answers HTTP %d %s (replayed %t), want no old title", res.Code, res.Body, apitest.Replayed(res))
		}
	}
}

func TestAKeptPlanReviewIsNotReplayedOnceItsTitlesNameAnIssueItsReaderLost(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue, private := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work"), w.VaultIssue(t)
	path, _ := w.Propose(t, "rename it", apitest.E4Rename(t, issue, "Renamed ferry work"))
	plan := w.ReadPlan(t, path)
	const key = "kept-titles"
	apitest.RequireCommandStatus(t, "approve the plan", w.ApproveUnderKey(t, path, plan, key), http.StatusOK)
	var kept struct {
		Body   map[string]json.RawMessage
		Titles map[string]string
	}
	if err := json.Unmarshal([]byte(apitest.StoredText(t, w.Db, "the kept review", `select convert_from(response, 'UTF8') from request_keys where idempotency_key = $1`, key)), &kept.Body); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(kept.Body["titles"], &kept.Titles); err != nil || kept.Titles[issue] == "" {
		t.Fatalf("control: the kept review holds the titles %s (%v), want %s's in them", kept.Body["titles"], err, issue)
	}
	title := apitest.StoredText(t, w.Db, "the vault issue's title", apitest.TitleOfIssue, private)
	kept.Titles[private] = title
	kept.Body["titles"] = apitest.CommandJSON(t, kept.Titles)
	apitest.SeedExec(t, w.Db, "keep a title of the vault issue in the review", `update request_keys set response = $2 where idempotency_key = $1`,
		key, []byte(apitest.CommandJSON(t, kept.Body)))
	if res := w.ApproveUnderKey(t, path, plan, key); res.Code != http.StatusOK || !apitest.Replayed(res) || !strings.Contains(res.Body.String(), title) {
		t.Fatalf("control: the kept review answers HTTP %d %s (replayed %t), want the vault issue's title in it", res.Code, res.Body, apitest.Replayed(res))
	}
	w.LeaveVault(t, private)
	if res := w.ApproveUnderKey(t, path, plan, key); res.Code != http.StatusNotFound || strings.Contains(res.Body.String(), title) {
		t.Errorf("after alice lost VAULT the kept review answers HTTP %d %s (replayed %t), want 404", res.Code, res.Body, apitest.Replayed(res))
	}
}

const unknownEndWords = "The agent ended this run for a reason that Dispatch does not know."

func TestTheEndOfARunTellsItsReaderOnlyWordsDispatchWrote(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	const told = "upstream transport failure: diagnostic-marker-419"
	for _, row := range []struct{ reason, want string }{
		{told, unknownEndWords},
		{agentwire.CodeCallFailed, "CALL_FAILED: the agent could not finish this run"},
	} {
		path := w.Ask(t, api.GoingRunInputForTest{Words: "close the login bugs", Line: "do"})
		client, lease := testserver.E4Lease(t, w.Server, strings.TrimPrefix(path, apitest.CommandBarRuns+"/"))
		if err := client.End(t.Context(), agentwire.EndRequest{Run: lease.Run, LeaseToken: lease.LeaseToken,
			State: agentwire.StateFailed, Reason: row.reason}); err != nil {
			t.Fatalf("the worker ended the run with the reason %q, and Dispatch answered %v", row.reason, err)
		}
		res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path, nil, "")
		apitest.RequireCommandStatus(t, "read the ended run", res, http.StatusOK)
		body := res.Body.String()
		run := apitest.DecodeBody[api.GoingRunWithPlanForTest](t, res)
		events := strings.Join(replayEvents(t, w.Alice, path, "", ""), "\n")
		if run.State != "failed" || run.StopReason == nil || *run.StopReason != row.want || !strings.Contains(events, "end ") {
			t.Errorf("after an end with the reason %q the run reads %s and replays %q, want it failed with the reason %q",
				row.reason, body, events, row.want)
		}
		if strings.Contains(body, told) || strings.Contains(events, told) {
			t.Errorf("the worker's own words reached the reader: the run reads %s and replays %q", body, events)
		}
	}
}

func TestTheEndOfARunTakesNoReasonThatNamesAProjectInTheWorkersWords(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	private := w.VaultIssue(t)
	path := w.Ask(t, api.GoingRunInputForTest{Words: "close the login bugs", Line: "do"})
	client, lease := testserver.E4Lease(t, w.Server, strings.TrimPrefix(path, apitest.CommandBarRuns+"/"))
	const told = "CALL_FAILED: could not read vault"
	if err := client.End(t.Context(), agentwire.EndRequest{Run: lease.Run, LeaseToken: lease.LeaseToken,
		State: agentwire.StateFailed, Reason: told}); err != nil {
		t.Fatalf("the worker ended the run with words that name a project in lower case, and Dispatch answered %v", err)
	}
	w.LeaveVault(t, private)
	res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path, nil, "")
	apitest.RequireCommandStatus(t, "read the ended run", res, http.StatusOK)
	body := res.Body.String()
	run := apitest.DecodeBody[api.GoingRunWithPlanForTest](t, res)
	events := strings.Join(replayEvents(t, w.Alice, path, "", ""), "\n")
	if run.State != "failed" || run.StopReason == nil || *run.StopReason != unknownEndWords {
		t.Errorf("the run reads %s, want it failed with the reason %q", body, unknownEndWords)
	}
	if strings.Contains(body, told) || strings.Contains(events, told) {
		t.Errorf("the words of the worker reached a reader who lost VAULT: the run reads %s and replays %q", body, events)
	}
}

func TestAnEventOfARunCarriesOnlyANameDispatchKnows(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	private := w.VaultIssue(t)
	path := w.Ask(t, api.GoingRunInputForTest{Words: "close the login bugs", Line: "do"})
	id := strings.TrimPrefix(path, apitest.CommandBarRuns+"/")
	client, lease := testserver.E4Lease(t, w.Server, id)
	working := apitest.CommandJSON(t, map[string]string{"state": "working"})
	var refusal *agentwire.Error
	if _, err := client.Frames(t.Context(), agentwire.FramesRequest{Run: lease.Run, LeaseToken: lease.LeaseToken,
		Frames: []agentwire.Frame{{Name: private, Data: working}}}); !errors.As(err, &refusal) {
		t.Errorf("a worker's frame named %s was taken: %v", private, err)
	}
	var stored int
	if err := w.Db.Pool.QueryRow(t.Context(), `select count(*) from going_run_events where run_id = $1::uuid`, id).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != 0 {
		t.Errorf("the run holds %d events after the worker's frame, want none", stored)
	}
	if err := client.End(t.Context(), agentwire.EndRequest{Run: lease.Run, LeaseToken: lease.LeaseToken,
		State: agentwire.StateDone}); err != nil {
		t.Fatal(err)
	}
	w.Tell(t, path, goingrun.Frame{Name: private, Data: working}, calledFrame(t, "Read the login bugs"))
	told := strings.Join(replayEvents(t, w.Alice, path, "", ""), "\n")
	if !strings.Contains(told, "Read the login bugs") {
		t.Fatalf("control: the replay tells %q, want the event whose name Dispatch knows in it", told)
	}
	if strings.Contains(told, private) {
		t.Errorf("the replay tells %q, want no event named %s", told, private)
	}
}

func TestTheWordsOfARunReachOnlyAReaderWhoStillSeesWhatTheRunRead(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue, private := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work"), w.VaultIssue(t)
	apitest.SeedExec(t, w.Db, "name the private project", `update projects set name = 'Quiet observatory' where key = 'VAULT'`)
	apitest.SeedExec(t, w.Db, "title the private issue", `update issues set title = 'Unannounced moon launch' where key = $1`, private)
	read := func(key string) string {
		res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v2/issues/"+key, nil, "")
		apitest.RequireCommandStatus(t, "alice reads "+key, res, http.StatusOK)
		return res.Body.String()
	}
	hidden, visible := read(private), read(issue)
	replied := func(result, reply string) string {
		path := w.Ask(t, api.GoingRunInputForTest{Words: "close the login bugs", Line: "do"})
		client, lease := testserver.E4Lease(t, w.Server, strings.TrimPrefix(path, apitest.CommandBarRuns+"/"))
		w.ReadThrough(t, path, result)
		if _, err := client.Frames(t.Context(), agentwire.FramesRequest{Run: lease.Run, LeaseToken: lease.LeaseToken,
			Frames: []agentwire.Frame{{Name: "call", Data: apitest.CommandJSON(t, map[string]string{"label": "Read the issue"})},
				{Name: "reply", Data: apitest.CommandJSON(t, map[string]string{"text": reply})}}}); err != nil {
			t.Fatal(err)
		}
		if err := client.End(t.Context(), agentwire.EndRequest{Run: lease.Run, LeaseToken: lease.LeaseToken, State: agentwire.StateDone}); err != nil {
			t.Fatal(err)
		}
		return path
	}
	told := func(path string) (run, events string) {
		res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path, nil, "")
		apitest.RequireCommandStatus(t, "read the run", res, http.StatusOK)
		return res.Body.String(), strings.Join(append(replayEvents(t, w.Alice, path, "", ""), replayEvents(t, w.Alice, path, "", "1")...), "\n")
	}
	paths := map[string]string{}
	for _, reply := range []string{"Read vault", "Read VaUlT", "Read Quiet observatory", "Read Unannounced moon launch"} {
		paths[reply] = replied(hidden, reply)
	}
	const kept = "Read the ferry work"
	paths[kept] = replied(visible, kept)
	for reply, path := range paths {
		if run, events := told(path); !strings.Contains(run, reply) || !strings.Contains(events, reply) {
			t.Fatalf("control: the run reads %s and replays %q, want %q in both", run, events, reply)
		}
	}
	w.LeaveVault(t, private)
	for reply, path := range paths {
		run, events := told(path)
		if shown := strings.Contains(run, reply) || strings.Contains(events, reply); shown != (reply == kept) {
			t.Errorf("after alice lost VAULT the run reads %s and replays %q; want %q in them only where the run read nothing of VAULT", run, events, reply)
		}
	}
}

func TestThePlanOfARunIsWithheldFromAReaderWhoLostWhatTheRunRead(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue, private := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work"), w.VaultIssue(t)
	apitest.SeedExec(t, w.Db, "title the private issue", `update issues set title = 'Unannounced moon launch' where key = $1`, private)
	res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v2/issues/"+private, nil, "")
	apitest.RequireCommandStatus(t, "alice reads "+private, res, http.StatusOK)
	const title = "Ferry work after the Unannounced moon launch"
	path, _ := w.Propose(t, "rename it", apitest.E4Rename(t, issue, title))
	w.ReadThrough(t, path, res.Body.String())
	plan := w.ReadPlan(t, path)
	const key = "read-plan"
	if first := w.ApproveUnderKey(t, path, plan, key); first.Code != http.StatusOK || !strings.Contains(first.Body.String(), title) {
		t.Fatalf("control: the review answers HTTP %d %s, want the plan with %q", first.Code, first.Body, title)
	}
	w.LeaveVault(t, private)
	if res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path+"/plan", nil, ""); res.Code != http.StatusNotFound || strings.Contains(res.Body.String(), title) {
		t.Errorf("after alice lost VAULT the plan answers HTTP %d %s, want 404", res.Code, res.Body)
	}
	if res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path, nil, ""); strings.Contains(res.Body.String(), title) {
		t.Errorf("after alice lost VAULT the run reads HTTP %d %s, want it without the plan", res.Code, res.Body)
	}
	if res := w.ApproveUnderKey(t, path, plan, key); res.Code != http.StatusNotFound || strings.Contains(res.Body.String(), title) {
		t.Errorf("after alice lost VAULT the kept review answers HTTP %d %s (replayed %t), want 404", res.Code, res.Body, apitest.Replayed(res))
	}
}

func TestARepeatedStopOfARunNamesNoIssueThatItsReaderLost(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue, private := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work"), w.VaultIssue(t)
	path, _ := w.Propose(t, "rename it", apitest.E4Rename(t, issue, "Rename for "+private))
	stop := func() *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, w.Alice, http.MethodPut, path+"/state", map[string]string{"state": "stopped"}, "", "stop-answer")
	}
	first := stop()
	if first.Code != http.StatusOK || !strings.Contains(first.Body.String(), private) {
		t.Fatalf("control: the stop answers HTTP %d %s, want the plan that names %s", first.Code, first.Body, private)
	}
	recipients := func(res *httptest.ResponseRecorder) string {
		var answer map[string]json.RawMessage
		if err := json.Unmarshal(res.Body.Bytes(), &answer); err != nil {
			t.Fatalf("read the stop's answer %s: %v", res.Body, err)
		}
		return string(answer["write_recipients"])
	}
	kept := recipients(first)
	if kept == "" {
		t.Fatalf("control: the stop answers %s, want its write_recipients", first.Body)
	}
	w.LeaveVault(t, private)
	again := stop()
	if again.Code != http.StatusOK || !apitest.Replayed(again) || strings.Contains(again.Body.String(), private) {
		t.Errorf("after alice lost VAULT the same stop answers HTTP %d (replayed %t) %s, want the run as she reads it now", again.Code, apitest.Replayed(again), again.Body)
	}
	if now := recipients(again); now != kept {
		t.Errorf("after alice lost VAULT the same stop answers write_recipients %s, want %s as the first answer had them", now, kept)
	}
	if run := apitest.DecodeBody[api.GoingRunWithPlanForTest](t, again); run.State != "stopped" || run.Plan != nil {
		t.Errorf("after alice lost VAULT the same stop answers %s, want the stopped run without its plan", again.Body)
	}
}

func TestAStopReasonThatDispatchDidNotWriteReachesNoReader(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	for _, row := range []struct{ stored, want string }{
		{"outside transport diagnostic 731", unknownEndWords},
		{"CALL_FAILED: could not read the ferry list", unknownEndWords},
		{"CALL_FAILED: approved changes 1, 2 and 3 were not made", "CALL_FAILED: approved changes 1, 2 and 3 were not made"},
		{"STOPPED: its person stopped it", "STOPPED: its person stopped it"},
	} {
		path := w.Ask(t, api.GoingRunInputForTest{Words: "close the login bugs", Line: "do"})
		client, lease := testserver.E4Lease(t, w.Server, strings.TrimPrefix(path, apitest.CommandBarRuns+"/"))
		if err := client.End(t.Context(), agentwire.EndRequest{Run: lease.Run, LeaseToken: lease.LeaseToken, State: agentwire.StateFailed}); err != nil {
			t.Fatal(err)
		}
		apitest.SeedExec(t, w.Db, "keep a reason an earlier build wrote", `update going_runs set stop_reason = $2 where id = $1::uuid`, lease.Run, row.stored)
		apitest.SeedExec(t, w.Db, "keep the end event an earlier build wrote", `update going_run_events set data = jsonb_set(data, '{reason}', to_jsonb($2::text))
			where run_id = $1::uuid and name = 'end'`, lease.Run, row.stored)
		res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path, nil, "")
		apitest.RequireCommandStatus(t, "read the ended run", res, http.StatusOK)
		run := apitest.DecodeBody[api.GoingRunWithPlanForTest](t, res)
		events := strings.Join(replayEvents(t, w.Alice, path, "", ""), "\n")
		if run.StopReason == nil || *run.StopReason != row.want || !strings.Contains(events, strconv.Quote(row.want)) {
			t.Errorf("with the stored reason %q the run reads %s and replays %q, want the reason %q in both", row.stored, res.Body, events, row.want)
		}
		if row.want != row.stored && (strings.Contains(res.Body.String(), row.stored) || strings.Contains(events, row.stored)) {
			t.Errorf("the stored reason %q reached the reader: the run reads %s and replays %q", row.stored, res.Body, events)
		}
	}
}

func TestAFailedRunsReasonCarriesNoWordsFromWhatTheRunRead(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	private := w.VaultIssue(t)
	apitest.SeedExec(t, w.Db, "title the private issue", `update issues set title = 'Harbour code 4242' where key = $1`, private)
	source := apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v2/issues/"+private, nil, "")
	apitest.RequireCommandStatus(t, "alice reads "+private, source, http.StatusOK)
	const secret, reason = "4242", "MODEL_FAILED: the harbour code is 4242."
	if !strings.Contains(source.Body.String(), secret) {
		t.Fatalf("control: alice reads %s as %s, want %q in it", private, source.Body, secret)
	}
	paths := map[string]string{}
	for _, kept := range []string{"the agent's end", "an earlier build's stored reason"} {
		path := w.Ask(t, api.GoingRunInputForTest{Words: "why did the planner fail", Line: "do"})
		client, lease := testserver.E4Lease(t, w.Server, strings.TrimPrefix(path, apitest.CommandBarRuns+"/"))
		w.ReadThrough(t, path, source.Body.String())
		if err := client.End(t.Context(), agentwire.EndRequest{Run: lease.Run, LeaseToken: lease.LeaseToken, State: agentwire.StateFailed, Reason: reason}); err != nil {
			t.Fatal(err)
		}
		if kept != "the agent's end" {
			apitest.SeedExec(t, w.Db, "keep a reason an earlier build wrote", `update going_runs set stop_reason = $2 where id = $1::uuid`, lease.Run, reason)
			apitest.SeedExec(t, w.Db, "keep the end event an earlier build wrote", `update going_run_events set data = jsonb_set(data, '{reason}', to_jsonb($2::text))
				where run_id = $1::uuid and name = 'end'`, lease.Run, reason)
		}
		paths[kept] = path
	}
	check := func(when string) {
		for kept, path := range paths {
			res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path, nil, "")
			apitest.RequireCommandStatus(t, "read the failed run", res, http.StatusOK)
			run := apitest.DecodeBody[api.GoingRunWithPlanForTest](t, res)
			events := strings.Join(replayEvents(t, w.Alice, path, "", ""), "\n")
			if run.State != agentwire.StateFailed || run.StopReason == nil || *run.StopReason != unknownEndWords || !strings.Contains(events, unknownEndWords) {
				t.Errorf("%s, with %s, the run reads %s and replays %q, want it failed with %q in both", when, kept, res.Body, events, unknownEndWords)
			}
			if strings.Contains(res.Body.String(), secret) || strings.Contains(events, secret) {
				t.Errorf("%s, with %s, %q reached the reader: the run reads %s and replays %q", when, kept, secret, res.Body, events)
			}
		}
	}
	check("while alice reads VAULT")
	w.LeaveVault(t, private)
	check("after alice lost VAULT")
}

func TestWhatThePlannerWroteFromAReadReachesOnlyAReaderWhoStillSeesIt(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), testserver.NewCommandWitness(t)
	issue, private := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work"), w.VaultIssue(t)
	const title = "Unannounced moon launch"
	apitest.SeedExec(t, w.Db, "title the private issue", `update issues set title = $2 where key = $1`, private, title)
	planner := core.ServerChangePlannerForTest(w.Server.Server, ctx)
	readsVault := func(says string) (string, agentwire.ClaimedRun, *core.ChangeWorkForTest) {
		path, run, work := claimPlanned(t, w, planner, says, "planner-reads")
		if read, found, err := work.Issue(ctx, private); err != nil || !found || read.Title != title {
			t.Fatalf("control: the planner reads %s as %+v (found %t, %v), want the title %q", private, read, found, err, title)
		}
		return path, run, work
	}
	replied, run, replier := readsVault("what is the vault work")
	if err := core.ChangeWorkReplyForTest(replier, ctx, "Read "+title); err != nil {
		t.Fatal(err)
	}
	endPlanned(t, planner, run, agentwire.StateDone)
	proposed, run, proposer := readsVault("rename the ferry work")
	proposeFrom(t, planner, run, proposer, apitest.E4Rename(t, issue, "Ferry work after the "+title))
	if _, said := runTells(t, w, replied, true); !strings.Contains(said, "Read "+title) {
		t.Fatalf("control: the replying run tells %s, want its reply", said)
	}
	if code, said := runTells(t, w, proposed, false); code != http.StatusOK || !strings.Contains(said, title) {
		t.Fatalf("control: the plan answers HTTP %d and the run tells %s, want the plan with %q", code, said, title)
	}
	w.LeaveVault(t, private)
	if _, said := runTells(t, w, replied, true); strings.Contains(said, title) {
		t.Errorf("after alice lost VAULT the run whose planner read %s and replied tells %s", private, said)
	}
	if code, said := runTells(t, w, proposed, false); code != http.StatusNotFound || strings.Contains(said, title) {
		t.Errorf("after alice lost VAULT the plan made from a read of %s answers HTTP %d and the run tells %s, want 404 and no %q", private, code, said, title)
	}
}
