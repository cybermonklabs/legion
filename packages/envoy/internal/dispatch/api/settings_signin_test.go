// settings_signin_test.go holds what a Dispatch sign-in's token may do with Dispatch's settings: the
// sign-in is made, approved and traded at a real broker (ciphertest.Rig.DispatchSignIn), and its
// token reaches this server through the real broker-token verifier, which asks that broker about it.
package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/dpopreplay"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestADispatchSignInTickingSettingsWritesASetting: settings is a scope a person may tick for a
// Dispatch sign-in, and the token traded from the sign-in carries the scopes ticked, which every
// write of a setting needs. So a sign-in whose person ticked settings, beside person or alone,
// writes the deployment's new-issue defaults in /api/v1 and /api/v2, and the write lands; one that
// asked for settings beside person and whose person left settings unticked is refused each write
// 403 OAUTH_SCOPE_REQUIRED naming settings, under the challenge for it, and the defaults stay as
// they were. The broker's introspection of each traded token names exactly the scopes ticked.
//
// The named reverts: leave settings out of DISPATCH_SIGN_IN_SCOPES, and the broker refuses the
// sign-in's request SCOPE_NOT_CONSENTABLE; read the asked scopes in place of the approved ones, and
// the sign-in that left settings unticked writes.
func TestADispatchSignInTickingSettingsWritesASetting(t *testing.T) {
	t.Parallel()
	broker := ciphertest.NewRig(t)
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{
		brokerTokens: func(database *store.Store) *ciphertoken.Verifier {
			verifier, err := ciphertoken.New(ciphertoken.Options{
				BrokerURL: broker.URL,
				Account:   ciphertoken.NewAccountToken("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", accountTokenFile(t, broker.UIToken)),
				Origins:   []string{testServerURL}, Replay: dpopreplay.NewDPoPProofs(database.Pool),
				Address: auth.ForwardedAddress, WaitArm: testwait.BoundArm(t),
			})
			if err != nil {
				t.Fatalf("the verifier of the real broker's tokens: %v", err)
			}
			return verifier
		},
	})
	seedPeople(t, database, broker.Operator)
	for _, signIn := range []struct {
		name            string
		asked, approved []string
		writes          bool
	}{
		{"person and settings ticked", []string{model.ScopePerson, model.ScopeSettings}, []string{model.ScopePerson, model.ScopeSettings}, true},
		{"settings ticked alone", []string{model.ScopeSettings}, []string{model.ScopeSettings}, true},
		{"settings left unticked", []string{model.ScopePerson, model.ScopeSettings}, []string{model.ScopePerson}, false},
	} {
		t.Run(signIn.name, func(t *testing.T) {
			key, token := broker.DispatchSignIn(t, signIn.asked, signIn.approved)
			want := strings.Join(slices.Sorted(slices.Values(signIn.approved)), " ")
			if answer := broker.Introspect(t, token); !answer.Active || answer.ProjectScope != oauthwire.ProjectScopeConsented || answer.Scope != want {
				t.Fatalf("the broker's introspection of the traded token = %+v, want a live consented token holding %q", answer, want)
			}
			caller := delegationCaller(t, key)
			send := func(method, path string, body any) *httptest.ResponseRecorder {
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, caller.presenting(t, method, path, token, body))
				return response
			}
			stored := func() newIssueSettings {
				t.Helper()
				read := send(http.MethodGet, "/api/v2/settings/new-issue", nil)
				requireTaken(t, "the read of the new-issue defaults", read, http.StatusOK)
				return decodeBody[newIssueSettings](t, read)
			}
			for _, version := range []string{"v1", "v2"} {
				before := stored()
				label := "signin-" + version + "-" + strings.ReplaceAll(signIn.name, " ", "-")
				put := send(http.MethodPut, "/api/"+version+"/settings/new-issue", map[string]any{"label": label, "session": ""})
				after := stored()
				if !signIn.writes {
					assertScopeRefused(t, version+" PUT of the new-issue defaults", put, model.ScopeSettings)
					if after != before {
						t.Fatalf("the new-issue defaults after the refused %s write = %+v, want %+v as before", version, after, before)
					}
					continue
				}
				requireTaken(t, version+" PUT of the new-issue defaults", put, http.StatusOK)
				if after.Label != label {
					t.Fatalf("the new-issue defaults after the %s write = %+v, want the label %q", version, after, label)
				}
			}
		})
	}
}
