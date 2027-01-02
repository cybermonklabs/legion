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
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

func TestAuthLoginKeepsApprovedRights(t *testing.T) {
	t.Parallel()
	var starts, polls atomic.Int32
	var brokerURL string
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/oauth/device_authorization":
			starts.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"device_code": "private-grant-fixture", "user_code": "E5F6", "verification_uri": brokerURL + "/approve", "interval": 1, "expires_in": 90,
			})
		case "/v1/oauth/token":
			polls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token_type": "DPoP", "credential_id": "login-example", "credential_expires_at": time.Now().Add(time.Hour).Format(time.RFC3339),
				"expires_in": 90, "scope": "dispatch", "dispatch_scopes": []string{"settings"},
				"access_token": "private-access-fixture", "refresh_token": "private-refresh-fixture",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(broker.Close)
	brokerURL = broker.URL
	path := filepath.Join(t.TempDir(), "device-login.json")
	x := &cmdtest.Exec{
		Cmd: newAuthLoginCommand(), Now: time.Now(),
		Env:  map[string]string{"AGENT_SECRETS_URL": broker.URL, "AGENT_SECRETS_DEVICE_LOGIN_FILE": path},
		Held: []clikit.Right{"approve"}, HeldKnown: true,
	}
	var progress bytes.Buffer
	x.Cmd.SetErr(&progress)
	if err := x.Cmd.ParseFlags([]string{"--device", "--person", "ada@example.test", "--scope", "person,settings", "--reason", "/dev/stdin"}); err != nil {
		t.Fatal(err)
	}
	if err := runAuthLogin(context.Background(), x, nil); err != nil {
		t.Fatal(err)
	}
	if starts.Load() != 1 || polls.Load() != 1 || !strings.Contains(progress.String(), "E5F6") || !strings.Contains(progress.String(), broker.URL+"/approve") {
		t.Errorf("start/poll count or public verification prompt is wrong")
	}
	if !x.HeldKnown || !slices.Equal(x.Held, []clikit.Right{"settings"}) || len(x.Printed) != 1 || x.Printed[0].Kind != clikit.Interactive {
		t.Fatalf("held rights = %v, known = %t, disposition count = %d", x.Held, x.HeldKnown, len(x.Printed))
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
