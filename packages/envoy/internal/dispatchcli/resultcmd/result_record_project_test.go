package resultcmd_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

const cutNote = "\n[The middle of the text is cut here. A result keeps 2000 characters of what the job observed: its start and its end.]\n"

func TestProjectResultPrintsTheStoredResultAsJSONAndReadsNoSession(t *testing.T) {
	t.Parallel()
	answer := `{"id":"r1","seq":3,"attestation":{"predicate":{"check":"ci/one","verdict":"pass","run":{"attempt":1.0}}},"write_recipients":{"known":true,"items":[],"event_ids":[]},"note":"a<b&c\u2028\u001f"}`
	x := &cmdtest.Exec{Place: dispatchcli.Origin{Cwd: "/unused"}, Replies: map[string][]cmdtest.Reply{"create-project-result": {reply(t, answer)}}}
	if err := run(t, "result record", x, "--project", "DSP", "--check", "ci/one", "--verdict", "pass", "--commit", commitA, "--observed", "ok"); err != nil {
		t.Fatalf("Run() = %v", err)
	}
	wantSteps(t, x, "create-project-result")
	if !reflect.DeepEqual(x.Calls[0].In.Path, map[string]string{"key": "DSP"}) {
		t.Fatalf("path %v", x.Calls[0].In.Path)
	}
	wantJSON(t, x, 0, `{"commit":"`+commitA+`","check":"ci/one","verdict":"pass","observed":"ok"}`)
	want := "{\n  \"id\": \"r1\",\n  \"seq\": 3,\n  \"attestation\": {\n    \"predicate\": {\n      \"check\": \"ci/one\",\n      \"verdict\": \"pass\",\n      \"run\": {\n        \"attempt\": 1\n      }\n    }\n  },\n  \"write_recipients\": {\n    \"known\": true,\n    \"items\": [],\n    \"event_ids\": []\n  },\n  \"note\": \"a<b&c\\u2028\\u001f\"\n}\n"
	if got := printed(x); got != want {
		t.Fatalf("stdout\n got %q\nwant %q", got, want)
	}
	if x.SessionReads != 0 || len(x.Warnings) != 0 {
		t.Fatalf("session reads %d, warnings %q; a project result reads no session", x.SessionReads, x.Warnings)
	}
}

func TestProjectResultSendsNoObservedWhenNoneIsGiven(t *testing.T) {
	t.Parallel()
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"create-project-result": {reply(t, `{"id":"r2"}`)}}}
	if err := run(t, "result record", x, "--project", "DSP", "--check", "ci/two", "--verdict", "could_not_run", "--commit", commitA); err != nil {
		t.Fatalf("Run() = %v", err)
	}
	wantJSON(t, x, 0, `{"commit":"`+commitA+`","check":"ci/two","verdict":"could_not_run"}`)
	if got := printed(x); got != "{\n  \"id\": \"r2\"\n}\n" {
		t.Fatalf("stdout %q", got)
	}
}

func TestProjectResultKeepsTheStartAndTheEndOfLongObservedText(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("𝄞", 600) + strings.Repeat("x", 1401)
	exact := strings.Repeat("𝄞", 1000) + strings.Repeat("y", 1000)
	for _, row := range []struct {
		name, observed, sent string
		files                map[string][]byte
		args                 []string
	}{
		{name: "2001 characters", observed: long, sent: strings.Repeat("𝄞", 500) + cutNote + strings.Repeat("x", 1381)},
		{name: "2000 characters", observed: exact, sent: exact},
		{name: "bad bytes from a file", files: map[string][]byte{"job.log": []byte("a\x00b\xfe")}, args: []string{"--observed-file", "job.log"}, sent: "a\ufffdb\ufffd"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			x := &cmdtest.Exec{Files: row.files, Replies: map[string][]cmdtest.Reply{"create-project-result": {reply(t, `{"id":"r3"}`)}}}
			args := []string{"--project", "DSP", "--check", "ci/one", "--verdict", "fail", "--commit", commitA}
			if row.args != nil {
				args = append(args, row.args...)
			} else {
				args = append(args, "--observed", row.observed)
			}
			if err := run(t, "result record", x, args...); err != nil {
				t.Fatalf("Run() = %v", err)
			}
			var sent struct {
				Observed string `json:"observed"`
			}
			if err := jsonUnmarshal(body(t, x.Calls[0].In.Body), &sent); err != nil || sent.Observed != row.sent {
				t.Fatalf("observed sent %q (%v), want %q", sent.Observed, err, row.sent)
			}
		})
	}
}

func TestProjectResultPrintsTheTwoOutcomeLinesAsToday(t *testing.T) {
	t.Parallel()
	args := []string{"--project", "DSP", "--check", "ci/one", "--verdict", "pass", "--commit", commitA}
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"create-project-result": {refused("WRITE_LANDED", "the answer was lost", 0, dispatchclient.AnswerLost)}}}
	if err := run(t, "result record", x, args...); err != nil {
		t.Fatalf("Run() = %v; an answer lost after the write landed exits 0", err)
	}
	if got := printed(x); got != "{\"landed_without_answer\":\"WRITE_LANDED\"}\n" {
		t.Fatalf("stdout %q", got)
	}
	for _, row := range []struct{ code, want string }{
		{"DISPATCH_UNREACHABLE", "{\"write_outcome_unknown\":\"DISPATCH_UNREACHABLE\"}\n"},
		{"", "{\"write_outcome_unknown\":\"Error\"}\n"},
	} {
		x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"create-project-result": {refused(row.code, "no answer", 0, dispatchclient.Unknown)}}}
		err := run(t, "result record", x, args...)
		wantExit(t, err, 1)
		if got := printed(x); got != row.want {
			t.Fatalf("stdout %q, want %q", got, row.want)
		}
	}
	refusal := refused("SPEC_FILES_REFUSED", "the spec files do not name ci/one", 400, dispatchclient.NotApplied)
	x = &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"create-project-result": {refusal}}}
	if err := run(t, "result record", x, args...); err != refusal.Err || len(x.Printed) != 0 {
		t.Fatalf("Run() = %v, stdout %q; want the refusal and no output", err, printed(x))
	}
}

func TestProjectResultRefusesOtherArgumentsWithExit2(t *testing.T) {
	t.Parallel()
	rule := "With project, the call records a CI job's result of a check of the spec files. It takes project, check, verdict, commit and observed, and no other argument."
	for _, row := range []struct {
		name string
		args []string
		want string
	}{
		{"an issue and a run", []string{"--project", "DSP", "--issue", "DSP-1", "--run", "make", "--check", "c", "--verdict", "pass", "--commit", commitA}, rule + " This call also carries issue, run."},
		{"a carry", []string{"--project", "DSP", "--check", "c", "--verdict", "pass", "--commit", commitA, "--carried-from", commitB, "--reason", "r"}, rule + " This call also carries carried_from, reason."},
		{"no verdict and no commit", []string{"--project", "DSP", "--check", "c"}, "a CI job's result needs verdict, commit. " + rule},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			x := &cmdtest.Exec{}
			err := run(t, "result record", x, row.args...)
			wantUsage(t, x, err, row.want)
		})
	}
}

func TestProjectResultDryRunPrintsTheInputAndSendsNothing(t *testing.T) {
	t.Parallel()
	x := &cmdtest.Exec{}
	if err := run(t, "result record", x, "--project", "DSP", "--check", "ci/one", "--verdict", "pass", "--commit", commitA, "--dry-run"); err != nil {
		t.Fatalf("Run() = %v", err)
	}
	want := "{\n  \"project\": \"DSP\",\n  \"check\": \"ci/one\",\n  \"verdict\": \"pass\",\n  \"commit\": \"" + commitA + "\"\n}\n"
	if got := printed(x); got != want || len(x.Calls) != 0 {
		t.Fatalf("stdout %q, steps %v; want %q", got, x.Names(), want)
	}
}
