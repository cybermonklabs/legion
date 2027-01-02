package issuecmd

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/tools"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
	"github.com/spf13/cobra"
)

const milestoneUnsupported = "This Dispatch server does not support milestones yet, so nothing was saved."

const milestoneActor = `{"kind":"session","id":"ses-1","origin":{"host":"omp","machine":"box","cwd":"/work"}}`

var milestonePlace = dispatchcli.Origin{Host: "omp", Machine: "box", Cwd: "/work", SessionID: "ses-1"}

type milestoneRegistrar struct {
	dispatchcli.Registrar
	root   *cobra.Command
	leaves map[*cobra.Command]dispatchcli.Command
}

func (r *milestoneRegistrar) Root() *cobra.Command { return r.root }

func (r *milestoneRegistrar) Group(name, short string) *cobra.Command {
	group := &cobra.Command{Use: name, Short: short}
	r.root.AddCommand(group)
	return group
}

func (r *milestoneRegistrar) Add(parent, cmd *cobra.Command, leaf dispatchcli.Command) {
	parent.AddCommand(cmd)
	clikit.AddOutputFlags(cmd)
	r.leaves[cmd] = leaf
}

func milestoneTree() *milestoneRegistrar {
	root := &cobra.Command{Use: "dispatch", SilenceErrors: true, SilenceUsage: true}
	root.PersistentFlags().Bool("dry-run", false, "")
	r := &milestoneRegistrar{root: root, leaves: map[*cobra.Command]dispatchcli.Command{}}
	addMilestone(r)
	return r
}

func milestoneLeaf(t *testing.T, args ...string) (*cobra.Command, dispatchcli.Command) {
	t.Helper()
	r := milestoneTree()
	command, _, err := r.root.Find(args)
	if err != nil {
		t.Fatal(err)
	}
	leaf, ok := r.leaves[command]
	if !ok {
		t.Fatalf("dispatch %s is not registered", strings.Join(args, " "))
	}
	return command, leaf
}

func milestoneRun(t *testing.T, x *cmdtest.Exec, args ...string) error {
	t.Helper()
	r := milestoneTree()
	command, _, err := r.root.Find(args)
	if err != nil {
		t.Fatal(err)
	}
	leaf, ok := r.leaves[command]
	if !ok {
		t.Fatalf("dispatch %s is not registered", strings.Join(args, " "))
	}
	if x.Replies == nil {
		x.Replies = map[string][]cmdtest.Reply{}
	}
	command.RunE = func(cmd *cobra.Command, args []string) error {
		x.Cmd = cmd
		return leaf.Run(cmd.Context(), x, args)
	}
	r.root.SetArgs(args)
	err = r.root.ExecuteContext(context.Background())
	milestoneDeclared(t, x)
	return err
}

func milestoneDeclared(t *testing.T, x *cmdtest.Exec) {
	t.Helper()
	declaration, ok := tools.Lookup("dispatch_milestone")
	if !ok {
		t.Fatal("the catalogue holds no dispatch_milestone")
	}
	for _, call := range x.Calls {
		i := slices.IndexFunc(declaration.Steps, func(step tools.Step) bool { return step.Name == call.Name })
		if i < 0 {
			t.Errorf("sent step %q, which dispatch_milestone does not declare", call.Name)
			continue
		}
		route := declaration.Steps[i].Route
		for key := range call.In.Query {
			if !slices.Contains(route.QueryKeys, key) {
				t.Errorf("step %s sent query key %q; it declares %v", call.Name, key, route.QueryKeys)
			}
		}
		if call.In.Body == nil {
			continue
		}
		sent, err := json.Marshal(call.In.Body)
		if err != nil {
			t.Fatal(err)
		}
		var members map[string]json.RawMessage
		if err := json.Unmarshal(sent, &members); err != nil {
			t.Fatalf("step %s sent a body that is no JSON object: %s", call.Name, sent)
		}
		for member := range members {
			if !slices.Contains(route.BodyMembers, member) {
				t.Errorf("step %s sent body member %q; it declares %v", call.Name, member, route.BodyMembers)
			}
		}
	}
}

func milestoneSteps(t *testing.T, x *cmdtest.Exec, want ...string) {
	t.Helper()
	if got := x.Names(); !slices.Equal(got, want) {
		t.Fatalf("steps = %v, want %v", got, want)
	}
}

func milestoneBody(t *testing.T, got any, want string) {
	t.Helper()
	sent, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var a, b any
	if err := json.Unmarshal(sent, &a); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(want), &b); err != nil {
		t.Fatalf("bad want %s: %v", want, err)
	}
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("body = %s, want %s", sent, want)
	}
}

func milestoneUsage(t *testing.T, x *cmdtest.Exec, err error, want string) {
	t.Helper()
	var usage *clikit.CommandError
	if !errors.As(err, &usage) || usage.Exit != 2 || !strings.Contains(usage.Problem.Detail+" "+strings.Join(usage.Problem.Problems, " "), want) {
		t.Errorf("error = %#v, want exit 2 mentioning %q", err, want)
	}
	if len(x.Calls)+len(x.RawCalls)+len(x.Printed)+len(x.WrittenLines) != 0 {
		t.Errorf("refusal produced requests or output: calls %v, printed %+v", x.Names(), x.Printed)
	}
}

func milestoneFailure(t *testing.T, err error, code, detail string) *clikit.CommandError {
	t.Helper()
	var failure *clikit.CommandError
	if !errors.As(err, &failure) || failure.Exit != 1 || failure.Problem.Code != code || !strings.Contains(failure.Problem.Detail, detail) {
		t.Fatalf("error = %#v, want exit 1 with code %s and detail containing %q", err, code, detail)
	}
	return failure
}

func milestonePrinted(t *testing.T, x *cmdtest.Exec) string {
	t.Helper()
	if len(x.Printed) != 1 {
		t.Fatalf("printed %d results, want one: %+v", len(x.Printed), x.Printed)
	}
	return strings.TrimSuffix(x.Printed[0].Text, "\n")
}

func milestoneRow(id, name string, order int, set map[string]any) map[string]any {
	row := map[string]any{
		"id": id, "name": name, "order": order, "tasks": []string{}, "missing_tasks": []string{},
		"done_at": nil, "due_date": nil, "due_date_by": nil, "due_date_set_at": nil,
		"updated_at": "2030-04-01T09:00:00Z", "updated_by": map[string]any{"kind": "session", "id": "ses-1"},
		"issues": []string{}, "issue_details": []any{}, "ask_details": []any{}, "omitted_issues": 0,
		"waits_for":   map[string]any{"milestones": []string{}, "issues": []string{}, "asks": []string{}, "omitted_issues": 0, "omitted_asks": 0},
		"expected_at": nil, "expected_first_at": nil, "expected_set_at": nil, "expected_set_by": nil,
	}
	maps.Copy(row, set)
	return row
}

func milestoneAnswer(change map[string]any, extra map[string]any) map[string]any {
	answer := map[string]any{
		"key": "DSP-1", "title": "Native workspace", "status": "todo",
		"milestones": []any{}, "milestones_change": map[string]any{"first-eval": change},
	}
	maps.Copy(answer, extra)
	return answer
}

func milestoneExec(replies map[string][]cmdtest.Reply) *cmdtest.Exec {
	return &cmdtest.Exec{Place: milestonePlace, Replies: replies}
}

func TestMilestoneListPrintsEachMilestone(t *testing.T) {
	first := milestoneRow("first-eval", "First evaluation", 1, map[string]any{
		"tasks": []string{"evaluate", "review"}, "missing_tasks": []string{"review"},
		"done_at": "2030-04-01T10:00:00Z", "issues": []string{"CROSS-2"}, "omitted_issues": 2,
		"waits_for": map[string]any{
			"milestones": []string{"prototype"}, "issues": []string{"CROSS-3"},
			"asks": []string{"0b5c1d4e-0000-4000-8000-000000000001"}, "omitted_issues": 1, "omitted_asks": 3,
		},
		"expected_at": "2030-04-06T12:00:00Z", "expected_first_at": "2030-04-05T12:00:00Z",
		"expected_set_by": map[string]any{"kind": "session", "id": "ses-1"}, "expected_set_at": "2030-04-02T09:00:00Z",
		"due_date": "2030-04-07", "due_date_by": map[string]any{"kind": "person", "id": "person@example.com"},
		"due_date_set_at": "2030-04-03T08:00:00Z",
	})
	handoff := milestoneRow("handoff", "Evaluation handoff", 2, map[string]any{
		"expected_at": "2030-05-01T00:00:00Z", "expected_first_at": "2030-05-01T00:00:00Z",
		"expected_set_at": "2030-04-20T00:00:00Z",
	})
	ship := milestoneRow("ship", "Ship", 3, map[string]any{"due_date": "2030-06-01"})
	answer := map[string]any{"key": "DSP-1", "title": "Native workspace", "milestones": []any{first, handoff, ship}}
	body, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	x := milestoneExec(map[string][]cmdtest.Reply{"list-milestone": {{Status: 200, Body: body}}})
	if err := milestoneRun(t, x, "milestone", "list", "--issue", "DSP-1"); err != nil {
		t.Fatal(err)
	}
	milestoneSteps(t, x, "list-milestone")
	in := x.Calls[0].In
	if !reflect.DeepEqual(in.Path, map[string]string{"key": "DSP-1"}) || in.Body != nil {
		t.Fatalf("list sent path %v body %v", in.Path, in.Body)
	}
	if want := (url.Values{"include": {"milestones"}, "exclude": {"artifacts"}}); !reflect.DeepEqual(in.Query, want) {
		t.Fatalf("list sent query %v, want %v", in.Query, want)
	}
	want := strings.Join([]string{
		"first-eval First evaluation (order 1) · done at 2030-04-01T10:00:00Z · tasks evaluate, review (left the plan) · issues CROSS-2 · " +
			"2 member issues omitted · waits for milestones prototype · waits for issues CROSS-3 · 1 waiting issues omitted · " +
			"waits for asks 0b5c1d4e-0000-4000-8000-000000000001 · 3 waiting asks omitted · expected delivery 2030-04-06T12:00:00Z · " +
			"first estimate 2030-04-05T12:00:00Z · estimate set by ses-1 at 2030-04-02T09:00:00Z · due 2030-04-07 · " +
			"deadline set by person@example.com at 2030-04-03T08:00:00Z",
		"handoff Evaluation handoff (order 2) · open · expected delivery 2030-05-01T00:00:00Z · estimate set at 2030-04-20T00:00:00Z",
		"ship Ship (order 3) · open · due 2030-06-01",
	}, "\n")
	if text := milestonePrinted(t, x); text != want {
		t.Fatalf("text\n%s\nwant\n%s", text, want)
	}
	if string(x.Printed[0].Body) != string(body) {
		t.Fatalf("printed body %s, want the server's bytes", x.Printed[0].Body)
	}
}

func TestMilestoneListOfNoMilestones(t *testing.T) {
	x := milestoneExec(map[string][]cmdtest.Reply{"list-milestone": {cmdtest.JSON(map[string]any{"key": "DSP-1", "milestones": []any{}})}})
	if err := milestoneRun(t, x, "milestone", "list", "--issue", "DSP-1"); err != nil {
		t.Fatal(err)
	}
	if text := milestonePrinted(t, x); text != "No milestones" {
		t.Fatalf("text %q, want No milestones", text)
	}
}

func TestMilestoneListOnAServerWithoutMilestones(t *testing.T) {
	invalid := &dispatchclient.Error{Problem: dispatchwire.Problem{Code: "INVALID_QUERY", Status: 400, Detail: `include takes blocks, comment_count; "milestones" is none of them`}, Sent: true}
	x := milestoneExec(map[string][]cmdtest.Reply{"list-milestone": {{Err: invalid}}})
	err := milestoneRun(t, x, "milestone", "list", "--issue", "DSP-1")
	failure := milestoneFailure(t, err, "MILESTONES_UNSUPPORTED", milestoneUnsupported)
	if strings.Contains(failure.Problem.Detail, "comment_count") {
		t.Fatalf("detail %q prints the server's query choices", failure.Problem.Detail)
	}
	milestoneSteps(t, x, "list-milestone")
	if len(x.Printed) != 0 {
		t.Fatalf("printed %+v", x.Printed)
	}
	missing := &dispatchclient.Error{Problem: dispatchwire.Problem{Code: "ISSUE_NOT_FOUND", Status: 404, Detail: "no issue DSP-1"}, Sent: true}
	x = milestoneExec(map[string][]cmdtest.Reply{"list-milestone": {{Err: missing}}})
	if err := milestoneRun(t, x, "milestone", "list", "--issue", "DSP-1"); !errors.Is(err, missing) {
		t.Fatalf("error %v, want the server's refusal unchanged", err)
	}
}

func TestMilestoneWritesSendOneChange(t *testing.T) {
	base := func(set map[string]any) map[string]any { return milestoneRow("first-eval", "First evaluation", 0, set) }
	for _, tc := range []struct {
		name   string
		args   []string
		change string
		answer map[string]any
		want   string
	}{
		{"set creates", []string{"set", "first-eval", "--name", "First evaluation"}, `{"name":"First evaluation"}`,
			base(map[string]any{"created": true}), "Created first-eval First evaluation (order 0) · open"},
		{"set updates", []string{"set", "first-eval", "--name", "First evaluation"}, `{"name":"First evaluation"}`,
			base(map[string]any{"created": false}), "Updated first-eval First evaluation (order 0) · open"},
		{"close", []string{"close", "first-eval"}, `{"done":true}`,
			base(map[string]any{"done_at": "2030-04-01T10:00:00Z"}), "first-eval First evaluation (order 0) · done at 2030-04-01T10:00:00Z"},
		{"reopen", []string{"reopen", "first-eval"}, `{"done":false}`,
			base(nil), "first-eval First evaluation (order 0) · open"},
		{"update due date", []string{"update", "first-eval", "--due-date", "2030-04-05"}, `{"due_date":"2030-04-05"}`,
			base(map[string]any{"due_date": "2030-04-05", "due_date_by": map[string]any{"kind": "session", "id": "ses-1"}, "due_date_set_at": "2030-04-02T09:00:00Z"}),
			"first-eval First evaluation (order 0) · open · due 2030-04-05 · deadline set by ses-1 at 2030-04-02T09:00:00Z"},
		{"update clears the due date", []string{"update", "first-eval", "--clear-due-date"}, `{"due_date":null}`,
			base(nil), "first-eval First evaluation (order 0) · open"},
		{"delete", []string{"delete", "first-eval"}, `null`,
			base(nil), "Removed first-eval First evaluation (order 0) · open"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := milestoneExec(map[string][]cmdtest.Reply{"update-milestone": {cmdtest.JSON(milestoneAnswer(tc.answer, nil))}})
			args := append([]string{"milestone"}, tc.args...)
			if err := milestoneRun(t, x, append(args, "--issue", "DSP-1")...); err != nil {
				t.Fatal(err)
			}
			milestoneSteps(t, x, "update-milestone")
			in := x.Calls[0].In
			if !reflect.DeepEqual(in.Path, map[string]string{"key": "DSP-1"}) || len(in.Query) != 0 {
				t.Fatalf("write sent path %v query %v", in.Path, in.Query)
			}
			milestoneBody(t, in.Body, `{"actor":`+milestoneActor+`,"milestones":{"first-eval":`+tc.change+`}}`)
			if text := milestonePrinted(t, x); text != tc.want {
				t.Fatalf("text %q\nwant %q", text, tc.want)
			}
			if x.Printed[0].Kind != clikit.Resource {
				t.Fatalf("printed kind %q", x.Printed[0].Kind)
			}
		})
	}
}

func TestMilestoneSetSendsEachField(t *testing.T) {
	for _, tc := range []struct {
		name   string
		flags  []string
		change string
	}{
		{"every field", []string{
			"--name", "First evaluation", "--order", "3", "--task", "evaluate", "--task", "review", "--issue-member", "CROSS-2",
			"--wait-for-milestone", "prototype", "--wait-for-issue", "CROSS-3", "--wait-for-ask", "ask-1", "--expected-at", "2030-04-05T12:00:00Z",
		}, `{"name":"First evaluation","order":3,"tasks":["evaluate","review"],"issues":["CROSS-2"],` +
			`"waits_for":{"milestones":["prototype"],"issues":["CROSS-3"],"asks":["ask-1"]},"expected_at":"2030-04-05T12:00:00Z"}`},
		{"every clear", []string{"--clear-tasks", "--clear-issues", "--clear-waits", "--clear-expected"},
			`{"tasks":[],"issues":[],"waits_for":{"milestones":[],"issues":[],"asks":[]},"expected_at":null}`},
		{"one wait keeps none of the others", []string{"--wait-for-issue", "CROSS-3"},
			`{"waits_for":{"milestones":[],"issues":["CROSS-3"],"asks":[]}}`},
		{"order zero", []string{"--order", "0"}, `{"order":0}`},
		{"an empty task", []string{"--task", ""}, `{"tasks":[""]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := milestoneExec(map[string][]cmdtest.Reply{"update-milestone": {cmdtest.JSON(milestoneAnswer(milestoneRow("first-eval", "First evaluation", 3, nil), nil))}})
			args := append([]string{"milestone", "set", "first-eval", "--issue", "DSP-1"}, tc.flags...)
			if err := milestoneRun(t, x, args...); err != nil {
				t.Fatal(err)
			}
			milestoneSteps(t, x, "update-milestone")
			milestoneBody(t, x.Calls[0].In.Body, `{"actor":`+milestoneActor+`,"milestones":{"first-eval":`+tc.change+`}}`)
		})
	}
}

func TestMilestoneSetPrintsWhatItDropped(t *testing.T) {
	change := milestoneRow("first-eval", "First evaluation", 0, map[string]any{
		"created": false, "tasks": []string{"evaluate"}, "dropped_tasks": []string{"review", "publish"}, "dropped_issues": []string{"CROSS-9"},
	})
	x := milestoneExec(map[string][]cmdtest.Reply{"update-milestone": {cmdtest.JSON(milestoneAnswer(change, nil))}})
	if err := milestoneRun(t, x, "milestone", "set", "first-eval", "--issue", "DSP-1", "--task", "evaluate"); err != nil {
		t.Fatal(err)
	}
	want := "Updated first-eval First evaluation (order 0) · open · tasks evaluate · dropped: review, publish · dropped issues: CROSS-9"
	if text := milestonePrinted(t, x); text != want {
		t.Fatalf("text %q\nwant %q", text, want)
	}
}

func TestMilestoneWriteAddsTheRecipientsLine(t *testing.T) {
	answer := milestoneAnswer(milestoneRow("first-eval", "First evaluation", 0, nil), map[string]any{
		"write_recipients": map[string]any{"known": true, "event_ids": []int{3}, "items": []any{}},
	})
	body, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	x := milestoneExec(map[string][]cmdtest.Reply{"update-milestone": {{Status: 200, Body: body}}})
	if err := milestoneRun(t, x, "milestone", "delete", "first-eval", "--issue", "DSP-1"); err != nil {
		t.Fatal(err)
	}
	want := "Removed first-eval First evaluation (order 0) · open\nRecipients: nobody."
	if text := milestonePrinted(t, x); text != want {
		t.Fatalf("text %q\nwant %q", text, want)
	}
	if string(x.Printed[0].Body) != string(body) {
		t.Fatalf("printed body %s, want the server's bytes", x.Printed[0].Body)
	}
}

func TestMilestoneWriteOnAServerWithoutMilestones(t *testing.T) {
	ordinary := map[string]any{"key": "DSP-1", "title": "Native workspace", "status": "todo", "labels": []string{}}
	for _, args := range [][]string{
		{"set", "first-eval", "--name", "First evaluation"},
		{"close", "first-eval"},
		{"reopen", "first-eval"},
		{"update", "first-eval", "--due-date", "2030-04-05"},
		{"delete", "first-eval"},
	} {
		t.Run(args[0], func(t *testing.T) {
			x := milestoneExec(map[string][]cmdtest.Reply{"update-milestone": {cmdtest.JSON(ordinary)}})
			err := milestoneRun(t, x, append(append([]string{"milestone"}, args...), "--issue", "DSP-1")...)
			failure := milestoneFailure(t, err, "MILESTONES_UNSUPPORTED", milestoneUnsupported)
			if failure.Problem.Applied != clikit.AppliedNo {
				t.Fatalf("applied %q, want no: the old server saved nothing", failure.Problem.Applied)
			}
			milestoneSteps(t, x, "update-milestone")
			if len(x.Printed)+len(x.WrittenLines) != 0 {
				t.Fatalf("printed %+v", x.Printed)
			}
		})
	}
}

func TestMilestoneWriteAnswerWithoutTheMilestone(t *testing.T) {
	answer := map[string]any{"key": "DSP-1", "milestones": []any{}, "milestones_change": map[string]any{}}
	x := milestoneExec(map[string][]cmdtest.Reply{"update-milestone": {cmdtest.JSON(answer)}})
	err := milestoneRun(t, x, "milestone", "close", "first-eval", "--issue", "DSP-1")
	failure := milestoneFailure(t, err, "DISPATCH_ANSWER_LOST", "dispatch milestone list --issue DSP-1")
	if failure.Problem.Applied != clikit.AppliedAnswerLost {
		t.Fatalf("applied %q, want answer_lost", failure.Problem.Applied)
	}
	if len(x.Printed) != 0 {
		t.Fatalf("printed %+v", x.Printed)
	}
}

func TestMilestoneWritePassesARefusalOn(t *testing.T) {
	refusal := &dispatchclient.Error{Problem: dispatchwire.Problem{Code: "MILESTONE_INPUT", Status: 400, Detail: `no milestone "first-eva". Existing milestone IDs: first-eval`}, Outcome: dispatchclient.NotApplied, Sent: true}
	x := milestoneExec(map[string][]cmdtest.Reply{"update-milestone": {{Err: refusal}}})
	err := milestoneRun(t, x, "milestone", "set", "first-eva", "--issue", "DSP-1", "--order", "3")
	if !errors.Is(err, refusal) {
		t.Fatalf("error %v, want the server's refusal unchanged", err)
	}
	if len(x.Printed)+len(x.WrittenLines) != 0 {
		t.Fatalf("printed %+v after a refusal", x.Printed)
	}
}

func TestMilestoneResolvesAnExternalIssue(t *testing.T) {
	x := milestoneExec(map[string][]cmdtest.Reply{
		"resolve-issue":    {cmdtest.JSON(map[string]any{"items": []map[string]string{{"key": "DSP-5"}}, "total": 1})},
		"update-milestone": {cmdtest.JSON(milestoneAnswer(milestoneRow("first-eval", "First evaluation", 0, nil), nil))},
	})
	if err := milestoneRun(t, x, "milestone", "reopen", "first-eval", "--issue", " Acme/App.git#5 "); err != nil {
		t.Fatal(err)
	}
	milestoneSteps(t, x, "resolve-issue", "update-milestone")
	if got := x.Calls[0].In.Query; !reflect.DeepEqual(got, url.Values{"ref": {"acme/app#5"}}) {
		t.Fatalf("resolve query %v, want ref=acme/app#5", got)
	}
	if got := x.Calls[1].In.Path["key"]; got != "DSP-5" {
		t.Fatalf("write of %q, want DSP-5", got)
	}
}

func TestMilestoneIssueFromLegionIssue(t *testing.T) {
	listed := func() cmdtest.Reply { return cmdtest.JSON(map[string]any{"key": "DSP-7", "milestones": []any{}}) }
	for _, tc := range []struct {
		name    string
		env     string
		repo    string
		flag    []string
		steps   []string
		ref     string
		key     string
		refusal string
	}{
		{name: "a native key", env: "DSP-7", steps: []string{"list-milestone"}, key: "DSP-7"},
		{name: "a reference", env: "acme/app#41", steps: []string{"resolve-issue", "list-milestone"}, ref: "acme/app#41", key: "DSP-7"},
		{name: "a bare number in a repository", env: "41", repo: "acme/app", steps: []string{"resolve-issue", "list-milestone"}, ref: "acme/app#41", key: "DSP-7"},
		{name: "the flag wins", env: "DSP-9", flag: []string{"--issue", "DSP-7"}, steps: []string{"list-milestone"}, key: "DSP-7"},
		{name: "no issue", refusal: "issue is required; supply issue or set LEGION_ISSUE"},
		{name: "no form", env: "seven", refusal: "LEGION_ISSUE must be a native issue key (e.g. LEGION-3), an external owner/repo#n reference, or a bare positive issue number"},
		{name: "a bare number outside a repository", env: "41", refusal: "issue is required; LEGION_ISSUE needs a GitHub repository in cwd"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := milestoneExec(map[string][]cmdtest.Reply{
				"resolve-issue":  {cmdtest.JSON(map[string]any{"items": []map[string]string{{"key": "DSP-7"}}, "total": 1})},
				"list-milestone": {listed()},
			})
			x.Env = map[string]string{"LEGION_ISSUE": tc.env}
			x.Repo = tc.repo
			err := milestoneRun(t, x, append([]string{"milestone", "list"}, tc.flag...)...)
			if tc.refusal != "" {
				milestoneUsage(t, x, err, tc.refusal)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			milestoneSteps(t, x, tc.steps...)
			if tc.ref != "" {
				if got := x.Calls[0].In.Query.Get("ref"); got != tc.ref {
					t.Fatalf("resolved %q, want %q", got, tc.ref)
				}
			}
			if got := x.Calls[len(x.Calls)-1].In.Path["key"]; got != tc.key {
				t.Fatalf("read %q, want %q", got, tc.key)
			}
		})
	}
}

func TestMilestoneUsageRefusals(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"list", "first-eval", "--issue", "DSP-1"}, "dispatch milestone list takes no operand"},
		{[]string{"set", "--issue", "DSP-1", "--name", "X"}, "dispatch milestone set takes one operand, ID"},
		{[]string{"set", "a", "b", "--issue", "DSP-1", "--name", "X"}, "dispatch milestone set takes one operand, ID"},
		{[]string{"set", " ", "--issue", "DSP-1", "--name", "X"}, "dispatch milestone set takes one operand, ID"},
		{[]string{"close", "--issue", "DSP-1"}, "dispatch milestone close takes one operand, ID"},
		{[]string{"reopen", "--issue", "DSP-1"}, "dispatch milestone reopen takes one operand, ID"},
		{[]string{"delete", "--issue", "DSP-1"}, "dispatch milestone delete takes one operand, ID"},
		{[]string{"update", "--issue", "DSP-1", "--due-date", "2030-04-05"}, "dispatch milestone update takes one operand, ID"},
		{[]string{"set", "first-eval", "--issue", "DSP-1"}, "Give a field to change. Run dispatch milestone set --help for the set flags."},
		{[]string{"set", "first-eval", "--issue", "DSP-1", "--clear-waits=false", "--clear-expected=false"}, "Give a field to change."},
		{[]string{"set", "first-eval", "--issue", "DSP-1", "--clear-waits", "--wait-for-milestone", "prototype"},
			"Use --clear-waits on its own or give the waits to keep with --wait-for-milestone, --wait-for-issue or --wait-for-ask."},
		{[]string{"set", "first-eval", "--issue", "DSP-1", "--expected-at", "2030-04-05T12:00:00Z", "--clear-expected"}, "Use --expected-at or --clear-expected, one at a time."},
		{[]string{"set", "first-eval", "--issue", "DSP-1", "--task", "a", "--clear-tasks"}, "Use --task or --clear-tasks, one at a time."},
		{[]string{"set", "first-eval", "--issue", "DSP-1", "--issue-member", "CROSS-2", "--clear-issues"}, "Use --issue-member or --clear-issues, one at a time."},
		{[]string{"set", "first-eval", "--issue", "DSP-1", "--issue-member", ""}, "--issue-member needs a value that is not empty"},
		{[]string{"set", "first-eval", "--issue", "DSP-1", "--wait-for-milestone", ""}, "--wait-for-milestone needs a value that is not empty"},
		{[]string{"set", "first-eval", "--issue", "DSP-1", "--wait-for-issue", ""}, "--wait-for-issue needs a value that is not empty"},
		{[]string{"set", "first-eval", "--issue", "DSP-1", "--wait-for-ask", ""}, "--wait-for-ask needs a value that is not empty"},
		{[]string{"update", "first-eval", "--issue", "DSP-1"}, "dispatch milestone update needs --due-date DAY, or --clear-due-date to clear the deadline"},
		{[]string{"update", "first-eval", "--issue", "DSP-1", "--clear-due-date=false"}, "dispatch milestone update needs --due-date DAY"},
		{[]string{"update", "first-eval", "--issue", "DSP-1", "--due-date", "2030-04-05", "--clear-due-date"}, "Use --due-date or --clear-due-date, one at a time."},
		{[]string{"update", "first-eval", "--issue", "DSP-1", "--due-date", ""}, "--due-date needs a day as YYYY-MM-DD; use --clear-due-date to clear the deadline"},
		{[]string{"close", "first-eval", "--issue", " "}, "--issue needs the issue's key or owner/repo#n"},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			x := milestoneExec(nil)
			err := milestoneRun(t, x, append([]string{"milestone"}, tc.args...)...)
			milestoneUsage(t, x, err, tc.want)
		})
	}
}

func TestMilestoneDryRunPrintsTheParsedInput(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"list"}, `{"issue":"DSP-1"}`},
		{[]string{"set", "first-eval", "--name", "First evaluation", "--clear-expected"}, `{"issue":"DSP-1","milestones":{"first-eval":{"name":"First evaluation","expected_at":null}}}`},
		{[]string{"close", "first-eval"}, `{"issue":"DSP-1","milestones":{"first-eval":{"done":true}}}`},
		{[]string{"reopen", "first-eval"}, `{"issue":"DSP-1","milestones":{"first-eval":{"done":false}}}`},
		{[]string{"update", "first-eval", "--clear-due-date"}, `{"issue":"DSP-1","milestones":{"first-eval":{"due_date":null}}}`},
		{[]string{"delete", "first-eval"}, `{"issue":"DSP-1","milestones":{"first-eval":null}}`},
	} {
		t.Run(tc.args[0], func(t *testing.T) {
			x := milestoneExec(nil)
			x.Dry = true
			if err := milestoneRun(t, x, append(append([]string{"milestone"}, tc.args...), "--issue", "DSP-1")...); err != nil {
				t.Fatal(err)
			}
			milestoneSteps(t, x)
			if len(x.Printed) != 1 {
				t.Fatalf("dry run printed %+v", x.Printed)
			}
			var parsed any
			if err := json.Unmarshal([]byte(x.Printed[0].Text), &parsed); err != nil {
				t.Fatalf("dry run text %q is no JSON", x.Printed[0].Text)
			}
			milestoneBody(t, parsed, tc.want)
		})
	}
}

func TestMilestoneLeavesUseTheMilestoneTool(t *testing.T) {
	for _, tc := range []struct {
		verb   string
		use    string
		writes bool
		flags  []string
	}{
		{"list", "list", false, []string{"issue"}},
		{"set", "set ID", true, []string{"issue", "name", "order", "task", "clear-tasks", "issue-member", "clear-issues",
			"wait-for-milestone", "wait-for-issue", "wait-for-ask", "clear-waits", "expected-at", "clear-expected"}},
		{"close", "close ID", true, []string{"issue"}},
		{"reopen", "reopen ID", true, []string{"issue"}},
		{"update", "update ID", true, []string{"issue", "due-date", "clear-due-date"}},
		{"delete", "delete ID", true, []string{"issue"}},
	} {
		command, leaf := milestoneLeaf(t, "milestone", tc.verb)
		if leaf.Tool != "dispatch_milestone" || leaf.Run == nil {
			t.Errorf("milestone %s registers tool %q", tc.verb, leaf.Tool)
		}
		if command.Use != tc.use || leaf.Declaration.Marks.Writes != tc.writes {
			t.Errorf("milestone %s: use %q writes %t, want %q and %t", tc.verb, command.Use, leaf.Declaration.Marks.Writes, tc.use, tc.writes)
		}
		for _, name := range tc.flags {
			if command.Flags().Lookup(name) == nil {
				t.Errorf("milestone %s has no --%s", tc.verb, name)
			}
		}
		for _, retired := range []string{"id", "action", "issue-file", "name-file", "expected-at-file", "due-date-file", "id-file"} {
			if command.Flags().Lookup(retired) != nil {
				t.Errorf("milestone %s keeps the retired --%s", tc.verb, retired)
			}
		}
	}
}

func TestMilestoneLeavesBuildInTheProgram(t *testing.T) {
	program := dispatchcli.NewProgram(func(string) string { return "" }, dispatchcli.Stdio{}, tools.All(), addMilestone)
	for _, verb := range []string{"list", "set", "close", "reopen", "update", "delete"} {
		command, _, err := program.Root.Find([]string{"milestone", verb})
		if err != nil || command.Name() != verb || command.Parent().Name() != "milestone" {
			t.Errorf("the program has no dispatch milestone %s: %v", verb, err)
		}
	}
	if err := program.Check(); err != nil && strings.Contains(err.Error(), "milestone") {
		t.Errorf("the milestone declarations do not check: %v", err)
	}
}
