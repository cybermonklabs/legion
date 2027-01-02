package resultcmd_test

import (
	"errors"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

const actorJSON = `{"kind":"session","id":"sess-1","origin":{"host":"claude","machine":"box-1","cwd":"/work/repo"}}`

const bodyNote = "The pull request body holds no result line: its one `Checks:` line names `dispatch result list --issue DSP-42` and the head, and the role that owns the body writes it at its handoff."

func wantJSON(t *testing.T, x *cmdtest.Exec, i int, want string) {
	t.Helper()
	if got := string(body(t, x.Calls[i].In.Body)); got != want {
		t.Fatalf("step %s body\n got %s\nwant %s", x.Calls[i].Name, got, want)
	}
}

func wantFailure(t *testing.T, err error, code, detail string) {
	t.Helper()
	var failure *clikit.CommandError
	if !errors.As(err, &failure) || failure.Exit != clikit.Failed || failure.Problem.Code != code || failure.Problem.Detail != detail {
		t.Fatalf("Run() = %#v, want exit 1 with %s: %q", err, code, detail)
	}
}

func TestRecordSendsTheRunsResultAndPrintsItsLineAndRecipients(t *testing.T) {
	t.Parallel()
	answer := `{"line":"- k1: pass at 1111111 (step/s-1)","result":{"id":"res-1","issue_key":"DSP-42","check_issue_key":"DSP-40","check_block_id":"k1","role":"implementer","commit_sha":"` + commitA + `","verdict":"pass","session":"sess-1","actor":{"kind":"session","id":"sess-1"}},"write_recipients":{"known":true,"items":[{"kind":"role","id":"reviewer","state":"routed","session_id":"sess-9"}],"event_ids":[7]}}`
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"create-result": {reply(t, answer)}}}
	err := run(t, "result record", x, "--issue", "DSP-42", "--check", "k1", "--verdict", "pass", "--commit", commitA,
		"--negative-control", "the test failed before the fix", "--observed", "ok 3 tests", "--surface", "dispatch result list",
		"--run", "go test ./...", "--failed", "0", "--skipped", "0", "--excluded", "0", "--request-id", "step/s-1",
		"--screenshot", "dispatch://DSP-42/artifact/shot-png", "--ran")
	if err != nil {
		t.Fatalf("Run() = %v", err)
	}
	wantSteps(t, x, "create-result")
	if !reflect.DeepEqual(x.Calls[0].In.Path, map[string]string{"key": "DSP-42"}) {
		t.Fatalf("path %v", x.Calls[0].In.Path)
	}
	wantJSON(t, x, 0, `{"actor":`+actorJSON+`,"check":"k1","commit":"`+commitA+`","screenshots":["dispatch://DSP-42/artifact/shot-png"],"verdict":"pass","surface":"dispatch result list","run":"go test ./...","observed":"ok 3 tests","negative_control":"the test failed before the fix","failed":0,"skipped":0,"excluded":0,"request_id":"step/s-1","ran":true}`)
	want := "Recorded pass for check k1 of DSP-40 at " + commitA + ", as implementer. Result res-1.\n\nResult line:\n- k1: pass at 1111111 (step/s-1)\n\n" + bodyNote + "\nRecipients: role:reviewer (holder session:sess-9, routed).\n"
	if got := printed(x); got != want {
		t.Fatalf("stdout\n got %q\nwant %q", got, want)
	}
	if string(x.Printed[0].Body) != answer {
		t.Fatalf("printed body %s, want the server's answer", x.Printed[0].Body)
	}
	if len(x.Warnings) != 0 {
		t.Fatalf("warnings %q", x.Warnings)
	}
}

func TestRecordSendsOnlyTheMembersGiven(t *testing.T) {
	t.Parallel()
	answer := `{"line":"L","result":{"id":"res-2","issue_key":"DSP-42","check_issue_key":"DSP-42","check_block_id":"k2","role":"","commit_sha":"` + commitA + `","verdict":"fail","session":"sess-1","actor":{"kind":"session","id":"sess-1"}},"role_notice":"The daemon has not listed the session."}`
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"create-result": {reply(t, answer)}}}
	if err := run(t, "result record", x, "--issue", "DSP-42", "--check", "k2", "--verdict", "fail", "--commit", commitA, "--ran=false"); err != nil {
		t.Fatalf("Run() = %v", err)
	}
	wantJSON(t, x, 0, `{"actor":`+actorJSON+`,"check":"k2","commit":"`+commitA+`","verdict":"fail","ran":false}`)
	want := "Recorded fail for check k2 of DSP-42 at " + commitA + ", as session sess-1, with no role of DSP-42. Result res-2.\n\nThe daemon has not listed the session.\n\nResult line:\nL\n\n" + bodyNote + "\n"
	if got := printed(x); got != want {
		t.Fatalf("stdout\n got %q\nwant %q", got, want)
	}
}

func TestRecordNamesAPersonWithNoRoleAndEscapesWhatItPrints(t *testing.T) {
	t.Parallel()
	answer := `{"line":"::warning ok\u001b[0m","result":{"id":"res-3","issue_key":"DSP-42","check_issue_key":"DSP-42","check_block_id":"k\u200b3","role":"","commit_sha":"` + commitA + `","verdict":"pass","session":"","actor":{"kind":"user","id":"ann@example.com","act":{"session":"s-7"}}}}`
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"create-result": {reply(t, answer)}}}
	if err := run(t, "result record", x, "--issue", "DSP-42", "--check", "k3", "--verdict", "pass", "--commit", commitA, "--negative-control", "nc"); err != nil {
		t.Fatalf("Run() = %v", err)
	}
	want := "Recorded pass for check k\\u200b3 of DSP-42 at " + commitA + ", as user ann@example.com, acting through session s-7, with no role of DSP-42. Result res-3.\n\nResult line:\n\\x3a:warning ok\\x1b[0m\n\n" + bodyNote + "\n"
	if got := printed(x); got != want {
		t.Fatalf("stdout\n got %q\nwant %q", got, want)
	}
}

func TestRecordWarnsThatItDoesNotSendRole(t *testing.T) {
	t.Parallel()
	answer := `{"line":"L","result":{"id":"res-4","issue_key":"DSP-42","check_issue_key":"DSP-42","check_block_id":"k4","role":"reviewer","commit_sha":"` + commitA + `","verdict":"fail","session":"sess-1","actor":{"kind":"session","id":"sess-1"}}}`
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"create-result": {reply(t, answer)}}}
	if err := run(t, "result record", x, "--issue", "DSP-42", "--check", "k4", "--verdict", "fail", "--commit", commitA, "--role", "reviewer"); err != nil {
		t.Fatalf("Run() = %v", err)
	}
	wantJSON(t, x, 0, `{"actor":`+actorJSON+`,"check":"k4","commit":"`+commitA+`","verdict":"fail"}`)
	want := []string{"dispatch: warning: the command did not send --role. Dispatch records the role that this session holds on DSP-42. Record results without --role."}
	if !reflect.DeepEqual(x.Warnings, want) {
		t.Fatalf("warnings %q, want %q", x.Warnings, want)
	}
}

func TestRecordCarriesAPassAndChecksTheCarryLanded(t *testing.T) {
	t.Parallel()
	args := []string{"--issue", "DSP-42", "--check", "k1", "--commit", commitA, "--carried-from", commitB, "--reason", "The diff since touches only docs"}
	carried := `{"line":"L","result":{"id":"res-5","issue_key":"DSP-42","check_issue_key":"DSP-42","check_block_id":"k1","role":"implementer","commit_sha":"` + commitA + `","carried_from":"` + commitB + `","verdict":"pass","session":"sess-1","actor":{"kind":"session","id":"sess-1"}}}`
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"create-result-carry": {reply(t, carried)}}}
	if err := run(t, "result record", x, args...); err != nil {
		t.Fatalf("Run() = %v", err)
	}
	wantSteps(t, x, "create-result-carry")
	wantJSON(t, x, 0, `{"actor":`+actorJSON+`,"check":"k1","commit":"`+commitA+`","carried_from":"`+commitB+`","reason":"The diff since touches only docs"}`)
	if got, want := printed(x), "Recorded pass for check k1 of DSP-42 at "+commitA+", as implementer. Result res-5.\n\nResult line:\nL\n\n"+bodyNote+"\n"; got != want {
		t.Fatalf("stdout\n got %q\nwant %q", got, want)
	}
	unconfirmed := "Dispatch did not confirm the requested carry. Read the results with `dispatch result list --issue DSP-42` before retrying."
	for name, r := range map[string]cmdtest.Reply{
		"a stored result of no carry":  reply(t, strings.Replace(carried, `"carried_from":"`+commitB+`",`, "", 1)),
		"an answer lost after landing": refused("", "the connection closed", 0, dispatchclient.AnswerLost),
	} {
		x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"create-result-carry": {r}}}
		err := run(t, "result record", x, args...)
		wantFailure(t, err, "", unconfirmed)
		if len(x.Printed) != 0 || len(x.Calls) != 1 {
			t.Fatalf("%s: stdout %q, steps %v", name, printed(x), x.Names())
		}
	}
}

func TestRecordSaysToRunAgainWhenTheCheckMovedTwice(t *testing.T) {
	t.Parallel()
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"create-result": {refused("CHECK_CONTENDED", "the check was reworded at each attempt.", 409, dispatchclient.NotApplied)}}}
	err := run(t, "result record", x, "--issue", "DSP-42", "--check", "k1", "--verdict", "fail", "--commit", commitA)
	var failed *dispatchclient.Error
	if !errors.As(err, &failed) || failed.Problem.Code != "CHECK_CONTENDED" ||
		failed.Problem.Detail != "the check was reworded at each attempt. The check moved twice while this result was being written, and nothing was recorded: run the same dispatch result command again" {
		t.Fatalf("Run() = %#v", err)
	}
	other := refused("CHECK_AMBIGUOUS", "k1 names two checks", 409, dispatchclient.NotApplied)
	x = &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"create-result": {other}}}
	err = run(t, "result record", x, "--issue", "DSP-42", "--check", "k1", "--verdict", "fail", "--commit", commitA)
	if !errors.As(err, &failed) || failed.Problem.Detail != "k1 names two checks" || len(x.Printed) != 0 {
		t.Fatalf("Run() = %#v; want the server's refusal unchanged", err)
	}
}

func TestRecordResolvesAnExternalIssueReferenceFirst(t *testing.T) {
	t.Parallel()
	answer := `{"line":"L","result":{"id":"res-6","issue_key":"DSP-9","check_issue_key":"DSP-9","check_block_id":"k1","role":"implementer","commit_sha":"` + commitA + `","verdict":"fail","session":"sess-1","actor":{"kind":"session","id":"sess-1"}}}`
	args := []string{"--issue", "acme/site#12", "--check", "k1", "--verdict", "fail", "--commit", commitA}
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"resolve-issue": {reply(t, `{"items":[{"key":"DSP-9"}]}`)}, "create-result": {reply(t, answer)}}}
	if err := run(t, "result record", x, args...); err != nil {
		t.Fatalf("Run() = %v", err)
	}
	wantSteps(t, x, "resolve-issue", "create-result")
	if !reflect.DeepEqual(x.Calls[0].In.Query, url.Values{"ref": {"acme/site#12"}}) || !reflect.DeepEqual(x.Calls[1].In.Path, map[string]string{"key": "DSP-9"}) {
		t.Fatalf("resolve query %v, record path %v", x.Calls[0].In.Query, x.Calls[1].In.Path)
	}
	for _, row := range []struct{ page, code, detail string }{
		{`{"items":[]}`, "ISSUE_NOT_FOUND", "no Dispatch issue is linked to acme/site#12"},
		{`{"items":[{"key":"DSP-9"},{"key":"DSP-3"}]}`, "AMBIGUOUS_ISSUE_REF", `external issue reference "acme/site#12" is linked to multiple Dispatch issues: DSP-3, DSP-9`},
	} {
		x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"resolve-issue": {reply(t, row.page)}}}
		err := run(t, "result record", x, args...)
		var failure *clikit.CommandError
		if !errors.As(err, &failure) || failure.Exit != clikit.Failed || failure.Problem.Code != row.code || failure.Problem.Detail != row.detail {
			t.Fatalf("Run() = %#v, want %s: %s", err, row.code, row.detail)
		}
		wantSteps(t, x, "resolve-issue")
	}
}

func TestRecordRefusesAWrongShapeWithExit2BeforeAnyStep(t *testing.T) {
	t.Parallel()
	base := []string{"--issue", "DSP-42", "--check", "k1", "--commit", commitA}
	carry := append(append([]string{}, base...), "--carried-from", commitB)
	retract := "Pass retract with the id of a result recorded before, and reason with why that result is wrong, to retract it."
	for _, row := range []struct {
		name string
		args []string
		want string
	}{
		{"no commit", []string{"--issue", "DSP-42", "--check", "k1", "--verdict", "pass"}, "recording a result needs commit. " + retract},
		{"no issue and no check", []string{"--verdict", "pass", "--commit", commitA}, "recording a result needs issue, check. " + retract},
		{"could not run", append(append([]string{}, base...), "--verdict", "could_not_run"), "verdict could_not_run goes with project alone: a role's result of a check of a Verification document is pass or fail."},
		{"a pass that did not run", append(append([]string{}, base...), "--verdict", "pass", "--ran=false"), "ran false records an attempt that did not run, which proves nothing: its verdict is fail."},
		{"a reason with no carry", append(append([]string{}, base...), "--verdict", "pass", "--reason", "why"), "Use --reason with --retract or --carried-from. Otherwise omit --reason."},
		{"a carry with a verdict and a run", append(append([]string{}, carry...), "--verdict", "pass", "--run", "go test", "--reason", "only comments changed"), "--carried-from cannot be used with --verdict, --run."},
		{"a carry with no reason", carry, "--carried-from needs --reason. One nonblank line of at most 300 characters."},
		{"a carry with a reason of two lines", append(append([]string{}, carry...), "--reason", "one\ntwo"), "--carried-from needs --reason. One nonblank line of at most 300 characters."},
		{"a carry with a reason of 301 characters", append(append([]string{}, carry...), "--reason", strings.Repeat("𝄞", 301)), "--carried-from needs --reason. One nonblank line of at most 300 characters."},
		{"a carry with no commit", []string{"--issue", "DSP-42", "--check", "k1", "--carried-from", commitB, "--reason", "only comments changed"}, "--carried-from needs --commit."},
		{"a verdict of no kind", append(append([]string{}, base...), "--verdict", "maybe"), `verdict: Invalid option: expected one of "pass"|"fail"|"could_not_run"`},
		{"a negative count", append(append([]string{}, base...), "--verdict", "fail", "--failed", "-1"), "failed: Too small: expected number to be >=0"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			x := &cmdtest.Exec{}
			err := run(t, "result record", x, row.args...)
			wantUsage(t, x, err, row.want)
		})
	}
}

func TestRecordTakesACarryReasonOf300CharactersOutsideTheBMP(t *testing.T) {
	t.Parallel()
	reason := strings.Repeat("𝄞", 300)
	carried := `{"line":"L","result":{"id":"res-7","issue_key":"DSP-42","check_issue_key":"DSP-42","check_block_id":"k1","role":"implementer","commit_sha":"` + commitA + `","carried_from":"` + commitB + `","verdict":"pass","session":"sess-1","actor":{"kind":"session","id":"sess-1"}}}`
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"create-result-carry": {reply(t, carried)}}}
	if err := run(t, "result record", x, "--issue", "DSP-42", "--check", "k1", "--commit", commitA, "--carried-from", commitB, "--reason", reason); err != nil {
		t.Fatalf("Run() = %v", err)
	}
	wantSteps(t, x, "create-result-carry")
}

func TestRecordDryRunPrintsTheParsedInputAndSendsNothing(t *testing.T) {
	t.Parallel()
	x := &cmdtest.Exec{}
	if err := run(t, "result record", x, "--issue", "DSP-42", "--check", "k1", "--verdict", "fail", "--commit", commitA, "--observed", "exit 1", "--failed", "2", "--dry-run"); err != nil {
		t.Fatalf("Run() = %v", err)
	}
	want := "{\n  \"issue\": \"DSP-42\",\n  \"check\": \"k1\",\n  \"verdict\": \"fail\",\n  \"commit\": \"" + commitA + "\",\n  \"observed\": \"exit 1\",\n  \"failed\": 2\n}\n"
	if got := printed(x); got != want || len(x.Calls) != 0 || x.SessionReads != 0 {
		t.Fatalf("stdout %q, steps %v, session reads %d; want %q and nothing sent", got, x.Names(), x.SessionReads, want)
	}
	x = &cmdtest.Exec{}
	err := run(t, "result record", x, "--issue", "DSP-42", "--check", "k1", "--commit", commitA, "--dry-run")
	wantUsage(t, x, err, "recording a result needs verdict.")
}

func TestRecordKeepsBadBytesOfObservedTextAndRefusesThemElsewhere(t *testing.T) {
	t.Parallel()
	answer := `{"line":"L","result":{"id":"res-8","issue_key":"DSP-42","check_issue_key":"DSP-42","check_block_id":"k1","role":"implementer","commit_sha":"` + commitA + `","verdict":"fail","session":"sess-1","actor":{"kind":"session","id":"sess-1"}}}`
	files := map[string][]byte{"out.log": []byte("a\x00b\xffc"), "nc.txt": []byte("control\x00")}
	x := &cmdtest.Exec{Files: files, Replies: map[string][]cmdtest.Reply{"create-result": {reply(t, answer)}}}
	if err := run(t, "result record", x, "--issue", "DSP-42", "--check", "k1", "--verdict", "fail", "--commit", commitA, "--observed-file", "out.log"); err != nil {
		t.Fatalf("Run() = %v", err)
	}
	wantJSON(t, x, 0, `{"actor":`+actorJSON+`,"check":"k1","commit":"`+commitA+`","verdict":"fail","observed":"`+"a\ufffdb\ufffdc"+`"}`)
	x = &cmdtest.Exec{Files: files}
	err := run(t, "result record", x, "--issue", "DSP-42", "--check", "k1", "--verdict", "fail", "--commit", commitA, "--negative-control-file", "nc.txt")
	var failure *clikit.CommandError
	if !errors.As(err, &failure) || failure.Exit != clikit.Failed || failure.Problem.Code != "NUL_CHARACTER" || len(x.Calls) != 0 {
		t.Fatalf("Run() = %#v, steps %v; want exit 1 NUL_CHARACTER and no step", err, x.Names())
	}
}
