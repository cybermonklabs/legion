package processcmd_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/processcmd"
)

func mainRun(t *testing.T, env map[string]string, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	getenv := func(name string) string { return env[name] }
	code := dispatchcli.Main(args, getenv, dispatchcli.Stdio{Stdin: strings.NewReader(""), Stdout: &stdout, Stderr: &stderr}, nil, processcmd.Add)
	return code, stdout.String(), stderr.String()
}

func TestProcessLeavesPassTheProgramCheck(t *testing.T) {
	t.Parallel()
	program := dispatchcli.NewProgram(func(string) string { return "" }, dispatchcli.Stdio{Stdin: strings.NewReader(""), Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}}, nil, processcmd.Add)
	if err := program.Check(); err != nil {
		t.Fatal(err)
	}
}

func TestTheFrameRunsEnvoyRequestSignWithItsExitsAndStreams(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name           string
		env            map[string]string
		args           []string
		code           int
		stdout, stderr string
	}{
		{"bearer", envoyEnv(t, "ENVOY_TOKEN", "frame-token-1"), []string{"envoy-request", "sign", "--method", "post", "--url", listener + "/v1/messages/send"}, 0, "Authorization: Bearer frame-token-1\n", ""},
		{"last repeated url wins", envoyEnv(t, "ENVOY_TOKEN", "frame-token-2"), []string{"envoy-request", "sign", "--method=GET", "--url=http://127.0.0.1:9021/x", "--url=" + listener + "/x"}, 0, "Authorization: Bearer frame-token-2\n", ""},
		{"missing url", envoyEnv(t, "ENVOY_TOKEN", "t"), []string{"envoy-request", "sign", "--method", "GET"}, 2, "", "dispatch envoy-request sign: --url is required. Run dispatch envoy-request sign --help.\n"},
		{"no credential", envoyEnv(t), []string{"envoy-request", "sign", "--method", "GET", "--url", listener + "/x"}, 3, "", "dispatch envoy-request sign: no credential: ENVOY_TOKEN, ENVOY_TOKEN_FILE and envoy.token name no bearer, and AGENT_SECRETS_URL names no secrets broker to trade it at\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			code, stdout, stderr := mainRun(t, row.env, row.args...)
			if code != row.code || stdout != row.stdout || stderr != row.stderr {
				t.Fatalf("exit %d, stdout %q, stderr %q; want exit %d, stdout %q, stderr %q", code, stdout, stderr, row.code, row.stdout, row.stderr)
			}
		})
	}
}

func TestTheFrameRunsTheHiddenEnvoyCredentialAsToday(t *testing.T) {
	t.Parallel()
	code, stdout, stderr := mainRun(t, envoyEnv(t, "ENVOY_TOKEN", "frame-token-3"), "envoy-credential", "--method", "GET", "--url", listener+"/x", "--session", "s1")
	if code != 0 || stdout != "Authorization: Bearer frame-token-3\n" || stderr != "" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	code, stdout, stderr = mainRun(t, envoyEnv(t, "ENVOY_TOKEN", "t"), "envoy-credential", "--mehtod", "GET")
	if code != 2 || stdout != "" || stderr != "dispatch envoy-credential: unknown argument \"--mehtod\". Run dispatch envoy-credential --help.\n" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	code, stdout, stderr = mainRun(t, envoyEnv(t), "envoy-credential", "--help")
	if code != 0 || !strings.HasPrefix(stdout, "Usage: dispatch envoy-credential --method <method> --url <url> [--session <id>]\n") || stderr != "" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}
