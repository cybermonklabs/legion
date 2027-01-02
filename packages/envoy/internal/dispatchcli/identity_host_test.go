package dispatchcli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/dispatchwire/tools"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/spf13/cobra"
)

const (
	noHostRefusal = "DISPATCH_HOST is not set. The host plugin sets it in an agent's shell. From an agent's session, send the command as a bash call. To run dispatch by hand, set DISPATCH_HOST, and set DISPATCH_SESSION_ID to the id of your own session."
	hostSession   = "4b0f4d3e-8f0c-4a47-9f57-7d1b9a0e2c11"
	launchSession = "c0a7f7f2-5d4e-4b43-8a55-3f8f0b2d6e90"
)

type identityCall struct {
	code     int
	stdout   string
	stderr   string
	requests int
	actors   []issues.Actor
}

func writeLeaf(use, tool string) func(r Registrar) {
	return func(r Registrar) {
		parent := r.Root()
		if group, leaf, nested := strings.Cut(use, " "); nested {
			parent, use = r.Group(group, "Work with "+group), leaf
		}
		r.Add(parent, &cobra.Command{Use: use, Short: "Write as the session"}, Command{
			Tool:        tool,
			Declaration: clikit.Declaration{Kind: clikit.Resource},
			Run: func(ctx context.Context, x Exec, _ []string) error {
				actor, err := Actor(ctx, x)
				if err != nil {
					return err
				}
				if x.DryRun() {
					_, err := fmt.Fprintf(x.Command().OutOrStdout(), "dry run as %q\n", actor.ID)
					return err
				}
				_, err = x.Step(ctx, "post", StepInput{Body: struct {
					Actor *issues.Actor `json:"actor"`
				}{actor}}, nil)
				return err
			},
		})
	}
}

func readLeaf(r Registrar) {
	r.Add(r.Root(), &cobra.Command{Use: "search", Short: "Read with any session"}, Command{
		Tool: "dispatch_search",
		Run: func(ctx context.Context, x Exec, _ []string) error {
			_, err := x.Step(ctx, "read", StepInput{}, nil)
			return err
		},
	})
}

func previewLeaf(r Registrar) {
	cmd := &cobra.Command{Use: "preview", Short: "Check the input, then write as the session"}
	cmd.Flags().String("body", "", "Text to post")
	r.Add(r.Root(), cmd, Command{
		Tool:        "dispatch_comment",
		Declaration: clikit.Declaration{Kind: clikit.Resource},
		Run: func(ctx context.Context, x Exec, _ []string) error {
			if body, _ := x.Command().Flags().GetString("body"); body == "" {
				return clikit.Usage("preview needs body.")
			}
			if x.DryRun() {
				_, err := fmt.Fprintln(x.Command().OutOrStdout(), "would post")
				return err
			}
			actor, err := Actor(ctx, x)
			if err != nil {
				return err
			}
			_, err = x.Step(ctx, "post", StepInput{Body: struct {
				Actor *issues.Actor `json:"actor"`
			}{actor}}, nil)
			return err
		},
	})
}

func identityDeclarations() []tools.Declaration {
	post := []tools.Step{{Name: "post", Role: tools.Main, Writes: true, Keyless: true,
		Route: tools.Route{Method: http.MethodPost, Path: "/api/v1/posts", Document: tools.Unlisted}}}
	return []tools.Declaration{
		{Tool: "dispatch_comment", Right: tools.RightNone, Steps: post},
		{Tool: "dispatch_artifact", Right: tools.RightNone, Steps: post},
		{Tool: "dispatch_search", Right: tools.RightNone, Steps: []tools.Step{{Name: "read", Role: tools.Main,
			Route: tools.Route{Method: http.MethodGet, Path: "/api/v1/reads", Document: tools.Unlisted}}}},
	}
}

func runIdentityCall(t *testing.T, env map[string]string, args ...string) identityCall {
	t.Helper()
	var call identityCall
	var requests atomic.Int32
	var seen []issues.Actor
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		var body struct {
			Actor *issues.Actor `json:"actor"`
		}
		if r.Method == http.MethodPost && json.NewDecoder(r.Body).Decode(&body) == nil && body.Actor != nil {
			seen = append(seen, *body.Actor)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	full := map[string]string{"DISPATCH_URL": server.URL, "DISPATCH_TOKEN": "fixture", "DISPATCH_STATE_DIR": t.TempDir()}
	for name, value := range env {
		full[name] = value
	}
	var stdout, stderr bytes.Buffer
	groups := []AddGroup{writeLeaf("comment", "dispatch_comment"), writeLeaf("artifact upload", "dispatch_artifact"), readLeaf, previewLeaf}
	call.code = Main(args, func(name string) string { return full[name] }, Stdio{Stdout: &stdout, Stderr: &stderr}, identityDeclarations(), groups...)
	server.Close()
	call.stdout, call.stderr, call.requests, call.actors = stdout.String(), stderr.String(), int(requests.Load()), seen
	return call
}

func leafPath(args []string) string {
	words := []string{"dispatch"}
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") {
			break
		}
		words = append(words, arg)
	}
	return strings.Join(words, " ")
}

func TestDispatchRefusesACallWithNoHostOrSessionBeforeAnyRequest(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  map[string]string
		args []string
		want string
	}{
		{"no host, dry run", nil, []string{"comment", "--dry-run"}, noHostRefusal},
		{"no host", nil, []string{"comment"}, noHostRefusal},
		{"no host, session named", map[string]string{"DISPATCH_SESSION_ID": hostSession}, []string{"comment"}, noHostRefusal},
		{"unknown host", map[string]string{"DISPATCH_HOST": "ompx", "DISPATCH_SESSION_ID": hostSession}, []string{"comment", "--dry-run"},
			"DISPATCH_HOST is \"ompx\", not omp, claude or codex."},
		{"unknown host on a read", map[string]string{"DISPATCH_HOST": "ompx"}, []string{"search"},
			"DISPATCH_HOST is \"ompx\", not omp, claude or codex."},
		{"omp with no session", map[string]string{"DISPATCH_HOST": "omp"}, []string{"comment", "--dry-run"},
			"DISPATCH_SESSION_ID is not set, so this call has no session to act as. The host plugin sets it in an agent's shell."},
		{"claude with no session", map[string]string{"DISPATCH_HOST": "claude", "DISPATCH_SESSION_ID": hostSession}, []string{"comment"},
			"ENVOY_SESSION_ID or CLAUDE_CODE_SESSION_ID is not set, so this call has no session to act as. The host plugin sets it in an agent's shell."},
		{"codex with no thread", map[string]string{"DISPATCH_HOST": "codex", "DISPATCH_SESSION_ID": hostSession}, []string{"comment"},
			"CODEX_THREAD_ID is not set, so this call has no session to act as. The host plugin sets it in an agent's shell."},
		{"hostless write with no session", nil, []string{"artifact", "upload", "--dry-run"},
			"DISPATCH_SESSION_ID names no session. With no host, a write acts as the session DISPATCH_SESSION_ID names."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := runIdentityCall(t, tc.env, tc.args...)
			want := leafPath(tc.args) + " was not called: 1 problem\n- " + tc.want + "\n"
			if got.code != clikit.BadUsage || !strings.HasPrefix(got.stderr, want) || got.stdout != "" || got.requests != 0 {
				t.Errorf("dispatch %v: exit %d, stdout %q, stderr %q, %d requests; want exit 2, stderr from %q and no request",
					tc.args, got.code, got.stdout, got.stderr, got.requests, want)
			}
		})
	}
}

func TestDispatchHostRefusalIsOneJSONProblem(t *testing.T) {
	got := runIdentityCall(t, nil, "comment", "--json")
	var problem clikit.Problem
	if err := json.Unmarshal([]byte(got.stderr), &problem); err != nil {
		t.Fatalf("stderr is not one JSON problem: %v\n%s", err, got.stderr)
	}
	if got.code != clikit.BadUsage || problem.Code != clikit.CodeUsage || len(problem.Problems) != 1 || problem.Problems[0] != noHostRefusal || got.requests != 0 {
		t.Errorf("JSON refusal exit %d, problem %+v, %d requests", got.code, problem, got.requests)
	}
}

func TestDispatchRefusesADryRunThatNeverAsksForTheSession(t *testing.T) {
	got := runIdentityCall(t, nil, "preview", "--body", "hello", "--dry-run")
	want := "dispatch preview was not called: 1 problem\n- " + noHostRefusal + "\n"
	if got.code != clikit.BadUsage || !strings.HasPrefix(got.stderr, want) || got.stdout != "" || got.requests != 0 {
		t.Errorf("dispatch preview --dry-run: exit %d, stdout %q, stderr %q, %d requests; want exit 2, no output, stderr from %q",
			got.code, got.stdout, got.stderr, got.requests, want)
	}
}

func TestDispatchReportsAnInputProblemBeforeTheSessionRefusal(t *testing.T) {
	for _, args := range [][]string{{"preview"}, {"preview", "--dry-run"}} {
		got := runIdentityCall(t, nil, args...)
		want := "dispatch preview was not called: 1 problem\n- preview needs body.\n"
		if got.code != clikit.BadUsage || !strings.HasPrefix(got.stderr, want) || got.requests != 0 {
			t.Errorf("dispatch %v: exit %d, stderr %q, %d requests; want exit 2 and stderr from %q", args, got.code, got.stderr, got.requests, want)
		}
	}
}

func TestDispatchWritesActAsTheHostSession(t *testing.T) {
	for _, tc := range []struct {
		name     string
		env      map[string]string
		args     []string
		id, host string
	}{
		{"omp", map[string]string{"DISPATCH_HOST": "omp", "DISPATCH_SESSION_ID": hostSession}, []string{"comment"}, hostSession, "omp"},
		{"claude", map[string]string{"DISPATCH_HOST": "claude", "CLAUDE_CODE_SESSION_ID": hostSession}, []string{"comment"}, hostSession, "claude"},
		{"codex registered thread", map[string]string{"DISPATCH_HOST": "codex", "AGENT_SESSION_OMP_ID": hostSession, "CODEX_THREAD_ID": launchSession}, []string{"comment"}, hostSession, "codex"},
		{"hostless write with a named session", map[string]string{"DISPATCH_SESSION_ID": hostSession}, []string{"artifact", "upload"}, hostSession, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := runIdentityCall(t, tc.env, tc.args...)
			if got.code != 0 || len(got.actors) != 1 || got.actors[0].ID != tc.id || got.actors[0].Origin == nil || got.actors[0].Origin.Host != tc.host {
				t.Errorf("dispatch %v: exit %d, stderr %q, actors %+v; want one write as %s from host %q", tc.args, got.code, got.stderr, got.actors, tc.id, tc.host)
			}
		})
	}
	dry := runIdentityCall(t, map[string]string{"DISPATCH_HOST": "omp", "DISPATCH_SESSION_ID": hostSession}, "comment", "--dry-run")
	if dry.code != 0 || dry.stdout != fmt.Sprintf("dry run as %q\n", hostSession) || dry.requests != 0 {
		t.Errorf("Hosted dry run: exit %d, stdout %q, stderr %q, %d requests", dry.code, dry.stdout, dry.stderr, dry.requests)
	}
	read := runIdentityCall(t, nil, "search")
	if read.code != 0 || read.requests != 1 || read.stderr != "" {
		t.Errorf("A hostless read with no session: exit %d, stderr %q, %d requests; want it sent", read.code, read.stderr, read.requests)
	}
}

func fakeLauncher(t *testing.T, session string) (string, *atomic.Int32) {
	t.Helper()
	ln, err := net.Listen("unix", filepath.Join(t.TempDir(), "launcher"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	var reads atomic.Int32
	go func() {
		for {
			connection, err := ln.Accept()
			if err != nil {
				return
			}
			reads.Add(1)
			line, err := bufio.NewReader(connection).ReadBytes('\n')
			var req launcherwire.AgentRequest
			if err == nil && json.Unmarshal(line, &req) == nil {
				_ = json.NewEncoder(connection).Encode(launcherwire.AgentIdentity{ID: req.ID, Session: session, Role: "worker", Saved: "/tmp/example"})
			}
			connection.Close()
		}
	}()
	return ln.Addr().String(), &reads
}

func TestDispatchManagedWorkerActsAsTheLauncherSession(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  map[string]string
		args []string
		host string
	}{
		{"no host", nil, []string{"comment"}, ""},
		{"omp with no session variable", map[string]string{"DISPATCH_HOST": "omp"}, []string{"comment"}, "omp"},
		{"a host with no plugin", map[string]string{"DISPATCH_HOST": "ompx"}, []string{"comment"}, ""},
		{"hostless write", nil, []string{"artifact", "upload"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			socket, reads := fakeLauncher(t, launchSession)
			env := map[string]string{launcherwire.SocketVariable: socket}
			for name, value := range tc.env {
				env[name] = value
			}
			got := runIdentityCall(t, env, tc.args...)
			if got.code != 0 || reads.Load() != 1 || len(got.actors) != 1 || got.actors[0].ID != launchSession || got.actors[0].Origin.Host != tc.host {
				t.Errorf("dispatch %v: exit %d, stderr %q, launcher reads %d, actors %+v; want one write as the launcher session from host %q",
					tc.args, got.code, got.stderr, reads.Load(), got.actors, tc.host)
			}
		})
	}
	socket, reads := fakeLauncher(t, launchSession)
	dry := runIdentityCall(t, map[string]string{launcherwire.SocketVariable: socket}, "comment", "--dry-run")
	if dry.code != 0 || reads.Load() != 0 || dry.requests != 0 || strings.Contains(dry.stdout, "unknown") {
		t.Errorf("Managed dry run: exit %d, stdout %q, stderr %q, launcher reads %d, %d requests; want exit 0 with no connection",
			dry.code, dry.stdout, dry.stderr, reads.Load(), dry.requests)
	}
}
