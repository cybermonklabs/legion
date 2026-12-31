//go:build testhooks

package documents_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

// A presented broker token decides even when a valid cookie rides beside it. A project-scoped
// broker session that can read the document joins read-only, not as the writable cookie's person.
// An inactive token and a limited read-only broker token get the broker token's refusal.
func TestADocumentSocketUpgradePresentingATokenBesideACookieIsTheTokens(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDocumentSocketTokenRig(t, time.Hour, clocktest.New(time.Now()))
	rig.CreateSpec(t)
	url := "ws" + strings.TrimPrefix(rig.Server.URL, "http") + "/ws/doc/" + rig.ArtifactID
	for _, beside := range []struct {
		name   string
		answer func(jkt string) ciphertoken.Introspection
		status int
		code   string
	}{
		{"an inactive broker token", nil, http.StatusUnauthorized, "BROKER_TOKEN_NOT_ACTIVE"},
		{"a limited read-only broker token", apitest.ReadOnlyToken, http.StatusForbidden, "READ_ONLY_TOKEN"},
		{"an eligible project-scoped broker session", apitest.LiveNamedToken, http.StatusSwitchingProtocols, ""},
	} {
		caller := testserver.NewBrokerCaller(t)
		var session string
		token := "a-token-beside-the-cookie: " + beside.name
		if beside.answer != nil {
			answer := beside.answer(caller.Jkt)
			session = answer.Session
			rig.Broker.Says(token, answer)
		}
		headers := apitest.PresentedHeaders(caller.Presenting(t, http.MethodGet, "/ws/doc/"+rig.ArtifactID, token, nil))
		looked := rig.Logins.Looked.Load()
		if beside.status == http.StatusSwitchingProtocols {
			peer := rig.OpenDocument(t, rig.ArtifactID, true, headers)
			if scope := apitest.TokenMessageScope(t, peer); scope != "readonly" {
				t.Errorf("%s beside a valid cookie: scope %q, want readonly", beside.name, scope)
			}
			registered := rig.Documents.ConnectedActors(rig.ArtifactID)
			if len(registered) != 1 || registered[0].Kind != "session" || registered[0].ID != session {
				t.Fatalf("room registered %+v, want the broker session %q alone, not the cookie's person", registered, session)
			}
			apitest.RequireEditDropped(t, rig.Database, peer, rig.ArtifactID, "Typed through the project-scoped broker session beside a cookie.")
			peer.CloseAndWait(t)
		} else if status, heard, code := apitest.DocumentSocketAnswer(t, url, http.Header{
			"Authorization": headers.Values("Authorization"), "DPoP": headers.Values("DPoP"),
			"Cookie": {rig.Cookie.Name + "=" + rig.Cookie.Value},
		}); code != beside.code || status != beside.status {
			t.Errorf("%s beside a valid cookie: %d %s, want %d %s", beside.name, status, heard, beside.status, beside.code)
		}
		if got := rig.Logins.Looked.Load() - looked; got != 0 {
			t.Errorf("%s read the cookie %d times, want none", beside.name, got)
		}
	}
}
