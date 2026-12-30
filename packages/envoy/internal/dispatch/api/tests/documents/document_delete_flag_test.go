//go:build testhooks

package documents_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestTheDocumentDeleteFlagHookIsMountedOnlyUnderTestHooks(t *testing.T) {
	t.Parallel()
	for _, hooks := range []bool{false, true} {
		path := filepath.Join(t.TempDir(), "flag")
		if err := os.WriteFile(path, []byte("off"), 0600); err != nil {
			t.Fatal(err)
		}
		tokens, err := auth.ParseSharedAgentTokens("agent-token")
		if err != nil {
			t.Fatal(err)
		}
		deps := core.Deps{TestHooks: core.TestHooks{Enabled: hooks}, AgentTokens: tokens, Identity: identity.HeaderIdentity{},
			DocumentsDeps: core.DocumentsDeps{DocumentDeleteFile: path}}
		mux := http.NewServeMux()
		lifetime, stop := context.WithCancel(t.Context())
		background := api.Register(mux, lifetime, deps)
		testcleanup.Add(t, func() { stop(); background.Wait() })
		for _, route := range []string{"/api/v1/artifacts/_test/document-delete-flag", "/api/v2/_test/artifacts/document-delete-flag"} {
			for _, tt := range []struct {
				auth bool
				body string
				want int
				file string
			}{
				{true, `{"value":"on"}`, http.StatusNotFound, "off"},
				{false, `{"value":"on"}`, http.StatusUnauthorized, "off"},
				{true, `{"value":"project:sdcheck"}`, http.StatusBadRequest, "off"},
				{true, `{"value":"on"}}`, http.StatusBadRequest, "off"},
				{true, `{"value":"on"}]`, http.StatusBadRequest, "off"},
				{true, `{"value":"project:SDCHECK"}`, http.StatusNoContent, "project:SDCHECK"},
			} {
				if !hooks && tt.want != http.StatusNotFound || hooks && tt.want == http.StatusNotFound {
					continue
				}
				if err := os.WriteFile(path, []byte("off"), 0600); err != nil {
					t.Fatal(err)
				}
				req := httptest.NewRequest(http.MethodPut, route, strings.NewReader(tt.body))
				req.Header.Set("Content-Type", "application/json")
				if tt.auth {
					req.Header.Set("Authorization", "Bearer agent-token")
				}
				answer := httptest.NewRecorder()
				mux.ServeHTTP(answer, req)
				if answer.Code != tt.want {
					t.Errorf("hooks=%t PUT %s %s: got %d %s, want %d", hooks, route, tt.body, answer.Code, answer.Body, tt.want)
				}
				got, err := os.ReadFile(path)
				if err != nil || strings.TrimSpace(string(got)) != tt.file {
					t.Errorf("hooks=%t PUT %s %s: flag = %q, %v; want %q", hooks, route, tt.body, got, err, tt.file)
				}
			}
		}
	}
}
