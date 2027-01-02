package dispatchcli

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/tools"
	"github.com/spf13/cobra"
)

func TestDispatchCredentialSource(t *testing.T) {
	const fileBearer = "fixture-file"
	const envBearer = "fixture-env"
	const settingsBearer = "fixture-settings"
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path != "/api/v2/me" {
			t.Errorf("Operation path %q", r.URL.Path)
		}
		_, _ = io.WriteString(w, r.Header.Get("Authorization"))
	}))
	defer server.Close()
	root := t.TempDir()
	tokenFile := filepath.Join(root, "fixture-token")
	settingsFile := filepath.Join(root, "envoy.json")
	if err := os.WriteFile(tokenFile, []byte(fileBearer+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settingsFile, []byte(`{"dispatch":{"serverUrl":"`+server.URL+`","token":"`+settingsBearer+`"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name          string
		settings      map[string]string
		authorization string
		problem       string
	}{
		{"bearer file first", map[string]string{"DISPATCH_TOKEN": envBearer, "DISPATCH_TOKEN_FILE": tokenFile}, "Bearer " + fileBearer, ""},
		{"environment bearer", map[string]string{"DISPATCH_TOKEN": envBearer}, "Bearer " + envBearer, ""},
		{"configuration bearer", nil, "Bearer " + settingsBearer, ""},
		{"forced broker cannot fall back", map[string]string{"DISPATCH_TOKEN": envBearer, "DISPATCH_TOKEN_BROKER": "1", "AGENT_SECRETS_URL": server.URL}, "", "NOT_SIGNED_IN"},
		{"invalid cut", map[string]string{"DISPATCH_TOKEN_BROKER_READ": "1", "DISPATCH_TOKEN_BROKER_AS_OF": "2024-13-01T00:00:00Z"}, "", "DISPATCH_TOKEN_BROKER_AS_OF"},
		{"incomplete token pair", map[string]string{"DISPATCH_BROKER_TOKEN_FILE": tokenFile}, "", "DISPATCH_BROKER_DPOP_KEY_FILE"},
	} {
		t.Run(test.name, func(t *testing.T) {
			before := requests.Load()
			var stdout, stderr bytes.Buffer
			env := func(name string) string {
				switch name {
				case "DISPATCH_URL":
					return server.URL
				case "ENVOY_CONFIG_FILE":
					return settingsFile
				case "DISPATCH_HOST":
					return "omp"
				case "DISPATCH_SESSION_ID":
					return "0183e845-86cc-7faa-83b9-e504d7fc995c"
				case "DISPATCH_STATE_DIR":
					return root
				default:
					return test.settings[name]
				}
			}
			group := func(r Registrar) {
				r.Add(r.Root(), &cobra.Command{Use: "api", Short: "Call one API path"}, Command{Tool: "dispatch_api", Run: func(ctx context.Context, x Exec, _ []string) error {
					answer, err := x.Raw(ctx, http.MethodGet, "/api/v2/me", nil, nil)
					if err != nil {
						return err
					}
					return x.Print(clikit.Bytes, answer.Body, string(answer.Body))
				}})
			}
			code := Main([]string{"api"}, env, Stdio{Stdout: &stdout, Stderr: &stderr}, []tools.Declaration{{Tool: "dispatch_api", Raw: true, Right: tools.RightNone}}, group)
			if test.problem != "" {
				if code != 1 || requests.Load() != before || stdout.Len() != 0 || !strings.Contains(stderr.String(), test.problem) {
					t.Errorf("Refusal exit %d, requests %d, stdout %q, stderr %q", code, requests.Load()-before, stdout.String(), stderr.String())
				}
				return
			}
			if code != 0 || stderr.Len() != 0 || requests.Load() != before+1 || stdout.String() != test.authorization {
				t.Errorf("Credential exit %d, requests %d, stdout %q, stderr %q", code, requests.Load()-before, stdout.String(), stderr.String())
			}
		})
	}
}

func TestProjectReporterIgnoresLauncherAndBearer(t *testing.T) {
	const grant = "fixture-airlock"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h := r.Header.Get("Authorization"); h != "DPoP "+grant {
			t.Errorf("The request did not use the project result grant: %q", h)
		}
		if r.URL.Path == "/api/v2/openapi" {
			_, _ = io.WriteString(w, `{"openapi":"3.1.0","paths":{"/api/v2/projects/{key}/results":{"post":{}}}}`)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	var stderr bytes.Buffer
	env := func(name string) string {
		switch name {
		case "DISPATCH_URL":
			return server.URL
		case "DISPATCH_RESULTS_TOKEN":
			return grant
		case "ENVOY_LAUNCHER_SOCKET", "DISPATCH_HOST", "DISPATCH_SESSION_ID", "DISPATCH_TOKEN":
			t.Errorf("Sessionless project reporter read %s", name)
		}
		return ""
	}
	group := func(r Registrar) {
		cmd := &cobra.Command{Use: "record", Short: "Record a result"}
		cmd.Flags().String("project", "", "Project key")
		r.Add(r.Group("result", "Work with results"), cmd, Command{
			Tool: "dispatch_result", Run: func(ctx context.Context, x Exec, _ []string) error {
				_, err := x.Step(ctx, "record", StepInput{Path: map[string]string{"key": "DSP"}}, nil)
				return err
			},
		})
	}
	decl := tools.Declaration{Tool: "dispatch_result", Right: tools.RightNone, Steps: []tools.Step{{Name: "record", Role: tools.Main, Writes: true, Route: tools.Route{Method: http.MethodPost, Path: "/api/v2/projects/{key}/results", Document: tools.Public}}}}
	code := Main([]string{"result", "record", "--project", "DSP"}, env, Stdio{Stdout: io.Discard, Stderr: &stderr}, []tools.Declaration{decl}, group)
	if code != 0 || stderr.Len() != 0 {
		t.Fatalf("Project result exit %d, stderr %q", code, stderr.String())
	}
}

func TestDispatchBrokerReadTrade(t *testing.T) {
	const cut = "2026-11-19T08:30:00.123456Z"
	var trades, operations atomic.Int32
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		trades.Add(1)
		if err := r.ParseForm(); err != nil || r.Method != http.MethodPost || r.URL.Path != "/v1/oauth/token" ||
			r.PostForm.Get("subject_token") != "fixture.projected.token" || r.PostForm.Get("session") != "fixture-job" ||
			r.PostForm.Get("scope") != "read" || r.PostForm.Get("as_of") != cut || r.Header.Get("DPoP") == "" {
			t.Error("Broker received the wrong read-only trade")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"fixture-broker","token_type":"DPoP","expires_in":3600,"scope":"read"}`)
	}))
	defer broker.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		operations.Add(1)
		if r.Header.Get("Authorization") != "DPoP fixture-broker" || r.Header.Get("DPoP") == "" {
			t.Error("Dispatch received no broker credential and proof")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	dir := t.TempDir()
	path := filepath.Join(dir, "subject")
	if err := os.WriteFile(path, []byte("fixture.projected.token"), 0600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{
		"DISPATCH_URL": server.URL, "DISPATCH_STATE_DIR": dir, "DISPATCH_TOKEN": "fixture-bearer",
		"DISPATCH_TOKEN_BROKER_READ": "1", "DISPATCH_TOKEN_BROKER_AS_OF": cut,
		"AGENT_SECRETS_URL": broker.URL, "AGENT_SECRETS_MACHINE_IDENTITY": "kubernetes",
		"AGENT_SECRETS_MACHINE_TOKEN_FILE": path, "AGENT_SECRETS_SESSION": "fixture-job",
	}
	code, stderr := runCredentialAPIFixture(env)
	if code != 0 || stderr != "" || trades.Load() != 1 || operations.Load() != 1 {
		t.Errorf("Read trade exit %d, trades %d, operations %d, stderr %q", code, trades.Load(), operations.Load(), stderr)
	}
}

func TestDispatchTokenFiles(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Authorization") != "DPoP fixture-file-token" || r.Header.Get("DPoP") == "" {
			t.Error("Dispatch received no file credential and proof")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	dir := t.TempDir()
	tokenPath, keyPath := filepath.Join(dir, "token"), filepath.Join(dir, "key")
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tokenPath, []byte("fixture-file-token\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encoded}), 0600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{
		"DISPATCH_URL": server.URL, "DISPATCH_STATE_DIR": dir,
		"DISPATCH_BROKER_TOKEN_FILE": tokenPath, "DISPATCH_BROKER_DPOP_KEY_FILE": keyPath,
	}
	code, stderr := runCredentialAPIFixture(env)
	if code != 0 || stderr != "" || requests.Load() != 1 {
		t.Errorf("Token files exit %d, requests %d, stderr %q", code, requests.Load(), stderr)
	}
}

func runCredentialAPIFixture(env map[string]string) (int, string) {
	var stderr bytes.Buffer
	group := func(r Registrar) {
		r.Add(r.Root(), &cobra.Command{Use: "api", Short: "Call one API path"}, Command{
			Tool: "dispatch_api",
			Run: func(ctx context.Context, x Exec, _ []string) error {
				_, err := x.Raw(ctx, http.MethodGet, "/api/v2/me", nil, nil)
				return err
			},
		})
	}
	code := Main([]string{"api"}, func(name string) string { return env[name] }, Stdio{Stdout: io.Discard, Stderr: &stderr},
		[]tools.Declaration{{Tool: "dispatch_api", Raw: true, Right: tools.RightNone}}, group)
	return code, stderr.String()
}
