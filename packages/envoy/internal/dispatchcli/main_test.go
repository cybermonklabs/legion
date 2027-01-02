package dispatchcli

import (
	"bytes"
	"context"
	jsonv2 "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/tools"
	"github.com/spf13/cobra"
)

func TestProgramHelpAndVersion(t *testing.T) {
	dir := t.TempDir()
	calls := 0
	group := func(r Registrar) {
		parent := r.Group("issue", "Work with issues")
		for _, name := range []string{"view", "close"} {
			cmd := &cobra.Command{Use: name, Short: "Work with an issue"}
			c := Command{Declaration: clikit.Declaration{Kind: clikit.Resource, Right: clikit.NoRight}, Run: func(context.Context, Exec, []string) error {
				calls++
				return nil
			}}
			if name == "close" {
				c.Tool = "dispatch_issue_close"
				c.Guards = map[string]Guard{"close": func(context.Context, Exec, StepInput) error { return nil }}
			}
			r.Add(parent, cmd, c)
		}
	}
	declarations := []tools.Declaration{{
		Tool: "dispatch_issue_close", Right: tools.RightPerson,
		Steps:  []tools.Step{{Name: "close", Role: tools.Main, Writes: true, BuiltFrom: "read"}},
		Guards: []tools.Guard{{Step: "close", Description: "Check if the issue can close", ServerTwin: "close"}},
	}}
	run := func(args ...string) string {
		t.Helper()
		var stdout, stderr bytes.Buffer
		getenv := func(name string) string {
			if name != "DISPATCH_STATE_DIR" {
				t.Errorf("Unexpected settings read of %s", name)
				return ""
			}
			return dir
		}
		if code := Main(args, getenv, Stdio{Stdin: strings.NewReader(""), Stdout: &stdout, Stderr: &stderr}, declarations, group); code != 0 || stderr.Len() > 0 {
			t.Fatalf("dispatch %v returned %d, stderr %q", args, code, stderr.String())
		}
		return stdout.String()
	}
	if got := run("--version"); !strings.HasPrefix(got, "dispatch ") {
		t.Fatalf("Version output = %q", got)
	}
	if got := run("-h"); !strings.Contains(got, "dispatch issue close") {
		t.Fatalf("Without a rights file, help omitted the close command: %s", got)
	}
	before := run("help", "--json")
	for _, want := range []string{`"right":"person"`, `"name":"close","role":"main"`, `"built_from_read":true`, "Check if the issue can close"} {
		if !strings.Contains(before, want) {
			t.Errorf("Catalogue omitted %s", want)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "held-rights.json"), []byte("[]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := run("help"); strings.Contains(got, "dispatch issue close") || !strings.Contains(got, "1 more command needs the right person") {
		t.Errorf("Help with no rights held: %s", got)
	}
	if got := run("help", "--all"); !strings.Contains(got, "dispatch issue close") {
		t.Errorf("Unfiltered help omitted the close command: %s", got)
	}
	if after := run("help", "--json"); after != before {
		t.Error("Catalogue changed after saving held rights")
	}
	if got := run("help", "environment"); !strings.Contains(got, "DISPATCH_URL") || !strings.Contains(got, "DISPATCH_STATE_DIR") {
		t.Errorf("Environment help omitted settings: %s", got)
	}
	if got := run("completion", "bash"); !strings.Contains(got, "__dispatch") {
		t.Error("Bash completion did not produce a dispatch script")
	}
	if calls != 0 {
		t.Errorf("Help or completion ran %d operation handlers", calls)
	}
}

func TestProgramParsesBeforeReadingSettings(t *testing.T) {
	var stderr bytes.Buffer
	code := Main([]string{"--unrecognized"}, func(name string) string {
		t.Fatalf("Invalid arguments read %s", name)
		return ""
	}, Stdio{Stdout: io.Discard, Stderr: &stderr}, nil)
	if code != 2 || !strings.Contains(stderr.String(), "--unrecognized") {
		t.Fatalf("Unknown flag returned %d and %q", code, stderr.String())
	}
}

func TestProgramFixture(t *testing.T) {
	binary := os.Getenv("DISPATCH_FRAME_FIXTURE")
	if binary == "" {
		t.Skip("DISPATCH_FRAME_FIXTURE names the Bazel-built command")
	}
	if runfiles := os.Getenv("TEST_SRCDIR"); runfiles != "" && !filepath.IsAbs(binary) {
		binary = filepath.Join(runfiles, filepath.FromSlash(binary))
	}
	root := t.TempDir()
	for _, row := range []struct {
		args   []string
		exit   int
		stdout string
		stderr string
	}{
		{[]string{"--version"}, 0, "dispatch ", ""},
		{[]string{"issue", "view", "--json"}, 0, "{\"key\":\"DSP-1\"}\n", ""},
		{[]string{"issue-view"}, 2, "", "dispatch issue view"},
	} {
		var stdout, stderr bytes.Buffer
		cmd := exec.CommandContext(t.Context(), binary, row.args...)
		cmd.Env = []string{"HOME=" + root, "DISPATCH_STATE_DIR=" + root, "DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=0183e845-86cc-7faa-83b9-e504d7fc995c"}
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		if err != nil && cmd.ProcessState == nil {
			t.Fatalf("dispatch %v did not start: %v", row.args, err)
		}
		if cmd.ProcessState.ExitCode() != row.exit ||
			(row.stdout == "" && stdout.Len() != 0 || !strings.HasPrefix(stdout.String(), row.stdout)) ||
			(row.stderr == "" && stderr.Len() != 0 || !strings.Contains(stderr.String(), row.stderr)) {
			t.Errorf("dispatch %v exit %d, stdout %q, stderr %q", row.args, cmd.ProcessState.ExitCode(), stdout.String(), stderr.String())
		} else {
			t.Logf("dispatch %v exit %d, stdout %q, stderr %q", row.args, row.exit, stdout.String(), stderr.String())
		}
	}
}

func TestProgramBuiltInSteps(t *testing.T) {
	var calls atomic.Int32
	directRuns := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/probe" {
			t.Errorf("Built-in operation: %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	dir := t.TempDir()
	env := map[string]string{"DISPATCH_URL": server.URL, "DISPATCH_TOKEN": "fixture", "DISPATCH_STATE_DIR": dir}
	group := func(r Registrar) {
		cmd := &cobra.Command{Use: "view STEP", Short: "Read a built-in resource"}
		r.Add(r.Group("sample", "Work with samples"), cmd, Command{
			Declaration: clikit.Declaration{Right: clikit.NoRight, Arguments: []clikit.Argument{{Name: "STEP", Required: true}}},
			Steps:       []tools.Step{{Name: "probe", Role: tools.Main, Route: tools.Route{Method: http.MethodGet, Path: "/probe", Document: tools.Unlisted}}},
			Run: func(ctx context.Context, x Exec, args []string) error {
				_, err := x.Step(ctx, args[0], StepInput{}, nil)
				return err
			},
		})
		ownRun := &cobra.Command{Use: "list", Short: "List built-in resources", RunE: func(*cobra.Command, []string) error {
			directRuns++
			return nil
		}}
		r.Add(r.Group("sample", "Work with samples"), ownRun, Command{
			Declaration: clikit.Declaration{Right: clikit.NoRight},
			Steps:       []tools.Step{{Name: "collect", Role: tools.Main, Route: tools.Route{Method: http.MethodGet, Path: "/collect", Document: tools.Unlisted}}},
		})
	}
	run := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := Main(args, func(name string) string { return env[name] }, Stdio{Stdout: &stdout, Stderr: &stderr}, nil, group)
		return code, stdout.String(), stderr.String()
	}
	if code, stdout, stderr := run("help", "--json"); code != 0 || !strings.Contains(stdout, `"name":"probe","role":"main"`) ||
		!strings.Contains(stdout, `"name":"collect","role":"main"`) || stderr != "" || calls.Load() != 0 || directRuns != 0 {
		t.Errorf("Built-in help exit %d, calls %d, stdout %q, stderr %q", code, calls.Load(), stdout, stderr)
	}
	if code, _, stderr := run("sample", "view", "probe"); code != 0 || stderr != "" || calls.Load() != 1 {
		t.Errorf("Declared step exit %d, calls %d, stderr %q", code, calls.Load(), stderr)
	}
	if code, _, stderr := run("sample", "view", "wrong"); code != 1 || !strings.Contains(stderr, "UNDECLARED_STEP") || calls.Load() != 1 {
		t.Errorf("Undeclared step exit %d, calls %d, stderr %q", code, calls.Load(), stderr)
	}
	if code, _, stderr := run("sample", "list"); code != 0 || stderr != "" || directRuns != 1 || calls.Load() != 1 {
		t.Errorf("Built-in RunE exit %d, runs %d, calls %d, stderr %q", code, directRuns, calls.Load(), stderr)
	}
}

func TestProgramWritten(t *testing.T) {
	const written = "Created DSP-7: Fixture\n"
	const result = `{"key":"DSP-7"}` + "\n"
	for _, test := range []struct {
		name  string
		flags []string
		early string
		final string
	}{
		{"text", nil, written, written + "Advice\n"},
		{"json", []string{"--json"}, "", result},
		{"fields", []string{"--fields", "key"}, "", "DSP-7\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			group := func(r Registrar) {
				cmd := &cobra.Command{Use: "create", Short: "Create a sample"}
				clikit.AddOutputFlags(cmd)
				r.Add(r.Group("sample", "Work with samples"), cmd, Command{
					Declaration: clikit.Declaration{Kind: clikit.Resource, Right: clikit.NoRight, Fields: []string{"key"}},
					Run: func(_ context.Context, x Exec, _ []string) error {
						x.Written(strings.TrimSuffix(written, "\n"))
						if stdout.String() != test.early {
							t.Errorf("Stdout before the advice read = %q, want %q", stdout.String(), test.early)
						}
						return x.Print(clikit.Resource, []byte(result), written+"Advice\n")
					},
				})
			}
			code := Main(append([]string{"sample", "create"}, test.flags...), func(string) string { return "" },
				Stdio{Stdout: &stdout, Stderr: &stderr}, nil, group)
			if code != 0 || stdout.String() != test.final || stderr.Len() != 0 {
				t.Errorf("Write exit %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
			}
		})
	}
}

func TestProgramRegistersOutputFlags(t *testing.T) {
	group := func(r Registrar) {
		cmd := &cobra.Command{Use: "read", Short: "Read a fixture"}
		r.Add(r.Root(), cmd, Command{
			Declaration: clikit.Declaration{Kind: clikit.Resource, Right: clikit.NoRight, Fields: []string{"key"}},
			Run: func(_ context.Context, x Exec, _ []string) error {
				return x.Print(clikit.Resource, []byte("{\"key\":\"DSP-7\"}\n"), "Read DSP-7\n")
			},
		})
	}
	var stdout, stderr bytes.Buffer
	code := Main([]string{"read", "--json", "--fields", "key"}, func(string) string { return "" },
		Stdio{Stdout: &stdout, Stderr: &stderr}, nil, group)
	if code != 0 || stdout.String() != "{\"key\":\"DSP-7\"}\n" || stderr.Len() != 0 {
		t.Errorf("Read exit %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
}

func TestProgramVariadicOperand(t *testing.T) {
	group := func(r Registrar) {
		cmd := &cobra.Command{Use: "search WORDS...", Short: "Search fixture text", Args: cobra.ArbitraryArgs}
		cmd.Flags().String("query", "", "Search query")
		r.Add(r.Root(), cmd, Command{
			Declaration: clikit.Declaration{Right: clikit.NoRight, Arguments: []clikit.Argument{{Name: "WORDS...", Selector: "query"}}},
			Run: func(_ context.Context, x Exec, words []string) error {
				return x.Print(clikit.Bytes, nil, strings.Join(words, " "))
			},
		})
	}
	for _, test := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"search", "cache", "miss"}, 0, "cache miss"},
		{[]string{"search", "--query", "cache miss"}, 0, ""},
		{[]string{"search", "cache", "miss", "--query", "other"}, 2, ""},
		{[]string{"search"}, 2, ""},
	} {
		var stdout, stderr bytes.Buffer
		code := Main(test.args, func(string) string { return "" }, Stdio{Stdout: &stdout, Stderr: &stderr}, nil, group)
		if code != test.code || stdout.String() != test.want || (code == 0) != (stderr.Len() == 0) {
			t.Errorf("dispatch %v exit %d, stdout %q, stderr %q", test.args, code, stdout.String(), stderr.String())
		}
	}
}

func TestProgramByteOutputRemainsWholeOnAgentHosts(t *testing.T) {
	body := strings.Repeat("raw payload\n", 11000)
	const session = "0183e845-86cc-7faa-83b9-e504d7fc995c"
	group := func(r Registrar) {
		r.Add(r.Root(), &cobra.Command{Use: "api", Short: "Read a raw fixture"}, Command{
			Declaration: clikit.Declaration{Kind: clikit.Bytes, Right: clikit.NoRight},
			Run: func(_ context.Context, x Exec, _ []string) error {
				return x.Print(clikit.Bytes, []byte(body), body)
			},
		})
	}
	for _, host := range []string{"claude", "codex"} {
		t.Run(host, func(t *testing.T) {
			env := map[string]string{
				"DISPATCH_HOST": host, "DISPATCH_STATE_DIR": t.TempDir(),
				"ENVOY_SESSION_ID": session, "AGENT_SESSION_OMP_ID": session,
			}
			var stdout, stderr bytes.Buffer
			code := Main([]string{"api"}, func(name string) string { return env[name] },
				Stdio{Stdout: &stdout, Stderr: &stderr}, nil, group)
			if code != 0 || stdout.String() != body || stderr.Len() != 0 {
				t.Errorf("Raw API exit %d, wrote %d of %d bytes, stderr %q", code, stdout.Len(), len(body), stderr.String())
			}
		})
	}
}

func TestProgramRefusalKeepsTheServerProblemMembers(t *testing.T) {
	const refusal = `{"type":"https://dispatch.example/problems/POSSIBLE_DUPLICATE","title":"Conflict","status":409,` +
		`"code":"POSSIBLE_DUPLICATE","error":"possible duplicate of DSP-9","applied":"no",` +
		`"idempotency_key":"planted-by-server","retryable":"planted-by-server",` +
		`"candidates":[{"key":"DSP-9","title":"Nightly export","status":"in_progress","href":"/issues/DSP-9"},` +
		`{"key":"DSP-12","title":"Export retries","status":"todo","href":"/issues/DSP-12"}]}`
	var sentKey atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/openapi":
			_, _ = io.WriteString(w, `{"openapi":"3.1.0","paths":{"/api/v2/issues":{"post":{}}}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v2/issues":
			sentKey.Store(r.Header.Get("Idempotency-Key"))
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, refusal)
		default:
			t.Errorf("Unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	env := map[string]string{"DISPATCH_URL": server.URL, "DISPATCH_TOKEN": "fixture", "DISPATCH_STATE_DIR": t.TempDir()}
	group := func(r Registrar) {
		r.Add(r.Group("sample", "Work with samples"), &cobra.Command{Use: "create", Short: "Create a sample"}, Command{
			Declaration: clikit.Declaration{Kind: clikit.Resource, Right: clikit.NoRight},
			Steps: []tools.Step{{Name: "create", Role: tools.Main, Writes: true,
				Route: tools.Route{Method: http.MethodPost, Path: "/api/v2/issues", Document: tools.Unlisted}}},
			Run: func(ctx context.Context, x Exec, _ []string) error {
				_, err := x.Step(ctx, "create", StepInput{Body: map[string]string{"title": "Nightly export"}}, nil)
				return err
			},
		})
	}
	var stdout, stderr bytes.Buffer
	code := Main([]string{"sample", "create", "--json"}, func(name string) string { return env[name] },
		Stdio{Stdout: &stdout, Stderr: &stderr}, nil, group)
	var printed struct {
		Code           string `json:"code"`
		Status         int    `json:"status"`
		Applied        string `json:"applied"`
		IdempotencyKey string `json:"idempotency_key"`
		Retryable      any    `json:"retryable"`
		Candidates     []struct {
			Key string `json:"key"`
		} `json:"candidates"`
	}
	if err := jsonv2.Unmarshal(bytes.TrimSpace(stderr.Bytes()), &printed); err != nil {
		t.Fatalf("stderr is not one JSON problem with distinct member names: %v\n%s", err, stderr.String())
	}
	var keys []string
	for _, candidate := range printed.Candidates {
		keys = append(keys, candidate.Key)
	}
	key, _ := sentKey.Load().(string)
	if code != 1 || stdout.Len() != 0 || printed.Code != "POSSIBLE_DUPLICATE" || printed.Status != http.StatusConflict || printed.Applied != "no" ||
		!slices.Equal(keys, []string{"DSP-9", "DSP-12"}) {
		t.Errorf("refusal exit %d, stdout %q, stderr %s; want exit 1 and the code, status and both candidates", code, stdout.String(), stderr.String())
	}
	if printed.IdempotencyKey == "" || strconv.Quote(printed.IdempotencyKey) != key || printed.Retryable != nil {
		t.Errorf("a server member replaced a member of the command's problem: sent key %s, stderr %s", key, stderr.String())
	}
}
