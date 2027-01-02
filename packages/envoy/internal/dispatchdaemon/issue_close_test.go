package dispatchdaemon

import (
	"strings"
	"testing"
)

const closeWritePath = "/legion/v1/roots/close"
const closeBody = `{"issue":"DSP-3","reason":"R"}`

func closeIssue() IssueCloseOptions {
	return IssueCloseOptions{Issue: "DSP-3", Reason: Input{Inline: new("R")}}
}

func TestIssueCloseReasonSources(t *testing.T) {
	for _, mode := range []string{"inline", "file", "stdin"} {
		t.Run(mode, func(t *testing.T) {
			cli, _, daemon, dispatch := setupClient(t, nil)
			const reason = " R\n"
			cli.Files = boundedReader{stdin: strings.NewReader(reason)}
			options := IssueCloseOptions{Issue: "DSP-3"}
			switch mode {
			case "inline":
				options.Reason.Inline = new(reason)
			case "file":
				options.Reason.File = new(textFile(t, reason))
			case "stdin":
				options.Reason.File = new("-")
			}
			answer, err := cli.IssueClose(t.Context(), options)
			if err != nil {
				t.Error(err)
			}
			wantJSON(t, answer, `{}`)
			dispatch.noCalls(t)
			wantCall(t, daemon, closeWritePath, `{"issue":"DSP-3","reason":" R\n"}`)
		})
	}
}

func TestIssueCloseConflictingReasons(t *testing.T) {
	cli, _, daemon, dispatch := setupClient(t, nil)
	cli.Files = boundedReader{stdin: strings.NewReader("other reason")}
	options := closeIssue()
	options.Reason.File = new("-")
	_, err := cli.IssueClose(t.Context(), options)
	wantError(t, err, 2, "CONFLICTING_INPUT", "--reason-file")
	daemon.check(t, 0, 0)
	dispatch.noCalls(t)
}

func TestIssueCloseOversizeReason(t *testing.T) {
	cli, _, daemon, dispatch := setupClient(t, nil)
	cli.Files = boundedReader{}
	path := textFile(t, strings.Repeat("R", fileBound+1))
	_, err := cli.IssueClose(t.Context(), IssueCloseOptions{Issue: "DSP-3", Reason: Input{File: &path}})
	wantError(t, err, 2, "FILE_TOO_LARGE", "--reason-file")
	daemon.check(t, 0, 0)
	dispatch.noCalls(t)
}

func TestIssueCloseDryRun(t *testing.T) {
	cli, env, daemon, dispatch := setupClient(t, nil)
	delete(env, "LEGION_DAEMON_URL")
	options := closeIssue()
	options.DryRun = true
	answer, err := cli.IssueClose(t.Context(), options)
	if err != nil {
		t.Error(err)
	}
	wantJSON(t, answer, `{"method":"POST","path":"/legion/v1/roots/close","body":`+closeBody+`}`)
	daemon.check(t, 0, 0)
	dispatch.noCalls(t)
}

func TestIssueCloseWithLauncher(t *testing.T) {
	cli, env, daemon, dispatch := setupClient(t, nil)
	checkLauncher(t, func(path string) {
		env["ENVOY_LAUNCHER_SOCKET"] = path
		if _, err := cli.IssueClose(t.Context(), closeIssue()); err != nil {
			t.Error(err)
		}
	})
	dispatch.noCalls(t)
	wantCall(t, daemon, closeWritePath, closeBody)
}
