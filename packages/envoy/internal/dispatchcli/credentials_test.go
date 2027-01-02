package dispatchcli

import (
	"bytes"
	"context"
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
