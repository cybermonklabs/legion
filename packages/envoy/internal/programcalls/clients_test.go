package programcalls

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/testcheckout"
)

func TestDispatchsClientTakesEachAnswerForARoleAsAnOutage(t *testing.T) {
	t.Setenv(dispatchPrincipalEnvVar, dispatchName)
	h := newHub(t)
	h.heard()
	h.privateProjects()
	h.follows("ses_b", nil)
	h.runs("ses_b", "the holder")
	h.roles.holds("ses_b", "CORE", "core-triage", native.HolderLive)
	h.roles.answers(native.RoleSendAnswer{Outcome: native.RoleSendOutcomeStored, EventID: "event-1"})
	h.open()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.routes.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), callerKey{}, Caller{Principal: dispatchName})))
	}))
	defer listener.Close()
	token := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(token, []byte("an account token"), 0o600))
	dispatch := envoy.New(listener.URL, envoy.WithAccountTokenFile(token))

	for name, ask := range map[string]func() error{
		"Role": func() error {
			_, err := dispatch.Role(t.Context(), "core-triage")
			return err
		},
		"Send": func() error {
			_, err := dispatch.Send(t.Context(), envoy.SendInput{TargetSession: "ses_b", Role: "core-triage", Message: "look", IdempotencyKey: "k1"})
			return err
		},
		"PublishToRole": func() error {
			_, err := dispatch.PublishToRole(t.Context(), envoy.RolePublishInput{
				Role: "core-triage", Message: "look", Payload: json.RawMessage(`{}`), IdempotencyKey: "k2",
				Post: listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: "11111111-1111-4111-8111-111111111111"},
			})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			err := ask()
			require.ErrorIs(t, err, envoy.ErrUnavailable)
			require.NotErrorIs(t, err, envoy.ErrNoRoleHolder)
			require.NotErrorIs(t, err, envoy.ErrNotFound)
		})
	}
	require.Empty(t, h.roles.took())
	require.Empty(t, h.messages())
	_, err := dispatch.Send(t.Context(), envoy.SendInput{TargetSession: "ses_b", Message: "look", IdempotencyKey: "k1"})
	require.NoError(t, err)
	require.Len(t, h.mailOf("ses_b"), 1)
}

// The Legion daemon's tests read the same file, so this answer and what the daemon takes from it stay one.
func TestCallerKeyReservedKeyAnswerIsTheCapturedFixture(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(testcheckout.RepositoryRoot(t), "packages/daemon/internal/notify/testdata/publish/403-reserved-key.json"))
	require.NoError(t, err)
	var capture struct {
		Request struct {
			Method, Path string
			Body         json.RawMessage
			BodySHA256   string `json:"body_sha256"`
		}
		Response struct {
			Status  int
			Headers map[string]string
			Body    string
		}
	}
	require.NoError(t, json.Unmarshal(raw, &capture))
	var body bytes.Buffer
	require.NoError(t, json.Compact(&body, capture.Request.Body))
	sum := sha256.Sum256(body.Bytes())
	require.Equal(t, capture.Request.BodySHA256, hex.EncodeToString(sum[:]))
	h := newHub(t)
	h.privateProjects()
	h.open(func(config *Config) { config.LegionKeyPolicy = legionKeyEnforce })

	got := h.call(Caller{SharedToken: true}, capture.Request.Method, capture.Request.Path, json.RawMessage(body.Bytes()))
	require.Equal(t, capture.Response.Status, got.status)
	require.Equal(t, capture.Response.Body, got.body)
	require.Equal(t, capture.Response.Headers["Content-Type"], got.header.Get("Content-Type"))
}
