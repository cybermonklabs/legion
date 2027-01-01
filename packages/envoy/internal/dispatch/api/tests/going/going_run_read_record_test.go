//go:build testhooks

package going_test

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
)

func workerRead(t *testing.T, w testserver.CommandWitness, says, words string, saved bool, between func(), paths ...string) (string, []string) {
	t.Helper()
	ctx := t.Context()
	path := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: says, Line: "do"})
	client, lease := testserver.E4Lease(t, w.Server, strings.TrimPrefix(path, apitest.CommandBarRuns+"/"))
	var steps []agentwire.StepRequest
	var answers []string
	for at, read := range paths {
		arguments := apitest.ReadCall(t, read)
		answer, err := client.Call(ctx, agentwire.CallRequest{Run: lease.Run, LeaseToken: lease.LeaseToken, Step: at + 1, Call: 1,
			Kind: agentwire.KindRoute, Tool: agentwire.ToolDispatch, Arguments: arguments})
		if err != nil || answer.Status != http.StatusOK {
			t.Fatalf("the worker reads %s: HTTP %d %s, %v", read, answer.Status, answer.Body, err)
		}
		body, err := agentwire.SavedResultBody(agentwire.ToolDispatch, arguments, at+1, 1, answer.Status, answer.Body, answer.Cut)
		if err != nil {
			t.Fatal(err)
		}
		answers = append(answers, string(answer.Body))
		steps = append(steps, agentwire.StepRequest{Run: lease.Run, LeaseToken: lease.LeaseToken, Step: at + 1, Kind: agentwire.StepTool, Note: "Read " + read, Body: body})
	}
	between()
	for _, step := range steps {
		if !saved {
			break
		}
		if _, err := client.Step(ctx, step); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := client.Frames(ctx, agentwire.FramesRequest{Run: lease.Run, LeaseToken: lease.LeaseToken,
		Frames: []agentwire.Frame{{Name: "reply", Data: apitest.CommandJSON(t, map[string]string{"text": words})}}}); err != nil {
		t.Fatal(err)
	}
	if err := client.End(ctx, agentwire.EndRequest{Run: lease.Run, LeaseToken: lease.LeaseToken, State: agentwire.StateDone}); err != nil {
		t.Fatal(err)
	}
	return path, answers
}

func TestAWorkersReadIsASourceOfItsRunWhetherOrNotAStepKeepsIt(t *testing.T) {
	t.Parallel()
	const title, name = "Unannounced moon launch", "Quartz lantern harbour"
	for _, row := range []struct {
		read, words string
		saved       bool
	}{
		{"/api/v2/projects", name, true},
		{"/api/v2/projects", name, false},
		{"an issue", title, true},
		{"an issue", title, false},
	} {
		t.Run(fmt.Sprintf("%s, a step saved %t", row.read, row.saved), func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
			private := w.VaultIssue(t)
			apitest.SeedExec(t, w.Db, "title the vault work", `update issues set title = $2 where key = $1`, private, title)
			apitest.SeedExec(t, w.Db, "name the vault", `update projects set name = $1 where key = 'VAULT'`, name)
			read := row.read
			if read == "an issue" {
				read = "/api/v2/issues/" + private
			}
			kept, answers := workerRead(t, w, "what is in the vault", row.words, row.saved, func() {}, read)
			if !strings.Contains(answers[0], row.words) {
				t.Fatalf("control: the worker reads %s as %s; want %q in it", read, answers[0], row.words)
			}
			if _, said := runTells(t, w, kept, true); !strings.Contains(said, row.words) {
				t.Fatalf("control: while alice sees VAULT the worker that read %s tells her %s; want %q shown", read, said, row.words)
			}
			lost, _ := workerRead(t, w, "what is in the vault", row.words, row.saved, func() { w.LeaveVault(t, private) }, read)
			for when, path := range map[string]string{"after its read": lost, "after an earlier run's read": kept} {
				if _, said := runTells(t, w, path, true); strings.Contains(said, row.words) {
					t.Errorf("alice lost VAULT %s of %s: the worker's run tells her %s; want %q withheld", when, read, said, row.words)
				}
			}
		})
	}
}

func TestAWorkerThatWritesWhatOnlyTheServerWritesGetsNothingFromIt(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), testserver.NewCommandWitness(t)
	unseen := unseenIssue(t, w)
	public := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Public source")
	fields := func(more map[string]any) map[string]any {
		maps.Copy(more, map[string]any{"made_from": map[string][]string{"project": {apitest.CommandWitnessProject}}, "mentioned": unseen, "read": public})
		return more
	}
	words := "Read " + unseen
	path := workerReplied(t, w, "what did the worker read", words,
		agentwire.StepRequest{Kind: agentwire.StepModel, Note: "Noted what was read", Body: apitest.CommandJSON(t, fields(map[string]any{}))},
		agentwire.StepRequest{Kind: agentwire.StepTool, Note: "Read " + public, Body: apitest.CommandJSON(t, fields(map[string]any{
			"call":   map[string]any{"tool": agentwire.ToolDispatch, "arguments": map[string]string{"method": http.MethodGet, "path": "/api/v2/issues/" + public}},
			"result": "step 2, call 1: status 200\nnothing"}))})
	var held int
	if err := w.Db.Pool.QueryRow(ctx, `select count(*) from going_run_steps where run_id = $1::uuid
		and (body ? 'read' or body->'made_from'->'project' ? $2)`,
		strings.TrimPrefix(path, apitest.CommandBarRuns+"/"), apitest.CommandWitnessProject).Scan(&held); err != nil || held != 0 {
		t.Errorf("%d steps of the worker's run keep the read or the source that the worker wrote in the fields only the server writes (%v); want none", held, err)
	}
	if _, said := runTells(t, w, path, true); strings.Contains(said, words) {
		t.Errorf("a worker that wrote %s as a name it mentioned tells alice %s; want %q withheld", unseen, said, words)
	}
}

func TestAnIssueMovedToAProjectItsReaderCannotSeeWithholdsWhatWasReadOfIt(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), testserver.NewCommandWitness(t)
	const title = "Unannounced moon launch"
	staying := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	moving := apitest.CommandWitnessProject + "-50"
	apitest.SeedExec(t, w.Db, "an issue no event names, so that it can move", `insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, $2, 50, $3, '{"kind":"user","id":"alice@d.example"}', 'U00050')`, moving, apitest.CommandWitnessProject, title)
	unseenIssue(t, w)
	planner := plannerOf(w.Server, ctx)
	path, run, work := claimPlanned(t, w, planner, "what is the moon launch", "planner-moved")
	if issue, found, err := work.Issue(ctx, moving); err != nil || !found || issue.Title != title {
		t.Fatalf("control: the planner reads %s as %+v, found %t, %v; want the title %q", moving, issue, found, err, title)
	}
	if err := work.Reply(ctx, title); err != nil {
		t.Fatal(err)
	}
	endPlanned(t, planner, run, agentwire.StateDone)
	if _, said := runTells(t, w, path, true); !strings.Contains(said, title) {
		t.Fatalf("control: before the move the run tells alice %s; want %q", said, title)
	}
	apitest.SeedExec(t, w.Db, "move the issue to MOAT", `with resolved as (delete from issue_resolved where issue_key = $1), state as (delete from user_issue_state where issue_key = $1)
		update issues set key = 'MOAT-50', project_key = 'MOAT', number = 50 where key = $1`, moving)
	apitest.RequireCommandStatus(t, "alice still reads "+staying, apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v2/issues/"+staying, nil, ""), http.StatusOK)
	if _, said := runTells(t, w, path, true); strings.Contains(said, title) {
		t.Errorf("after %s moved to MOAT, which alice cannot see, the run that read it tells her %s; want %q withheld", moving, said, title)
	}
}

func TestAFollowUpRechecksWhatAnEarlierWorkersReadWasMadeFrom(t *testing.T) {
	t.Parallel()
	const title = "Unannounced moon launch"
	for _, lost := range []bool{false, true} {
		t.Run(fmt.Sprintf("alice lost VAULT %t", lost), func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
			private := w.VaultIssue(t)
			apitest.SeedExec(t, w.Db, "title the vault work", `update issues set title = $2 where key = $1`, private, title)
			earlier, _ := workerRead(t, w, "what is the vault work", "It is the "+title, false, func() {}, "/api/v2/issues/"+private)
			if lost {
				w.LeaveVault(t, private)
			}
			c := w.Converse(t, w.Alice)
			c.Last = strings.TrimPrefix(earlier, apitest.CommandBarRuns+"/")
			if given := c.Ask(t, "and who wrote it", "Nothing more is written there.", &apitest.ScriptedDecisions{}); strings.Contains(given, title) == lost {
				t.Errorf("with VAULT lost %t, the follow-up's model was given the answer of a worker that only read %s: %t; want %t. It read:\n%s",
					lost, private, lost, !lost, given)
			}
		})
	}
}

func TestASecondWorkerOfARunKeepsWhatTheFirstOneRead(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), testserver.NewCommandWitness(t)
	const title = "Unannounced moon launch"
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	private := w.VaultIssue(t)
	apitest.SeedExec(t, w.Db, "title the vault work", `update issues set title = $2 where key = $1`, private, title)
	path := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "what is the vault work", Line: "do"})
	id := strings.TrimPrefix(path, apitest.CommandBarRuns+"/")
	client, lease := testserver.E4Lease(t, w.Server, id)
	arguments := apitest.ReadCall(t, "/api/v2/issues/"+private)
	answer, err := client.Call(ctx, agentwire.CallRequest{Run: id, LeaseToken: lease.LeaseToken, Step: 1, Call: 1, Kind: agentwire.KindRoute,
		Tool: agentwire.ToolDispatch, Arguments: arguments})
	if err != nil || !strings.Contains(string(answer.Body), title) {
		t.Fatalf("control: the first worker reads %s as HTTP %d %s, %v; want %q", private, answer.Status, answer.Body, err, title)
	}
	body, err := agentwire.SavedResultBody(agentwire.ToolDispatch, arguments, 1, 1, answer.Status, answer.Body, answer.Cut)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Step(ctx, agentwire.StepRequest{Run: id, LeaseToken: lease.LeaseToken, Step: 1, Kind: agentwire.StepTool, Note: "Read " + private, Body: body}); err != nil {
		t.Fatal(err)
	}
	w.ExpireLease(t, id)
	claim, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "e4-second-worker"})
	if err != nil || claim.Run == nil || claim.Run.ID != id {
		t.Fatalf("the second worker claims %+v, %v; want run %s", claim.Run, err, id)
	}
	var given []int
	for _, step := range claim.Run.History {
		given = append(given, step.Step)
	}
	if !slices.Equal(given, []int{1}) {
		t.Errorf("the second worker's history holds the steps %v; want the first worker's step 1 alone", given)
	}
	if _, err := client.Frames(ctx, agentwire.FramesRequest{Run: id, LeaseToken: claim.Run.LeaseToken,
		Frames: []agentwire.Frame{{Name: "reply", Data: apitest.CommandJSON(t, map[string]string{"text": "It is the " + title})}}}); err != nil {
		t.Fatal(err)
	}
	if err := client.End(ctx, agentwire.EndRequest{Run: id, LeaseToken: claim.Run.LeaseToken, State: agentwire.StateDone}); err != nil {
		t.Fatal(err)
	}
	listed := testserver.ReadGoingConversation(t, w.Alice, id)
	var shown []int
	for _, turn := range listed.Turns {
		for _, step := range turn.Steps {
			shown = append(shown, step.Number)
		}
	}
	if !slices.Equal(shown, []int{1}) {
		t.Errorf("alice's conversation shows the steps %v; want the worker's step 1 alone", shown)
	}
	if _, said := runTells(t, w, path, true); !strings.Contains(said, title) {
		t.Fatalf("control: while alice sees VAULT the run tells her %s; want %q", said, title)
	}
	w.LeaveVault(t, private)
	if _, said := runTells(t, w, path, true); strings.Contains(said, title) {
		t.Errorf("after alice lost VAULT, the run whose first worker read %s tells her %s; want %q withheld", private, said, title)
	}
}

func TestAWorkersReplyIsNotKeptWhenItsRunsReadRecordCannotBeKept(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	private := w.VaultIssue(t)
	path := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "what is the ferry work", Line: "do"})
	id := strings.TrimPrefix(path, apitest.CommandBarRuns+"/")
	client, lease := testserver.E4Lease(t, w.Server, id)
	read := func(step int, key string) {
		t.Helper()
		answer, err := client.Call(ctx, agentwire.CallRequest{Run: id, LeaseToken: lease.LeaseToken, Step: step, Call: 1, Kind: agentwire.KindRoute,
			Tool: agentwire.ToolDispatch, Arguments: apitest.ReadCall(t, "/api/v2/issues/"+key)})
		if err != nil || answer.Status != http.StatusOK {
			t.Fatalf("the worker reads %s as HTTP %d, %v", key, answer.Status, err)
		}
	}
	frame := func(name, field, text string) error {
		_, err := client.Frames(ctx, agentwire.FramesRequest{Run: id, LeaseToken: lease.LeaseToken,
			Frames: []agentwire.Frame{{Name: name, Data: apitest.CommandJSON(t, map[string]string{field: text})}}})
		return err
	}
	read(1, issue)
	if err := frame("call", "label", "Read "+issue); err != nil {
		t.Fatalf("control: a frame after a read whose record is kept: %v", err)
	}
	if kept := testserver.RunCount(t, w, `select count(*) from going_run_steps where run_id = $1::uuid and step = 0`, id); kept != 1 {
		t.Fatalf("control: the run's read record is kept in %d steps, want 1", kept)
	}
	apitest.SeedExec(t, w.Db, "spoil the record of the run's reads", `update going_run_steps set body = '{"made_from":"spoiled"}' where run_id = $1::uuid and step = 0`, id)
	read(2, private)
	const words = "The vault work waits"
	apitest.RequireAgentCode(t, frame("reply", "text", words), apicode.AgentCallFailed.FrameName())
	if shown := testserver.RunCount(t, w, `select count(*) from going_run_events where run_id = $1::uuid and data::text like '%' || $2 || '%'`, id, words); shown != 0 {
		t.Errorf("a reply after a read whose record could not be kept is kept in %d events; want none", shown)
	}
}

func TestAPlanThatNamesAListedProjectByItsNameIsWithheldOnceItsReaderLosesIt(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), testserver.NewCommandWitness(t)
	const name = "Quartz lantern harbour"
	renamed := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	private := w.VaultIssue(t)
	apitest.SeedExec(t, w.Db, "name the vault", `update projects set name = $1 where key = 'VAULT'`, name)
	planner := plannerOf(w.Server, ctx)
	path, run, work := claimPlanned(t, w, planner, "rename the ferry work after the harbour", "planner-named")
	if projects, err := work.Projects(ctx); err != nil || !slices.Contains(projects, "VAULT "+name) {
		t.Fatalf("control: the planner lists the projects %q, %v; want VAULT with its name", projects, err)
	}
	work.propose(t, &agentwire.PlanProposal{Summary: "Rename it for the " + name, Changes: []agentwire.PlanChange{apitest.E4Rename(t, renamed, "Ferry work renamed")}})
	endPlanned(t, planner, run, agentwire.StateWaiting)
	if code, said := runTells(t, w, path, false); code != http.StatusOK || !strings.Contains(said, name) {
		t.Fatalf("control: while alice sees VAULT the plan answers HTTP %d and the run tells %s; want %q", code, said, name)
	}
	w.LeaveVault(t, private)
	if code, said := runTells(t, w, path, false); code != http.StatusOK || strings.Contains(said, name) {
		t.Errorf("after alice lost VAULT the plan that names it as %q answers HTTP %d and the run tells %s; want the plan without %q", name, code, said, name)
	}
}
