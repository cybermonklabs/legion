package corecmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/tools"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
	"github.com/spf13/cobra"
)

type signInBroker struct {
	*httptest.Server
	starts, polls atomic.Int32
	mu            sync.Mutex
	asked         [][]string
}

func newSignInBroker(t *testing.T, approved []string) *signInBroker {
	b := &signInBroker{}
	b.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.ParseForm() != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch r.URL.Path {
		case "/v1/oauth/device_authorization":
			b.starts.Add(1)
			claims, err := record.VerifyRequestObject(r.Form.Get("request"), "http://"+r.Host, time.Minute, time.Now())
			if err != nil || len(claims.Details) != 1 || r.Form.Get("scope") != "dispatch" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"invalid_request","error_description":"the fixture serves only a Dispatch sign-in"}`))
				return
			}
			b.mu.Lock()
			b.asked = append(b.asked, claims.Details[0].Actions)
			b.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"device_code": "private-grant-fixture", "user_code": "E5F6", "verification_uri": "http://" + r.Host + "/approve", "interval": 1, "expires_in": 90,
			})
		case "/v1/oauth/token":
			b.polls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token_type": "DPoP", "credential_id": "login-example", "credential_expires_at": time.Now().Add(time.Hour).Format(time.RFC3339),
				"expires_in": 90, "scope": "dispatch", "dispatch_scopes": approved,
				"access_token": "private-access-fixture", "refresh_token": "private-refresh-fixture",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(b.Close)
	return b
}

func (b *signInBroker) askedScopes() [][]string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.asked)
}

func TestAuthLoginKeepsApprovedRights(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		flags    []string
		asked    []string
		approved []string
	}{
		{"person by default", nil, []string{"person"}, []string{"person"}},
		{"named sign-in scopes approved in part", []string{"--scope", "person,p0,issue-create"}, []string{"issue-create", "p0", "person"}, []string{"issue-create", "person"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			broker := newSignInBroker(t, tc.approved)
			path := filepath.Join(t.TempDir(), "device-login.json")
			x := &cmdtest.Exec{
				Cmd: newAuthLoginCommand(), Now: time.Now(),
				Env:  map[string]string{"AGENT_SECRETS_URL": broker.URL, "AGENT_SECRETS_DEVICE_LOGIN_FILE": path},
				Held: []clikit.Right{"approve"}, HeldKnown: true,
			}
			var progress bytes.Buffer
			x.Cmd.SetErr(&progress)
			if err := x.Cmd.ParseFlags(append([]string{"--device", "--person", "ada@example.test", "--reason", "/dev/stdin"}, tc.flags...)); err != nil {
				t.Fatal(err)
			}
			if err := runAuthLogin(context.Background(), x, nil); err != nil {
				t.Fatalf("auth login %v: %v", tc.flags, err)
			}
			if asked := broker.askedScopes(); len(asked) != 1 || !slices.Equal(asked[0], tc.asked) {
				t.Errorf("auth login %v asked for %v, want exactly the sign-in scopes %v", tc.flags, asked, tc.asked)
			}
			if broker.starts.Load() != 1 || broker.polls.Load() != 1 || !strings.Contains(progress.String(), "E5F6") || !strings.Contains(progress.String(), broker.URL+"/approve") {
				t.Errorf("start/poll count or public verification prompt is wrong")
			}
			want := make([]clikit.Right, 0, len(tc.approved))
			for _, scope := range tc.approved {
				want = append(want, clikit.Right(scope))
			}
			if !x.HeldKnown || !slices.Equal(x.Held, want) || len(x.Printed) != 1 || x.Printed[0].Kind != clikit.Interactive {
				t.Fatalf("held rights = %v, known = %t, disposition count = %d; want exactly the approved %v", x.Held, x.HeldKnown, len(x.Printed), want)
			}
			if strings.Contains(progress.String()+string(x.Printed[0].Body)+x.Printed[0].Text, "private-") {
				t.Fatal("device login printed a private credential")
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != 0o600 {
				t.Errorf("file mode = %04o, want 0600", info.Mode().Perm())
			}
		})
	}
}

func TestAuthLoginHelpLeavesOutRightsTheSignInLacks(t *testing.T) {
	t.Parallel()
	broker := newSignInBroker(t, []string{"person"})
	env := map[string]string{
		"AGENT_SECRETS_URL": broker.URL, "AGENT_SECRETS_PERSON": "ada@example.test",
		"AGENT_SECRETS_DEVICE_LOGIN_FILE": filepath.Join(t.TempDir(), "device-login.json"), "DISPATCH_STATE_DIR": t.TempDir(),
	}
	planted := func(r dispatchcli.Registrar) {
		group := r.Group("sample", "Work with samples")
		for _, right := range []clikit.Right{"person", "settings"} {
			r.Add(group, &cobra.Command{Use: string(right), Short: "Use a sample that needs " + string(right)}, dispatchcli.Command{
				Declaration: clikit.Declaration{Kind: clikit.Resource, Right: right},
				Run:         func(context.Context, dispatchcli.Exec, []string) error { return nil },
			})
		}
	}
	run := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := dispatchcli.Main(args, func(name string) string { return env[name] },
			dispatchcli.Stdio{Stdin: strings.NewReader(""), Stdout: &stdout, Stderr: &stderr}, tools.All(), Add, planted)
		return code, stdout.String(), stderr.String()
	}
	const lastLine = "1 more command needs the right settings: dispatch help --all"
	if code, help, stderr := run("help"); code != 0 || !strings.Contains(help, "dispatch sample settings") || strings.Contains(help, "more command") {
		t.Fatalf("help before the sign-in exit %d, stderr %q, stdout:\n%s", code, stderr, help)
	}
	if code, stdout, stderr := run("auth", "login", "--device"); code != 0 {
		t.Fatalf("auth login exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	code, help, stderr := run("help")
	lines := strings.Split(strings.TrimSpace(help), "\n")
	if code != 0 || !strings.Contains(help, "dispatch sample person") || strings.Contains(help, "dispatch sample settings") || lines[len(lines)-1] != lastLine {
		t.Errorf("help after a sign-in that holds person exit %d, stderr %q, stdout:\n%s\nwant the settings command left out and the last line %q", code, stderr, help, lastLine)
	}
}

func TestAuthLoginRefusesUsageWithoutBrokerRequests(t *testing.T) {
	t.Parallel()
	var requests atomic.Int32
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	t.Cleanup(broker.Close)
	for _, tc := range []struct {
		name   string
		flags  []string
		extra  map[string]string
		wanted string
	}{
		{name: "no device flag", wanted: "--device"},
		{name: "no approver", flags: []string{"--device", "--person", ""}, wanted: "--person"},
		{name: "unsupported scope", flags: []string{"--device", "--scope", "approve"}, wanted: "--scope"},
		{name: "mixed none with scopes", flags: []string{"--device", "--scope", "none,person"}, wanted: "--scope"},
		{name: "scope a sign-in cannot give", flags: []string{"--device", "--scope", "person,settings"}, wanted: "--scope"},
		{name: "token file", flags: []string{"--device"}, extra: map[string]string{"DISPATCH_BROKER_TOKEN_FILE": "/unused/token"}, wanted: "DISPATCH_BROKER_TOKEN_FILE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "unused-login.json")
			x := &cmdtest.Exec{Cmd: newAuthLoginCommand(), Now: time.Now(), Env: map[string]string{
				"AGENT_SECRETS_URL": broker.URL, "AGENT_SECRETS_DEVICE_LOGIN_FILE": path, "AGENT_SECRETS_PERSON": "ada@example.test",
			}}
			for key, value := range tc.extra {
				x.Env[key] = value
			}
			if err := x.Cmd.ParseFlags(tc.flags); err != nil {
				t.Fatal(err)
			}
			err := runAuthLogin(context.Background(), x, nil)
			var refusal *clikit.CommandError
			if !errors.As(err, &refusal) || refusal.Exit != clikit.BadUsage || !strings.Contains(strings.Join(refusal.Problem.Problems, "\n"), tc.wanted) {
				t.Fatalf("wanted usage refusal naming %s, got %v", tc.wanted, err)
			}
			if x.HeldKnown || len(x.Printed) != 0 || requests.Load() != 0 {
				t.Error("invalid login took effect or contacted the broker")
			}
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("invalid login created the login file: stat error %v", err)
			}
		})
	}
}
