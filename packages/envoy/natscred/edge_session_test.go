package natscred_test

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/agenttoken"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

// edgeAccount is the service account the edge listener's platform tokens name, listed in an
// edge-session entry; edgeMachine is that entry's machine id.
const (
	edgeAccount = "system:serviceaccount:example-ns:example-edge"
	edgeMachine = "example-edge"
)

// edgeDispatch is a stand-in Dispatch serving GET /api/v1/whoami: the agent token it was made with
// is a person's agent token of id tokenID seeing PRIV, and every other bearer is 401. It keeps each
// bearer it was asked about.
type edgeDispatch struct {
	server *httptest.Server
	mu     sync.Mutex
	asked  []string
}

func newEdgeDispatch(t *testing.T, agentToken, tokenID string) *edgeDispatch {
	t.Helper()
	d := &edgeDispatch{}
	d.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bearer, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		d.mu.Lock()
		d.asked = append(d.asked, bearer)
		d.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/api/v1/whoami" || bearer != agentToken {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":"UNAUTHORIZED","error":"unknown credential"}`))
			return
		}
		_, _ = w.Write([]byte(`{"cut":null,"kind":"agent","owner":"ada","project":null,"projects":["PRIV"],"scopes":["person"],"service":null,"session":null,"sign_in_required":false,"token_id":"` + tokenID + `"}`))
	}))
	t.Cleanup(d.server.Close)
	return d
}

// bearers is every bearer Dispatch was asked about, in order.
func (d *edgeDispatch) bearers() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string{}, d.asked...)
}

// The edge session's credential sends, at each CONNECT, the user edge-session/<session id>, as the
// password the platform token its reader holds then, and as the token the caller's agent token,
// retrying a refusal as Service does. On a hub behind the real auth service, listing the edge's
// account in an edge-session entry and asking a stand-in Dispatch, the connection is admitted as
// edge-session/<machine id>/<session id>, Dispatch is asked about the agent token as its bearer,
// and the grant is the session's delivery subject spelled with that token's id: the server takes
// its subscribe to it and refuses its subscribe to the session's plain delivery subject. With no
// platform token to read, the connection is refused and Dispatch is asked nothing.
func TestEdgeSessionCredentialPresentsTheSessionThePlatformTokenAndTheAgentToken(t *testing.T) {
	require.Equal(t, "edge-session/", natscred.EdgeSessionUserPrefix)
	const session, tokenID = "ses_edge", "tok-edge"
	raw := make([]byte, 32)
	_, err := rand.Read(raw)
	require.NoError(t, err)
	agentToken := "dsp_" + base64.RawURLEncoding.EncodeToString(raw)
	file := filepath.Join(t.TempDir(), "token")
	first := platformToken(edgeAccount, time.Now().Add(time.Hour))
	require.NoError(t, os.WriteFile(file, []byte(first+"\n"), 0o600))
	reader := natscred.ServiceFile(file, "NATS_SERVICE_TOKEN_FILE")

	option := natscred.EdgeSession(session, agentToken, reader)
	user, password := userInfo(t, option)
	require.Equal(t, natscred.EdgeSessionUserPrefix+session, user)
	require.Equal(t, first, password)
	opts := nats.GetDefaultOptions()
	require.NoError(t, option(&opts))
	require.Equal(t, agentToken, opts.Token, "the CONNECT's token field")
	later := platformToken(edgeAccount, time.Now().Add(50*time.Minute))
	require.NoError(t, os.WriteFile(file, []byte(later+"\n"), 0o600))
	_, password = userInfo(t, option)
	require.Equal(t, later, password, "the next CONNECT sent a token the reader no longer holds")

	dispatch := newEdgeDispatch(t, agentToken, tokenID)
	rig := startRig(t, "edge-session/"+edgeMachine+"/*="+edgeAccount, natscallout.Deps{
		ServiceToken: func(_ context.Context, raw string) (identity.Caller, error) { return readPlatformToken(raw) },
		AgentTokens:  agenttoken.New(agenttoken.Options{DispatchURL: dispatch.server.URL, HTTPClient: dispatch.server.Client()}),
	})
	var mu sync.Mutex
	var errs []string
	nc, err := nats.Connect(rig.url, option, nats.Timeout(10*time.Second), nats.NoReconnect(),
		nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
			mu.Lock()
			errs = append(errs, err.Error())
			mu.Unlock()
		}))
	require.NoError(t, err, "the edge session's connection was refused:\n%s", rig.log.String())
	t.Cleanup(nc.Close)
	cid, err := nc.GetClientID()
	require.NoError(t, err)
	require.Equal(t, "edge-session/"+edgeMachine+"/"+session, authorizedUser(t, rig.server, cid))
	require.Equal(t, []string{agentToken}, dispatch.bearers(), "the bearers Dispatch was asked about")

	deliver, err := bus.EdgeDeliverSubject(tokenID, session)
	require.NoError(t, err)
	_, err = nc.SubscribeSync(deliver)
	require.NoError(t, err)
	_, err = nc.SubscribeSync(bus.DeliverSubject(session))
	require.NoError(t, err)
	require.NoError(t, nc.Flush())
	refused := `Permissions Violation for Subscription to "` + bus.DeliverSubject(session) + `"`
	testwait.Until(t, refused, func() ([]string, bool) {
		mu.Lock()
		defer mu.Unlock()
		seen := false
		for _, line := range errs {
			if strings.Contains(line, "Permissions Violation") && !strings.Contains(line, refused) {
				t.Fatalf("the server refused the edge session's own subscribe: %s", line)
			}
			seen = seen || strings.Contains(line, refused)
		}
		return append([]string{}, errs...), seen
	})

	t.Run("no platform token to read", func(t *testing.T) {
		missing := natscred.EdgeSession(session, agentToken, natscred.ServiceFile(filepath.Join(t.TempDir(), "missing"), "NATS_SERVICE_TOKEN_FILE"))
		nc, err := nats.Connect(rig.url, missing, nats.Timeout(10*time.Second), nats.NoReconnect())
		if err == nil {
			nc.Close()
		}
		require.ErrorIs(t, err, nats.ErrAuthorization, "the hub admitted an edge session that sent no platform token")
		require.Equal(t, []string{agentToken}, dispatch.bearers(), "Dispatch was asked about a connection that sent no platform token")
	})
}
